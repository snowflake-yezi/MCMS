package inbox

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"mcms/internal/domain"
	"mcms/internal/testpg"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"mcms/internal/stalwart"
)

type fixtureMail struct {
	roles    []stalwart.Folder
	messages map[string]stalwart.Message
	ids      []string
	state    string
	change   stalwart.Delta
	brokenID string
	reset    bool
}

func (source *fixtureMail) Folders(context.Context) ([]stalwart.Folder, error) {
	if source.roles != nil {
		return source.roles, nil
	}
	return []stalwart.Folder{{ID: "one", Role: "inbox"}, {ID: "two", Role: "archive"}}, nil
}

func (source *fixtureMail) State(context.Context) (string, error) { return source.state, nil }

func (source *fixtureMail) ListIDs(_ context.Context, offset, limit int) (stalwart.ListResult, error) {
	total := len(source.ids)
	return stalwart.ListResult{IDs: source.ids[offset:min(offset+limit, total)], QueryState: source.state, Total: &total, Position: &offset}, nil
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

func inboxTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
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
	t.Cleanup(func() { connection.Close(context.Background()) })
	name := pgx.Identifier{"mcms_recv_test_" + rand.Text()}.Sanitize()
	if _, err := connection.Exec(ctx, "CREATE SCHEMA "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = connection.Exec(context.Background(), "DROP SCHEMA "+name+" CASCADE") })
	if err := testpg.EnsureTrigram(ctx, connection); err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.RuntimeParams["search_path"] = name
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

type blockedSource struct {
	*fixtureMail
	entered chan string
	resume  chan struct{}
}

func (s *blockedSource) Changes(ctx context.Context, state string, limit int) (stalwart.Delta, error) {
	s.entered <- "Changes"
	select {
	case <-s.resume:
	case <-ctx.Done():
		return stalwart.Delta{}, ctx.Err()
	}
	return s.fixtureMail.Changes(ctx, state, limit)
}

