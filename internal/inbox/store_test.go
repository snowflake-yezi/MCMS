package inbox

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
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
	if _, err := connection.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS pg_trgm WITH SCHEMA public"); err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.RuntimeParams["search_path"] = name + ",public"
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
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
