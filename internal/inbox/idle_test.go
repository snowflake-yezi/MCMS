package inbox

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"mcms/internal/domain"
	"mcms/internal/stalwart"
	"testing"
	"time"
)

type idleSource struct {
	*fixtureMail
	reads       int
	beforeReply func()
	err         error
}

func (s *idleSource) FolderChanges(ctx context.Context, since string, limit int) ([]stalwart.Folder, stalwart.Delta, error) {
	s.reads++
	if s.beforeReply != nil {
		s.beforeReply()
	}
	if s.err != nil {
		return nil, stalwart.Delta{}, s.err
	}
	list, err := s.fixtureMail.Folders(ctx)
	if err != nil {
		return nil, stalwart.Delta{}, err
	}
	delta, err := s.fixtureMail.Changes(ctx, since, limit)
	return list, delta, err
}

func TestIdlePollVerifiesCursorAndOwner(t *testing.T) {
	ctx := t.Context()
	pool := inboxTestPool(t)
	if err := domain.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	s := New(pool)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	const box = "account@idle.test"
	src := &idleSource{fixtureMail: &fixtureMail{state: "1", messages: map[string]stalwart.Message{}}}
	if err := s.Sync(ctx, box, src); err != nil {
		t.Fatal(err)
	}
	if src.reads != 0 {
		t.Fatal("mixed snapshot with incremental query")
	}
	// A row lock held by another writer must not stall an unchanged poll.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := tx.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Error(err)
		}
	}()
	if _, err := tx.Exec(ctx, "SELECT 1 FROM mcms_inbox_sync WHERE mailbox_id=$1 FOR UPDATE", box); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if more, err := s.SyncBounded(short, box, src, 1, 0); err != nil || more || src.reads != 1 {
		t.Fatalf("idle poll: more=%t reads=%d err=%v", more, src.reads, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	src.beforeReply = func() {
		if pool.Stat().AcquiredConns() != 0 {
			t.Fatal("connection held during remote read")
		}
		if _, err := pool.Exec(ctx, "UPDATE mcms_inbox_sync SET email_state=email_state WHERE mailbox_id=$1", box); err != nil {
			t.Fatal(err)
		}
	}
	if more, err := s.SyncBounded(ctx, box, src, 1, 0); err != nil || !more {
		t.Fatalf("missed changed cursor: %t %v", more, err)
	}
	src.beforeReply = func() {
		if _, err := pool.Exec(ctx, "INSERT INTO mcms_static_mailbox(address,account_id,mailbox_uid) VALUES ($1,'new-id','new-uid')", box); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Sync(ctx, box, src); !errors.Is(err, ErrMailboxChanged) {
		t.Fatalf("missed replacement: %v", err)
	}
	src.beforeReply = func() {
		if _, err := pool.Exec(ctx, "DELETE FROM mcms_inbox_sync WHERE mailbox_id=$1", box); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Sync(ctx, box, src); !errors.Is(err, ErrMailboxChanged) {
		t.Fatalf("missing cursor: %v", err)
	}
}

func TestCombinedPollDeliversAndReplaysRoleChange(t *testing.T) {
	ctx := t.Context()
	pool := inboxTestPool(t)
	if err := domain.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	s := New(pool)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	const box = "new@idle.test"
	src := &idleSource{fixtureMail: &fixtureMail{state: "a", messages: map[string]stalwart.Message{}}}
	if err := s.Sync(ctx, box, src); err != nil {
		t.Fatal(err)
	}
	var delivered []string
	s.OnNewMessage = func(_ context.Context, event NewMessageEvent) {
		if len(event.Item.FolderRoles) != 1 {
			t.Fatal("missing role")
		}
		delivered = append(delivered, event.Item.ID+":"+event.Item.FolderRoles[0])
	}
	for i, id := range []string{"b", "c"} {
		if i == 1 {
			src.roles = []stalwart.Folder{{ID: "one", Role: "archive"}}
		}
		src.state = id
		src.messages[id] = stalwart.Message{ID: id, FolderIDs: []string{"one"}, ReceivedAt: time.Now()}
		src.ids = append(src.ids, id)
		src.change = stalwart.Delta{State: id, Changed: []string{id}, Created: []string{id}}
		if err := s.Sync(ctx, box, src); err != nil {
			t.Fatal(err)
		}
	}
	if len(delivered) != 2 || delivered[0] != "b:inbox" || delivered[1] != "c:archive" || src.reads != 2 {
		t.Fatalf("bad results: %v %d", delivered, src.reads)
	}
	for _, err := range []error{errors.ErrUnsupported, stalwart.ErrResync} {
		src.err = err
		if err := s.Sync(ctx, box, src); err != nil || len(delivered) != 2 {
			t.Fatalf("unexpected fallback: %v %v", err, delivered)
		}
	}
	src.err = errors.New("untrusted response")
	if err := s.Sync(ctx, box, src); !errors.Is(err, src.err) {
		t.Fatal("masked invalid reply")
	}
}
