package integration

import (
	"errors"
	"testing"
	"time"
)

func TestIdempotencyLeaseAndExpiry(t *testing.T) {
	s := integrationDB(t)
	ctx := t.Context()
	reserve := func(hash string) IdempotencyReservation {
		t.Helper()
		r, err := s.ReserveIdempotency(ctx, "k", "i", "POST", "/a", hash)
		if err != nil || !r.Acquired {
			t.Fatal(r, err)
		}
		return r
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	first := reserve("one")
	exec(`UPDATE mcms_idempotency SET lease_until=now()`)
	if _, err := s.ReserveIdempotency(ctx, "k", "i", "POST", "/a", "two"); !errors.Is(err, ErrIdempotencyMismatch) {
		t.Fatal(err)
	}
	second := reserve("one")
	if err := s.ReleaseIdempotency(ctx, "k", "i", first.LeaseUntil); !errors.Is(err, ErrLeaseLost) {
		t.Fatal(err)
	}
	if err := s.CompleteIdempotency(ctx, "k", "i", first.LeaseUntil, 200, []byte(`{}`)); !errors.Is(err, ErrLeaseLost) {
		t.Fatal(err)
	}
	if err := s.CompleteIdempotency(ctx, "k", "i", second.LeaseUntil, 201, []byte(`{"ok":true}`)); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE mcms_idempotency SET expires_at=now()`)
	exec(`UPDATE mcms_idempotency SET request_hash='',expires_at=now()+interval '1 hour'`)
	if _, err := s.ReserveIdempotency(ctx, "k", "i", "POST", "/a", "three"); !errors.Is(err, ErrIdempotencyMismatch) {
		t.Fatal(err)
	}
	exec(`UPDATE mcms_idempotency SET expires_at=now()`)
	third := reserve("three")
	if err := s.ReleaseIdempotency(ctx, "k", "i", third.LeaseUntil); err != nil {
		t.Fatal(err)
	}
	reserve("four")
	exec(`UPDATE mcms_idempotency SET expires_at=now()`)
	if err := s.PruneExpiredIdempotency(ctx); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM mcms_idempotency`).Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}

func TestTouchKeyCoalescesAfterAuthentication(t *testing.T) {
	s := integrationDB(t)
	ctx := t.Context()
	k, err := s.CreateKey(ctx, CreateKeyInput{Name: "touch", Scopes: []string{"messages:read"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Authenticate(ctx, k.Token); err != nil {
		t.Fatal(err)
	}
	if len(s.lastTouch) != 0 {
		t.Fatal("authentication scheduled a touch")
	}
	s.TouchKeyUsed(k.ID)
	deadline := time.Now().Add(3 * time.Second)
	var last time.Time
	for {
		if err = s.pool.QueryRow(ctx, `SELECT last_used_at FROM mcms_api_key WHERE id=$1`, k.ID).Scan(&last); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	for range 100 {
		s.TouchKeyUsed(k.ID)
	}
	for len(s.touchSlots) > 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	var after time.Time
	if err = s.pool.QueryRow(ctx, `SELECT last_used_at FROM mcms_api_key WHERE id=$1`, k.ID).Scan(&after); err != nil || !last.Equal(after) {
		t.Fatal(after, last, err)
	}
}
