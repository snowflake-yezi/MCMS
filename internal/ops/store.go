package ops

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mcms/internal/secretbox"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"mcms/internal/domain"
)

//go:embed schema.sql
var opsSchema string

var ErrNotFound = errors.New("找不到目标记录")

type Store struct {
	rules        ruleCache
	PendingLease time.Duration // Zero uses the standard SMTP reservation lease.
	box          *secretbox.Box
	pool         *pgxpool.Pool
	startedAt    time.Time
}

func New(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool, startedAt: time.Now().UTC()}
}

func (s *Store) StartedAt() time.Time {
	return s.startedAt
}

func (s *Store) Migrate(ctx context.Context) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(78321940511209)`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, opsSchema); err != nil {
			return err
		}
		return domain.Migrate(ctx, tx)
	})
}

func randomID(prefix string, nBytes int) string {
	buf := make([]byte, nBytes)
	_, _ = rand.Read(buf)
	return prefix + hex.EncodeToString(buf)
}

type AuditEntry struct {
	ID           string         `json:"id"`
	Actor        string         `json:"actor"`
	ActorType    string         `json:"actorType"`
	Action       string         `json:"action"`
	ResourceType string         `json:"resourceType"`
	ResourceID   string         `json:"resourceId"`
	Summary      string         `json:"summary"`
	Status       string         `json:"status"`
	IPAddress    string         `json:"ipAddress"`
	Metadata     map[string]any `json:"metadata"`
	CreatedAt    time.Time      `json:"createdAt"`
}

type AuditInput struct {
	Actor        string
	ActorType    string
	Action       string
	ResourceType string
	ResourceID   string
	Summary      string
	Status       string
	IPAddress    string
	Metadata     map[string]any
}

func (s *Store) RecordAudit(ctx context.Context, in AuditInput) {
	if s == nil || s.pool == nil {
		return
	}
	actor := strings.TrimSpace(in.Actor)
	if actor == "" {
		actor = "system"
	}
	actorType := strings.TrimSpace(in.ActorType)
	if actorType == "" {
		actorType = "admin"
	}
	status := strings.TrimSpace(in.Status)
	if status == "" {
		status = "ok"
	}
	meta := in.Metadata
	if meta == nil {
		meta = map[string]any{}
	}
	rawMeta, _ := json.Marshal(meta)
	id := randomID("aud_", 8)
	_, err := s.pool.Exec(ctx, `
		INSERT INTO mcms_audit_log (id, actor, actor_type, action, resource_type, resource_id, summary, status, ip_address, metadata)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10::jsonb)`,
		id, actor, actorType, strings.TrimSpace(in.Action), strings.TrimSpace(in.ResourceType),
		strings.TrimSpace(in.ResourceID), strings.TrimSpace(in.Summary), status, strings.TrimSpace(in.IPAddress), rawMeta)
	if err != nil {
		slog.Warn("audit insert failed", "action", in.Action, "error", err)
	}
}

func (s *Store) ListAudit(ctx context.Context, actorType, actionFilter, query string, limit int) ([]AuditEntry, error) {
	if limit <= 0 || limit > 200 {
		limit = 80
	}
	args := []any{}
	conds := []string{"1=1"}
	if v := strings.TrimSpace(actorType); v != "" && v != "all" {
		args = append(args, v)
		conds = append(conds, fmt.Sprintf("actor_type = $%d", len(args)))
	}
	if v := strings.TrimSpace(actionFilter); v != "" {
		args = append(args, v+"%")
		conds = append(conds, fmt.Sprintf("action ILIKE $%d", len(args)))
	}
	if v := strings.TrimSpace(query); v != "" {
		args = append(args, "%"+v+"%")
		idx := len(args)
		conds = append(conds, fmt.Sprintf("(actor ILIKE $%d OR action ILIKE $%d OR resource_id ILIKE $%d OR summary ILIKE $%d)", idx, idx, idx, idx))
	}
	args = append(args, limit)
	stmt := `SELECT id, actor, actor_type, action, resource_type, resource_id, summary, status, ip_address, metadata, created_at
		FROM mcms_audit_log WHERE ` + strings.Join(conds, " AND ") + fmt.Sprintf(` ORDER BY created_at DESC LIMIT $%d`, len(args))
	rows, err := s.pool.Query(ctx, stmt, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AuditEntry{}
	for rows.Next() {
		var e AuditEntry
		var rawMeta []byte
		if err := rows.Scan(&e.ID, &e.Actor, &e.ActorType, &e.Action, &e.ResourceType, &e.ResourceID, &e.Summary, &e.Status, &e.IPAddress, &rawMeta, &e.CreatedAt); err != nil {
			return nil, err
		}
		e.Metadata = map[string]any{}
		if len(rawMeta) > 0 {
			_ = json.Unmarshal(rawMeta, &e.Metadata)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) SetSecretBox(box *secretbox.Box) { s.box = box }
func (s *Store) EncryptLegacySecrets(ctx context.Context) error {
	if s.box == nil {
		var hasEncrypted bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM mcms_outbound_relay WHERE password LIKE 'enc:v1:%')`).Scan(&hasEncrypted); err != nil {
			return err
		}
		if hasEncrypted {
			return errors.New("mcms_outbound_relay contains encrypted credentials, but MCMS_SECRETS_KEY is not configured")
		}
		return nil
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id,password FROM mcms_outbound_relay WHERE password<>'' ORDER BY id FOR UPDATE`)
		if err != nil {
			return err
		}
		type credential struct{ ID, Stored string }
		creds, err := pgx.CollectRows(rows, pgx.RowToStructByPos[credential])
		if err != nil {
			return err
		}
		for _, c := range creds {
			plain, rotate, err := s.box.Decrypt(c.Stored)
			if err != nil {
				return err
			}
			if !rotate {
				continue
			}
			sealed, err := s.box.Encrypt(plain)
			if err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, `UPDATE mcms_outbound_relay SET password=$2 WHERE id=$1`, c.ID, sealed); err != nil {
				return err
			}
		}
		return nil
	})
}
