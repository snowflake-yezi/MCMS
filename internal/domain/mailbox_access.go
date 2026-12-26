package domain

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"mcms/internal/domaincore"
)

type MailboxAccess string

const (
	MailboxEnabled   MailboxAccess = "enabled"
	MailboxDisabled  MailboxAccess = "disabled"
	MailboxPending   MailboxAccess = "pending"
	MailboxUnmanaged MailboxAccess = "unmanaged"
)

type mailboxAccessRow struct {
	UID, Address, DomainID, AccountID string
	Blocked                           bool
}

func (m mailboxAccessRow) status(a domaincore.AccountAccess) MailboxAccess {
	switch {
	case a.ID == "" || a.ID != m.AccountID || a.DomainID != m.DomainID || a.EmailAddress != m.Address:
		return MailboxUnmanaged
	case a.Inherited && !m.Blocked:
		return MailboxEnabled
	case a.Suspended && m.Blocked:
		return MailboxDisabled
	case a.Inherited && m.Blocked:
		return MailboxPending
	default:
		return MailboxUnmanaged
	}
}

func (d *Directory) mailboxAccessRows(ctx context.Context, uids []string) ([]mailboxAccessRow, error) {
	rows, err := d.pool.Query(ctx, `SELECT m.mailbox_uid,m.address,m.domain_id,m.account_id,s.mailbox_uid IS NOT NULL
        FROM mcms_managed_mailbox m JOIN mcms_managed_domain d ON d.id=m.domain_id
        LEFT JOIN mcms_mailbox_suspension s USING (mailbox_uid,address,account_id)
        WHERE m.mailbox_uid=ANY($1::text[]) AND m.account_id<>'' AND NOT d.delete_pending
        AND split_part(m.address,'@',2)=d.name AND NOT (m.address=ANY($2::text[]))`, uids, d.ExcludedAddresses())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[mailboxAccessRow])
}

func (d *Directory) MailboxAccesses(ctx context.Context, uids []string) (map[string]MailboxAccess, error) {
	rows, err := d.mailboxAccessRows(ctx, uids)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(rows))
	for _, m := range rows {
		ids = append(ids, m.AccountID)
	}
	accounts, err := d.core.AccountAccesses(ctx, ids)
	if err != nil {
		return nil, err
	}
	result := make(map[string]MailboxAccess, len(rows))
	for _, m := range rows {
		result[m.UID] = m.status(accounts[m.AccountID])
	}
	return result, nil
}

func (d *Directory) setMailboxBlock(ctx context.Context, m mailboxAccessRow, blocked bool) error {
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE mcms_managed_mailbox SET cred_version=cred_version+1
            WHERE mailbox_uid=$1 AND address=$2 AND account_id=$3 AND domain_id=$4`, m.UID, m.Address, m.AccountID, m.DomainID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrChanged
		}
		sql := `DELETE FROM mcms_mailbox_suspension WHERE mailbox_uid=$1 AND address=$2 AND account_id=$3`
		if blocked {
			sql = `INSERT INTO mcms_mailbox_suspension(mailbox_uid,address,account_id) VALUES ($1,$2,$3)`
		}
		tag, err = tx.Exec(ctx, sql, m.UID, m.Address, m.AccountID)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrChanged
		}
		return err
	})
}

func (d *Directory) SetMailboxEnabled(ctx context.Context, address, uid string, enabled bool) error {
	address = strings.ToLower(strings.TrimSpace(address))
	_, name, ok := strings.Cut(address, "@")
	if !ok || uid == "" || d.excluded[address] {
		return domaincore.ErrNotFound
	}
	d.write.Lock()
	defer d.write.Unlock()
	unlock, err := d.lockDomains(ctx, name)
	if err != nil {
		return err
	}
	defer unlock()
	rows, err := d.mailboxAccessRows(ctx, []string{uid})
	if err != nil {
		return err
	}
	if len(rows) != 1 || rows[0].Address != address {
		return ErrChanged
	}
	m := rows[0]
	accounts, err := d.core.AccountAccesses(ctx, []string{m.AccountID})
	if err != nil {
		return err
	}
	a := accounts[m.AccountID]
	status := m.status(a)
	if status == MailboxUnmanaged {
		return domaincore.ErrMailboxPolicy
	}
	if enabled && status == MailboxEnabled || !enabled && status == MailboxDisabled {
		return nil
	}
	if !m.Blocked {
		if err := d.setMailboxBlock(ctx, m, true); err != nil {
			return err
		}
	}
	err = d.core.SetAccountEnabled(ctx, a, enabled)
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err != nil {
		if m.Blocked || errors.Is(err, domaincore.ErrAccessUnconfirmed) {
			return errors.Join(ErrPartialMutation, err)
		}
		if releaseErr := d.setMailboxBlock(saveCtx, m, false); releaseErr != nil {
			return errors.Join(ErrPartialMutation, err, releaseErr)
		}
		return err
	}
	if enabled {
		if err := d.setMailboxBlock(saveCtx, m, false); err != nil {
			return errors.Join(ErrPartialMutation, err)
		}
	}
	return nil
}
