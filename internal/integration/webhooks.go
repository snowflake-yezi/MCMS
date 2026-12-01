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
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"mcms/internal/inbox"
)

type WebhookSubscription struct {
	ID              string    `json:"id"`
	Name            string    `json:"name"`
	TargetURL       string    `json:"targetUrl"`
	Secret          string    `json:"secret"`
	Events          []string  `json:"events"`
	FilterDomains   []string  `json:"filterDomains"`
	FilterMailboxes []string  `json:"filterMailboxes"`
	FilterSender    string    `json:"filterSender"`
	FilterSubject   string    `json:"filterSubject"`
	IncludeBody     bool      `json:"includeBody"`
	Enabled         bool      `json:"enabled"`
	CreatedAt       time.Time `json:"createdAt"`
	UpdatedAt       time.Time `json:"updatedAt"`
}

type WebhookInput struct {
	Name            string   `json:"name"`
	TargetURL       string   `json:"targetUrl"`
	Secret          string   `json:"secret,omitempty"`
	Events          []string `json:"events,omitempty"`
	FilterDomains   []string `json:"filterDomains,omitempty"`
	FilterMailboxes []string `json:"filterMailboxes,omitempty"`
	FilterSender    string   `json:"filterSender,omitempty"`
	FilterSubject   string   `json:"filterSubject,omitempty"`
	IncludeBody     *bool    `json:"includeBody,omitempty"`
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

func validateTargetURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
		return "", errors.New("目标地址必须是合法的 http:// 或 https:// URL")
	}
	return parsed.String(), nil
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

func (store *Store) notifyDispatcher() {
	select {
	case store.wake <- struct{}{}:
	default:
	}
}

