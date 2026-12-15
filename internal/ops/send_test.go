package ops

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/mail"
	"net/textproto"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func sampleMail() SendMailInput {
	return SendMailInput{FromAddress: "Sender <Owner@Example.org>", FromName: "支持团队", To: []string{"Client <TO@example.org>"}, Cc: []string{"cc@example.org"}, Bcc: []string{"private@example.org", "TO@example.org"}, Subject: "测试邮件", Text: strings.Repeat("正文", 70), HTML: "<p>正文</p>", InReplyTo: "<one@example.org>", References: "<root@example.org> <one@example.org>"}
}
func multipartReader(t *testing.T, body io.Reader, contentType, want string) *multipart.Reader {
	t.Helper()
	typ, p, err := mime.ParseMediaType(contentType)
	if err != nil || typ != want {
		t.Fatalf("Content-Type %q, want %s", contentType, want)
	}
	return multipart.NewReader(body, p["boundary"])
}
func nextPart(t *testing.T, r *multipart.Reader) *multipart.Part {
	t.Helper()
	p, err := r.NextRawPart()
	if err != nil {
		t.Fatal(err)
	}
	return p
}
func checkEncoded(t *testing.T, r io.Reader, want string) {
	t.Helper()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range bytes.Split(b, []byte("\r\n")) {
		if len(line) > 76 {
			t.Fatalf("base64 line has %d bytes", len(line))
		}
	}
	got, err := base64.StdEncoding.DecodeString(string(b))
	if err != nil || string(got) != want {
		t.Fatalf("base64 round trip: %q, %v", got, err)
	}
}
func TestBuildRawMessage(t *testing.T) {
	in := sampleMail()
	in.FromName = `张三, "Sales" (Team)`
	payload := strings.Repeat("\x00\xff", 90)
	in.Attachments = []SendAttachmentInput{{Name: `C:\upload\报告 &.pdf`, Type: "application/pdf", ContentBase64: base64.StdEncoding.EncodeToString([]byte(payload))}}
	raw, id, meta, err := BuildRawMessage(in, OutboundRelay{FromRewrite: "relay@example.net"})
	if err != nil {
		t.Fatal(err)
	}
	m, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	h := m.Header
	subject, err := new(mime.WordDecoder).DecodeHeader(h.Get("Subject"))
	if err != nil || subject != in.Subject {
		t.Fatal(subject, err)
	}
	from, err := mail.ParseAddress(h.Get("From"))
	if err != nil || from.Name != in.FromName || from.Address != "relay@example.net" {
		t.Fatal(from, err)
	}
	if _, err = h.Date(); err != nil {
		t.Fatal(err)
	}
	if id != h.Get("Message-ID") || !strings.HasSuffix(id, "@example.net>") || h.Get("Reply-To") != "owner@example.org" || h.Get("References") != in.References || h.Get("In-Reply-To") != in.InReplyTo || h.Get("To") != "TO@example.org" || h.Get("Cc") != "cc@example.org" || h.Get("MIME-Version") != "1.0" {
		t.Fatal(h)
	}
	if _, exists := h["Bcc"]; exists || bytes.Contains(raw, []byte("private@example.org")) {
		t.Fatal("Bcc leaked")
	}
	if !slices.Equal(meta, []SentAttachmentMeta{{"报告 &.pdf", "application/pdf", int64(len(payload))}}) {
		t.Fatal(meta)
	}
	mixed := multipartReader(t, m.Body, h.Get("Content-Type"), "multipart/mixed")
	body := nextPart(t, mixed)
	alt := multipartReader(t, body, body.Header.Get("Content-Type"), "multipart/alternative")
	for _, p := range []struct{ typ, value string }{{"text/plain", in.Text}, {"text/html", in.HTML}} {
		part := nextPart(t, alt)
		typ, params, err := mime.ParseMediaType(part.Header.Get("Content-Type"))
		if err != nil || typ != p.typ || params["charset"] != "utf-8" || part.Header.Get("Content-Transfer-Encoding") != "base64" {
			t.Fatal(part.Header)
		}
		checkEncoded(t, part, p.value)
	}
	if _, err = alt.NextPart(); err != io.EOF {
		t.Fatal(err)
	}
	file := nextPart(t, mixed)
	if file.FileName() != meta[0].Name || !strings.Contains(file.Header.Get("Content-Disposition"), "filename*=UTF-8''") {
		t.Fatal(file.Header)
	}
	checkEncoded(t, file, payload)
	if _, err = mixed.NextPart(); err != io.EOF {
		t.Fatal(err)
	}
	in.HTML = ""
	in.Attachments = nil
	raw, _, _, err = BuildRawMessage(in, OutboundRelay{})
	if err != nil {
		t.Fatal(err)
	}
	m, err = mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	checkEncoded(t, m.Body, in.Text)
}
func TestInvalidMail(t *testing.T) {
	const injected = "ok\r\nBcc: secret@example.org"
	for name, mutate := range map[string]func(*SendMailInput){
		"from": func(in *SendMailInput) { in.FromAddress = injected }, "name": func(in *SendMailInput) { in.FromName = injected }, "to": func(in *SendMailInput) { in.To = []string{injected} }, "cc": func(in *SendMailInput) { in.Cc = []string{injected} }, "bcc": func(in *SendMailInput) { in.Bcc = []string{injected} }, "subject": func(in *SendMailInput) { in.Subject = injected }, "reply": func(in *SendMailInput) { in.InReplyTo = injected }, "references": func(in *SendMailInput) { in.References = injected }, "filename": func(in *SendMailInput) { in.Attachments = []SendAttachmentInput{{Name: injected}} }, "type": func(in *SendMailInput) { in.Attachments = []SendAttachmentInput{{Name: "a", Type: injected}} }, "base64": func(in *SendMailInput) { in.Attachments = []SendAttachmentInput{{Name: "a", ContentBase64: "!?"}} }, "count": func(in *SendMailInput) { in.Attachments = make([]SendAttachmentInput, 6) }, "size": func(in *SendMailInput) {
			in.Attachments = []SendAttachmentInput{{Name: "a", ContentBase64: strings.Repeat("A", base64.StdEncoding.EncodedLen(10<<20))}}
		}, "emptyTo": func(in *SendMailInput) { in.To = nil; in.Cc = nil; in.Bcc = nil }, "invalidAddress": func(in *SendMailInput) { in.To = []string{"a"} }, "emptyMessage": func(in *SendMailInput) { in.Subject = " "; in.Text = ""; in.HTML = "" }, "tooManyRecipients": func(in *SendMailInput) {
			for i := 0; i < 50; i++ {
				in.To = append(in.To, fmt.Sprintf("%d@example.org", i))
			}
		}} {
		t.Run(name, func(t *testing.T) {
			in := sampleMail()
			mutate(&in)
			if _, _, _, err := BuildRawMessage(in, OutboundRelay{}); !errors.Is(err, ErrInvalidMail) {
				t.Fatalf("want validation failure, got %v", err)
			}
		})
	}
}

