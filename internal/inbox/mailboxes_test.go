package inbox

import (
	"cmp"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"mcms/internal/domain"
)

func discoveryStore(t *testing.T) *Store {
	t.Helper()
	ctx := t.Context()
	pool := inboxTestPool(t)
	if err := domain.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	s := New(pool)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	_, err := pool.Exec(ctx, `INSERT INTO mcms_managed_domain(id,name,enabled,records) VALUES ('a','a.test',true,'[]'),('b','b.test',true,'[]');
 UPDATE mcms_ingress_settings SET default_quota_bytes=999`)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func referenceMailboxes(input []MailboxRecordView, s MailboxScope, q MailboxListQuery) MailboxListPage {
	page := MailboxListPage{DefaultQuotaBytes: 999, Mailboxes: []MailboxRecordView{}, Domains: []DomainFacet{}}
	domains := map[string]DomainFacet{}
	domainOf := func(a string) string { _, d, _ := strings.Cut(strings.ToLower(a), "@"); return d }
	allows := func(a string) bool { return s.AllManaged || slices.Contains(s.Domains, domainOf(a)) }
	managed := map[string]bool{}
	for _, b := range input {
		if b.DomainID != "" {
			managed[b.Address] = true
		}
	}
	for _, b := range input {
		if b.AccountID == "" || slices.Contains(s.ExcludedAddresses, b.Address) {
			continue
		}
		if b.DomainID == "" && (managed[b.Address] || s.StaticOwners != nil && s.StaticOwners[b.Address] != b.MailboxUID) {
			continue
		}
		if !allows(b.Address) && (s.RequireManaged || s.ExplicitOwners[b.Address] != b.MailboxUID) {
			continue
		}
		if (q.Exact || q.Address != "") && !strings.EqualFold(q.Address, b.Address) {
			continue
		}
		raw := b.Aliases
		b.Aliases = []domain.MailboxAlias{}
		for _, a := range raw {
			if (!s.RestrictAliasDomains || slices.Contains(s.Domains, domainOf(a.Address))) && !slices.Contains(s.ExcludedAddresses, a.Address) {
				b.Aliases = append(b.Aliases, a)
			}
		}
		st := b.Stats
		d := domainOf(b.Address)
		f := domains[d]
		f.Name = d
		f.Count++
		f.UnreadCount += st.UnreadCount
		domains[d] = f
		page.TotalAll++
		sum := &page.Summary
		sum.Total += st.TotalCount
		sum.Unread += st.UnreadCount
		sum.Starred += st.StarredCount
		sum.Inbox += st.InboxCount
		sum.InboxUnread += st.InboxUnread
		sum.Archive += st.ArchiveCount
		sum.Junk += st.JunkCount
		sum.Trash += st.TrashCount
		sum.UsedBytes += b.UsedBytes
		sum.QuotaBytes += b.QuotaBytes
		sum.AliasCount += int64(len(b.Aliases))
		sum.MailboxCount++
		if q.Domain != "" && !strings.EqualFold(q.Domain, d) || q.UnreadOnly && st.UnreadCount == 0 {
			continue
		}
		contains := func(a string) bool { return strings.Contains(strings.ToLower(a), strings.ToLower(q.Q)) }
		if contains(b.Address) || contains(b.Description) || slices.ContainsFunc(b.Aliases, func(a domain.MailboxAlias) bool { return contains(a.Address) }) {
			page.Mailboxes = append(page.Mailboxes, b)
		}
	}
	for _, f := range domains {
		page.Domains = append(page.Domains, f)
	}
	slices.SortFunc(page.Domains, func(a, b DomainFacet) int { return cmp.Compare(a.Name, b.Name) })
	ratio := func(b MailboxRecordView) float64 {
		if b.QuotaBytes <= 0 {
			return 0
		}
		return float64(b.UsedBytes) / float64(b.QuotaBytes)
	}
	slices.SortFunc(page.Mailboxes, func(a, b MailboxRecordView) int {
		var c int
		switch q.Sort {
		case "", "address":
			if strings.EqualFold(a.Address, q.Q) != strings.EqualFold(b.Address, q.Q) {
				if strings.EqualFold(a.Address, q.Q) {
					return -1
				}
				return 1
			}
		case "usage":
			c = cmp.Or(cmp.Compare(ratio(b), ratio(a)), cmp.Compare(b.UsedBytes, a.UsedBytes))
		case "unread":
			c = cmp.Compare(b.Stats.UnreadCount, a.Stats.UnreadCount)
		case "recent":
			x, y := a.Stats.LastReceivedAt, b.Stats.LastReceivedAt
			if x != nil && y != nil {
				c = y.Compare(*x)
			} else if x != nil {
				return -1
			} else if y != nil {
				return 1
			}
		}
		return cmp.Or(c, cmp.Compare(a.Address, b.Address))
	})
	page.Total = len(page.Mailboxes)
	start := min(page.Total, q.Offset)
	end := page.Total
	if q.Limit > 0 {
		end = min(end, start+q.Limit)
	}
	page.HasMore = end < page.Total
	page.Mailboxes = page.Mailboxes[start:end]
	return page
}

func TestMailboxDiscoveryDifferential(t *testing.T) {
	ctx := t.Context()
	s := discoveryStore(t)
	var fixture []MailboxRecordView
	var external string
	now := time.Now().Truncate(time.Microsecond)
	for i, addr := range []string{"alpha@a.test", "beta@a.test", "low@a.test", "zero@a.test", "grant@b.test", "other@b.test", "svc@a.test", "pending@a.test"} {
		b := MailboxRecordView{MailboxRecord: domain.MailboxRecord{Address: addr, DomainID: strings.Split(addr, "@")[1][:1], AccountID: addr, CredVersion: 2, CredResetPending: i == 1, Aliases: []domain.MailboxAlias{}, UsedBytes: int64(i+1) * 10, QuotaBytes: int64(i+1) * 20}, Stats: MailboxStats{MailboxID: addr}}
		if i == 0 {
			b.Description = "Ops 20%_!"
			b.Aliases = []domain.MailboxAlias{{Address: "team@a.test", Enabled: true}, {Address: "hidden@b.test", Enabled: true}, {Address: "svc@a.test"}, {Address: "disabled@a.test"}}
		}
		if i == 2 {
			b.QuotaBytes = 0
		}
		if i == 3 {
			b.UsedBytes = 0
		}
		if i == 7 {
			b.AccountID = ""
		}
		err := s.pool.QueryRow(ctx, `INSERT INTO mcms_managed_mailbox(address,domain_id,account_id,cred_version,cred_reset_pending,used_bytes,quota_bytes,description,aliases)
 VALUES($1,$2,$3,2,$4,$5,$6,$7,$8) RETURNING mailbox_uid`, addr, b.DomainID, b.AccountID, b.CredResetPending, b.UsedBytes, b.QuotaBytes, b.Description, b.Aliases).Scan(&b.MailboxUID)
		if err != nil {
			t.Fatal(err)
		}
		if i == 4 {
			external = b.MailboxUID
		}
		if i != 3 {
			at := now.Add(-time.Duration(i%3) * time.Hour)
			st := MailboxStats{MailboxID: addr, TotalCount: 10, UnreadCount: int64(i % 3), StarredCount: 2, InboxCount: 4, InboxUnread: int64(i % 3), ArchiveCount: 3, JunkCount: 1, TrashCount: 2, LastReceivedAt: &at}
			b.Stats = st
			_, err = s.pool.Exec(ctx, `WITH sync AS (INSERT INTO mcms_inbox_sync(mailbox_id) VALUES($1) RETURNING mailbox_id)
 INSERT INTO mcms_mailbox_stats SELECT mailbox_id,10,$2::bigint,2,4,$2,3,1,2,$3 FROM sync`, addr, st.UnreadCount, at)
			if err != nil {
				t.Fatal(err)
			}
		}
		fixture = append(fixture, b)
	}
	statics := map[string]string{}
	for _, addr := range []string{"static@a.test", "removed@b.test", "pending@a.test", "alpha@a.test", "replaced@a.test"} {
		b := MailboxRecordView{MailboxRecord: domain.MailboxRecord{Address: addr, AccountID: "static", Aliases: []domain.MailboxAlias{}}, Stats: MailboxStats{MailboxID: addr}}
		if err := s.pool.QueryRow(ctx, `INSERT INTO mcms_static_mailbox(address,account_id) VALUES($1,'static') RETURNING mailbox_uid`, addr).Scan(&b.MailboxUID); err != nil {
			t.Fatal(err)
		}
		statics[addr] = b.MailboxUID
		fixture = append(fixture, b)
	}
	delete(statics, "removed@b.test")
	statics["replaced@a.test"] = "old"
	grant := map[string]string{"grant@b.test": external}
	for name, scope := range map[string]MailboxScope{
		"super": {AllManaged: true}, "domain": {Domains: []string{"a.test"}, ExplicitOwners: grant},
		"managed": {Domains: []string{"a.test"}, ExplicitOwners: grant, RequireManaged: true},
		"member":  {ExplicitOwners: map[string]string{"alpha@a.test": fixture[0].MailboxUID}}, "key": {Domains: []string{"a.test"}}, "empty": {},
	} {
		scope.RestrictAliasDomains = len(scope.Domains) > 0
		scope.StaticOwners = statics
		scope.ExcludedAddresses = []string{"svc@a.test"}
		t.Run(name, func(t *testing.T) {
			for _, q := range []MailboxListQuery{{}, {Q: "OPS"}, {Q: "%_!"}, {Q: "TEAM"}, {Q: "hidden"}, {Q: "disabled"}, {Q: "svc"}, {Q: "a@", Domain: "A.TEST"}, {Address: "BETA@a.test"}, {Exact: true}, {Domain: "b.test"}, {UnreadOnly: true}, {Q: "a", Domain: "a.test", UnreadOnly: true, Address: "beta@a.test"}} {
				for _, order := range []string{"address", "unread", "usage", "recent"} {
					for _, bounds := range [][2]int{{0, 0}, {1, 0}, {2, 1}, {3, 99}} {
						q.Sort = order
						q.Limit = bounds[0]
						q.Offset = bounds[1]
						got, err := s.ListMailboxesPage(ctx, scope, q)
						if err != nil {
							t.Fatal(q, err)
						}
						want := referenceMailboxes(fixture, scope, q)
						if !reflect.DeepEqual(got, want) {
							t.Fatalf("%+v\ngot %+v\nwant %+v", q, got, want)
						}
					}
				}
			}
			for _, b := range fixture {
				if b.Address == "replaced@a.test" {
					continue
				}
				want := referenceMailboxes(fixture, scope, MailboxListQuery{Address: b.Address})
				got, found, err := s.ResolveMailbox(ctx, scope, b.Address)
				if err != nil || found != (want.Total > 0) || found && !reflect.DeepEqual(got, want.Mailboxes[0]) {
					t.Fatal(b.Address, got, found, err)
				}
			}
		})
	}
	stale := MailboxScope{ExplicitOwners: map[string]string{"grant@b.test": "stale"}, RequireManaged: true}
	if _, err := s.ListMailboxesPage(ctx, stale, MailboxListQuery{Address: "other@b.test"}); !errors.Is(err, ErrMailboxChanged) {
		t.Fatal(err)
	}
	if _, _, err := s.ResolveMailbox(ctx, stale, "grant@b.test"); !errors.Is(err, ErrMailboxChanged) {
		t.Fatal(err)
	}
}

func TestResolveMailboxChecksOtherGrants(t *testing.T) {
	ctx := t.Context()
	s := discoveryStore(t)
	scope := MailboxScope{ExplicitOwners: map[string]string{}}
	for _, addr := range []string{"a@a.test", "b@a.test"} {
		var uid string
		if err := s.pool.QueryRow(ctx, `INSERT INTO mcms_managed_mailbox(address,domain_id,account_id) VALUES ($1,'a',$1) RETURNING mailbox_uid`, addr).Scan(&uid); err != nil {
			t.Fatal(err)
		}
		scope.ExplicitOwners[addr] = uid
	}
	if _, found, err := s.ResolveMailbox(ctx, scope, "a@a.test"); err != nil || !found {
		t.Fatal(found, err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE mcms_managed_mailbox SET mailbox_uid='new' WHERE address='b@a.test'`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ResolveMailbox(ctx, scope, "a@a.test"); !errors.Is(err, ErrMailboxChanged) {
		t.Fatal(err)
	}
}

func TestMailboxExactSearchPriority(t *testing.T) {
	ctx := t.Context()
	s := discoveryStore(t)
	_, err := s.pool.Exec(ctx, `INSERT INTO mcms_managed_mailbox(address,domain_id,account_id)
 SELECT CASE WHEN i=0 THEN '' ELSE lpad(i::text,2,'0') END || 'sales@example.org','a',i::text FROM generate_series(0,30) i`)
	if err != nil {
		t.Fatal(err)
	}
	q := MailboxListQuery{Q: "SALES@example.org", Limit: 30, Sort: "address"}
	page, err := s.ListMailboxesPage(ctx, MailboxScope{AllManaged: true}, q)
	if err != nil || !page.HasMore || page.Total != 31 || len(page.Mailboxes) != 30 || page.Mailboxes[0].Address != "sales@example.org" {
		t.Fatal(page, err)
	}
	q.Offset = 30
	page, err = s.ListMailboxesPage(ctx, MailboxScope{AllManaged: true}, q)
	if err != nil || page.HasMore || len(page.Mailboxes) != 1 || page.Mailboxes[0].Address != "30sales@example.org" {
		t.Fatal(page, err)
	}
}

func TestMailboxOverviewScope(t *testing.T) {
	ctx := t.Context()
	s := discoveryStore(t)
	_, err := s.pool.Exec(ctx, `INSERT INTO mcms_managed_mailbox(address,domain_id,account_id,aliases) VALUES
 ('box@a.test','a','a','[{"address":"local@a.test","enabled":true},{"address":"private@b.test","enabled":true}]'),
 ('other@b.test','b','b','[]'),('svc@a.test','a','s','[]');
 INSERT INTO mcms_static_mailbox(address,account_id) VALUES ('removed@a.test','old');
 INSERT INTO mcms_inbox_sync(mailbox_id) SELECT address FROM mcms_managed_mailbox UNION ALL SELECT address FROM mcms_static_mailbox`)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	_, err = s.pool.Exec(ctx, `INSERT INTO mcms_inbox_message(mailbox_id,email_id,subject,sender,recipients,received_at,snippet,unread,starred,has_attachments,folder_roles,search_text,search_vector,scan_epoch)
 SELECT mailbox_id,i::text,'message','','',$1::timestamptz-i*interval '24 hours','',true,false,false,'{inbox}','','',1 FROM mcms_inbox_sync CROSS JOIN generate_series(0,2) i`, now)
	if err != nil {
		t.Fatal(err)
	}
	scope := MailboxScope{Domains: []string{"a.test"}, RestrictAliasDomains: true, StaticOwners: map[string]string{}, ExcludedAddresses: []string{"svc@a.test"}}
	o, err := s.OverviewAggregates(ctx, scope, now.Add(-24*time.Hour), 2)
	if err != nil || o.MailboxCount != 1 || o.AliasCount != 1 || o.Total != 3 || o.Recent24h != 2 || len(o.DailyVolume) != 2 || o.DailyVolume[0].Count != 1 || o.DailyVolume[1].Count != 1 || len(o.RecentMessages) != 3 {
		t.Fatal(o, err)
	}
	for _, m := range o.RecentMessages {
		if m.Address != "box@a.test" || m.MailboxUID == "" {
			t.Fatal(m)
		}
	}
	if names, err := s.SenderDomains(ctx, scope); err != nil || !slices.Equal(names, []string{"a.test"}) {
		t.Fatal(names, err)
	}
	if _, err = s.pool.Exec(ctx, `ALTER TABLE mcms_mailbox_stats RENAME TO unavailable`); err != nil {
		t.Fatal(err)
	}
	if _, err = s.OverviewAggregates(ctx, scope, time.Now(), 7); err == nil {
		t.Fatal("overview hid database failure")
	}
}

func TestMailboxDiscoveryScale10k(t *testing.T) {
	ctx := t.Context()
	s := discoveryStore(t)
	n, err := s.pool.CopyFrom(ctx, pgx.Identifier{"mcms_managed_mailbox"}, []string{"address", "domain_id", "account_id", "used_bytes", "quota_bytes"}, pgx.CopyFromSlice(10000, func(i int) ([]any, error) {
		return []any{fmt.Sprintf("box%05d@a.test", i), "a", fmt.Sprint(i), int64(i), int64(10000)}, nil
	}))
	if err != nil || n != 10000 {
		t.Fatal(n, err)
	}
	_, err = s.pool.Exec(ctx, `INSERT INTO mcms_inbox_sync(mailbox_id) SELECT address FROM mcms_managed_mailbox;
 INSERT INTO mcms_inbox_message(mailbox_id,email_id,subject,sender,recipients,received_at,snippet,unread,starred,has_attachments,folder_roles,search_text,search_vector,scan_epoch)
 SELECT mailbox_id,'id','message','','',now(),'snippet',true,true,false,'{junk}','','',1 FROM mcms_inbox_sync;
 ANALYZE mcms_managed_mailbox; ANALYZE mcms_mailbox_stats; ANALYZE mcms_inbox_message`)
	if err != nil {
		t.Fatal(err)
	}
	scope := MailboxScope{AllManaged: true, StaticOwners: map[string]string{}}
	start := time.Now()
	p, err := s.ListMailboxesPage(ctx, scope, MailboxListQuery{Limit: 50})
	pageTime := time.Since(start)
	if err != nil || len(p.Mailboxes) != 50 || p.Total != 10000 || p.TotalAll != 10000 || !p.HasMore || p.Summary.Unread != 10000 || p.Summary.UsedBytes != 49995000 {
		t.Fatal(err, len(p.Mailboxes), p.Summary, pageTime)
	}
	const addr = "box09999@a.test"
	start = time.Now()
	box, ok, err := s.ResolveMailbox(ctx, scope, addr)
	lookup := time.Since(start)
	if err != nil || !ok || box.AccountID != "9999" {
		t.Fatal(box, ok, err, lookup)
	}
	start = time.Now()
	exact, err := s.ListMailboxesPage(ctx, scope, MailboxListQuery{Address: addr, Limit: 1})
	t.Logf("exact picker hydration: %s", time.Since(start))
	if err != nil || exact.Total != 1 || exact.TotalAll != 1 || exact.Summary.MailboxCount != 1 || exact.Summary.UsedBytes != 9999 || exact.Summary.Unread != 1 || len(exact.Domains) != 1 || exact.Domains[0].Count != 1 || len(exact.Mailboxes) != 1 || exact.Mailboxes[0].Address != addr {
		t.Fatal(exact, err)
	}
	start = time.Now()
	overview, err := s.OverviewAggregates(ctx, scope, time.Now().Add(-24*time.Hour), 7)
	elapsed := time.Since(start)
	if err != nil || overview.MailboxTotals != p.Summary || overview.Recent24h != 10000 || len(overview.DailyVolume) != 7 || overview.DailyVolume[6].Count != 10000 || len(overview.RecentMessages) != 8 || overview.RecentMessages[0].MailboxUID != p.Mailboxes[0].MailboxUID {
		t.Fatal(err, overview)
	}
	t.Logf("10k mailboxes + 10k messages: page(50)=%s resolve=%s overview=%s", pageTime, lookup, elapsed)
	args := scope.pointArgs(addr)
	args["domain"], args["unread"], args["pattern"] = "", false, ""
	args["limit"], args["offset"] = 1, 0
	for name, sql := range map[string]string{"resolve": exactMailbox, "facets": facetsSQL(exactAddressFilter), "page": mailboxPageSQL(exactAddressFilter, "")} {
		rows, err := s.pool.Query(ctx, `EXPLAIN (ANALYZE,BUFFERS) `+sql, args)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		plan := strings.Join(lines, "\n")
		t.Logf("%s:\n%s", name, plan)
		if !strings.Contains(plan, "mcms_managed_mailbox_pkey") || strings.Contains(plan, "Seq Scan on mcms_managed_mailbox") || strings.Contains(plan, "Seq Scan on mcms_mailbox_stats") {
			t.Fatal("expected primary-key lookup")
		}
	}
}
