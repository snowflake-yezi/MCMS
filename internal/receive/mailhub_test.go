package receive

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"mcms/internal/integration"
	"mcms/internal/stalwart"
)

func TestMailHubRouteBoundary(test *testing.T) {
	for _, enabled := range []bool{false, true} {
		api := &API{MailHubCompat: enabled, Integrations: &integration.Store{}}
		router := chi.NewRouter()
		api.Register(router)
		for methodPath, target := range map[string]string{
			"POST": "/api/v1/mailboxes/direct",
			"GET":  "/api/v1/mailboxes/user%40example.test/messages",
		} {
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest(methodPath, target, nil))
			if !enabled {
				if recorder.Code != http.StatusNotFound {
					test.Fatalf("unexpected default route: %d", recorder.Code)
				}
				continue
			}
			var body struct {
				Code      int
				RequestID string `json:"request_id"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
				test.Fatal(err)
			}
			if recorder.Code != 401 || body.Code != 1003 || body.RequestID == "" || body.RequestID != recorder.Header().Get("X-Request-ID") {
				test.Fatalf("unexpected auth failure %d %+v", recorder.Code, body)
			}
		}
	}
}

func TestMailHubReadValidation(test *testing.T) {
	api := &API{}
	for _, params := range []string{"page=0", "size=101", "size=-1", "page=999999999999", "cursor=opaque", "q=" + strings.Repeat("a", 257)} {
		request := httptest.NewRequest("GET", "/api/v1/mailboxes/box@example.test/messages?"+params, nil)
		recorder := httptest.NewRecorder()
		api.mailHubList(recorder, request)
		if recorder.Code != 400 || !strings.Contains(recorder.Body.String(), "invalid page") {
			test.Fatalf("invalid pagination accepted: %s", params)
		}
	}
	for _, mode := range []string{"body", "raw", "attachment"} {
		recorder := httptest.NewRecorder()
		api.mailHubMessage(mode)(recorder, httptest.NewRequest("GET", "/", nil))
		if recorder.Code != 400 {
			test.Errorf("%s missing identifier: %d", mode, recorder.Code)
		}
	}
}

func TestMailHubSummaryAndStreaming(test *testing.T) {
	msg := stalwart.Message{ID: "stable-id", MessageID: []string{"header@example.test"}, Attachments: []stalwart.Attachment{{BlobID: "private", Name: "report"}}}
	item := mailHubSummary("box@example.test", msg)
	if item["message_id"] != "stable-id" || item["rfc_message_id"] != "<header@example.test>" || item["attachments_count"] != 1 {
		test.Fatal("incorrect message identifiers or attachment metadata")
	}
	recorder := httptest.NewRecorder()
	const raw = "Content-Type: text/plain\r\n\r\nraw\x00payload"
	mailHubEnvelope(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "message/rfc822")
		copyDownload(writer, strings.NewReader(raw))
	})).ServeHTTP(recorder, httptest.NewRequest("GET", "/", nil))
	if recorder.Body.String() != raw || recorder.Header().Get("Content-Type") != "message/rfc822" {
		test.Fatal("the adapter changed the raw stream")
	}
}
