package ops

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"net/textproto"
	"path"
	"strings"
	"time"
	"unicode"

	"golang.org/x/net/html"
)

// mimeEntity writes to an in-memory buffer, including when nested in a multipart.
type mimeEntity struct {
	header textproto.MIMEHeader
	write  func(io.Writer) error
}

func encodedPart(mediaType string, data []byte) mimeEntity {
	h := textproto.MIMEHeader{}
	h.Set("Content-Type", mediaType)
	h.Set("Content-Transfer-Encoding", "base64")
	return mimeEntity{h, func(w io.Writer) error {
		var line [78]byte
		for len(data) > 0 {
			n := min(57, len(data))
			width := base64.StdEncoding.EncodedLen(n)
			base64.StdEncoding.Encode(line[:width], data[:n])
			line[width], line[width+1] = '\r', '\n'
			if _, err := w.Write(line[:width+2]); err != nil {
				return err
			}
			data = data[n:]
		}
		return nil
	}}
}
func multipartEntity(subtype string, children []mimeEntity) mimeEntity {
	boundary := randomID("mcms_", 16)
	h := textproto.MIMEHeader{}
	h.Set("Content-Type", mime.FormatMediaType("multipart/"+subtype, map[string]string{"boundary": boundary}))
	return mimeEntity{h, func(w io.Writer) error {
		mw := multipart.NewWriter(w)
		if err := mw.SetBoundary(boundary); err != nil {
			return err
		}
		for _, child := range children {
			part, err := mw.CreatePart(child.header)
			if err != nil {
				return err
			}
			if err = child.write(part); err != nil {
				return err
			}
		}
		return mw.Close()
	}}
}
func encodedFilename(name string) string {
	var s strings.Builder
	for _, b := range []byte(name) {
		if b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || strings.ContainsRune("-._~", rune(b)) {
			s.WriteByte(b)
		} else {
			fmt.Fprintf(&s, "%%%02X", b)
		}
	}
	return s.String()
}
func htmlPlainText(source string) string {
	z := html.NewTokenizer(strings.NewReader(source))
	var out strings.Builder
	skip := ""
	for {
		switch z.Next() {
		case html.ErrorToken:
			return strings.TrimSpace(out.String())
		case html.StartTagToken, html.EndTagToken:
			t := z.Token()
			if skip != "" {
				if t.Type == html.EndTagToken && t.Data == skip {
					skip = ""
				}
				continue
			}
			switch t.Data {
			case "script", "style", "head":
				if t.Type == html.StartTagToken {
					skip = t.Data
				}
			case "br", "p", "div", "li", "tr":
				out.WriteByte('\n')
			}
		case html.TextToken:
			if skip == "" {
				out.Write(z.Text())
			}
		}
	}
}

const maxRawSize = 15 << 20

type rawBodyWriter struct{ buf *bytes.Buffer }

func (w rawBodyWriter) Write(p []byte) (int, error) {
	if len(p) > maxRawSize-w.buf.Len() {
		return 0, invalidMail("邮件总大小不能超过 15 MiB")
	}
	return w.buf.Write(p)
}
func messageBody(in SendMailInput) (mimeEntity, []SentAttachmentMeta, error) {
	body := encodedPart("text/plain; charset=utf-8", []byte(in.Text))
	if in.HTML != "" {
		body = multipartEntity("alternative", []mimeEntity{body, encodedPart("text/html; charset=utf-8", []byte(in.HTML))})
	}
	metas := []SentAttachmentMeta{}
	parts := []mimeEntity{body}
	remaining := 10 << 20
	if len(in.Attachments) > 5 {
		return body, nil, invalidMail("附件不能超过 5 个")
	}
	for _, a := range in.Attachments {
		if strings.ContainsAny(a.Name+a.Type, "\r\n") {
			return body, nil, invalidMail("附件头含换行符")
		}
		name := path.Base(strings.ReplaceAll(a.Name, "\\", "/"))
		name = strings.TrimSpace(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return -1
			}
			return r
		}, name))
		if name == "" || name == "." || name == ".." || name == "/" || len(name) > 255 {
			return body, nil, invalidMail("附件名称无效")
		}
		mediaType := a.Type
		if mediaType == "" {
			mediaType = "application/octet-stream"
		}
		mediaType, _, err := mime.ParseMediaType(mediaType)
		if err != nil || !strings.Contains(mediaType, "/") || len(mediaType) > 255 {
			return body, nil, invalidMail("附件类型无效")
		}
		cleaned := strings.NewReplacer("\r", "", "\n", "").Replace(a.ContentBase64)
		decodedLen := base64.StdEncoding.DecodedLen(len(cleaned)) - min(2, len(cleaned)-len(strings.TrimRight(cleaned, "=")))
		if decodedLen > remaining || len(cleaned) > base64.StdEncoding.EncodedLen(remaining) {
			return body, nil, invalidMail("附件总大小不能超过 10 MiB")
		}
		data, err := base64.StdEncoding.DecodeString(cleaned)
		if err != nil {
			return body, nil, invalidMail("附件 Base64 内容无效")
		}
		remaining -= len(data)
		if remaining < 0 {
			return body, nil, invalidMail("附件总大小不能超过 10 MiB")
		}
		part := encodedPart(mediaType, data)
		part.header.Set("Content-Disposition", "attachment; filename*=UTF-8''"+encodedFilename(name))
		parts = append(parts, part)
		metas = append(metas, SentAttachmentMeta{Name: name, Type: mediaType, Size: int64(len(data))})
	}
	if len(parts) > 1 {
		body = multipartEntity("mixed", parts)
	}
	return body, metas, nil
}