func (store *Store) ListWebhooks(ctx context.Context) ([]WebhookSubscription, error) {
	rows, err := store.pool.Query(ctx, `
		SELECT id, name, target_url, secret, events, filter_domains, filter_mailboxes,
		       filter_sender, filter_subject, include_body, enabled, created_at, updated_at
		FROM mcms_webhook_subscription
		ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WebhookSubscription{}
	for rows.Next() {
		var sub WebhookSubscription
		if err := rows.Scan(
			&sub.ID, &sub.Name, &sub.TargetURL, &sub.Secret, &sub.Events,
			&sub.FilterDomains, &sub.FilterMailboxes, &sub.FilterSender, &sub.FilterSubject,
			&sub.IncludeBody, &sub.Enabled, &sub.CreatedAt, &sub.UpdatedAt,
		); err != nil {
			return nil, err
		}
		if sub.Events == nil {
			sub.Events = []string{}
		}
		if sub.FilterDomains == nil {
			sub.FilterDomains = []string{}
		}
		if sub.FilterMailboxes == nil {
			sub.FilterMailboxes = []string{}
		}
		out = append(out, sub)
	}
	return out, rows.Err()
}

func (store *Store) CreateWebhook(ctx context.Context, input WebhookInput) (WebhookSubscription, error) {
	name := strings.TrimSpace(input.Name)
	if name == "" || len(name) > 80 {
		return WebhookSubscription{}, errors.New("请输入 1–80 个字符的 Webhook 名称")
	}
	target, err := validateTargetURL(input.TargetURL)
	if err != nil {
		return WebhookSubscription{}, err
	}
	secret := strings.TrimSpace(input.Secret)
	if secret == "" {
		secret = "whsec_" + randomHex(24)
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
	err = store.pool.QueryRow(ctx, `
		INSERT INTO mcms_webhook_subscription
			(id, name, target_url, secret, events, filter_domains, filter_mailboxes, filter_sender, filter_subject, include_body, enabled)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
		RETURNING id, name, target_url, secret, events, filter_domains, filter_mailboxes,
		          filter_sender, filter_subject, include_body, enabled, created_at, updated_at`,
		id, name, target, secret, events,
		normalizeStringList(input.FilterDomains, true),
		normalizeStringList(input.FilterMailboxes, true),
		strings.TrimSpace(input.FilterSender),
		strings.TrimSpace(input.FilterSubject),
		includeBody, enabled,
	).Scan(
		&sub.ID, &sub.Name, &sub.TargetURL, &sub.Secret, &sub.Events,
		&sub.FilterDomains, &sub.FilterMailboxes, &sub.FilterSender, &sub.FilterSubject,
		&sub.IncludeBody, &sub.Enabled, &sub.CreatedAt, &sub.UpdatedAt,
	)
	return sub, err
}

func (store *Store) UpdateWebhook(ctx context.Context, id string, input WebhookInput) (WebhookSubscription, error) {
	var current WebhookSubscription
	err := store.pool.QueryRow(ctx, `
		SELECT id, name, target_url, secret, events, filter_domains, filter_mailboxes,
		       filter_sender, filter_subject, include_body, enabled, created_at, updated_at
		FROM mcms_webhook_subscription WHERE id = $1`, id,
	).Scan(
		&current.ID, &current.Name, &current.TargetURL, &current.Secret, &current.Events,
		&current.FilterDomains, &current.FilterMailboxes, &current.FilterSender, &current.FilterSubject,
		&current.IncludeBody, &current.Enabled, &current.CreatedAt, &current.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return current, ErrNotFound
	}
	if err != nil {
		return current, err
	}
	if strings.TrimSpace(input.Name) != "" {
		current.Name = strings.TrimSpace(input.Name)
	}
	if strings.TrimSpace(input.TargetURL) != "" {
		target, err := validateTargetURL(input.TargetURL)
		if err != nil {
			return current, err
		}
		current.TargetURL = target
	}
	if strings.TrimSpace(input.Secret) != "" {
		current.Secret = strings.TrimSpace(input.Secret)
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
	if input.FilterSender != "" || input.Name != "" {
		current.FilterSender = strings.TrimSpace(input.FilterSender)
	}
	if input.FilterSubject != "" || input.Name != "" {
		current.FilterSubject = strings.TrimSpace(input.FilterSubject)
	}
	if input.IncludeBody != nil {
		current.IncludeBody = *input.IncludeBody
	}
	if input.Enabled != nil {
		current.Enabled = *input.Enabled
	}
	err = store.pool.QueryRow(ctx, `
		UPDATE mcms_webhook_subscription
		SET name=$2, target_url=$3, secret=$4, events=$5, filter_domains=$6, filter_mailboxes=$7,
		    filter_sender=$8, filter_subject=$9, include_body=$10, enabled=$11, updated_at=now()
		WHERE id=$1
		RETURNING id, name, target_url, secret, events, filter_domains, filter_mailboxes,
		          filter_sender, filter_subject, include_body, enabled, created_at, updated_at`,
		id, current.Name, current.TargetURL, current.Secret, current.Events,
		current.FilterDomains, current.FilterMailboxes, current.FilterSender, current.FilterSubject,
		current.IncludeBody, current.Enabled,
	).Scan(
		&current.ID, &current.Name, &current.TargetURL, &current.Secret, &current.Events,
		&current.FilterDomains, &current.FilterMailboxes, &current.FilterSender, &current.FilterSubject,
		&current.IncludeBody, &current.Enabled, &current.CreatedAt, &current.UpdatedAt,
	)
	return current, err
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

func (store *Store) HandleNewMessage(ctx context.Context, evt inbox.NewMessageEvent) {
	enqueueCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	subs, err := store.ListWebhooks(enqueueCtx)
	if err != nil {
		slog.Warn("webhook list failed on new message", "error", err)
		return
	}
	_, dom, _ := strings.Cut(strings.ToLower(evt.Item.Address), "@")
	atts := make([]map[string]any, 0, len(evt.Attachments))
	for _, a := range evt.Attachments {
		atts = append(atts, map[string]any{
			"id":           a.BlobID,
			"filename":     a.Name,
			"content_type": a.Type,
			"size":         a.Size,
		})
	}
	enqueued := false
	for _, sub := range subs {
		if !sub.Matches("message.received", evt.Item) {
			continue
		}
		deliveryID := "whd_" + randomHex(10)
		data := map[string]any{
			"message_id":      evt.Item.ID,
			"sync_seq":        evt.Item.SyncSeq,
			"domain":          dom,
			"mailbox":         evt.Item.Address,
			"from":            evt.Item.From,
			"to":              evt.Item.To,
			"subject":         evt.Item.Subject,
			"snippet":         evt.Item.Snippet,
			"has_attachments": evt.Item.HasAttachments,
			"attachments":     atts,
			"received_at":     evt.Item.ReceivedAt.UTC().Format(time.RFC3339),
		}
		if sub.IncludeBody {
			data["text_body"] = evt.BodyText
		}
		envelope := map[string]any{
			"event":       "message.received",
			"delivery_id": deliveryID,
			"occurred_at": time.Now().UTC().Format(time.RFC3339),
			"data":        data,
		}
		raw, err := json.Marshal(envelope)
		if err != nil {
			continue
		}
		_, err = store.pool.Exec(enqueueCtx, `
			INSERT INTO mcms_webhook_delivery (id, subscription_id, event_type, mailbox_id, email_id, payload, status, max_attempts)
			VALUES ($1, $2, 'message.received', $3, $4, $5::jsonb, 'pending', 5)`,
			deliveryID, sub.ID, evt.Item.MailboxID, evt.Item.ID, string(raw))
		if err != nil {
			slog.Warn("webhook enqueue failed", "subscription", sub.ID, "error", err)
			continue
		}
		enqueued = true
	}
	if enqueued {
		store.notifyDispatcher()
	}
}

func (store *Store) SendTest(ctx context.Context, subID string) (WebhookDelivery, error) {
	var sub WebhookSubscription
	err := store.pool.QueryRow(ctx, `
		SELECT id, name, target_url, secret FROM mcms_webhook_subscription WHERE id = $1`, subID,
	).Scan(&sub.ID, &sub.Name, &sub.TargetURL, &sub.Secret)
	if errors.Is(err, pgx.ErrNoRows) {
		return WebhookDelivery{}, ErrNotFound
	}
	if err != nil {
		return WebhookDelivery{}, err
	}
	deliveryID := "whd_" + randomHex(10)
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
	_, err = store.pool.Exec(ctx, `
		INSERT INTO mcms_webhook_delivery (id, subscription_id, event_type, payload, status, max_attempts)
		VALUES ($1, $2, 'mcms.test', $3::jsonb, 'pending', 1)`,
		deliveryID, sub.ID, string(raw))
	if err != nil {
		return WebhookDelivery{}, err
	}
	return store.deliverOne(ctx, deliveryID)
}

func (store *Store) ReplayDelivery(ctx context.Context, deliveryID string) (WebhookDelivery, error) {
	tag, err := store.pool.Exec(ctx, `
		UPDATE mcms_webhook_delivery
		SET status = 'pending', next_retry_at = now(), completed_at = NULL, max_attempts = GREATEST(max_attempts, attempts + 1)
		WHERE id = $1`, deliveryID)
	if err != nil {
		return WebhookDelivery{}, err
	}
	if tag.RowsAffected() == 0 {
		return WebhookDelivery{}, ErrNotFound
	}
	return store.deliverOne(ctx, deliveryID)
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

func (store *Store) deliverOne(ctx context.Context, deliveryID string) (WebhookDelivery, error) {
	var d WebhookDelivery
	var secret string
	err := store.pool.QueryRow(ctx, `
		SELECT d.id, d.subscription_id, s.name, s.target_url, s.secret, d.event_type, d.mailbox_id, d.email_id,
		       d.payload, d.status, d.attempts, d.max_attempts, d.next_retry_at, d.created_at
		FROM mcms_webhook_delivery d
		JOIN mcms_webhook_subscription s ON s.id = d.subscription_id
		WHERE d.id = $1`, deliveryID,
	).Scan(
		&d.ID, &d.SubscriptionID, &d.SubscriptionName, &d.TargetURL, &secret,
		&d.EventType, &d.MailboxID, &d.EmailID, &d.Payload,
		&d.Status, &d.Attempts, &d.MaxAttempts, &d.NextRetryAt, &d.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, ErrNotFound
	}
	if err != nil {
		return d, err
	}

	ts := strconv.FormatInt(time.Now().Unix(), 10)
	sig := SignPayload(secret, ts, d.Payload)
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, d.TargetURL, bytes.NewReader(d.Payload))
	start := time.Now()
	var statusCode int
	var respSnippet string
	if err != nil {
		respSnippet = err.Error()
	} else {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "MCMS-Webhook/1.0")
		req.Header.Set("X-MCMS-Event", d.EventType)
		req.Header.Set("X-MCMS-Delivery-ID", d.ID)
		req.Header.Set("X-MCMS-Timestamp", ts)
		req.Header.Set("X-MCMS-Signature", sig)
		resp, doErr := store.httpClient.Do(req)
		if doErr != nil {
			respSnippet = doErr.Error()
		} else {
			statusCode = resp.StatusCode
			bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
			resp.Body.Close()
			respSnippet = strings.TrimSpace(string(bodyBytes))
		}
	}
	durationMs := int(time.Since(start).Milliseconds())
	if len(respSnippet) > 1000 {
		respSnippet = respSnippet[:1000]
	}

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

	_, err = store.pool.Exec(ctx, `
		UPDATE mcms_webhook_delivery
		SET status=$2, attempts=$3, next_retry_at=$4, last_http_status=$5, last_duration_ms=$6,
		    last_response=$7, completed_at=$8
		WHERE id=$1`,
		d.ID, nextStatus, nextAttempts, nextRetry, statusCode, durationMs, respSnippet, completedAt)
	d.Status = nextStatus
	d.Attempts = nextAttempts
	d.NextRetryAt = nextRetry
	d.LastHTTPStatus = statusCode
	d.LastDurationMs = durationMs
	d.LastResponse = respSnippet
	d.CompletedAt = completedAt
	return d, err
}

func (store *Store) Run(ctx context.Context) {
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

func (store *Store) dispatchDue(ctx context.Context) {
	qCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	rows, err := store.pool.Query(qCtx, `
		SELECT id FROM mcms_webhook_delivery
		WHERE status IN ('pending', 'retrying') AND next_retry_at <= now()
		ORDER BY next_retry_at ASC
		LIMIT 10`)
	if err != nil {
		cancel()
		return
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	cancel()
	if err != nil || len(ids) == 0 {
		return
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		if _, err := store.deliverOne(ctx, id); err != nil {
			slog.Warn("webhook delivery update failed", "delivery", id, "error", err)
		}
	}
}
