package integration

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"mcms/internal/inbox"
)

type WebhookSubscription struct {
	ID              string    `json:"id"`
	Name            string    `json:"name"`
	TargetURL       string    `json:"targetUrl"`
	Secret          string    `json:"secret,omitempty"`
	SecretPreview   string    `json:"secretPreview"`
	HasSecret       bool      `json:"hasSecret"`
	Events          []string  `json:"events"`
	FilterDomains   []string  `json:"filterDomains"`
	FilterMailboxes []string  `json:"filterMailboxes"`
	FilterSender    string    `json:"filterSender"`
	FilterSubject   string    `json:"filterSubject"`
	IncludeBody     bool      `json:"includeBody"`
	AllowPrivate    bool      `json:"allowPrivate"`
	Enabled         bool      `json:"enabled"`
	CreatedAt       time.Time `json:"createdAt"`
	UpdatedAt       time.Time `json:"updatedAt"`
}

func webhookFilter(v *string) string {
	if v == nil {
		return ""
	}
	return strings.TrimSpace(*v)
}

type WebhookInput struct {
	Name            string   `json:"name"`
	TargetURL       string   `json:"targetUrl"`
	Secret          string   `json:"secret,omitempty"`
	Events          []string `json:"events,omitempty"`
	FilterDomains   []string `json:"filterDomains,omitempty"`
	FilterMailboxes []string `json:"filterMailboxes,omitempty"`
	FilterSender    *string  `json:"filterSender,omitempty"`
	FilterSubject   *string  `json:"filterSubject,omitempty"`
	IncludeBody     *bool    `json:"includeBody,omitempty"`
	AllowPrivate    *bool    `json:"allowPrivate,omitempty"`
	Enabled         *bool    `json:"enabled,omitempty"`
}

type WebhookDelivery struct {
	ID               string          `json:"id"`
	SubscriptionID   string          `json:"subscriptionId"`
	SubscriptionName string          `json:"subscriptionName,omitempty"`
	TargetURL        string          `json:"targetUrl,omitempty"`
	EventType        string          `json:"eventType"`
	MailboxID        string          `json:"mailboxId"`
	EmailID          string          `json:"emailId"`
	Payload          json.RawMessage `json:"payload,omitempty"`
	Status           string          `json:"status"`
	Attempts         int             `json:"attempts"`
	MaxAttempts      int             `json:"maxAttempts"`
	NextRetryAt      time.Time       `json:"nextRetryAt"`
	LastHTTPStatus   int             `json:"lastHttpStatus"`
	LastDurationMs   int             `json:"lastDurationMs"`
	LastResponse     string          `json:"lastResponse"`
	CreatedAt        time.Time       `json:"createdAt"`
	CompletedAt      *time.Time      `json:"completedAt,omitempty"`
}

type leasedDelivery struct {
	ID    string
	Token string
}

func sanitizeUTF8(value string, maxBytes int) string {
	value = strings.ToValidUTF8(strings.ReplaceAll(value, "\x00", ""), "\uFFFD")
	if maxBytes <= 0 || len(value) <= maxBytes {
		return value
	}
	for maxBytes > 0 && !utf8.RuneStart(value[maxBytes]) {
		maxBytes--
	}
	return value[:maxBytes]
}

func maskSecret(plain string) string {
	if plain == "" {
		return ""
	}
	runes := []rune(plain)
	if len(runes) <= 8 {
		return "••••"
	}
	prefix := ""
	if strings.HasPrefix(plain, "whsec_") {
		prefix = "whsec_"
	}
	return prefix + "••••" + string(runes[len(runes)-4:])
}

func (store *Store) decryptSecret(stored string) (string, error) {
	if stored == "" {
		return "", nil
	}
	plain, _, err := store.box.Decrypt(stored)
	return plain, err
}

func (store *Store) encryptSecret(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	return store.box.Encrypt(plain)
}

func SignPayload(secret string, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(timestamp))
	_, _ = mac.Write([]byte("."))
	_, _ = mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func (sub WebhookSubscription) Matches(eventType string, item inbox.Item) bool {
	if !sub.Enabled {
		return false
	}
	if len(sub.Events) > 0 && !slices.Contains(sub.Events, eventType) {
		return false
	}
	_, dom, _ := strings.Cut(strings.ToLower(item.Address), "@")
	if len(sub.FilterDomains) > 0 && !slices.Contains(sub.FilterDomains, dom) {
		return false
	}
	if len(sub.FilterMailboxes) > 0 && !slices.Contains(sub.FilterMailboxes, strings.ToLower(item.Address)) {
		return false
	}
	if sub.FilterSender != "" && !strings.Contains(strings.ToLower(item.From), strings.ToLower(sub.FilterSender)) {
		return false
	}
	if sub.FilterSubject != "" && !strings.Contains(strings.ToLower(item.Subject), strings.ToLower(sub.FilterSubject)) {
		return false
	}
	return true
}

// NotifyDispatcher wakes the background webhook worker loop after a commit.
func (store *Store) NotifyDispatcher() {
	select {
	case store.wake <- struct{}{}:
	default:
	}
}

func (store *Store) notifyDispatcher() {
	store.NotifyDispatcher()
}

