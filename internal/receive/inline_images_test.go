package receive

import (
	"context"
	"fmt"
	"io"
	"mcms/internal/stalwart"
	"strings"
	"testing"
	"time"
)

func TestInlineReferences(t *testing.T) {
	msg := stalwart.Message{HTML: `<style>.a{background:url('CID:Logo%40host')}</style><img src="cid:&lt;logo@host&gt;"><source srcset="cid:logo@host 1x, cid:logo@host 2x"><td background="cid:logo@host" style="background:url(cid:logo@host)">cid:unused</td><img src="cid:svg"><img src="cid:large">`, InlineParts: []stalwart.InlinePart{{CID: "logo@host", BlobID: "a", Type: "image/png", Size: 3}, {CID: "unused", BlobID: "unused", Type: "image/png"}, {CID: "svg", BlobID: "b", Type: "image/svg+xml"}, {CID: "large", BlobID: "c", Type: "image/jpeg", Size: inlineBudget + 1}}}
	calls := 0
	got := expandInlineImages(t.Context(), msg, func(ctx context.Context, blob string) (io.ReadCloser, error) {
		calls++
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 5*time.Second || blob != "a" {
			t.Fatal(deadline, blob)
		}
		return io.NopCloser(strings.NewReader("png")), nil
	})
	if calls != 1 || strings.Count(got, "data:image/png;base64,cG5n") != 6 || !strings.Contains(got, `src="cid:svg"`) || !strings.Contains(got, `src="cid:large"`) {
		t.Fatal(calls, got)
	}
}
func TestInlineAttemptAndByteLimits(t *testing.T) {
	for _, size := range []int{1, 1 << 20} {
		var msg stalwart.Message
		for i := range 26 {
			id := fmt.Sprint(i)
			msg.InlineParts = append(msg.InlineParts, stalwart.InlinePart{CID: id, BlobID: id, Type: "image/jpeg", Size: int64(size)})
			msg.HTML += `<img src="cid:` + id + `">`
		}
		calls := 0
		expandInlineImages(t.Context(), msg, func(context.Context, string) (io.ReadCloser, error) {
			calls++
			return io.NopCloser(strings.NewReader(strings.Repeat("x", size))), nil
		})
		if calls != min(20, inlineBudget/size) {
			t.Fatal(calls)
		}
	}
}
