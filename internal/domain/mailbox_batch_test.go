package domain

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestMailboxBatchWriteWaitRespectsDeadline(t *testing.T) {
	d := new(Directory)
	d.write.Lock()
	defer d.write.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
	defer cancel()
	_, err := d.CreateMailboxWithOptions(ctx, "domain", "example", "test-password", CreateMailboxOptions{Batch: true}, nil, nil, nil)
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, ErrCreateNotApplied) {
		t.Fatal("batch should stop before touching the directory", err)
	}
}
