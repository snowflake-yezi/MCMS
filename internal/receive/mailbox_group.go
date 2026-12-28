package receive

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"mcms/internal/domain"
	"mcms/internal/domaincore"
)

// Keep the unit of upstream mutation small enough for progress updates and
// bounded recovery. The public request and continuation size remains 50.
const mailboxGroupSize = 5

type mailboxGroupDirectory interface {
	CreateMailboxGroup(context.Context, domain.Entry, []domaincore.MailboxCreate, func(string) bool, func(context.Context, pgx.Tx, []error) error) ([]error, error)
}

func (b *mailboxBatchReceipt) createGroups(ctx context.Context, dir mailboxGroupDirectory, target domain.Entry, shared *string, allow func(string) bool, checkpoint func(context.Context, pgx.Tx) error, progress func(int)) []string {
	passwords := make([]string, len(b.Results))
	for start := 0; start < len(b.Results); start += mailboxGroupSize {
		if ctx.Err() != nil || b.Stopped {
			b.Stopped = true
			for i := start; i < len(b.Results); i++ {
				b.Results[i].Error = batchStopped
			}
			break
		}
		end := min(start+mailboxGroupSize, len(b.Results))
		inputs := make([]domaincore.MailboxCreate, end-start)
		for i := range inputs {
			inputs[i].Local, _, _ = strings.Cut(b.Results[start+i].Address, "@")
			if shared != nil {
				inputs[i].Password = *shared
			} else {
				inputs[i].Password = batchPassword()
			}
		}

		// Install a provisional receipt in the ownership transaction. Rebuild
		// from the final outcomes afterwards, including any compensated writes.
		prior := b.Created
		apply := func(results []error) {
			b.Created = prior
			for i := range inputs {
				item := &b.Results[start+i]
				switch {
				case i >= len(results):
					item.Error = batchStopped
				case results[i] == nil:
					item.Error = ""
					b.Created++
				case errors.Is(results[i], domaincore.ErrConflict):
					item.Error = batchConflict
				case errors.Is(results[i], domain.ErrCreateNotApplied), errors.Is(results[i], domaincore.ErrInvalidRequest):
					item.Error = batchFailed
				default:
					item.Error = batchUnconfirmed
					b.Stopped = true
				}
			}
			b.Failed = len(b.Results) - b.Created
		}
		work, cancel := context.WithTimeout(ctx, 15*time.Second)
		results, err := dir.CreateMailboxGroup(work, target, inputs, allow, func(save context.Context, tx pgx.Tx, results []error) error {
			if len(results) != len(inputs) {
				return domain.ErrChanged
			}
			apply(results)
			return checkpoint(save, tx)
		})
		cancel()
		apply(results)
		if err != nil || len(results) != len(inputs) {
			b.Stopped = true
		}
		if shared == nil {
			for i, input := range inputs {
				if b.Results[start+i].Error == "" {
					passwords[start+i] = input.Password
				}
			}
		}
		if len(results) == len(inputs) {
			progress(end)
		}
	}
	return passwords
}