func (s *blockedSource) GetForIndex(ctx context.Context, ids []string) ([]stalwart.Message, []string, error) {
	s.entered <- "GetForIndex"
	select {
	case <-s.resume:
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	return s.fixtureMail.GetForIndex(ctx, ids)
}

func TestRoleRescanReplaysNewMessage(t *testing.T) {
	ctx := t.Context()
	pool := inboxTestPool(t)
	if err := domain.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	s := New(pool)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	const box = "test@example.org"
	src := &fixtureMail{state: "a", messages: map[string]stalwart.Message{}, roles: []stalwart.Folder{{ID: "one", Role: "inbox"}}}
	for i := range syncPageSize + 1 {
		id := fmt.Sprint(i)
		src.ids = append(src.ids, id)
		src.messages[id] = stalwart.Message{ID: id, ReceivedAt: time.Now()}
	}
	var changes, webhooks, rules int
	s.OnMailboxChanged = func(context.Context, string, string, []NewMessageEvent) { changes++ }
	s.OnNewMessageTx = func(_ context.Context, _ pgx.Tx, events []NewMessageEvent) error {
		webhooks += len(events)
		return nil
	}
	s.OnNewMessage = func(_ context.Context, event NewMessageEvent) {
		if event.Item.ID != "new" || event.Item.SyncSeq == 0 || !reflect.DeepEqual(event.Item.FolderRoles, []string{"archive"}) {
			t.Fatal(event)
		}
		rules++
	}
	if err := s.Sync(ctx, box, src); err != nil || changes != 0 {
		t.Fatal(err, changes)
	}
	src.roles = append(src.roles, stalwart.Folder{ID: "two", Role: "archive"})
	src.ids = append(src.ids, "new")
	src.messages["new"] = stalwart.Message{ID: "new", ReceivedAt: time.Now(), FolderIDs: []string{"two"}}
	src.state = "b"
	src.change = stalwart.Delta{State: "b", Changed: []string{"new"}, Created: []string{"new"}}
	if more, err := s.SyncBounded(ctx, box, src, 1, 0); err != nil || !more {
		t.Fatal(err, more)
	}
	for range 2 {
		if err := s.Sync(ctx, box, src); err != nil {
			t.Fatal(err)
		}
	}
	if changes != 1 || webhooks != 1 || rules != 1 {
		t.Fatal(changes, webhooks, rules)
	}
}

func TestSyncNoLockDuringIO(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	pool := inboxTestPool(t)
	if err := domain.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	store := New(pool)
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	const box = "test@example.org"
	src := &fixtureMail{state: "a", messages: map[string]stalwart.Message{"new": {ID: "new", ReceivedAt: time.Now()}}}
	if err := store.Sync(ctx, box, src); err != nil {
		t.Fatal(err)
	}
	src.state = "b"
	src.change = stalwart.Delta{State: "b", Changed: []string{"new"}, Created: []string{"new"}}
	blocked := &blockedSource{src, make(chan string, 2), make(chan struct{})}
	var seqs []int64
	store.OnNewMessageTx = func(_ context.Context, _ pgx.Tx, events []NewMessageEvent) error {
		for _, ev := range events {
			seqs = append(seqs, ev.Item.SyncSeq)
		}
		return nil
	}
	done := make(chan error, 1)
	go func() {
		more, err := store.SyncBounded(ctx, box, blocked, 1, 0)
		if err == nil && !more {
			err = errors.New("expected optimistic conflict to yield")
		}
		done <- err
	}()
	for _, method := range []string{"Changes", "GetForIndex"} {
		select {
		case got := <-blocked.entered:
			if method != got {
				t.Fatal(got)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		if n := pool.Stat().AcquiredConns(); n != 0 {
			t.Fatalf("%s holds %d connections", method, n)
		}
		short, stop := context.WithTimeout(ctx, time.Second)
		err := store.DeleteMessageForUID(short, box, "static:"+box, "old")
		stop()
		if err != nil {
			t.Fatal(method, err)
		}
		if method == "GetForIndex" {
			// Another sync wins while the stale page is still in flight.
			if err := store.Sync(ctx, box, src); err != nil {
				t.Fatal(err)
			}
		}
		blocked.resume <- struct{}{}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	items, err := store.SyncAfter(ctx, []string{box}, 0, 10)
	if err != nil || len(items.Items) != 1 || len(seqs) != 1 || seqs[0] != items.Items[0].SyncSeq {
		t.Fatal(items, seqs, err)
	}

	// An idle delta leads to a historical header fetch, also outside the transaction.
	if _, err := pool.Exec(ctx, `UPDATE mcms_inbox_sync SET message_id_backfilled=false WHERE mailbox_id=$1`, box); err != nil {
		t.Fatal(err)
	}
	go func() { done <- store.Sync(ctx, box, blocked) }()
	for _, method := range []string{"Changes", "GetForIndex"} {
		select {
		case got := <-blocked.entered:
			if got != method || pool.Stat().AcquiredConns() != 0 {
				t.Fatalf("backfill %s: unexpected method or connection held", got)
			}
		case err := <-done:
			t.Fatalf("backfill ended prematurely: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		blocked.resume <- struct{}{}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestBodyFragmentsUseIndexedTextBeforePagination(t *testing.T) {
	ctx := t.Context()
	pool := inboxTestPool(t)
	if err := domain.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	store := New(pool)
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	const box = "itinerary@example.test"
	src := &fixtureMail{state: "v1", messages: map[string]stalwart.Message{}}
	for i, body := range []string{strings.Repeat("旅客须知🛫 ", 150) + "行程通知\n航班 MU5101，值机 50%_!", "行程单 mu5133", "其他", ""} {
		id := fmt.Sprint(i)
		src.ids = append(src.ids, id)
		src.messages[id] = stalwart.Message{
			ID: id, Text: body, MessageID: []string{id + "@example.test"},
			Subject: "行程 MU51\n标题词", From: []stalwart.Address{{Email: "only-sender@test"}},
			Attachments: []stalwart.Attachment{{Name: "doc\n附件名.pdf"}},
			ReceivedAt:  time.Unix(int64(i+1), 0), FolderIDs: []string{"one"},
		}
	}
	if err := store.Sync(ctx, box, src); err != nil {
		t.Fatal(err)
	}
	search := func(q string, offset int, bodyOnly bool, id string, more bool) {
		t.Helper()
		res, err := store.Search(ctx, Query{MailboxIDs: []string{box}, Folder: "inbox", Text: q,
			BodyOnly: bodyOnly, Limit: 1, Offset: offset})
		if err != nil || res.HasMore != more || (bodyOnly && res.SearchIn != "body") ||
			(id == "" && len(res.Items) != 0) || (id != "" && (len(res.Items) != 1 || res.Items[0].ID != id)) {
			t.Fatalf("q=%q, offset=%d: %+v, err=%v", q, offset, res, err)
		}
	}
	for _, q := range []string{"标题词", "only-sender", "附件名", "itinerary@", "MU51 标题词"} {
		search(q, 0, false, "3", true)
		search(q, 0, true, "", false)
	}
	search("mu51 行程", 0, true, "1", true)
	search("行程 mu51", 1, true, "0", false)
	search("值", 0, true, "0", false)
	search("知 航班", 0, true, "0", false)
	search("%_!", 0, true, "0", false)
	search("%", 0, true, "0", false)
	search("_", 0, true, "0", false)
	search("mu519", 0, true, "", false)

	// The search result itself provides context even for a match after the
	// ordinary 512-byte preview. Literal wildcard characters are not patterns.
	for _, term := range []string{"mu5101", "50%_!", "行程通知"} {
		res, err := store.Search(ctx, Query{MailboxIDs: []string{box}, Folder: "inbox", Text: term, BodyOnly: true})
		if err != nil || len(res.Items) != 1 {
			t.Fatalf("body context %q: %v, count %d", term, err, len(res.Items))
		}
		got := res.Items[0].Snippet
		if len(got) > 512 || !strings.Contains(got, "行程通知 航班 MU5101，值机 50%_!") || strings.Contains(got, "标题词") {
			t.Errorf("body context missing or invalid for %q", term)
		}
	}

	// Upgrade a mailbox whose Message-IDs were already complete. No header or
	// filename can become a false body hit while older messages are reindexed.
	if _, err := pool.Exec(ctx, `ALTER TABLE mcms_inbox_message DROP COLUMN body_chars;
		CREATE TABLE old_sequences AS SELECT email_id,sync_seq FROM mcms_inbox_message`); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	search("标题词", 0, true, "", false)
	store.OnNewMessage = func(context.Context, NewMessageEvent) { t.Fatal("backfill emitted new mail") }
	if err := store.Sync(ctx, box, src); err != nil {
		t.Fatal(err)
	}
	search("行程 MU51", 0, true, "1", true)
	search("附件名", 0, true, "", false)
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM old_sequences JOIN mcms_inbox_message
		USING (email_id, sync_seq) WHERE body_chars IS NOT NULL`).Scan(&count); err != nil || count != 4 {
		t.Fatalf("preserved %d indexes: %v", count, err)
	}
	// Ordinary refresh can grow or shrink the body without shifting a header into it.
	msg := src.messages["0"]
	msg.Text = "晚"
	src.messages["0"] = msg
	if err := store.Refresh(ctx, box, src, "0"); err != nil {
		t.Fatal(err)
	}
	search("晚", 0, true, "0", false)
	search("附件名", 0, true, "", false)
	search("MU51", 0, true, "1", false)
}

func TestScopedSearchAndSyncRecovery(t *testing.T) {
	ctx := t.Context()
	pool := inboxTestPool(t)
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
	for _, budget := range []struct {
		pages    int
		duration time.Duration
		position int
	}{{1, 0, syncPageSize}, {0, time.Nanosecond, 0}} {
		more, err := store.SyncBounded(ctx, mailbox, source, budget.pages, budget.duration)
		if err != nil || !more {
			t.Fatal(more, err)
		}
		var pos int
		if err := pool.QueryRow(ctx, `SELECT scan_position FROM mcms_inbox_sync WHERE mailbox_id=$1`, mailbox).Scan(&pos); err != nil || pos != budget.position {
			t.Fatal(pos, err)
		}
	}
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
			if ev.Item.MailboxUID != "static:"+ev.Item.MailboxID {
				t.Errorf("wrong outbox UID: %q", ev.Item.MailboxUID)
			}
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
		if evt.Item.MailboxUID != "static:"+evt.Item.MailboxID {
			t.Errorf("wrong rule UID: %q", evt.Item.MailboxUID)
		}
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

func TestIncrementalMailboxStatsAndBackfill(t *testing.T) {
	ctx := t.Context()
	pool := inboxTestPool(t)
	store := New(pool)
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	// Install the pre-stats schema, so the first migration sees real legacy rows.
	legacy, _, ok := strings.Cut(schema, "CREATE TABLE IF NOT EXISTS mcms_mailbox_stats")
	if !ok {
		t.Fatal("missing migration")
	}
	exec(legacy)
	exec(`INSERT INTO mcms_inbox_sync(mailbox_id) VALUES ('a'),('b')`)
	const insert = `INSERT INTO mcms_inbox_message(mailbox_id,email_id,subject,sender,recipients,received_at,snippet,unread,starred,has_attachments,folder_roles,search_text,search_vector,scan_epoch) `
	const values = `SELECT 'a',i::text,'','','','2025-01-01'::timestamptz+i*interval '1 hour','',i%2=0,i%3=0,false,ARRAY['inbox','junk'],'',''::tsvector,1 FROM generate_series`
	exec(insert + values + `(1,4) i`)
	migrate := func() {
		t.Helper()
		if err := store.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	migrate()
	parity := func() {
		t.Helper()
		ids := []string{"a", "b"}
		rows, err := pool.Query(ctx, `SELECT mailbox_id,count(*),count(*) FILTER (WHERE unread),count(*) FILTER (WHERE starred),count(*) FILTER (WHERE 'inbox'=ANY(folder_roles)), count(*) FILTER (WHERE unread AND 'inbox'=ANY(folder_roles)),count(*) FILTER (WHERE 'archive'=ANY(folder_roles)),count(*) FILTER (WHERE 'junk'=ANY(folder_roles)),count(*) FILTER (WHERE 'trash'=ANY(folder_roles)), max(received_at) FROM mcms_inbox_message GROUP BY mailbox_id`)
		if err != nil {
			t.Fatal(err)
		}
		expected, err := pgx.CollectRows(rows, pgx.RowToStructByPos[MailboxStats])
		if err != nil {
			t.Fatal(err)
		}
		actual, err := store.Stats(ctx, ids)
		if err != nil || len(expected) != len(actual) {
			t.Fatalf("stats %v, want %v (%v)", actual, expected, err)
		}
		var junk int64
		for _, row := range expected {
			junk += row.JunkCount
			if !reflect.DeepEqual(row, actual[row.MailboxID]) {
				t.Fatalf("stats %+v, want %+v", actual[row.MailboxID], row)
			}
		}
		n, err := store.JunkCount(ctx, ids)
		if n != junk || err != nil {
			t.Fatal(n, junk, err)
		}
	}
	parity()
	// A repeat migration must skip the backfill even if stats differ.
	exec(`UPDATE mcms_mailbox_stats SET total_count=999 WHERE mailbox_id='a'`)
	migrate()
	var n int
	if err := pool.QueryRow(ctx, `SELECT total_count FROM mcms_mailbox_stats WHERE mailbox_id='a'`).Scan(&n); err != nil || n != 999 {
		t.Fatal("unexpected repeat backfill", n, err)
	}
	exec(`UPDATE mcms_mailbox_stats SET total_count=4 WHERE mailbox_id='a'`)
	var ns string
	if err := pool.QueryRow(ctx, `SELECT quote_ident(current_schema())`).Scan(&ns); err != nil {
		t.Fatal(err)
	}
	qualified := ns + ".mcms_inbox_message"
	exec(`BEGIN; SET LOCAL search_path = pg_catalog; ` + strings.Replace(insert, "mcms_inbox_message", qualified, 1) + values + `(5,10) i; UPDATE ` + qualified + ` SET starred=true WHERE email_id='5'; DELETE FROM ` + qualified + ` WHERE false; COMMIT`)
	parity()
	exec(insert + values + `(9,11) i ON CONFLICT(mailbox_id,email_id) DO UPDATE SET unread=NOT excluded.unread,starred=NOT excluded.starred,folder_roles=ARRAY['archive','trash'],received_at=excluded.received_at-interval '1 day'`)
	parity()
	// A delete waits on the cursor held by a sync page even before touching the message.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT 1 FROM mcms_inbox_sync WHERE mailbox_id='a' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	wait, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	err = store.DeleteMessage(wait, "a", "1")
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("delete bypassed cursor lock: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteMessage(ctx, "a", "1"); err != nil {
		t.Fatal(err)
	}
	parity()
	exec(`DELETE FROM mcms_inbox_message WHERE email_id='11'`)
	parity()
	exec(`UPDATE mcms_inbox_message SET mailbox_id='b' WHERE email_id='8'`)
	parity()
	exec(`DELETE FROM mcms_inbox_message WHERE mailbox_id='b'`)
	parity()
	exec(`UPDATE mcms_inbox_message SET received_at=received_at-interval '2 days' WHERE email_id='7'`)
	parity()
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return domain.ClearMailboxIndex(ctx, tx, []string{"a"}) }); err != nil {
		t.Fatal(err)
	}
	parity()
}

func TestCrossMailboxBodyPlanIsTransactionLocal(t *testing.T) {
	ctx := t.Context()
	pool := inboxTestPool(t)
	if err := domain.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := New(pool).Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	// Reuse one connection so a leaked setting would affect the next query.
	cfg := pool.Config()
	cfg.MaxConns = 1
	cfg.MinConns = 0
	cfg.ConnConfig.RuntimeParams["plan_cache_mode"] = "force_generic_plan"
	cfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeCacheStatement
	pinned, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pinned.Close()
	store := New(pinned)
	for _, term := range []string{"行程", "订单", "通知", "航班", "行程", "行程"} {
		if _, err := store.Search(ctx, Query{ScopeDomains: []string{"one.test"}, BodyOnly: true, Text: term}); err != nil {
			t.Fatal(err)
		}
	}
	var custom, generic int64
	var mode string
	err = pinned.QueryRow(ctx, `SELECT custom_plans, generic_plans, current_setting('plan_cache_mode')
		FROM pg_prepared_statements WHERE statement LIKE 'SELECT email_id,%'
		AND statement LIKE '%owner.mailbox_uid%' AND statement LIKE '%right(search_text,%'`).Scan(&custom, &generic, &mode)
	if err != nil {
		t.Fatal(err)
	}
	if custom != 6 || generic != 0 || mode != "force_generic_plan" {
		t.Fatalf("custom=%d generic=%d session mode=%s", custom, generic, mode)
	}
}

func TestSearchPersistedOwnership(t *testing.T) {
	ctx := t.Context()
	pool := inboxTestPool(t)
	if err := domain.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	store := New(pool)
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	_, err := pool.Exec(ctx, `INSERT INTO mcms_managed_domain(id,name,enabled,records) VALUES ('d','one.test',true,'[]');
 INSERT INTO mcms_managed_mailbox(address,domain_id,account_id) VALUES ('a@one.test','d','managed'),('unresolved@one.test','d','');
 INSERT INTO mcms_static_mailbox(address,account_id,mailbox_uid) VALUES ('a@one.test','old','shadow'),('b@two.test','b','static-b'),('c@three.test','c','static-c');
 INSERT INTO mcms_inbox_sync(mailbox_id) SELECT address FROM mcms_static_mailbox UNION SELECT address FROM mcms_managed_mailbox;
 INSERT INTO mcms_inbox_message(mailbox_id,email_id,subject,sender,recipients,received_at,snippet,unread,starred,has_attachments,folder_roles,search_text,search_vector,scan_epoch) SELECT mailbox_id,'1','','','',now(),'',false,false,false,'{}','','',1 FROM mcms_inbox_sync;
 DELETE FROM mcms_static_mailbox WHERE address='c@three.test'`)
	if err != nil {
		t.Fatal(err)
	}
	var uid string
	if err := pool.QueryRow(ctx, `SELECT mailbox_uid FROM mcms_managed_mailbox WHERE account_id='managed'`).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	var unresolved string
	if err := pool.QueryRow(ctx, `SELECT mailbox_uid FROM mcms_managed_mailbox WHERE account_id=''`).Scan(&unresolved); err != nil {
		t.Fatal(err)
	}
	ids := []string{"a@one.test"}
	stats, err := store.StatsVerified(ctx, ids, map[string]string{ids[0]: "shadow"})
	if stats != nil || !errors.Is(err, ErrMailboxChanged) {
		t.Fatal(stats, err)
	}
	for _, tc := range []struct {
		q    Query
		want map[string]string
	}{
		{Query{ScopeAll: true, ExcludedAddresses: []string{"a@one.test"}}, map[string]string{"b@two.test": "static-b"}},
		{Query{ScopeDomains: []string{"one.test"}, ExcludedAddresses: []string{"a@one.test"}}, map[string]string{}},
		{Query{MailboxIDs: []string{"a@one.test"}, Owners: map[string]string{"a@one.test": uid}, ExcludedAddresses: []string{"a@one.test"}}, map[string]string{}},
		{Query{ScopeAll: true}, map[string]string{"a@one.test": uid, "b@two.test": "static-b"}},
		{Query{ScopeDomains: []string{"one.test"}}, map[string]string{"a@one.test": uid}},
		{Query{MailboxIDs: []string{"unresolved@one.test"}, Owners: map[string]string{"unresolved@one.test": unresolved}}, map[string]string{}},
		{Query{MailboxIDs: []string{"unresolved@one.test"}}, map[string]string{}},
		{Query{ScopeDomains: []string{"three.test"}}, map[string]string{}},
		{Query{ScopeDomains: []string{"two.test"}, MailboxIDs: []string{"a@one.test"}}, map[string]string{"a@one.test": uid, "b@two.test": "static-b"}},
	} {
		tc.q.Folder = "all"
		res, err := store.Search(ctx, tc.q)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, item := range res.Items {
			got[item.MailboxID] = item.MailboxUID
		}
		if !reflect.DeepEqual(got, tc.want) || len(res.Items) != len(tc.want) {
			t.Fatalf("search %+v: %+v", tc.q, res)
		}
	}

	// The same email ID in two authorized mailboxes must expose its own
	// body, never the stale snippet or a deleted or unresolved mailbox.
	_, err = pool.Exec(ctx, `UPDATE mcms_inbox_message SET folder_roles='{inbox}', snippet='unrelated',
		search_text='header ' || repeat('z',700) || ' ticket-42 ' || mailbox_id,
		body_chars=length(' ticket-42 ' || mailbox_id)`)
	if err != nil {
		t.Fatal(err)
	}
	res, err := store.Search(ctx, Query{ScopeAll: true, Folder: "inbox", Text: "TICKET-42", BodyOnly: true})
	if err != nil || len(res.Items) != 2 || res.HasMore {
		t.Fatalf("cross-mailbox search: %v, count %d", err, len(res.Items))
	}
	for i, address := range []string{"a@one.test", "b@two.test"} {
		item := res.Items[i]
		if item.MailboxID != address || item.ID != "1" || item.Snippet != "ticket-42 "+address ||
			item.MailboxUID != []string{uid, "static-b"}[i] {
			t.Errorf("incorrect body or ownership at position %d", i)
		}
	}
}

func TestIndexedMessageID(t *testing.T) {
	ctx := t.Context()
	pool := inboxTestPool(t)
	store := New(pool)
	if err := domain.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	const box = "user@a.test"
	const mid = "<MiX@a.test>"
	source := &fixtureMail{ids: []string{"email"}, state: "initial", messages: map[string]stalwart.Message{"email": {ID: "email", MessageID: []string{mid}, ReceivedAt: time.Now()}}}
	if err := store.Sync(ctx, box, source); err != nil {
		t.Fatal(err)
	}
	q := Query{Folder: "all", MailboxIDs: []string{box}, Limit: 10}
	for _, id := range []string{mid, "MiX@a.test"} {
		q.MessageID = id
		result, err := store.Search(ctx, q)
		if err != nil || len(result.Items) != 1 || result.Items[0].MessageID != mid {
			t.Fatal(id, result, err)
		}
	}
	for _, id := range []string{"a b", "\x00", "x\n", "x\u00a0y", strings.Repeat("a", 255), "<x"} {
		q.MessageID = id
		if _, err := store.Search(ctx, q); !errors.Is(err, ErrInvalidQuery) {
			t.Fatal(id, err)
		}
	}
	page, err := store.SyncAfter(ctx, q.MailboxIDs, 0, 1)
	if err != nil || len(page.Items) != 1 || page.Items[0].MessageID != mid {
		t.Fatal(page, err)
	}
	q.MessageID = ""
	q.Text = mid
	stream, err := store.OpenExportJSONL(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := stream(&out); err != nil {
		t.Fatal(err)
	}
	var item Item
	if err := json.Unmarshal([]byte(out.String()), &item); err != nil || item.MessageID != mid {
		t.Fatal(item, err)
	}
}

func TestResumeHeaderBackfillAfterDowntime(t *testing.T) {
	ctx := t.Context()
	pool := inboxTestPool(t)
	store := New(pool)
	if err := domain.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	const box = "old@test.example"
	source := &fixtureMail{state: "s1", messages: map[string]stalwart.Message{}}
	for i := range syncPageSize + 3 {
		id := fmt.Sprintf("m%03d", i)
		source.ids = append(source.ids, id)
		source.messages[id] = stalwart.Message{ID: id, ReceivedAt: time.Now()}
	}
	if err := store.Sync(ctx, box, source); err != nil {
		t.Fatal(err)
	}
	// Simulate upgrading the old schema with mail already indexed.
	if _, err := pool.Exec(ctx, `ALTER TABLE mcms_inbox_sync DROP COLUMN message_id_backfilled,DROP COLUMN message_id_backfill_cursor;
 CREATE TABLE historical AS SELECT email_id,sync_seq FROM mcms_inbox_message`); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range source.ids[1:] {
		msg := source.messages[id]
		msg.MessageID = []string{id + "@host"}
		source.messages[id] = msg
	}
	source.state = "s2"
	source.messages["new"] = stalwart.Message{ID: "new", MessageID: []string{"new@host"}, ReceivedAt: time.Now()}
	source.change = stalwart.Delta{State: "s2", Created: []string{"new"}, Changed: []string{"new"}}
	var txCalls, newCalls, notifications int
	hooks := func(s *Store) {
		s.OnNewMessageTx = func(_ context.Context, _ pgx.Tx, events []NewMessageEvent) error {
			txCalls++
			if len(events) != 1 || events[0].Item.ID != "new" {
				t.Fatal(events)
			}
			return nil
		}
		s.OnNewMessage = func(_ context.Context, e NewMessageEvent) {
			newCalls++
			if e.Item.ID != "new" {
				t.Fatal(e)
			}
		}
		s.OnMailboxChanged = func(context.Context, string, string, []NewMessageEvent) { notifications++ }
	}
	hooks(store)
	more, err := store.SyncBounded(ctx, box, source, 2, 0)
	if err != nil || !more || txCalls != 1 || newCalls != 1 || notifications != 1 {
		t.Fatalf("more=%v tx=%d post=%d notifications=%d err=%v", more, txCalls, newCalls, notifications, err)
	}
	var cursor, state string
	if err := pool.QueryRow(ctx, `SELECT message_id_backfill_cursor,email_state FROM mcms_inbox_sync WHERE mailbox_id=$1`, box).Scan(&cursor, &state); err != nil || cursor != source.ids[syncPageSize-1] || state != "s2" {
		t.Fatal(cursor, state, err)
	}
	resumed := New(pool)
	hooks(resumed)
	more, err = resumed.SyncBounded(ctx, box, source, 1, 0)
	if err != nil || more || txCalls != 1 || newCalls != 1 || notifications != 1 {
		t.Fatal(more, txCalls, newCalls, notifications, err)
	}
	var complete bool
	if err := pool.QueryRow(ctx, `SELECT message_id_backfilled AND message_id_backfill_cursor='' FROM mcms_inbox_sync WHERE mailbox_id=$1`, box).Scan(&complete); err != nil || !complete {
		t.Fatal(complete, err)
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM historical h JOIN mcms_inbox_message m USING(email_id,sync_seq) WHERE message_id=CASE WHEN email_id='m000' THEN '' ELSE '<'||email_id||'@host>' END`).Scan(&count); err != nil || count != len(source.ids) {
		t.Fatal(count, err)
	}
}

func TestMigrateRecoversInvalidConcurrentIndex(t *testing.T) {
	ctx := t.Context()
	pool := inboxTestPool(t)
	store := New(pool)
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DROP INDEX mcms_inbox_by_message_id;INSERT INTO mcms_inbox_sync(mailbox_id) VALUES ('a'),('b')`); err != nil {
		t.Fatal(err)
	}
	// PostgreSQL leaves a real invalid index behind after duplicate-key failure.
	if _, err := pool.Exec(ctx, `CREATE UNIQUE INDEX CONCURRENTLY mcms_inbox_by_message_id ON mcms_inbox_sync(email_state)`); err == nil {
		t.Fatal("expected duplicate key failure")
	}
	errs := make(chan error, 2)
	for range 2 {
		go func() { errs <- store.Migrate(ctx) }()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	var valid bool
	if err := pool.QueryRow(ctx, `SELECT indisvalid AND indrelid='mcms_inbox_message'::regclass FROM pg_index WHERE indexrelid='mcms_inbox_by_message_id'::regclass`).Scan(&valid); err != nil || !valid {
		t.Fatal(valid, err)
	}
}

type cappedSource struct {
	*fixtureMail
	busy  bool
	calls int
}

func (s *cappedSource) ListIDs(ctx context.Context, offset, limit int) (stalwart.ListResult, error) {
	s.calls++
	if s.busy && offset > 0 {
		id := fmt.Sprintf("new%d", s.calls)
		s.ids = append(s.ids, id)
		s.messages[id] = stalwart.Message{ID: id, ReceivedAt: time.Now()}
		s.state = id
		s.change.State = id
		s.change.Created = append(s.change.Created, id)
		s.change.Changed = s.change.Created
	}
	page, err := s.fixtureMail.ListIDs(ctx, offset, min(limit, 16))
	if !s.busy {
		page.Total = nil
	}
	return page, err
}
func TestCappedAndBusySnapshots(t *testing.T) {
	pool := inboxTestPool(t)
	ctx := t.Context()
	if err := domain.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	store := New(pool)
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	const box = "busy@test"
	src := &cappedSource{fixtureMail: &fixtureMail{messages: map[string]stalwart.Message{}, state: "baseline"}}
	for i := range 40 {
		id := fmt.Sprint(i)
		src.ids = append(src.ids, id)
		src.messages[id] = stalwart.Message{ID: id, ReceivedAt: time.Now()}
	}
	// Seed all historical rows and force a rescan. A clamped page must never prune them.
	if err := store.Sync(ctx, box, src.fixtureMail); err != nil {
		t.Fatal(err)
	}
	for _, busy := range []bool{false, true} {
		src.busy = busy
		src.calls = 0
		if _, err := pool.Exec(ctx, `UPDATE mcms_inbox_sync SET email_state=''`); err != nil {
			t.Fatal(err)
		}
		events := map[string]int{}
		store.OnNewMessage = func(_ context.Context, event NewMessageEvent) { events[event.Item.ID]++ }
		more, err := store.SyncBounded(ctx, box, src, 10, 0)
		if err != nil || more {
			t.Fatal("scan failed to finish", err, more)
		}
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM mcms_inbox_message`).Scan(&n); err != nil || n != len(src.ids) {
			t.Fatal(busy, n, len(src.ids), err)
		}
		if !busy && src.calls != 4 {
			t.Fatal("missing empty page confirmation", src.calls)
		}
		if busy && (src.calls < 3 || len(events) == 0) {
			t.Fatal("missing changes after scan", events)
		}
		for _, id := range src.change.Created {
			if events[id] != 1 {
				t.Fatal(id, events)
			}
		}
	}
}

type arrivingMail struct {
	*fixtureMail
	calls int
}

func (s *arrivingMail) ListIDs(ctx context.Context, offset, _ int) (stalwart.ListResult, error) {
	s.calls++
	id := fmt.Sprintf("new-%d", s.calls)
	s.ids = append(s.ids, id)
	s.messages[id] = stalwart.Message{ID: id, ReceivedAt: time.Now()}
	s.state = id
	s.change.State = id
	s.change.Created = append(s.change.Created, id)
	s.change.Changed = s.change.Created
	return s.fixtureMail.ListIDs(ctx, offset, 1)
}

func TestSnapshotOffsetShiftAndContinuousArrivals(t *testing.T) {
	ctx := t.Context()
	pool := inboxTestPool(t)
	if err := domain.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	store := New(pool)
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	src := &fixtureMail{messages: map[string]stalwart.Message{}, state: "initial"}
	for i := 1; i <= 65; i++ {
		id := fmt.Sprint(i)
		src.ids = append(src.ids, id)
		src.messages[id] = stalwart.Message{ID: id, ReceivedAt: time.Now()}
	}
	const box = "shift@test"
	if err := store.Sync(ctx, box, src); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE mcms_inbox_sync SET email_state=''`); err != nil {
		t.Fatal(err)
	}
	if more, err := store.SyncBounded(ctx, box, src, 1, 0); err != nil || !more {
		t.Fatal(more, err)
	}
	src.ids = src.ids[1:]
	delete(src.messages, "1")
	src.state = "deleted"
	src.change = stalwart.Delta{State: src.state, Destroyed: []string{"1"}}
	if err := store.Sync(ctx, box, src); err != nil {
		t.Fatal(err)
	}
	var intact bool
	if err := pool.QueryRow(ctx, `SELECT count(*)=64 AND bool_or(email_id='33') AND bool_and(email_id<>'1' AND m.scan_epoch=s.scan_epoch) FROM mcms_inbox_message m JOIN mcms_inbox_sync s USING(mailbox_id)`).Scan(&intact); err != nil || !intact {
		t.Fatal("shifted message lost", err)
	}

	busy := &arrivingMail{fixtureMail: &fixtureMail{ids: []string{"old"}, state: "before", messages: map[string]stalwart.Message{"old": {ID: "old", ReceivedAt: time.Now()}}}}
	var events []string
	store.OnNewMessage = func(_ context.Context, e NewMessageEvent) { events = append(events, e.Item.ID) }
	for step := 0; step < 8; step++ {
		more, err := store.SyncBounded(ctx, "busy@test", busy, 1, 0)
		if err != nil {
			t.Fatal(err)
		}
		if !more {
			break
		}
	}
	if busy.calls != 2 || !reflect.DeepEqual(events, []string{"new-1", "new-2"}) {
		t.Fatal(busy.calls, events)
	}
}
