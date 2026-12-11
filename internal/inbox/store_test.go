package inbox

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"mcms/internal/domain"
	"mcms/internal/testpg"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"mcms/internal/stalwart"
)

type fixtureMail struct {
	messages map[string]stalwart.Message
	ids      []string
	state    string
	change   stalwart.Delta
	brokenID string
	reset    bool
}

func (source *fixtureMail) Folders(context.Context) ([]stalwart.Folder, error) {
	return []stalwart.Folder{{ID: "one", Role: "inbox"}, {ID: "two", Role: "archive"}}, nil
}

func (source *fixtureMail) State(context.Context) (string, error) { return source.state, nil }

func (source *fixtureMail) ListIDs(_ context.Context, offset, limit int) ([]string, string, error) {
	return source.ids[offset:min(offset+limit, len(source.ids))], source.state, nil
}

func (source *fixtureMail) Changes(_ context.Context, state string, _ int) (stalwart.Delta, error) {
	if state == source.state {
		return stalwart.Delta{State: source.state}, nil
	}
	if source.reset {
		return stalwart.Delta{}, stalwart.ErrResync
	}
	return source.change, nil
}

func (source *fixtureMail) GetForIndex(_ context.Context, ids []string) ([]stalwart.Message, []string, error) {
	var found []stalwart.Message
	var missing []string
	for _, id := range ids {
		if id == source.brokenID {
			continue
		}
		if message, ok := source.messages[id]; ok {
			found = append(found, message)
		} else {
			missing = append(missing, id)
		}
	}
	return found, missing, nil
}

