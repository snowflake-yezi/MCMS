package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"mcms/internal/auth"
	"mcms/internal/domain"
	"mcms/internal/domaincore"
	"mcms/internal/httpserver"
	"mcms/internal/inbox"
	"mcms/internal/integration"
	"mcms/internal/ops"
	"mcms/internal/receive"
	"mcms/internal/receiveconfig"
	"mcms/internal/secretbox"
	"mcms/internal/stalwart"
	"mcms/web"
)

func main() {
	if err := run(); err != nil {
		slog.Error("MCMS stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) == 2 && os.Args[1] == "healthcheck" {
		return healthcheck(os.Getenv("MCMS_LISTEN"))
	}
	if len(os.Args) > 1 {
		if len(os.Args) != 4 || os.Args[1] != "init-receive" {
			return errors.New("usage: mcms healthcheck | mcms init-receive PRIVATE_DIRECTORY MAILBOX_ADDRESS")
		}
		return receiveconfig.Init(os.Args[2], os.Args[3])
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	checks := map[string]httpserver.Check{"postgres": nil, "stalwart": nil}
	stalwartHost := ""
	if raw := os.Getenv("MCMS_STALWART_HEALTH_URL"); raw != "" {
		if u, err := url.Parse(raw); err == nil {
			stalwartHost = u.Hostname()
		}
	}
	if stalwartHost == "" {
		if raw := os.Getenv("MCMS_DIRECTORY_JMAP_URL"); raw != "" {
			if u, err := url.Parse(raw); err == nil {
				stalwartHost = u.Hostname()
			}
		}
	}
	smtpProbeAddr := strings.TrimSpace(os.Getenv("MCMS_SMTP_PROBE_ADDR"))
	if smtpProbeAddr == "" && stalwartHost != "" {
		smtpProbeAddr = net.JoinHostPort(stalwartHost, "25")
	}
	receiver := &receive.API{
		ShutdownCtx:   ctx,
		SMTPProbeAddr: smtpProbeAddr,
		WebHost:       strings.TrimSpace(os.Getenv("MCMS_WEB_HOST")),
		Secure:        os.Getenv("MCMS_SECURE_COOKIES") == "true",
		JMAPURL:       os.Getenv("MCMS_JMAP_SESSION_URL"),
		MXAddresses:   os.Getenv("MCMS_MX_ADDRESSES"),
		StalwartHost:  stalwartHost,
		PGHost:        os.Getenv("PGHOST"),
	}
	if err := configureNetwork(receiver); err != nil {
		return err
	}
	var pool *pgxpool.Pool
	if os.Getenv("PGHOST") != "" {
		var err error
		pool, err = pgxpool.New(ctx, "")
		if err != nil {
			return errors.New("invalid PostgreSQL configuration")
		}
		defer pool.Close()
		checks["postgres"] = pool.Ping
		receiver.Auth = auth.New(pool)
		if err := receiver.Auth.Migrate(ctx); err != nil {
			return err
		}
		go receiver.Auth.Run(ctx)
		receiver.Store = inbox.New(pool)
		integrations := integration.New(pool)
		if err := integrations.Migrate(ctx); err != nil {
			return err
		}
		receiver.Integrations = integrations
		opsStore := ops.New(pool)
		if err := opsStore.Migrate(ctx); err != nil {
			return err
		}
		if _, err := opsStore.ReconcileStalePending(ctx); err != nil {
			return err
		}
		go func() {
			tick := time.NewTicker(time.Minute)
			defer tick.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
					if _, err := opsStore.ReconcileStalePending(ctx); err != nil && ctx.Err() == nil {
						slog.Warn("could not reconcile interrupted submissions", "error", err)
					}
				}
			}
		}()
		box, err := secretbox.LoadFromEnvOrFile("MCMS_SECRETS_KEY", "MCMS_SECRETS_KEY_PREVIOUS", "")
		if err != nil {
			return err
		}
		if box == nil {
			slog.Warn("no secrets key configured; relay and webhook credentials stored as plaintext")
		}
		opsStore.SetSecretBox(box)
		integrations.SetSecretBox(box)
		if err := opsStore.EncryptLegacySecrets(ctx); err != nil {
			return err
		}
		if err := integrations.EncryptLegacySecrets(ctx); err != nil {
			return err
		}
		receiver.Ops = opsStore
		receiver.Store.OnMailboxChanged = func(_ context.Context, mailboxID, mailboxUID string, events []inbox.NewMessageEvent) {
			receiver.PublishMailboxChange(mailboxID, mailboxUID, events)
		}
		receiver.Store.OnNewMessageTx = integrations.EnqueueNewMessagesTx
		receiver.Store.OnNewMessage = func(eventCtx context.Context, ev inbox.NewMessageEvent) {
			receiver.ApplyInboundRules(eventCtx, ev)
			integrations.NotifyDispatcher()
		}
		go integrations.Run(ctx)
	}
	if configFile := os.Getenv("MCMS_RECEIVE_CONFIG"); configFile != "" {
		if receiver.Store == nil {
			return errors.New("receiving mail requires PostgreSQL")
		}
		config, err := receiveconfig.Load(configFile)
		if err != nil {
			return err
		}
		receiver.Config = config
		if err := receiver.Store.Migrate(ctx); err != nil {
			return err
		}
		for _, box := range config.Mailboxes {
			login := box.Login
			if login == "" {
				login = box.Address
			}
			client, err := stalwart.New(os.Getenv("MCMS_JMAP_SESSION_URL"), login, box.Password)
			if err != nil {
				return err
			}
			receiver.AddStaticClient(box.Address, client)
		}
	}
	if directoryConfig := os.Getenv("MCMS_DIRECTORY_CONFIG"); directoryConfig != "" {
		if pool == nil || receiver.JMAPURL == "" || os.Getenv("MCMS_RECEIVE_CONFIG") == "" {
			return errors.New("directory requires database and receiving configuration")
		}
		var service struct {
			Username, Password string
			ExcludedMailboxes  []string
		}
		contents, err := os.ReadFile(directoryConfig)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(contents, &service); err != nil {
			return errors.New("invalid directory configuration")
		}
		core, err := domaincore.New(os.Getenv("MCMS_DIRECTORY_JMAP_URL"), service.Username, service.Password)
		if err != nil {
			return err
		}
		mx, err := domain.Normalize(os.Getenv("MCMS_MX_HOST"))
		if err != nil {
			return errors.New("invalid MCMS_MX_HOST")
		}
		// Publish the directory before the first background sync can emit changes.
		var initial map[string]domain.MailboxRecord
		onChanged := func(records map[string]domain.MailboxRecord) { initial = records }
		receiver.Directory, err = domain.NewDirectory(ctx, pool, core, mx, os.Getenv("MCMS_MX_ADDRESSES"), service.Username, service.ExcludedMailboxes, func(records map[string]domain.MailboxRecord) { onChanged(records) })
		if err != nil {
			return err
		}
		onChanged = receiver.ManagedClients(ctx, service.Username, service.Password)
		onChanged(initial)
		initial = nil
		if os.Getenv("MCMS_AUTO_DETECT_PUBLIC_IP") == "true" {
			go func() {
				bg, cancel := context.WithTimeout(ctx, 10*time.Second)
				defer cancel()
				settings, err := receiver.Directory.IngressSettings(bg)
				if err == nil && settings.IPMode == "auto" {
					_, err = receiver.Directory.RefreshDetectedIPs(bg)
				}
				if err != nil && ctx.Err() == nil {
					slog.Warn("could not refresh public ingress IPs", "error", err)
				}
			}()
		}
		receiver.Registry = domain.NewRegistry()
		go func() {
			if err := receiver.Directory.Reconcile(ctx); err != nil && ctx.Err() == nil {
				slog.Warn("could not refresh mail directory; retry through the management console", "error", err)
			}
		}()
	} else {
		receiver.ManagedClients(ctx, "", "")(nil)
	}
	if endpoint := os.Getenv("MCMS_STALWART_HEALTH_URL"); endpoint != "" {
		checks["stalwart"] = httpserver.HTTPCheck(endpoint)
	}
	assets, err := fs.Sub(web.Bundle, "dist")
	if err != nil {
		return err
	}
	address := os.Getenv("MCMS_LISTEN")
	if address == "" {
		address = "127.0.0.1:8080"
	}
	server := &http.Server{BaseContext: func(net.Listener) context.Context { return ctx }, Addr: address, Handler: httpserver.New(assets, checks, receiver.Register), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: time.Minute, WriteTimeout: 2 * time.Minute}
	finished := make(chan error, 1)
	go func() { finished <- server.ListenAndServe() }()
	slog.Info("MCMS starting", "address", address)
	select {
	case err := <-finished:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return server.Shutdown(shutdown)
	}
}
