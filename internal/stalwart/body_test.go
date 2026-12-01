package stalwart

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestHTMLOnlyBody(t *testing.T) {
	const source = `<p onclick="void 0">您好，<strong>退款</strong> 已到账 &amp; 核对。</p>` +
		`<img src="https://example.invalid/image.png"><form><label>表单内容</label></form>` +
		`<script type="application/json">{"metadata":true}</script><a href="https://example.invalid/">查看说明</a>`
	message := email{HTMLBody: []part{{PartID: "html", Type: "text/html"}}}
	message.BodyValues = map[string]struct {
		Value       string
		IsTruncated bool
	}{"html": {Value: source}}
	text, clipped := message.body(message.HTMLBody, 2048, false)
	if clipped || text != "您好，退款 已到账 & 核对。\n查看说明" {
		t.Fatalf("plain body = %q, truncated = %v", text, clipped)
	}
	formatted, clipped := message.body(message.HTMLBody, 2048, true)
	if clipped || formatted != `<p>您好，<strong>退款</strong> 已到账 &amp; 核对。</p>查看说明` {
		t.Fatalf("formatted body = %q, truncated = %v", formatted, clipped)
	}
}

func TestBodyUTF8BudgetAcrossParts(t *testing.T) {
	message := email{TextBody: []part{{PartID: "a", Type: "text/plain"}, {PartID: "b", Type: "text/plain"}}}
	message.BodyValues = map[string]struct {
		Value       string
		IsTruncated bool
	}{"a": {Value: "邮件"}, "b": {Value: "📦已收件"}}
	const complete = "邮件\n📦已收件"
	for budget := 0; budget <= len(complete)+1; budget++ {
		want := complete[:min(budget, len(complete))]
		for !utf8.ValidString(want) {
			want = want[:len(want)-1]
		}
		got, clipped := message.body(message.TextBody, budget, false)
		if got != want || clipped != (budget < len(complete)) {
			t.Errorf("budget %d: got %q, truncated %v; want %q, truncated %v", budget, got, clipped, want, budget < len(complete))
		}
	}
	part := message.BodyValues["a"]
	part.IsTruncated = true
	message.BodyValues["a"] = part
	if got, clipped := message.body(message.TextBody, 128, false); !clipped || !strings.HasPrefix(got, "邮件") {
		t.Errorf("upstream clipping lost: got %q, truncated %v", got, clipped)
	}
}