func normalizeWebhookSlices(sub *WebhookSubscription) {
	if sub.Events == nil {
		sub.Events = []string{}
	}
	if sub.FilterDomains == nil {
		sub.FilterDomains = []string{}
	}
	if sub.FilterMailboxes == nil {
		sub.FilterMailboxes = []string{}
	}
}

func (store *Store) ListWebhooks(ctx context.Context) ([]WebhookSubscription, error) {
	rows, err := store.pool.Query(ctx, `
		SELECT id, name, target_url, secret, events, filter_domains, filter_mailboxes,
		       filter_sender, filter_subject, include_body, allow_private, enabled, created_at, updated_at
		FROM mcms_webhook_subscription
		ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WebhookSubscription{}
	for rows.Next() {
		var sub WebhookSubscription
		var storedSecret string
		if err := rows.Scan(
			&sub.ID, &sub.Name, &sub.TargetURL, &storedSecret, &sub.Events,
			&sub.FilterDomains, &sub.FilterMailboxes, &sub.FilterSender, &sub.FilterSubject,
			&sub.IncludeBody, &sub.AllowPrivate, &sub.Enabled, &sub.CreatedAt, &sub.UpdatedAt,
		); err != nil {
			return nil, err
		}
		normalizeWebhookSlices(&sub)
		sub.HasSecret = storedSecret != ""
		if plain, decErr := store.decryptSecret(storedSecret); decErr == nil {
			sub.SecretPreview = maskSecret(plain)
		} else if storedSecret != "" {
			sub.SecretPreview = "enc:••••"
		}
		// Never return full plaintext secret on routine listing.
		sub.Secret = ""
		out = append(out, sub)
	}
	return out, rows.Err()
}

func (store *Store) CreateWebhook(ctx context.Context, input WebhookInput) (WebhookSubscription, error) {
	name := strings.TrimSpace(input.Name)
	if name == "" || utf8.RuneCountInString(name) > 80 {
		return WebhookSubscription{}, errors.New("请输入 1–80 个字符的 Webhook 名称")
	}
	allowPrivate := false
	if input.AllowPrivate != nil {
		allowPrivate = *input.AllowPrivate
	}
	target, err := validateTargetURL(input.TargetURL, allowPrivate)
	if err != nil {
		return WebhookSubscription{}, err
	}
	plainSecret := strings.TrimSpace(input.Secret)
	if plainSecret == "" {
		plainSecret = "whsec_" + randomHex(24)
	} else if utf8.RuneCountInString(plainSecret) < 16 {
		return WebhookSubscription{}, errors.New("自定义 Webhook 签名密钥长度不能少于 16 个字符")
	}
	sealedSecret, err := store.encryptSecret(plainSecret)
	if err != nil {
		return WebhookSubscription{}, err
	}
	events := normalizeStringList(input.Events, false)
	if len(events) == 0 {
		events = []string{"message.received"}
	}
	includeBody := true
	if input.IncludeBody != nil {
		includeBody = *input.IncludeBody
	}
	enabled := true
	if input.Enabled != nil {
		enabled = *input.Enabled
	}
	id := "wh_" + randomHex(8)
	var sub WebhookSubscription
	var storedSecret string
	err = store.pool.QueryRow(ctx, `
		INSERT INTO mcms_webhook_subscription
			(id, name, target_url, secret, events, filter_domains, filter_mailboxes, filter_sender, filter_subject, include_body, allow_private, enabled)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
		RETURNING id, name, target_url, secret, events, filter_domains, filter_mailboxes,
		          filter_sender, filter_subject, include_body, allow_private, enabled, created_at, updated_at`,
		id, name, target, sealedSecret, events,
		normalizeStringList(input.FilterDomains, true),
		normalizeStringList(input.FilterMailboxes, true),
		webhookFilter(input.FilterSender),
		webhookFilter(input.FilterSubject),
		includeBody, allowPrivate, enabled,
	).Scan(
		&sub.ID, &sub.Name, &sub.TargetURL, &storedSecret, &sub.Events,
		&sub.FilterDomains, &sub.FilterMailboxes, &sub.FilterSender, &sub.FilterSubject,
		&sub.IncludeBody, &sub.AllowPrivate, &sub.Enabled, &sub.CreatedAt, &sub.UpdatedAt,
	)
	if err != nil {
		return WebhookSubscription{}, err
	}
	normalizeWebhookSlices(&sub)
	sub.HasSecret = true
	sub.Secret = plainSecret
	sub.SecretPreview = maskSecret(plainSecret)
	return sub, nil
}

func (store *Store) UpdateWebhook(ctx context.Context, id string, input WebhookInput) (WebhookSubscription, error) {
	newPlainSecret := strings.TrimSpace(input.Secret)
	if newPlainSecret != "" && utf8.RuneCountInString(newPlainSecret) < 16 {
		return WebhookSubscription{}, errors.New("自定义 Webhook 签名密钥长度不能少于 16 个字符")
	}

	var current WebhookSubscription
	err := pgx.BeginFunc(ctx, store.pool, func(tx pgx.Tx) error {
		var storedSecret string
		err := tx.QueryRow(ctx, `
			SELECT id, name, target_url, secret, events, filter_domains, filter_mailboxes,
			       filter_sender, filter_subject, include_body, allow_private, enabled, created_at, updated_at
			FROM mcms_webhook_subscription WHERE id = $1 FOR UPDATE`, id,
		).Scan(
			&current.ID, &current.Name, &current.TargetURL, &storedSecret, &current.Events,
			&current.FilterDomains, &current.FilterMailboxes, &current.FilterSender, &current.FilterSubject,
			&current.IncludeBody, &current.AllowPrivate, &current.Enabled, &current.CreatedAt, &current.UpdatedAt,
		)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if strings.TrimSpace(input.Name) != "" {
			if utf8.RuneCountInString(strings.TrimSpace(input.Name)) > 80 {
				return errors.New("请输入 1–80 个字符的 Webhook 名称")
			}
			current.Name = strings.TrimSpace(input.Name)
		}
		prevAllowPrivate := current.AllowPrivate
		if input.AllowPrivate != nil {
			current.AllowPrivate = *input.AllowPrivate
		}
		prevTarget := current.TargetURL
		targetChanged := strings.TrimSpace(input.TargetURL) != "" && strings.TrimSpace(input.TargetURL) != prevTarget
		targetToCheck := prevTarget
		if strings.TrimSpace(input.TargetURL) != "" {
			targetToCheck = strings.TrimSpace(input.TargetURL)
		}
		if input.Enabled != nil {
			current.Enabled = *input.Enabled
		}
		// Always validate when enabling, changing URL, or changing allowPrivate;
		// allow pausing a legacy private webhook without forcing allowPrivate=true.
		if current.Enabled || targetChanged || current.AllowPrivate != prevAllowPrivate {
			validatedTarget, valErr := validateTargetURL(targetToCheck, current.AllowPrivate)
			if valErr != nil {
				return valErr
			}
			current.TargetURL = validatedTarget
		} else {
			current.TargetURL = targetToCheck
		}

		if input.Events != nil {
			ev := normalizeStringList(input.Events, false)
			if len(ev) > 0 {
				current.Events = ev
			}
		}
		if input.FilterDomains != nil {
			current.FilterDomains = normalizeStringList(input.FilterDomains, true)
		}
		if input.FilterMailboxes != nil {
			current.FilterMailboxes = normalizeStringList(input.FilterMailboxes, true)
		}
		if input.FilterSender != nil {
			current.FilterSender = webhookFilter(input.FilterSender)
		}
		if input.FilterSubject != nil {
			current.FilterSubject = webhookFilter(input.FilterSubject)
		}
		if input.IncludeBody != nil {
			current.IncludeBody = *input.IncludeBody
		}

		var updatedStored string
		var row pgx.Row
		if newPlainSecret != "" {
			sealed, encErr := store.encryptSecret(newPlainSecret)
			if encErr != nil {
				return encErr
			}
			row = tx.QueryRow(ctx, `
				UPDATE mcms_webhook_subscription
				SET name=$2, target_url=$3, secret=$4, events=$5, filter_domains=$6, filter_mailboxes=$7,
				    filter_sender=$8, filter_subject=$9, include_body=$10, allow_private=$11, enabled=$12, updated_at=now()
				WHERE id=$1
				RETURNING id, name, target_url, secret, events, filter_domains, filter_mailboxes,
				          filter_sender, filter_subject, include_body, allow_private, enabled, created_at, updated_at`,
				id, current.Name, current.TargetURL, sealed, current.Events,
				current.FilterDomains, current.FilterMailboxes, current.FilterSender, current.FilterSubject,
				current.IncludeBody, current.AllowPrivate, current.Enabled,
			)
		} else {
			row = tx.QueryRow(ctx, `
				UPDATE mcms_webhook_subscription
				SET name=$2, target_url=$3, events=$4, filter_domains=$5, filter_mailboxes=$6,
				    filter_sender=$7, filter_subject=$8, include_body=$9, allow_private=$10, enabled=$11, updated_at=now()
				WHERE id=$1
				RETURNING id, name, target_url, secret, events, filter_domains, filter_mailboxes,
				          filter_sender, filter_subject, include_body, allow_private, enabled, created_at, updated_at`,
				id, current.Name, current.TargetURL, current.Events,
				current.FilterDomains, current.FilterMailboxes, current.FilterSender, current.FilterSubject,
				current.IncludeBody, current.AllowPrivate, current.Enabled,
			)
		}
		if err := row.Scan(
			&current.ID, &current.Name, &current.TargetURL, &updatedStored, &current.Events,
			&current.FilterDomains, &current.FilterMailboxes, &current.FilterSender, &current.FilterSubject,
			&current.IncludeBody, &current.AllowPrivate, &current.Enabled, &current.CreatedAt, &current.UpdatedAt,
		); err != nil {
			return err
		}
		normalizeWebhookSlices(&current)
		current.HasSecret = updatedStored != ""
		if newPlainSecret != "" {
			current.Secret = newPlainSecret
			current.SecretPreview = maskSecret(newPlainSecret)
		} else if plain, decErr := store.decryptSecret(updatedStored); decErr == nil {
			current.SecretPreview = maskSecret(plain)
		}
		return nil
	})
	return current, err
}

func (store *Store) RotateWebhookSecret(ctx context.Context, id string) (WebhookSubscription, error) {
	newPlain := "whsec_" + randomHex(24)
	sealed, err := store.encryptSecret(newPlain)
	if err != nil {
		return WebhookSubscription{}, err
	}
	var sub WebhookSubscription
	var storedSecret string
	err = store.pool.QueryRow(ctx, `
		UPDATE mcms_webhook_subscription
		SET secret = $2, updated_at = now()
		WHERE id = $1
		RETURNING id, name, target_url, secret, events, filter_domains, filter_mailboxes,
		          filter_sender, filter_subject, include_body, allow_private, enabled, created_at, updated_at`,
		id, sealed,
	).Scan(
		&sub.ID, &sub.Name, &sub.TargetURL, &storedSecret, &sub.Events,
		&sub.FilterDomains, &sub.FilterMailboxes, &sub.FilterSender, &sub.FilterSubject,
		&sub.IncludeBody, &sub.AllowPrivate, &sub.Enabled, &sub.CreatedAt, &sub.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return WebhookSubscription{}, ErrNotFound
	}
	if err != nil {
		return WebhookSubscription{}, err
	}
	normalizeWebhookSlices(&sub)
	sub.HasSecret = true
	sub.Secret = newPlain
	sub.SecretPreview = maskSecret(newPlain)
	return sub, nil
}

func (store *Store) DeleteWebhook(ctx context.Context, id string) error {
	tag, err := store.pool.Exec(ctx, `DELETE FROM mcms_webhook_subscription WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// EnqueueNewMessagesTx atomically inserts matching webhook delivery rows inside the
// caller's inbox sync transaction so a crash after checkpoint commit can never drop events.
func (store *Store) EnqueueNewMessagesTx(ctx context.Context, tx pgx.Tx, events []inbox.NewMessageEvent) error {
	if len(events) == 0 {
		return nil
	}
	// FOR KEY SHARE prevents concurrent DeleteWebhook from raising a 23503 FK error mid-tx.
	rows, err := tx.Query(ctx, `
		SELECT id, events, filter_domains, filter_mailboxes, filter_sender, filter_subject, include_body, enabled
		FROM mcms_webhook_subscription
		WHERE enabled = true
		FOR KEY SHARE`)
	if err != nil {
		return err
	}
	var subs []WebhookSubscription
	for rows.Next() {
		var sub WebhookSubscription
		if err := rows.Scan(
			&sub.ID, &sub.Events, &sub.FilterDomains, &sub.FilterMailboxes,
			&sub.FilterSender, &sub.FilterSubject, &sub.IncludeBody, &sub.Enabled,
		); err != nil {
			rows.Close()
			return err
		}
		subs = append(subs, sub)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(subs) == 0 {
		return nil
	}

	batch := &pgx.Batch{}
	nowRFC3339 := time.Now().UTC().Format(time.RFC3339)
	for _, evt := range events {
		_, dom, _ := strings.Cut(strings.ToLower(evt.Item.Address), "@")
		atts := make([]map[string]any, 0, len(evt.Attachments))
		for _, a := range evt.Attachments {
			atts = append(atts, map[string]any{
				"id":           sanitizeUTF8(a.BlobID, 512),
				"filename":     sanitizeUTF8(a.Name, 512),
				"content_type": sanitizeUTF8(a.Type, 256),
				"size":         a.Size,
			})
		}
		for _, sub := range subs {
			if !sub.Matches("message.received", evt.Item) {
				continue
			}
			deliveryID := "whd_" + randomHex(10)
			data := map[string]any{
				"message_id":      sanitizeUTF8(evt.Item.ID, 512),
				"sync_seq":        evt.Item.SyncSeq,
				"domain":          sanitizeUTF8(dom, 255),
				"mailbox":         sanitizeUTF8(evt.Item.Address, 320),
				"from":            sanitizeUTF8(evt.Item.From, 8192),
				"to":              sanitizeUTF8(evt.Item.To, 8192),
				"subject":         sanitizeUTF8(evt.Item.Subject, 8192),
				"snippet":         sanitizeUTF8(evt.Item.Snippet, 512),
				"has_attachments": evt.Item.HasAttachments,
				"attachments":     atts,
				"received_at":     evt.Item.ReceivedAt.UTC().Format(time.RFC3339),
			}
			if sub.IncludeBody {
				data["text_body"] = sanitizeUTF8(evt.BodyText, 64<<10)
			}
			envelope := map[string]any{
				"event":       "message.received",
				"delivery_id": deliveryID,
				"occurred_at": nowRFC3339,
				"data":        data,
			}
			raw, err := json.Marshal(envelope)
			if err != nil {
				return err
			}
			batch.Queue(`
				INSERT INTO mcms_webhook_delivery (id, subscription_id, event_type, mailbox_id, mailbox_uid, email_id, payload, status, max_attempts)
				VALUES ($1, $2, 'message.received', $3, $4, $5, $6::jsonb, 'pending', 5)
				ON CONFLICT (subscription_id, mailbox_id, mailbox_uid, email_id) WHERE email_id <> '' DO NOTHING`,
				deliveryID, sub.ID, sanitizeUTF8(evt.Item.MailboxID, 320), evt.Item.MailboxUID, sanitizeUTF8(evt.Item.ID, 512), string(raw))
		}
	}
	if batch.Len() == 0 {
		return nil
	}
	return tx.SendBatch(ctx, batch).Close()
}

// HandleNewMessage remains available for non-transactional callers and delegates to EnqueueNewMessagesTx.
func (store *Store) HandleNewMessage(ctx context.Context, evt inbox.NewMessageEvent) {
	enqueueCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err := pgx.BeginFunc(enqueueCtx, store.pool, func(tx pgx.Tx) error {
		return store.EnqueueNewMessagesTx(enqueueCtx, tx, []inbox.NewMessageEvent{evt})
	})
	if err != nil {
		slog.Warn("webhook enqueue failed", "error", err)
		return
	}
	store.NotifyDispatcher()
}

func (store *Store) SendTest(ctx context.Context, subID string) (WebhookDelivery, error) {
	var sub WebhookSubscription
	err := store.pool.QueryRow(ctx, `
		SELECT id, name, target_url FROM mcms_webhook_subscription WHERE id = $1`, subID,
	).Scan(&sub.ID, &sub.Name, &sub.TargetURL)
	if errors.Is(err, pgx.ErrNoRows) {
		return WebhookDelivery{}, ErrNotFound
	}
	if err != nil {
		return WebhookDelivery{}, err
	}
	deliveryID := "whd_" + randomHex(10)
	leaseToken := "lt_" + randomHex(12)
	envelope := map[string]any{
		"event":       "mcms.test",
		"delivery_id": deliveryID,
		"occurred_at": time.Now().UTC().Format(time.RFC3339),
		"data": map[string]any{
			"message":           "MCMS Webhook 连通性与 HMAC-SHA256 签名测试事件",
			"subscription_id":   sub.ID,
			"subscription_name": sub.Name,
		},
	}
	raw, _ := json.Marshal(envelope)
	// Insert pre-leased with a unique fencing token so background workers cannot race.
	_, err = store.pool.Exec(ctx, `
		INSERT INTO mcms_webhook_delivery (id, subscription_id, event_type, payload, status, max_attempts, lease_until, lease_token)
		VALUES ($1, $2, 'mcms.test', $3::jsonb, 'delivering', 1, now() + interval '60 seconds', $4)`,
		deliveryID, sub.ID, string(raw), leaseToken)
	if err != nil {
		return WebhookDelivery{}, err
	}
	return store.deliverLeased(ctx, deliveryID, leaseToken)
}

func (store *Store) ReplayDelivery(ctx context.Context, deliveryID string) (WebhookDelivery, error) {
	leaseToken := "lt_" + randomHex(12)
	tag, err := store.pool.Exec(ctx, `
		UPDATE mcms_webhook_delivery
		SET status = 'delivering',
		    lease_until = now() + interval '60 seconds',
		    lease_token = $2,
		    next_retry_at = now(),
		    completed_at = NULL,
		    max_attempts = GREATEST(max_attempts, attempts + 1)
		WHERE id = $1
		  AND (status <> 'delivering' OR lease_until IS NULL OR lease_until <= now())`, deliveryID, leaseToken)
	if err != nil {
		return WebhookDelivery{}, err
	}
	if tag.RowsAffected() == 0 {
		var exists bool
		_ = store.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM mcms_webhook_delivery WHERE id = $1)`, deliveryID).Scan(&exists)
		if !exists {
			return WebhookDelivery{}, ErrNotFound
		}
		return WebhookDelivery{}, ErrDeliveryInProgress
	}
	return store.deliverLeased(ctx, deliveryID, leaseToken)
}

func (store *Store) ListDeliveries(ctx context.Context, subID string, limit int) ([]WebhookDelivery, error) {
	if limit <= 0 || limit > 100 {
		limit = 40
	}
	rows, err := store.pool.Query(ctx, `
		SELECT d.id, d.subscription_id, s.name, s.target_url, d.event_type, d.mailbox_id, d.email_id,
		       d.status, d.attempts, d.max_attempts, d.next_retry_at, d.last_http_status,
		       d.last_duration_ms, d.last_response, d.created_at, d.completed_at
		FROM mcms_webhook_delivery d
		JOIN mcms_webhook_subscription s ON s.id = d.subscription_id
		WHERE ($1 = '' OR d.subscription_id = $1)
		ORDER BY d.created_at DESC
		LIMIT $2`, subID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WebhookDelivery{}
	for rows.Next() {
		var item WebhookDelivery
		if err := rows.Scan(
			&item.ID, &item.SubscriptionID, &item.SubscriptionName, &item.TargetURL,
			&item.EventType, &item.MailboxID, &item.EmailID, &item.Status,
			&item.Attempts, &item.MaxAttempts, &item.NextRetryAt, &item.LastHTTPStatus,
			&item.LastDurationMs, &item.LastResponse, &item.CreatedAt, &item.CompletedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

var retryDelays = []time.Duration{
	10 * time.Second,
	1 * time.Minute,
	5 * time.Minute,
	30 * time.Minute,
	2 * time.Hour,
}

func (store *Store) leaseDue(ctx context.Context, limit int) ([]leasedDelivery, error) {
	if limit <= 0 {
		limit = 4
	}
	batchToken := "lt_" + randomHex(12)
	var leased []leasedDelivery
	err := pgx.BeginFunc(ctx, store.pool, func(tx pgx.Tx) error {
		// First fail any expired delivering rows whose attempt budget is already exhausted
		// so a persistent post-delivery error can never trigger an infinite redelivery loop.
		if _, err := tx.Exec(ctx, `
			UPDATE mcms_webhook_delivery
			SET status = 'failed',
			    attempts = attempts + 1,
			    lease_until = NULL,
			    lease_token = '',
			    last_response = CASE WHEN last_response = '' THEN '投递租约超时且已达最大重试次数' ELSE last_response END,
			    completed_at = now()
			WHERE status = 'delivering'
			  AND (lease_until IS NULL OR lease_until <= now())
			  AND attempts + 1 >= max_attempts`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
			WITH due AS (
				SELECT id, status
				FROM mcms_webhook_delivery
				WHERE (status IN ('pending', 'retrying') AND next_retry_at <= now())
				   OR (status = 'delivering' AND (lease_until IS NULL OR lease_until <= now()) AND attempts + 1 < max_attempts)
				ORDER BY next_retry_at ASC, created_at ASC
				LIMIT $1
				FOR UPDATE SKIP LOCKED
			)
			UPDATE mcms_webhook_delivery d
			SET status = 'delivering',
			    attempts = CASE WHEN due.status = 'delivering' THEN d.attempts + 1 ELSE d.attempts END,
			    lease_until = now() + interval '60 seconds',
			    lease_token = $2
			FROM due
			WHERE d.id = due.id
			RETURNING d.id, d.lease_token`, limit, batchToken)
		if err != nil {
			return err
		}
		leased, err = pgx.CollectRows(rows, pgx.RowToStructByPos[leasedDelivery])
		return err
	})
	return leased, err
}

