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
	"sync"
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

func run() (runErr error) {
	if len(os.Args) == 2 && os.Args[1] == "healthcheck" {
		return healthcheck(os.Getenv("MCMS_LISTEN"))
	}
	if len(os.Args) > 1 {
		if len(os.Args) != 4 || os.Args[1] != "init-receive" {
			return errors.New("usage: mcms healthcheck | mcms init-receive PRIVATE_DIRECTORY MAILBOX_ADDRESS")
		}
		return receiveconfig.Init(os.Args[2], os.Args[3])
	}
	bgCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	serverCtx, cancelServer := context.WithCancel(context.Background())
	defer cancelServer()
	var workers sync.WaitGroup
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
		ShutdownCtx:   bgCtx,
		SMTPProbeAddr: smtpProbeAddr,
		WebHost:       strings.TrimSpace(os.Getenv("MCMS_WEB_HOST")),
		Secure:        os.Getenv("MCMS_SECURE_COOKIES") == "true",
		MailHubCompat: os.Getenv("MCMS_MAILHUB_COMPAT") == "true",
		JMAPURL:       os.Getenv("MCMS_JMAP_SESSION_URL"),
		MXAddresses:   os.Getenv("MCMS_MX_ADDRESSES"),
		StalwartHost:  stalwartHost,
		PGHost:        os.Getenv("PGHOST"),
	}
	if err := configureNetwork(receiver); err != nil {
		stop()
		return err
	}
	var pool *pgxpool.Pool
	var server *http.Server
	// Also drain on startup errors after any worker has been admitted.
	defer func() {
		stop()
		drain, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		var drainErr error
		if server != nil {
			httpDrain, finish := context.WithTimeout(drain, 15*time.Second)
			if err := server.Shutdown(httpDrain); err != nil {
				drainErr = errors.Join(drainErr, errors.New("HTTP drain failed"), err)
				cancelServer()
				_ = server.Close()
			}
			finish()
		}
		if err := receiver.Close(drain); err != nil {
			drainErr = errors.Join(drainErr, err)
		}
		done := make(chan struct{})
		go func() { workers.Wait(); close(done) }()
		select {
		case <-done:
		case <-drain.Done():
			drainErr = errors.Join(drainErr, errors.New("background drain timed out"), drain.Err())
		}
		if drainErr != nil || drain.Err() != nil {
			runErr = errors.Join(runErr, errors.New("incomplete shutdown; skipping PostgreSQL pool close"), drainErr, drain.Err())
			return
		}
		if pool != nil {
			closed := make(chan struct{})
			go func() { pool.Close(); close(closed) }()
			select {
			case <-closed:
			case <-drain.Done():
				runErr = errors.Join(runErr, errors.New("PostgreSQL pool close timed out"), drain.Err())
			}
		}
	}()
	if os.Getenv("PGHOST") != "" {
		var err error
		pool, err = pgxpool.New(bgCtx, "")
		if err != nil {
			return errors.New("invalid PostgreSQL configuration")
		}
		checks["postgres"] = pool.Ping
		receiver.Auth = auth.New(pool)
		if err := receiver.Auth.Migrate(bgCtx); err != nil {
			return err
		}
		workers.Go(func() { receiver.Auth.Run(bgCtx) })
		receiver.Store = inbox.New(pool)
		integrations := integration.New(pool)
		if err := integrations.Migrate(bgCtx); err != nil {
			return err
		}
		receiver.Integrations = integrations
		opsStore := ops.New(pool)
		if err := opsStore.Migrate(bgCtx); err != nil {
			return err
		}
		if err := domain.MigrateMailboxAccess(bgCtx, pool); err != nil {
			return err
		}
		if _, err := opsStore.ReconcileStalePending(bgCtx); err != nil {
			return err
		}
		workers.Go(func() {
			tick := time.NewTicker(time.Minute)
			defer tick.Stop()
			for {
				select {
				case <-bgCtx.Done():
					return
				case <-tick.C:
					if _, err := opsStore.ReconcileStalePending(bgCtx); err != nil && bgCtx.Err() == nil {
						slog.Warn("could not reconcile interrupted submissions", "error", err)
					}
				}
			}
		})
		box, err := secretbox.LoadFromEnvOrFile("MCMS_SECRETS_KEY", "MCMS_SECRETS_KEY_PREVIOUS", "")
		if err != nil {
			return err
		}
		if box == nil {
			slog.Warn("no secrets key configured; relay and webhook credentials stored as plaintext")
		}
		opsStore.SetSecretBox(box)
		integrations.SetSecretBox(box)
		if err := opsStore.EncryptLegacySecrets(bgCtx); err != nil {
			return err
		}
		if err := integrations.EncryptLegacySecrets(bgCtx); err != nil {
			return err
		}
		receiver.Ops = opsStore
		receiver.StartRuleWorkers(bgCtx)
		receiver.Store.OnSnapshotComplete = receiver.PublishMailboxSnapshot
		receiver.Store.OnMailboxChanged = func(_ context.Context, mailboxID, mailboxUID string, events []inbox.NewMessageEvent) {
			receiver.PublishMailboxChange(mailboxID, mailboxUID, events)
		}
		receiver.Store.OnNewMessageTx = integrations.EnqueueNewMessagesTx
		receiver.Store.OnNewMessage = func(_ context.Context, ev inbox.NewMessageEvent) {
			receiver.QueueInboundRules(ev)
			integrations.NotifyDispatcher()
		}
		workers.Go(func() { integrations.Run(bgCtx) })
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
		if err := receiver.Store.Migrate(bgCtx); err != nil {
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
		receiver.Directory, err = domain.NewDirectory(bgCtx, pool, core, mx, os.Getenv("MCMS_MX_ADDRESSES"), service.Username, service.ExcludedMailboxes, func(records map[string]domain.MailboxRecord) { onChanged(records) })
		if err != nil {
			return err
		}
		onChanged = receiver.ManagedClients(bgCtx, service.Username, service.Password)
		onChanged(initial)
		initial = nil
		if os.Getenv("MCMS_AUTO_DETECT_PUBLIC_IP") == "true" {
			workers.Go(func() {
				bg, cancel := context.WithTimeout(bgCtx, 10*time.Second)
				defer cancel()
				settings, err := receiver.Directory.IngressSettings(bg)
				if err == nil && settings.IPMode == "auto" {
					_, err = receiver.Directory.RefreshDetectedIPs(bg)
				}
				if err != nil && bgCtx.Err() == nil {
					slog.Warn("could not refresh public ingress IPs", "error", err)
				}
			})
		}
		receiver.Registry = domain.NewRegistry()
		workers.Go(func() {
			if err := receiver.Directory.Reconcile(bgCtx); err != nil && bgCtx.Err() == nil {
				slog.Warn("could not refresh mail directory; retry through the management console", "error", err)
			}
		})
	} else {
		receiver.ManagedClients(bgCtx, "", "")(nil)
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
	server = &http.Server{BaseContext: func(net.Listener) context.Context { return serverCtx }, Addr: address, Handler: httpserver.New(assets, checks, receiver.Register), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: time.Minute, WriteTimeout: 2 * time.Minute}
	finished := make(chan error, 1)
	go func() { finished <- server.ListenAndServe() }()
	slog.Info("MCMS starting", "address", address)
	select {
	case err := <-finished:
		return err
	case <-bgCtx.Done():
		return nil
	}
}