// foldHeader folds at existing spaces only, preserving the unfolded value.
func foldHeader(b *bytes.Buffer, name, value string) error {
	col := len(name) + 2
	b.WriteString(name + ": ")
	for i, word := range strings.Split(value, " ") {
		if i > 0 {
			if col+1+len(word) > 78 {
				b.WriteString("\r\n")
				col = 0
			}
			b.WriteByte(' ')
			col++
		}
		if col+len(word) > 998 {
			return invalidMail("邮件头单行过长")
		}
		b.WriteString(word)
		col += len(word)
	}
	b.WriteString("\r\n")
	return nil
}
func BuildRawMessage(in SendMailInput, relay OutboundRelay) ([]byte, string, []SentAttachmentMeta, error) {
	if err := in.normalize(); err != nil {
		return nil, "", nil, err
	}
	return buildNormalizedMessage(in, relay)
}
func buildNormalizedMessage(in SendMailInput, relay OutboundRelay) ([]byte, string, []SentAttachmentMeta, error) {
	if len(in.Text)+len(in.HTML) > maxRawSize || len(in.Subject)+len(in.FromName)+len(in.References)+len(in.InReplyTo) > 64<<10 {
		return nil, "", nil, invalidMail("邮件正文或邮件头过大")
	}
	from := in.FromAddress
	reply := ""
	if relay.FromRewrite != "" {
		var err error
		from, err = NormalizeMailAddress(relay.FromRewrite)
		if err != nil {
			return nil, "", nil, err
		}
		if from != in.FromAddress {
			reply = in.FromAddress
		}
	}
	body, metas, err := messageBody(in)
	if err != nil {
		return nil, "", nil, err
	}
	_, domain, _ := strings.Cut(from, "@")
	id := "<" + randomID("", 16) + "@" + domain + ">"
	addr := mail.Address{Name: in.FromName, Address: from}
	fromHeader := addr.String()
	if strings.IndexFunc(in.FromName, func(r rune) bool { return r > 127 }) >= 0 {
		fromHeader = mime.QEncoding.Encode("utf-8", in.FromName) + " <" + from + ">"
	}
	var b bytes.Buffer
	for _, h := range [][2]string{{"Date", time.Now().UTC().Format(time.RFC1123Z)}, {"Message-ID", id}, {"From", fromHeader}, {"To", strings.Join(in.To, ", ")}, {"Cc", strings.Join(in.Cc, ", ")}, {"Reply-To", reply}, {"Subject", mime.QEncoding.Encode("utf-8", in.Subject)}, {"In-Reply-To", in.InReplyTo}, {"References", in.References}, {"MIME-Version", "1.0"}} {
		if h[1] != "" || h[0] == "Subject" {
			if err := foldHeader(&b, h[0], h[1]); err != nil {
				return nil, "", nil, err
			}
		}
	}
	for k, v := range body.header {
		fmt.Fprintf(&b, "%s: %s\r\n", k, v[0])
	}
	b.WriteString("\r\n")
	if err = body.write(rawBodyWriter{&b}); err != nil {
		return nil, "", nil, err
	}
	return b.Bytes(), id, metas, nil
}