func (store *Store) releaseLease(deliveryID, leaseToken, reason string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = store.pool.Exec(ctx, `
		UPDATE mcms_webhook_delivery
		SET status = CASE WHEN event_type = 'mcms.test' AND $3<>'' THEN 'failed' ELSE 'retrying' END,
		    lease_until = NULL,
		    lease_token = '',
		    next_retry_at = now() + interval '5 seconds',
		    last_response = CASE WHEN $3 <> '' THEN $3 ELSE last_response END,
		    completed_at = CASE WHEN event_type = 'mcms.test' AND $3<>'' THEN now() ELSE NULL END
		WHERE id = $1 AND status = 'delivering' AND lease_token = $2`,
		deliveryID, leaseToken, sanitizeUTF8(reason, 500))
}

func (store *Store) deliverLeased(ctx context.Context, deliveryID, leaseToken string) (WebhookDelivery, error) {
	return store.deliverAttempt(ctx, deliveryID, leaseToken, false)
}

func (store *Store) deliverAttempt(ctx context.Context, deliveryID, leaseToken string, dispatcher bool) (WebhookDelivery, error) {
	var d WebhookDelivery
	var storedSecret string
	var allowPrivate bool
	var subEnabled bool
	readCtx, cancelRead := context.WithTimeout(ctx, 10*time.Second)
	err := store.pool.QueryRow(readCtx, `
		SELECT d.id, d.subscription_id, s.name, s.target_url, s.secret, s.allow_private, s.enabled,
		       d.event_type, d.mailbox_id, d.email_id,
		       d.payload, d.status, d.attempts, d.max_attempts, d.next_retry_at, d.created_at
		FROM mcms_webhook_delivery d
		JOIN mcms_webhook_subscription s ON s.id = d.subscription_id
		WHERE d.id = $1 AND d.status = 'delivering' AND d.lease_token = $2`, deliveryID, leaseToken,
	).Scan(
		&d.ID, &d.SubscriptionID, &d.SubscriptionName, &d.TargetURL, &storedSecret, &allowPrivate, &subEnabled,
		&d.EventType, &d.MailboxID, &d.EmailID, &d.Payload,
		&d.Status, &d.Attempts, &d.MaxAttempts, &d.NextRetryAt, &d.CreatedAt,
	)
	cancelRead()
	if errors.Is(err, pgx.ErrNoRows) {
		return d, ErrNotFound
	}
	if err != nil {
		store.releaseLease(deliveryID, leaseToken, "投递前读取失败，稍后重试")
		return d, err
	}

	// Stop queued/retrying deliveries immediately if the subscription was paused (except explicit tests).
	if !subEnabled && d.EventType != "mcms.test" {
		now := time.Now().UTC()
		saveCtx, cancelSave := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancelSave()
		_, err = store.pool.Exec(saveCtx, `
			UPDATE mcms_webhook_delivery
			SET status = 'failed', lease_until = NULL, lease_token = '',
			    last_response = 'Webhook 订阅已暂停，已终止本次推送', completed_at = $3
			WHERE id = $1 AND status = 'delivering' AND lease_token = $2`,
			d.ID, leaseToken, now)
		d.Status = "failed"
		d.LastResponse = "Webhook 订阅已暂停，已终止本次推送"
		d.CompletedAt = &now
		return d, err
	}

	secret, decErr := store.decryptSecret(storedSecret)
	start := time.Now()
	var statusCode int
	var respSnippet string

	if decErr != nil {
		respSnippet = "无法解密 Webhook 签名密钥，请检查 MCMS_SECRETS_KEY 配置"
	} else if _, urlErr := validateTargetURL(d.TargetURL, allowPrivate); urlErr != nil {
		respSnippet = urlErr.Error()
	} else {
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		sig := SignPayload(secret, ts, d.Payload)
		reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		req, reqErr := http.NewRequestWithContext(reqCtx, http.MethodPost, d.TargetURL, bytes.NewReader(d.Payload))
		if reqErr != nil {
			respSnippet = reqErr.Error()
		} else {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("User-Agent", "MCMS-Webhook/1.0")
			req.Header.Set("X-MCMS-Event", d.EventType)
			req.Header.Set("X-MCMS-Delivery-ID", d.ID)
			req.Header.Set("X-MCMS-Delivery", d.ID)
			req.Header.Set("X-MCMS-Timestamp", ts)
			req.Header.Set("X-MCMS-Signature", sig)
			client := store.httpClient
			if allowPrivate {
				client = store.privateHTTPClient
			}
			resp, doErr := client.Do(req)
			// Only dispatcher shutdown preserves the attempt budget. An
			// interactive test consumes its single attempt even on disconnect.
			if dispatcher && doErr != nil && ctx.Err() != nil {
				cancel()
				store.releaseLease(deliveryID, leaseToken, "")
				return d, ctx.Err()
			}
			if doErr != nil {
				respSnippet = doErr.Error()
			} else {
				statusCode = resp.StatusCode
				bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
				resp.Body.Close()
				respSnippet = strings.TrimSpace(string(bodyBytes))
			}
		}
		cancel()
	}
	durationMs := int(time.Since(start).Milliseconds())
	respSnippet = sanitizeUTF8(respSnippet, 1000)

	nextAttempts := d.Attempts + 1
	nextStatus := "failed"
	var completedAt *time.Time
	nextRetry := time.Now()
	if statusCode >= 200 && statusCode < 300 {
		nextStatus = "succeeded"
		now := time.Now().UTC()
		completedAt = &now
	} else if nextAttempts < d.MaxAttempts {
		nextStatus = "retrying"
		delay := retryDelays[min(nextAttempts-1, len(retryDelays)-1)]
		nextRetry = time.Now().Add(delay)
	} else {
		now := time.Now().UTC()
		completedAt = &now
	}

	saveCtx, cancelSave := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancelSave()
	tag, err := store.pool.Exec(saveCtx, `
		UPDATE mcms_webhook_delivery
		SET status=$3, attempts=$4, next_retry_at=$5, lease_until=NULL, lease_token='',
		    last_http_status=$6, last_duration_ms=$7, last_response=$8, completed_at=$9
		WHERE id=$1 AND status='delivering' AND lease_token=$2`,
		d.ID, leaseToken, nextStatus, nextAttempts, nextRetry, statusCode, durationMs, respSnippet, completedAt)
	if err == nil && tag.RowsAffected() == 0 {
		slog.Warn("webhook delivery lease lost before finalize", "delivery", d.ID)
	}
	d.Status = nextStatus
	d.Attempts = nextAttempts
	d.NextRetryAt = nextRetry
	d.LastHTTPStatus = statusCode
	d.LastDurationMs = durationMs
	d.LastResponse = respSnippet
	d.CompletedAt = completedAt
	return d, err
}