func TestScopedSearchAndSyncRecovery(t *testing.T) {
	dsn := os.Getenv("MCMS_TEST_POSTGRES")
	if dsn == "" {
		t.Skip("set MCMS_TEST_POSTGRES to an isolated PostgreSQL 17 test database")
	}
	ctx := t.Context()
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	connection, err := pgx.ConnectConfig(ctx, config.ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close(context.Background())
	name := pgx.Identifier{"mcms_recv_test_" + rand.Text()}.Sanitize()
	if _, err := connection.Exec(ctx, "CREATE SCHEMA "+name); err != nil {
		t.Fatal(err)
	}
	defer connection.Exec(context.Background(), "DROP SCHEMA "+name+" CASCADE")
	if err := testpg.EnsureTrigram(ctx, connection); err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.RuntimeParams["search_path"] = name
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := domain.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	store := New(pool)
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	mailbox := "first@example.test"
	source := &fixtureMail{messages: make(map[string]stalwart.Message), state: "initial"}
	for number := range syncPageSize + 3 {
		id := fmt.Sprint(number)
		message := stalwart.Message{ID: id, Subject: "ordinary", Text: "内容", ReceivedAt: time.Now().UTC(), FolderIDs: []string{"one"}}
		source.ids = append(source.ids, id)
		source.messages[id] = message
	}
	featured := source.messages["0"]
	featured.Text = "测试退款记录 价格 15%_net! 客户"
	source.messages[featured.ID] = featured
	for _, owner := range []string{mailbox, "second@example.test"} {
		if err := store.Sync(ctx, owner, source); err != nil {
			t.Fatal(err)
		}
	}
	search := func(term, folder string) []Item {
		t.Helper()
		result, err := store.Search(ctx, Query{MailboxIDs: []string{mailbox}, Text: term, Folder: folder, Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range result.Items {
			if item.MailboxID != mailbox {
				t.Fatalf("out-of-scope result %q", item.MailboxID)
			}
		}
		return result.Items
	}
	for _, term := range []string{"退款", "款", "试退款记", "15%_net!", "%", "_", "款 客户"} {
		if items := search(term, "inbox"); len(items) != 1 || items[0].ID != featured.ID {
			t.Fatalf("unexpected results for %q: %+v", term, items)
		}
	}
	if result, err := store.Search(ctx, Query{MailboxIDs: nil}); err != nil || len(result.Items) != 0 {
		t.Fatalf("empty scope returned results: %+v %v", result, err)
	}
	if result, err := store.Search(ctx, Query{Folder: "bogus"}); !errors.Is(err, ErrInvalidQuery) || len(result.Items) != 0 {
		t.Fatalf("invalid folder accepted: %+v %v", result, err)
	}
	page, err := store.Search(ctx, Query{MailboxIDs: []string{mailbox}, Offset: syncPageSize, Limit: 2})
	if err != nil || !page.HasMore || len(page.Items) != 2 {
		t.Fatalf("pagination: %+v %v", page, err)
	}
	featured.Seen = true
	featured.FolderIDs = []string{"two"}
	source.messages[featured.ID] = featured
	source.state = "next"
	source.change = stalwart.Delta{Changed: []string{featured.ID}, Destroyed: []string{"1"}, State: source.state}
	notifications := 0
	store.OnMailboxChanged = func(_ context.Context, id, uid string, created []NewMessageEvent) {
		if uid != "static:"+mailbox || id != mailbox || len(created) != 0 {
			t.Fatalf("unexpected change for %s: %v", id, created)
		}
		notifications++
	}
	source.brokenID = featured.ID
	if err := store.Sync(ctx, mailbox, source); err == nil {
		t.Fatal("incomplete JMAP response advanced cursor")
	}
	if len(search("退款", "inbox")) != 1 {
		t.Fatal("failed transaction changed indexed rows")
	}
	source.brokenID = ""
	if err := store.Sync(ctx, mailbox, source); err != nil {
		t.Fatal(err)
	}
	if notifications != 1 {
		t.Fatalf("change callbacks including failed transaction: %d", notifications)
	}
	if err := store.Sync(ctx, mailbox, source); err != nil || notifications != 1 {
		t.Fatalf("idle sync: %d, %v", notifications, err)
	}
	if err := store.Refresh(ctx, mailbox, source, featured.ID); err != nil || notifications != 2 {
		t.Fatalf("refresh: %d, %v", notifications, err)
	}
	if items := search("退款", "archive"); len(items) != 1 || items[0].Unread {
		t.Fatalf("move and read flag missing: %+v", items)
	}
	if len(search("", "inbox")) != len(source.ids)-2 {
		t.Fatal("missing destruction or move")
	}
	source.reset = true
	source.state = "rescan"
	source.ids = []string{featured.ID}
	if err := store.Sync(ctx, mailbox, source); err != nil {
		t.Fatal(err)
	}
	if items := search("", "all"); len(items) != 1 || items[0].ID != featured.ID {
		t.Fatalf("expired state left stale messages: %+v", items)
	}
}

func TestCommitOrderedSyncSeqAndTxOutbox(t *testing.T) {
	dsn := os.Getenv("MCMS_TEST_POSTGRES")
	if dsn == "" {
		t.Skip("set MCMS_TEST_POSTGRES to an isolated PostgreSQL 17 test database")
	}
	ctx := t.Context()
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	connection, err := pgx.ConnectConfig(ctx, config.ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close(context.Background())
	name := pgx.Identifier{"mcms_syncseq_test_" + rand.Text()}.Sanitize()
	if _, err := connection.Exec(ctx, "CREATE SCHEMA "+name); err != nil {
		t.Fatal(err)
	}
	defer connection.Exec(context.Background(), "DROP SCHEMA "+name+" CASCADE")
	if err := testpg.EnsureTrigram(ctx, connection); err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.RuntimeParams["search_path"] = name
	config.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	if err := domain.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	store := New(pool)
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `CREATE TABLE test_outbox (mailbox_id text, email_id text, sync_seq bigint)`); err != nil {
		t.Fatal(err)
	}

	boxA := "a@example.test"
	boxB := "b@example.test"
	srcA := &fixtureMail{messages: map[string]stalwart.Message{}, state: "s0"}
	srcB := &fixtureMail{messages: map[string]stalwart.Message{}, state: "s0"}
	if err := store.Sync(ctx, boxA, srcA); err != nil {
		t.Fatal(err)
	}
	if err := store.Sync(ctx, boxB, srcB); err != nil {
		t.Fatal(err)
	}

	// 1. Failing OnNewMessageTx must roll back both inbox rows and checkpoint.
	msgFail := stalwart.Message{ID: "fail1", Subject: "fail", ReceivedAt: time.Now().UTC(), FolderIDs: []string{"one"}}
	srcA.messages["fail1"] = msgFail
	srcA.state = "s1"
	srcA.change = stalwart.Delta{Created: []string{"fail1"}, Changed: []string{"fail1"}, State: "s1"}
	store.OnNewMessageTx = func(_ context.Context, _ pgx.Tx, _ []NewMessageEvent) error {
		return errors.New("outbox boom")
	}
	if err := store.Sync(ctx, boxA, srcA); err == nil {
		t.Fatal("expected Sync to fail when OnNewMessageTx fails")
	}
	page, err := store.SyncAfter(ctx, []string{boxA, boxB}, 0, 10)
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("expected 0 items after outbox rollback, got %+v (%v)", page, err)
	}

	// 2. Concurrent syncs: mailbox A holds the tx briefly inside OnNewMessageTx while
	// mailbox B tries to commit; publishSeqLockID ensures B cannot commit ahead of A.
	enteredA := make(chan struct{})
	releaseA := make(chan struct{})
	store.OnNewMessageTx = func(cbCtx context.Context, tx pgx.Tx, events []NewMessageEvent) error {
		for _, ev := range events {
			if _, err := tx.Exec(cbCtx, `INSERT INTO test_outbox VALUES ($1,$2,$3)`, ev.Item.MailboxID, ev.Item.ID, ev.Item.SyncSeq); err != nil {
				return err
			}
			if ev.Item.MailboxID == boxA {
				close(enteredA)
				<-releaseA
			}
		}
		return nil
	}

	msgB := stalwart.Message{ID: "b1", Subject: "from B", ReceivedAt: time.Now().UTC(), FolderIDs: []string{"one"}}
	srcB.messages["b1"] = msgB
	srcB.state = "s1"
	srcB.change = stalwart.Delta{Created: []string{"b1"}, Changed: []string{"b1"}, State: "s1"}

	requestCtx, cancelRequest := context.WithCancel(ctx)
	defer cancelRequest()
	store.OnMailboxChanged = func(_ context.Context, id, uid string, _ []NewMessageEvent) {
		if id == boxA {
			cancelRequest()
		}
	}
	ruleRan := make(chan bool, 1)
	store.OnNewMessage = func(ruleCtx context.Context, evt NewMessageEvent) {
		if evt.Item.MailboxID == boxA {
			_, bounded := ruleCtx.Deadline()
			ruleRan <- bounded && ruleCtx.Err() == nil && requestCtx.Err() != nil
		}
	}
	errA := make(chan error, 1)
	go func() { errA <- store.Sync(requestCtx, boxA, srcA) }()
	<-enteredA

	errB := make(chan error, 1)
	go func() { errB <- store.Sync(ctx, boxB, srcB) }()

	// While A is uncommitted, B must NOT be visible ahead of A!
	time.Sleep(150 * time.Millisecond)
	midPage, err := store.SyncAfter(ctx, []string{boxA, boxB}, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(midPage.Items) != 0 {
		t.Fatalf("mailbox B committed ahead of lower sync_seq mailbox A: %+v", midPage.Items)
	}

	close(releaseA)
	if err := <-errA; err != nil {
		t.Fatal(err)
	}
	select {
	case ok := <-ruleRan:
		if !ok {
			t.Fatal("post-commit rule inherited request cancellation or lacked deadline")
		}
	default:
		t.Fatal("post-commit rule did not run")
	}
	if err := <-errB; err != nil {
		t.Fatal(err)
	}

	finalPage, err := store.SyncAfter(ctx, []string{boxA, boxB}, 0, 10)
	if err != nil || len(finalPage.Items) != 2 {
		t.Fatalf("expected 2 commit-ordered items, got %+v (%v)", finalPage, err)
	}
	if finalPage.Items[0].MailboxID != boxA || finalPage.Items[1].MailboxID != boxB || finalPage.Items[0].SyncSeq >= finalPage.Items[1].SyncSeq {
		t.Fatalf("unexpected sync_seq order: %+v", finalPage.Items)
	}
}