type smtpStep struct{ command, reply string }

func smtpScript(conn net.Conn, methods string, steps []smtpStep, raw []byte) error {
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(3 * time.Second))
	r := textproto.NewReader(bufio.NewReader(conn))
	fmt.Fprint(conn, "220 ready\r\n")
	line, err := r.ReadLine()
	if err != nil || !strings.HasPrefix(line, "EHLO ") {
		return fmt.Errorf("EHLO: %q, %v", line, err)
	}
	fmt.Fprintf(conn, "250-test\r\n250 AUTH %s\r\n", methods)
	for _, step := range steps {
		line, err = r.ReadLine()
		if err != nil || strings.TrimSpace(line) != step.command {
			return fmt.Errorf("got %q (%v), want %q", line, err, step.command)
		}
		fmt.Fprint(conn, step.reply+"\r\n")
		if step.command == "DATA" {
			b, err := r.ReadDotBytes()
			if err != nil || raw != nil && !bytes.Equal(b, bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))) {
				return fmt.Errorf("unexpected DATA (%v)", err)
			}
			fmt.Fprint(conn, "250 accepted\r\n")
		}
	}
	return nil
}
func TestDeliverSMTP(t *testing.T) {
	for _, method := range []string{"PLAIN", "LOGIN", "PLAIN LOGIN"} {
		t.Run(method, func(t *testing.T) {
			listener, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			relay := OutboundRelay{Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, Security: "plain", Username: "u", FromRewrite: "relay@example.net"}
			in := sampleMail()
			raw, _, _, err := BuildRawMessage(in, relay)
			if err != nil {
				t.Fatal(err)
			}
			plain := "AUTH PLAIN " + base64.StdEncoding.EncodeToString([]byte("\x00u\x00p"))
			steps := []smtpStep{{plain, "235 ok"}}
			if method != "PLAIN" {
				steps = []smtpStep{{"AUTH LOGIN", "334 VXNlcm5hbWU6"}, {"dQ==", "334 UGFzc3dvcmQ6"}, {"cA==", "235 ok"}}
			}
			steps = append(steps, smtpStep{"MAIL FROM:<relay@example.net>", "250 ok"})
			for _, addr := range []string{"TO@example.org", "cc@example.org", "private@example.org"} {
				steps = append(steps, smtpStep{"RCPT TO:<" + addr + ">", "250 ok"})
			}
			steps = append(steps, smtpStep{"DATA", "354 send"}, smtpStep{"QUIT", "221 bye"})
			done := make(chan error, 1)
			go func() {
				serve := func(script []smtpStep) error {
					conn, err := listener.Accept()
					if err != nil {
						return err
					}
					return smtpScript(conn, method, script, raw)
				}
				if method == "PLAIN LOGIN" {
					if err := serve([]smtpStep{{plain, "535 failed"}, {"*", "501 cancelled"}, {"QUIT", "221 bye"}}); err != nil {
						done <- err
						return
					}
				}
				done <- serve(steps)
			}()
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			_, err = DeliverSMTP(ctx, relay, "p", in, raw)
			listener.Close()
			mockErr := <-done
			if err != nil || mockErr != nil {
				t.Fatalf("delivery: %v; server: %v", err, mockErr)
			}
		})
	}
}

