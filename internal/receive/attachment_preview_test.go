package receive

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"mcms/internal/auth"
	"mcms/internal/receiveconfig"
	"mcms/internal/stalwart"
)

const readerBox = "me@allowed.test"
const readerPath = "/api/v1/mailboxes/" + readerBox + "/messages/anchor"

func readerClient(t *testing.T, handler http.HandlerFunc) *stalwart.Client {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && !strings.HasPrefix(r.URL.Path, "/blob/") {
			fmt.Fprint(w, `{"apiUrl":"/api","downloadUrl":"/blob/{blobId}?account={accountId}","primaryAccounts":{"urn:ietf:params:jmap:mail":"acct"}}`)
			return
		}
		handler(w, r)
	}))
	old := http.DefaultTransport
	http.DefaultTransport = srv.Client().Transport
	t.Cleanup(func() { srv.Close(); http.DefaultTransport = old })
	client, err := stalwart.New(srv.URL, readerBox, "test")
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func readerRequests(t *testing.T, api *API) func(string, int) *httptest.ResponseRecorder {
	router := chi.NewRouter()
	api.Register(router)
	api.sessions[sha256.Sum256([]byte("reader"))] = session{identity: auth.SessionRecord{Role: auth.DomainAdmin, AuthSource: auth.DBUser, UserID: "user", DomainGrants: []string{"allowed.test"}}, user: receiveconfig.User{Name: "reader"}, expires: time.Now().Add(time.Hour)}
	return func(path string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("GET", path, nil)
		r.AddCookie(&http.Cookie{Name: "mcms_session", Value: "reader"})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s: got %d want %d: %.256s", path, w.Code, status, w.Body.Bytes())
		}
		return w
	}
}

func TestAttachmentPreviewWebPDimensions(t *testing.T) {
	chunk := func(kind, data string) string {
		b := binary.LittleEndian.AppendUint32([]byte(kind), uint32(len(data)))
		b = append(b, data...)
		if len(data)%2 != 0 {
			b = append(b, 0)
		}
		return string(b)
	}
	riff := func(chunks string) []byte {
		data := []byte("RIFF....WEBP" + chunks)
		binary.LittleEndian.PutUint32(data[4:], uint32(len(data)-8))
		return data
	}
	zeros := func(n int) string { return strings.Repeat("\x00", n) }
	canvas := chunk("VP8X", zeros(10))
	image := chunk("VP8L", "\x2f\x00\x00\x00\x00\x07\x10\x11\xfd\x0f\x44\x44\xff\x03")
	anim := chunk("VP8X", "\x02"+zeros(9)) + chunk("ANIM", zeros(6))
	frame := chunk("ANMF", zeros(16)+image)
	meta := chunk("XMP ", "x")
	for _, chunks := range []string{image, canvas + image, anim + frame + frame, chunk("VP8X", "\x04"+zeros(9)) + image + meta} {
		if w, h := webpDimensions(riff(chunks)); w != 1 || h != 1 {
			t.Errorf("%q: %dx%d", chunks, w, h)
		}
	}
	for name, data := range map[string][]byte{
		"no payload":                riff(canvas),
		"reserved flags":            riff(chunk("VP8X", "\x80"+zeros(9)) + image),
		"reserved bytes":            riff(chunk("VP8X", "\x00\x01"+zeros(8)) + image),
		"bad padding":               riff(canvas + image + meta[:9] + "!"),
		"missing padding":           riff(canvas + image + meta[:9]),
		"bad RIFF length":           append(riff(image), 0, 0),
		"oversized chunk":           riff(canvas + "VP8L\xff\xff\xff\xff"),
		"truncated image":           riff(canvas + image[:12]),
		"header only":               riff(canvas + chunk("VP8L", "\x2f"+zeros(4))),
		"truncated partition":       riff(canvas + chunk("VP8 ", "\x30\x01\x00\x9d\x01\x2a\x01\x00\x01\x00\x00")),
		"wrong canvas":              riff(chunk("VP8X", zeros(4)+"\x01"+zeros(5)) + image),
		"missing animation":         riff(anim),
		"still in animation":        riff(anim + image),
		"outside canvas":            riff(anim + frame + chunk("ANMF", "\x01"+zeros(15)+image)),
		"short frame":               riff(anim + chunk("ANMF", zeros(15))),
		"truncated subframe":        riff(anim + chunk("ANMF", zeros(16)+image[:12])),
		"wrong subframe dimensions": riff(anim + chunk("ANMF", zeros(16)+chunk("VP8L", "\x2f\x01"+zeros(8)))),
	} {
		w := httptest.NewRecorder()
		writeAttachmentPreview(w, bytes.NewReader(data))
		if w.Code != 415 {
			t.Errorf("%s: got %d", name, w.Code)
		}
	}
}

