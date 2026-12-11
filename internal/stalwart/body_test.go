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
	if clipped || formatted != `<p>您好，<strong>退款</strong> 已到账 &amp; 核对。</p><img src="https://example.invalid/image.png"><a href="https://example.invalid/" target="_blank" rel="noopener noreferrer">查看说明</a>` {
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

func TestNewsletterHTML(t *testing.T) {
	raw := `<head><style>@charset "utf-8"; @import "https://invalid"; @media (max-width:600px){.card{width:100%;behavior:url(bad);color:blue}}</style></head><body><style>.footer{color:gray}</style><table bgcolor="#eee" width="600" align="center"><tr><td colspan="2" style="color:red;position:fixed;z-index:expression(1)"><a href="https://example.com">Read</a><img src="https://example.com/logo.png"><img src="cid:logo" onerror="bad"><picture><source srcset="data:image/png;base64,YQ== 1x, javascript:bad 2x, //cdn.example/logo 600w"></picture><img src="data:image/svg+xml,bad"><a href="javascript:bad" onclick="bad">label</a><script>bad</script><iframe>bad</iframe></td></tr></table>`
	_, got := readHTML(raw, true)
	for _, want := range []string{`<style>@media`, `.card{width:100%;color:blue;}`, `<style>.footer{color:gray;}</style>`, `<table bgcolor="#eee" width="600" align="center">`, `<td colspan="2" style="color:red;position:static;">`, `<a href="https://example.com" target="_blank" rel="noopener noreferrer">Read</a>`, `<img src="https://example.com/logo.png">`, `<img src="cid:logo">`, `srcset="data:image/png;base64,YQ== 1x, //cdn.example/logo 600w"`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
	for _, bad := range []string{"onclick", "onerror", "javascript:", "svg+xml", "bad", "<iframe", "<script", "@import", "@charset", "fixed", "expression"} {
		if strings.Contains(got, bad) {
			t.Errorf("retained %q", bad)
		}
	}
	text, _ := readHTML(raw, false)
	if strings.TrimSpace(text) != "Readlabel" {
		t.Fatal(text)
	}
	if css := safeCSS(`p{content:"</StYle><x>";width:2px}`, false); strings.Contains(css, "<") || !strings.Contains(css, "width:2px") {
		t.Fatal(css)
	}
}

func TestNewsletterMediaAndBody(t *testing.T) {
	_, got := readHTML(`<style media="print">.hide{display:none}</style><style media="print;">.unsafe{display:none}</style><body class="mail-root" dir="rtl" bgcolor="#f4f4f5" style="color:#222" onload="bad"><p>Hello</p></body>`, true)
	for _, want := range []string{`<style media="print">.hide{display:none;}</style>`, `<div data-mcms-body="1"`, `class="mail-root"`, `dir="rtl"`, `bgcolor="#f4f4f5"`, `style="background-color:#f4f4f5;color:#222;"`, `<p>Hello</p></div>`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
	if strings.Contains(got, "onload") || strings.Contains(got, ".unsafe") {
		t.Fatal(got)
	}
}

func TestCSSCIDsAndSelectors(t *testing.T) {
	got := safeCSS(`.mail>td{background-image:url('cid:<logo@host>')}`, false)
	if !strings.Contains(got, `.mail>td{`) || !strings.Contains(got, `cid:logo@host`) {
		t.Fatal(got)
	}
}
