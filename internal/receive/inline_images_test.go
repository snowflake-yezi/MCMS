package receive

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"mcms/internal/stalwart"
)

func TestInlineReferences(t *testing.T) {
	msg := stalwart.Message{
		HTML: `<style>.a{background:url('CID:Logo%40host')}</style><img src="cid:&lt;logo@host&gt;"><source srcset="cid:logo@host 1x, cid:logo@host 2x"><td background="cid:logo@host" style="background:url(cid:logo@host)">cid:unused</td><img src="cid:svg"><img src="cid:large">`,
		InlineParts: []stalwart.InlinePart{
			{CID: "logo@host", BlobID: "a", Type: "image/png", Size: 8},
			{CID: "unused", BlobID: "unused", Type: "image/png"},
			{CID: "svg", BlobID: "b", Type: "image/svg+xml"},
			{CID: "large", BlobID: "c", Type: "image/jpeg", Size: 2*inlineBudget + 1},
		},
	}
	calls := 0
	got := expandInlineImages(t.Context(), msg, func(ctx context.Context, blob string) (io.ReadCloser, error) {
		calls++
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 5*time.Second || blob != "a" {
			t.Fatal(deadline, blob)
		}
		return io.NopCloser(strings.NewReader("\x89PNG\r\n\x1a\n")), nil
	})
	if calls != 1 || strings.Count(got, "data:image/png;base64,iVBORw0KGgo=") != 6 || !strings.Contains(got, `src="cid:svg"`) || !strings.Contains(got, `src="cid:large"`) {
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

func TestInlineQQScreenshot(t *testing.T) {
	const pngBase64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jRZkAAAAASUVORK5CYII="
	png, err := base64.StdEncoding.DecodeString(pngBase64)
	if err != nil {
		t.Fatal(err)
	}
	for _, typ := range []string{"application/octet-stream", "", " IMAGE/JPG; name=screenshot.jpg"} {
		msg := stalwart.Message{
			HTML:        `<img src="cid:0D9CC6E0@44F6D909.png">`,
			InlineParts: []stalwart.InlinePart{{CID: "0d9cc6e0@44f6d909.png", Type: typ, Size: 999}},
		}
		got := expandInlineImages(t.Context(), msg, func(context.Context, string) (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(png)), nil
		})
		if want := `<img src="data:image/png;base64,` + pngBase64 + `">`; got != want {
			t.Errorf("declared %q: got %q, want %q", typ, got, want)
		}
	}
}

func TestInlineRejectsForgedImage(t *testing.T) {
	for _, typ := range []string{"image/png", "application/octet-stream"} {
		msg := stalwart.Message{HTML: `<img src="cid:fake">`, InlineParts: []stalwart.InlinePart{{CID: "fake", Type: typ}}}
		got := expandInlineImages(t.Context(), msg, func(context.Context, string) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader(`<svg onload=alert(1)>`)), nil
		})
		if got != msg.HTML {
			t.Errorf("expanded forged %q: %s", typ, got)
		}
	}
}

func TestInlineOversizedDownload(t *testing.T) {
	msg := stalwart.Message{
		HTML: `<img src="cid:large"><img src="cid:next">`,
		InlineParts: []stalwart.InlinePart{
			{CID: "large", BlobID: "large", Type: "image/png", Size: 8},
			{CID: "next", BlobID: "next", Type: "image/png"},
		},
	}
	blob := make([]byte, inlineBudget+100)
	copy(blob, "\x89PNG\r\n\x1a\n")
	stream := bytes.NewReader(blob)
	got := expandInlineImages(t.Context(), msg, func(_ context.Context, id string) (io.ReadCloser, error) {
		if id != "large" {
			t.Fatalf("downloaded %q after exhausting budget", id)
		}
		return io.NopCloser(stream), nil
	})
	if got != msg.HTML {
		t.Fatal("expanded oversized image")
	}
	if read := len(blob) - stream.Len(); read != inlineBudget+1 {
		t.Errorf("read %d bytes, want %d", read, inlineBudget+1)
	}
}