func TestPostDATAUnknown(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	done := make(chan error, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			done <- err
			return
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(4 * time.Second))
		r := textproto.NewReader(bufio.NewReader(conn))
		fmt.Fprint(conn, "220 fixture\r\n")
		for _, reply := range []string{"250 ok", "250 ok", "250 ok", "354 send"} {
			if _, err := r.ReadLine(); err != nil {
				done <- err
				return
			}
			fmt.Fprint(conn, reply+"\r\n")
		}
		_, err = r.ReadDotBytes()
		done <- err
	}()
	in := SendMailInput{FromAddress: "owner@example.org", To: []string{"First@EXAMPLE.com"}}
	report, err := DeliverSMTP(t.Context(), OutboundRelay{Host: "127.0.0.1", Security: "plain", Port: ln.Addr().(*net.TCPAddr).Port}, "", in, []byte("Subject: receipt\r\n\r\nbody\r\n"))
	if serverErr := <-done; serverErr != nil {
		t.Fatal(serverErr)
	}
	if err == nil || report.Status != "unknown" || report.Deliveries[0].Status != "unknown" {
		t.Fatal(report, err)
	}
}
func TestPartialAndFailedRecipients(t *testing.T) {
	in := SendMailInput{To: []string{"User@ONE.org", "user@one.org"}, Cc: []string{"cc@two.org"}, Bcc: []string{"bcc@three.org", "User@one.org"}}
	if err := normalizeRecipients(&in); err != nil {
		t.Fatal(err)
	}
	ds := planDelivery(OutboundRelay{Provider: "direct", Host: "direct-mx"}, in)
	if len(ds) != 3 || !slices.Equal(ds[0].Recipients, []string{"User@one.org", "user@one.org"}) {
		t.Fatal(ds)
	}
	ds[0].Status, ds[1].Status, ds[2].Status = "sent", "failed", "unknown"
	if overallStatus(ds) != "partial" {
		t.Fatal(ds)
	}
	ds[0].Status = "failed"
	if overallStatus(ds) != "unknown" {
		t.Fatal(ds)
	}
}
func TestHTMLFallbackAndRawLimit(t *testing.T) {
	in := sampleMail()
	in.Text = " "
	in.HTML = `<style>hidden</style><p>Final &amp; current</p><script>secret</script>`
	raw, _, _, err := BuildRawMessage(in, OutboundRelay{})
	if err != nil {
		t.Fatal(err)
	}
	m, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	alt := multipartReader(t, m.Body, m.Header.Get("Content-Type"), "multipart/alternative")
	checkEncoded(t, nextPart(t, alt), "Final & current")
	checkEncoded(t, nextPart(t, alt), in.HTML)
	in.HTML = ""
	in.Text = strings.Repeat("x", 12<<20)
	if _, _, _, err := BuildRawMessage(in, OutboundRelay{}); !errors.Is(err, ErrInvalidMail) {
		t.Fatal(err)
	}
}
func TestReceiptMigrations(t *testing.T) {
	for _, col := range []string{"deleted_at", "mailbox_uid", "deliveries"} {
		if !strings.Contains(opsSchema, "ALTER TABLE mcms_sent_message ADD COLUMN IF NOT EXISTS "+col) {
			t.Fatal(col)
		}
	}
}