type WebhookSnapshot struct {
	Pending      int64 `json:"pending"`
	Retrying     int64 `json:"retrying"`
	Delivering   int64 `json:"delivering"`
	Failed24h    int64 `json:"failed24h"`
	OldestDueSec int64 `json:"oldestDueSec"`
}

type TableSize struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
}

type runtimeCache struct {
	mu      sync.Mutex
	expires time.Time
	hooks   WebhookSnapshot
	tables  []TableSize
}

type DatabaseSnapshot struct {
	PoolTotal     int32       `json:"poolTotal"`
	PoolIdle      int32       `json:"poolIdle"`
	PoolAcquired  int32       `json:"poolAcquired"`
	PoolMax       int32       `json:"poolMax"`
	LargestTables []TableSize `json:"largestTables"`
}

func (store *Store) RuntimeStats(ctx context.Context) (WebhookSnapshot, DatabaseSnapshot, error) {
	stat := store.pool.Stat()
	db := DatabaseSnapshot{PoolTotal: stat.TotalConns(), PoolIdle: stat.IdleConns(), PoolAcquired: stat.AcquiredConns(), PoolMax: stat.MaxConns()}
	c := &store.runtime
	c.mu.Lock()
	if time.Now().Before(c.expires) {
		db.LargestTables = slices.Clone(c.tables)
		h := c.hooks
		c.mu.Unlock()
		return h, db, nil
	}
	c.mu.Unlock()
	var h WebhookSnapshot
	err := store.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status='pending'),count(*) FILTER (WHERE status='retrying'),
		(SELECT count(*) FROM mcms_webhook_delivery WHERE status='delivering'),
		(SELECT count(*) FROM mcms_webhook_delivery WHERE status='failed' AND completed_at>=now()-interval '24 hours'),
		greatest(0,floor(extract(epoch FROM now()-min(next_retry_at))))::bigint
		FROM mcms_webhook_delivery WHERE status IN ('pending','retrying')`).Scan(&h.Pending, &h.Retrying, &h.Delivering, &h.Failed24h, &h.OldestDueSec)
	if err != nil {
		return h, db, err
	}
	// Size sampling may wait on DDL. Keep the prior sample on timeout or error.
	sizeCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	var tables []TableSize
	err = store.pool.QueryRow(sizeCtx, `SELECT coalesce(json_agg(t),'[]') FROM (
			SELECT relname AS name,coalesce(pg_total_relation_size(oid),0) AS bytes FROM pg_class
			WHERE relnamespace=current_schema()::regnamespace AND relkind='r' AND starts_with(relname,'mcms_')
			ORDER BY bytes DESC,relname LIMIT 5) t`).Scan(&tables)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		c.tables = tables
	} else if c.tables == nil {
		c.tables = []TableSize{}
	}
	c.hooks, c.expires = h, time.Now().Add(15*time.Second)
	db.LargestTables = slices.Clone(c.tables)
	return h, db, nil
}

// PruneDeliveries retains recent completions and a per-subscription history floor.
// Check the live status again in DELETE because a replay may have just leased a row.
func (store *Store) PruneDeliveries(ctx context.Context, olderThan time.Duration, keepPerSub int) (int64, error) {
	if olderThan <= 0 || keepPerSub < 0 {
		return 0, errors.New("invalid webhook retention")
	}
	const batchSize = 500
	cutoff := time.Now().Add(-olderThan)
	var deleted int64
	for range 10 {
		tag, err := store.pool.Exec(ctx, `WITH ranked AS (
			SELECT id,coalesce(completed_at,created_at) AS finished,
			row_number() OVER (PARTITION BY subscription_id ORDER BY created_at DESC,id DESC) AS n
			FROM mcms_webhook_delivery WHERE status IN ('succeeded','failed','delivered')
		), victims AS MATERIALIZED (
			SELECT id FROM ranked WHERE n>$1 AND finished<$2 LIMIT $3
		) DELETE FROM mcms_webhook_delivery d USING victims v
		WHERE d.id=v.id AND d.status IN ('succeeded','failed','delivered')
		AND coalesce(d.completed_at,d.created_at)<$2`, keepPerSub, cutoff, batchSize)
		if err != nil {
			return deleted, err
		}
		deleted += tag.RowsAffected()
		if tag.RowsAffected() < batchSize {
			break
		}
	}
	return deleted, nil
}

// Wait closes admission and joins the dispatcher (including finalization) and key touches.
func (store *Store) Wait(ctx context.Context) error {
	store.touchMu.Lock()
	store.closing = true
	store.touchMu.Unlock()
	done := make(chan struct{})
	go func() { store.workers.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (store *Store) Run(ctx context.Context) {
	store.touchMu.Lock()
	if store.closing {
		store.touchMu.Unlock()
		return
	}
	store.workers.Add(1)
	store.workers.Go(func() { store.runPruning(ctx) })
	store.touchMu.Unlock()
	defer store.workers.Done()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		store.dispatchDue(ctx)
		select {
		case <-ctx.Done():
			return
		case <-store.wake:
		case <-ticker.C:
		}
	}
}

func (store *Store) runPruning(ctx context.Context) {
	// Prune stale idempotency rows once at startup as well as periodically.
	pruneNow := func() {
		pCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		_ = store.PruneExpiredIdempotency(pCtx)
	}
	pruneNow()
	pruneTicker := time.NewTicker(15 * time.Minute)
	retention := time.NewTicker(time.Hour)
	defer retention.Stop()
	defer pruneTicker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-pruneTicker.C:
			pruneNow()
		case <-retention.C:
			pCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			if _, err := store.PruneDeliveries(pCtx, 14*24*time.Hour, 100); err != nil && ctx.Err() == nil {
				slog.Warn("webhook retention failed", "error", err)
			}
			cancel()
		}
	}
}

func (store *Store) dispatchDue(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	qCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	// Lease at most 4 items and execute them concurrently so per-batch wall time
	// stays bounded (~10s HTTP timeout) well below the 60s lease duration.
	items, err := store.leaseDue(qCtx, 4)
	cancel()
	if err != nil || len(items) == 0 {
		return
	}
	if ctx.Err() != nil {
		for _, item := range items {
			store.releaseLease(item.ID, item.Token, "")
		}
		return
	}
	var wg sync.WaitGroup
	for _, item := range items {
		wg.Add(1)
		go func(ld leasedDelivery) {
			defer wg.Done()
			if _, err := store.deliverAttempt(ctx, ld.ID, ld.Token, true); err != nil {
				slog.Warn("webhook delivery update failed", "delivery", ld.ID, "error", err)
			}
		}(item)
	}
	wg.Wait()
}