func TestAttachmentPreview(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 2, 1))
	var p, j, g bytes.Buffer
	if err := png.Encode(&p, img); err != nil {
		t.Fatal(err)
	}
	if err := jpeg.Encode(&j, img, nil); err != nil {
		t.Fatal(err)
	}
	if err := gif.Encode(&g, img, nil); err != nil {
		t.Fatal(err)
	}
	webp, err := base64.StdEncoding.DecodeString("UklGRiIAAABXRUJQVlA4IBYAAAAwAQCdASoBAAEADsD+JaQAA3AAAAAA")
	if err != nil {
		t.Fatal(err)
	}
	bomb := func(w, h uint16) []byte {
		b := bytes.Clone(g.Bytes())
		binary.LittleEndian.PutUint16(b[6:], w)
		binary.LittleEndian.PutUint16(b[8:], h)
		return b
	}
	blobs := map[string][]byte{"png": p.Bytes(), "jpeg": j.Bytes(), "gif": g.Bytes(), "webp": webp, "svg": []byte(`<svg onload="alert(1)"/>`), "html": []byte("<html>"), "pdf": []byte("%PDF-1.7"), "big": make([]byte, previewLimit+1), "wide": bomb(8193, 1), "bomb": bomb(6000, 6000), "broken": p.Bytes()[:12]}
	var parts []string
	for key := range blobs {
		parts = append(parts, fmt.Sprintf(`{"blobId":%q,"name":"image.png","type":"image/png","size":1}`, key))
	}
	parts = append(parts, `{"blobId":"declared","name":"large.png","size":10485761}`)
	client := readerClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			fmt.Fprintf(w, `{"methodResponses":[["Email/get",{"accountId":"acct","list":[{"id":"anchor","attachments":[%s]}]},"mcms"]]}`, strings.Join(parts, ","))
			return
		}
		data, ok := blobs[strings.TrimPrefix(r.URL.Path, "/blob/")]
		if !ok {
			t.Errorf("unexpected download: %s", r.URL.Path)
		}
		w.Write(data)
	})
	uid := "static:" + readerBox
	api := &API{Config: receiveconfig.Config{Mailboxes: []receiveconfig.Mailbox{{Address: readerBox}}}, Clients: map[string]clientEntry{readerBox: {uid: uid, client: client}}}
	get := readerRequests(t, api)
	path := readerPath + "/attachments/"
	get(path+"png/preview?mailboxUid=old", 409)
	get(strings.Replace(path, readerBox, "other@outside.test", 1)+"png/preview", 404)
	get(path+"unlisted/preview", 404)
	for _, key := range []string{"svg", "html", "pdf", "broken"} {
		get(path+key+"/preview", 415)
	}
	for _, key := range []string{"big", "declared", "wide", "bomb"} {
		get(path+key+"/preview", 413)
	}
	for _, key := range []string{"png", "jpeg", "gif", "webp"} {
		w := get(path+key+"/preview?mailboxUid="+uid, 200)
		if !bytes.Equal(w.Body.Bytes(), blobs[key]) {
			t.Fatal(key)
		}
		for header, want := range map[string]string{"Content-Type": "image/" + key, "Content-Security-Policy": "default-src 'none'; sandbox", "Cache-Control": "private, no-store", "X-Content-Type-Options": "nosniff", "Content-Disposition": "inline"} {
			if got := w.Header().Get(header); got != want {
				t.Errorf("%s %s = %s", key, header, got)
			}
		}
	}
}