func TestRecipientIDNA(t *testing.T) {
	in := SendMailInput{To: []string{"User@例子.测试"}}
	if err := normalizeRecipients(&in); err != nil {
		t.Fatal(err)
	}
	plan := planDelivery(OutboundRelay{Provider: "direct", Host: "direct-mx"}, in)
	if len(plan) != 1 || plan[0].Target != "xn--fsqu00a.xn--0zwm56d" || in.To[0] != "User@"+plan[0].Target {
		t.Fatal(plan)
	}
}
func TestDirectMXError(t *testing.T) {
	const addr = "mx.example.test:25"
	for _, tc := range []struct {
		err    error
		reason string
		hint   bool
	}{
		{&net.DNSError{IsTimeout: true, Err: "lookup timeout"}, "DNS", false},
		{context.Canceled, "取消", false},
		{syscall.ECONNREFUSED, "拒绝", true},
		{context.DeadlineExceeded, "超时", true},
		{errors.New("unknown"), "失败", false},
	} {
		msg := directMXError(addr, &net.OpError{Op: "dial", Net: "tcp", Err: tc.err})
		if !strings.Contains(msg, addr) || !strings.Contains(msg, tc.reason) || strings.Contains(msg, "出站限制") != tc.hint {
			t.Fatal(msg)
		}
	}
}

func TestSMTPProbes(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	done := make(chan error, 1)
	go func() {
		c, e := ln.Accept()
		if e == nil {
			e = smtpScript(c, "LOGIN", []smtpStep{{"AUTH LOGIN", "334 VXNlcm5hbWU6"}, {"dQ==", "334 UGFzc3dvcmQ6"}, {"cA==", "235 ok"}, {"NOOP", "250 ok"}, {"QUIT", "221 bye"}}, nil)
		}
		done <- e
	}()
	r := probeSMTP(t.Context(), OutboundRelay{Host: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port, Security: "plain", Username: "u"}, "p")
	if e := <-done; e != nil || !r.OK || r.Auth != "verified" {
		t.Fatal(r, e)
	}
	r = probeDirectMX(t.Context(), ln.Addr().String())
	if !r.OK || !strings.Contains(r.TLS, "not probed") {
		t.Fatal(r)
	}
}
