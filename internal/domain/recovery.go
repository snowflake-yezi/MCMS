package domain

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"mcms/internal/domaincore"
)

// A separate session keeps locks across upstream I/O and ownership commits,
// even with a single-connection pool. Closing it releases partial acquisitions
// on cancellation and never returns a session lock to the pool.
func (d *Directory) lockDomains(ctx context.Context, names ...string) (func(), error) {
	for i, name := range names {
		normalized, err := Normalize(name)
		if err != nil {
			return nil, err
		}
		names[i] = normalized
	}
	slices.Sort(names)
	conn, err := pgx.ConnectConfig(ctx, d.pool.Config().ConnConfig)
	if err != nil {
		return nil, err
	}
	unlock := func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = conn.Close(closeCtx)
	}
	for _, name := range slices.Compact(names) {
		if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1,3))`, name); err != nil {
			unlock()
			return nil, err
		}
	}
	return unlock, nil
}

// Validation resolves alias IDs before we can order the locks. Recheck the
// mappings afterwards in case a deletion won the race while we were waiting.
func (d *Directory) lockMailboxDomains(ctx context.Context, address, primaryID string, proposed, existing []MailboxAlias) (func(), error) {
	_, primary, _ := strings.Cut(address, "@")
	names := []string{primary}
	expected := map[string]string{primaryID: primary}
	for _, a := range proposed {
		names = append(names, a.DomainName)
		expected[a.DomainID] = a.DomainName
	}
	for _, a := range existing {
		name := a.DomainName
		if name == "" {
			_, name, _ = strings.Cut(a.Address, "@")
		}
		if name != "" {
			names = append(names, name)
		}
	}
	unlock, err := d.lockDomains(ctx, names...)
	if err != nil {
		return nil, err
	}
	var n int
	err = d.pool.QueryRow(ctx, `SELECT count(*) FROM jsonb_each_text($1::jsonb) e JOIN mcms_managed_domain d ON d.id=e.key AND lower(d.name)=lower(e.value) WHERE NOT d.delete_pending`, expected).Scan(&n)
	if err == nil && n != len(expected) {
		err = ErrChanged
	}
	if err != nil {
		unlock()
		return nil, err
	}
	return unlock, nil
}

// retryWrite serializes recovery with normal publications. The caller holds
// write (or is still constructing the directory).
func (d *Directory) retryWrite(attempt func(context.Context) error) {
	d.usageMu.Lock()
	defer d.usageMu.Unlock()
	if d.usageClosed {
		return
	}
	d.usageWorkers.Add(1)
	go func() {
		defer d.usageWorkers.Done()
		for delay := time.Second; ; delay = min(30*time.Second, delay*2) {
			select {
			case <-d.lifetime.Done():
				return
			case <-time.After(delay):
			}
			d.write.Lock()
			ctx, cancel := context.WithTimeout(d.lifetime, 10*time.Second)
			err := attempt(ctx)
			cancel()
			d.write.Unlock()
			if err == nil {
				return
			}
		}
	}()
}

func (d *Directory) scheduleNotify() {
	if d.notifyPending || d.changed == nil {
		return
	}
	d.notifyPending = true
	d.retryWrite(func(ctx context.Context) error {
		// Every ownership change holds this row through COMMIT. Wait for its
		// outcome even when pg_xact_status was unavailable or still in progress.
		if _, err := d.pool.Exec(ctx, `SELECT 1 FROM mcms_ingress_settings WHERE id=1 FOR SHARE`); err != nil {
			return err
		}
		if err := d.notify(ctx); err != nil {
			return err
		}
		d.notifyPending = false
		return nil
	})
}

func (d *Directory) resumeDomainCleanup(ctx context.Context) error {
	if d.core == nil {
		return nil
	}
	rows, err := d.pool.Query(ctx, `SELECT id,name FROM mcms_managed_domain WHERE delete_pending`)
	if err != nil {
		return err
	}
	pending, err := pgx.CollectRows(rows, pgx.RowToStructByNameLax[Entry])
	if err != nil {
		return err
	}
	for _, item := range pending {
		d.scheduleDomainCleanup(item, false)
	}
	return nil
}

func (d *Directory) scheduleDomainCleanup(item Entry, deleted bool) {
	d.retryWrite(func(ctx context.Context) error {
		unlock, err := d.lockDomains(ctx, item.Name)
		if err != nil {
			return err
		}
		defer unlock()
		var pending bool
		if err := d.pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM mcms_managed_domain WHERE id=$1 AND name=$2 AND delete_pending)`, item.ID, item.Name).Scan(&pending); err != nil || !pending {
			return err
		}
		return d.finishDomainCleanup(ctx, item, deleted)
	})
}

func (d *Directory) finishDomainCleanup(ctx context.Context, item Entry, deleted bool) error {
	if !deleted {
		live, err := d.core.Get(ctx, item.ID)
		if err == nil {
			if live.Name != item.Name {
				return ErrChanged
			}
			return d.commitOwnership(ctx, nil, func(tx pgx.Tx) error {
				tag, err := tx.Exec(ctx, `UPDATE mcms_managed_domain SET delete_pending=false WHERE id=$1 AND name=$2 AND delete_pending`, item.ID, item.Name)
				if err != nil || tag.RowsAffected() == 0 {
					return err
				}
				return d.persist(ctx, tx, live, nil)
			})
		}
		if !errors.Is(err, domaincore.ErrNotFound) {
			return err
		}
	}
	return d.commitOwnership(ctx, nil, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM mcms_managed_domain WHERE id=$1 AND name=$2 AND delete_pending AND NOT EXISTS (SELECT FROM mcms_managed_mailbox WHERE domain_id=$1)`, item.ID, item.Name)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrChanged
		}
		return err
	})
}
