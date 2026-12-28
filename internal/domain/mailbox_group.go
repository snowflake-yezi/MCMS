package domain

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"mcms/internal/domaincore"
)

// CreateMailboxGroup handles a small group of plain mailboxes in one domain.
// Each result describes the corresponding input. A non-nil overall error stops
// further groups, even when some members were conclusively created.
func (d *Directory) CreateMailboxGroup(ctx context.Context, target Entry, inputs []domaincore.MailboxCreate, allow func(string) bool, checkpoint func(context.Context, pgx.Tx, []error) error) ([]error, error) {
	if len(inputs) == 0 || len(inputs) > 50 || checkpoint == nil || target.ID == "" {
		return nil, ErrMailbox
	}
	if err := target.checkMailboxAllocation(allow); err != nil {
		return nil, err
	}
	if err := d.lockBatchItem(ctx); err != nil {
		return nil, err
	}
	defer d.write.Unlock()
	unlock, err := d.lockDomains(ctx, target.Name)
	if err != nil {
		return nil, err
	}
	defer unlock()

	// Read the current flags and quota after acquiring the domain lock. The
	// existing per-account flow handles additional quota mutations.
	err = d.pool.QueryRow(ctx, `SELECT d.enabled,d.allocation_enabled,coalesce(d.default_quota_bytes,s.default_quota_bytes,0)
        FROM mcms_managed_domain d LEFT JOIN mcms_ingress_settings s ON s.id=1
        WHERE d.id=$1 AND d.name=$2 AND NOT d.delete_pending`, target.ID, target.Name).Scan(&target.Enabled, &target.AllocationEnabled, &target.EffectiveDefaultQuotaBytes)
	if err != nil {
		return nil, err
	}
	if err = target.checkMailboxAllocation(allow); err != nil {
		return nil, err
	}
	if target.EffectiveDefaultQuotaBytes != 0 {
		return nil, ErrChanged
	}

	addresses := make([]string, len(inputs))
	seen := make(map[string]bool, len(inputs))
	for i, input := range inputs {
		if !ValidLocalPart(input.Local) || seen[input.Local] {
			return nil, ErrMailbox
		}
		if !ValidMailboxPassword(input.Password) {
			return nil, ErrPassword
		}
		seen[input.Local] = true
		addresses[i] = input.Local + "@" + target.Name
	}
	// Rerunning a file should not send known accounts to the mail core at all.
	var existing []string
	if err = d.pool.QueryRow(ctx, `SELECT ARRAY(SELECT address FROM mcms_managed_mailbox WHERE address=ANY($1::text[]))`, addresses).Scan(&existing); err != nil {
		return nil, err
	}
	occupied := make(map[string]bool, len(existing))
	for _, a := range existing {
		occupied[a] = true
	}
	results := make([]error, len(inputs))
	var pending []domaincore.MailboxCreate
	var positions []int
	for i, a := range addresses {
		if occupied[a] || d.excluded[a] {
			results[i] = domaincore.ErrConflict
			continue
		}
		positions = append(positions, i)
		pending = append(pending, inputs[i])
	}
	if len(pending) == 0 {
		return results, nil
	}

	reply, upstreamErr := d.core.CreateMailboxes(ctx, target.ID, pending)
	var inserted, ids []string
	for k, pos := range positions {
		if k >= len(reply) || (reply[k].AccountID == "" && reply[k].Err == nil) {
			results[pos] = ErrPartialMutation
			upstreamErr = errors.Join(upstreamErr, ErrPartialMutation)
			continue
		}
		if reply[k].Err != nil {
			results[pos] = reply[k].Err
			continue
		}
		inserted = append(inserted, addresses[pos])
		ids = append(ids, reply[k].AccountID)
	}
	if len(inserted) == 0 {
		return results, upstreamErr
	}
	// Commit only confirmed creations. Never upsert over an existing UID or
	// clear history for a conflict. The receipt is atomic with the new rows.
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	var xid string
	var ready bool
	err = d.commitOwnership(save, nil, func(tx pgx.Tx) error {
		if err := tx.QueryRow(save, `SELECT pg_current_xact_id()::text`).Scan(&xid); err != nil {
			return err
		}
		if _, err := tx.Exec(save, `INSERT INTO mcms_managed_mailbox(address,domain_id,account_id)
            SELECT address,$1,account_id FROM unnest($2::text[],$3::text[]) AS input(address,account_id)`, target.ID, inserted, ids); err != nil {
			return err
		}
		if err := ClearMailboxIndex(save, tx, inserted); err != nil {
			return err
		}
		if err := checkpoint(save, tx, results); err != nil {
			return err
		}
		ready = true
		return nil
	})
	if err == nil {
		d.scheduleNotify()
		return results, upstreamErr
	}

	cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	if ready {
		// A lost commit acknowledgement must never trigger destructive compensation.
		var state string
		checkErr := d.pool.QueryRow(cleanup, `SELECT pg_xact_status($1::xid8)`, xid).Scan(&state)
		if checkErr == nil && state == "committed" {
			d.scheduleNotify()
			return results, upstreamErr
		}
		if checkErr != nil || state != "aborted" {
			for i := range results {
				if results[i] == nil {
					results[i] = ErrPartialMutation
				}
			}
			d.scheduleNotify()
			return results, errors.Join(ErrPartialMutation, err, checkErr)
		}
	}
	// Only undo the IDs returned by this request. Unknown or conflicting
	// accounts never participate in compensation.
	for k, pos := range positions {
		if results[pos] != nil {
			continue
		}
		results[pos] = ErrCreateNotApplied
		if rollback := d.core.DeleteMailbox(cleanup, reply[k].AccountID); rollback != nil {
			results[pos] = ErrPartialMutation
			err = errors.Join(err, ErrPartialMutation, rollback)
		}
	}
	return results, errors.Join(err, upstreamErr)
}
