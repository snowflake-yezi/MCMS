package integration

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestMailboxBatchCheckpointRecovery(t *testing.T) {
	store := integrationDB(t)
	ctx := t.Context()
	const id = "test-batch"
	reserve := func(hash string) (IdempotencyReservation, error) {
		return store.ReserveIdempotency(ctx, "owner", id, "POST", "/open/v1/mailboxes/batch", hash)
	}
	first, err := reserve("original")
	if err != nil || !first.Acquired || time.Until(first.LeaseUntil) < 90*time.Second {
		t.Fatal("missing batch lease", err)
	}
	checkpoint := func(tx pgx.Tx, body string) error {
		return store.CheckpointIdempotency(ctx, tx, "owner", id, first.LeaseUntil, []byte(body))
	}
	if err := checkpoint(nil, `{"created":0}`); err != nil {
		t.Fatal(err)
	}
	if err := store.ReleaseIdempotency(ctx, "owner", id, first.LeaseUntil); !errors.Is(err, ErrLeaseLost) {
		t.Fatal("checkpoint was released", err)
	}
	if _, err := reserve("original"); !errors.Is(err, ErrIdempotencyInProgress) {
		t.Fatal("admitted concurrent batch", err)
	}
	if err := pgx.BeginFunc(ctx, store.pool, func(tx pgx.Tx) error {
		return checkpoint(tx, `{"created":1}`)
	}); err != nil {
		t.Fatal(err)
	}
	rollback := errors.New("rollback")
	if err := pgx.BeginFunc(ctx, store.pool, func(tx pgx.Tx) error {
		if err := checkpoint(tx, `{"created":2}`); err != nil {
			return err
		}
		return rollback
	}); !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if _, err := store.pool.Exec(ctx, `UPDATE mcms_idempotency SET lease_until=now() WHERE idem_key=$1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := reserve("different"); !errors.Is(err, ErrIdempotencyMismatch) {
		t.Fatal("changed request accepted", err)
	}
	for range 2 {
		res, err := reserve("original")
		var body struct{ Created int }
		if err != nil || !res.Replayed || res.Acquired || res.Status != 200 || json.Unmarshal(res.Body, &body) != nil || body.Created != 1 {
			t.Fatal("did not preserve last committed checkpoint", err)
		}
	}
	if err := checkpoint(nil, `{}`); !errors.Is(err, ErrLeaseLost) {
		t.Fatal("stale writer replaced replay", err)
	}
}
