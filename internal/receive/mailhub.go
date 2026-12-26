package receive

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"mcms/internal/inbox"
	"mcms/internal/stalwart"
)

func (api *API) registerMailHub(router chi.Router) {
	routes := router.With(mailHubEnvelope, api.authorizeOpen)
	routes.Post("/api/v1/mailboxes/direct", api.requireScope("mailboxes:write", api.mailHubCreate))
	routes.Get("/api/v1/mailboxes/{mailbox}/messages", api.requireScope("messages:read", api.mailHubList))
	routes.Get("/api/v1/emails/{id}/body", api.requireScope("messages:read", api.mailHubMessage("body")))
	routes.Get("/api/v1/emails/{id}/raw", api.requireScope("messages:read", api.mailHubMessage("raw")))
	routes.Get("/api/v1/emails/{id}/attachments/{index}", api.requireScope("messages:read", api.mailHubMessage("attachment")))
}

type mailHubWriter struct {
	http.ResponseWriter
	status  int
	payload bytes.Buffer
}

func (writer *mailHubWriter) WriteHeader(status int) {
	if status >= 400 || status == http.StatusCreated {
		writer.status = status
		return
	}
	writer.ResponseWriter.WriteHeader(status)
}

func (writer *mailHubWriter) Write(data []byte) (int, error) {
	if writer.status != 0 {
		return writer.payload.Write(data)
	}
	return writer.ResponseWriter.Write(data)
}

func mailHubEnvelope(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("X-Request-ID", rand.Text())
		capture := &mailHubWriter{ResponseWriter: writer}
		next.ServeHTTP(capture, request)
		if capture.status == 0 {
			return
		}
		var result struct {
			Error    string
			Mailbox  struct{ Address string }
			Password string
		}
		if err := json.Unmarshal(capture.payload.Bytes(), &result); err != nil {
			mailHubReply(writer, 500, 5001, "invalid response", nil)
			return
		}
		if capture.status != http.StatusCreated {
			code := map[int]int{400: 1002, 401: 1003, 403: 1005, 404: 2001, 409: 2002, 415: 1002, 429: 1006, 502: 3001, 503: 3001}[capture.status]
			if code == 0 {
				code = 5001
			}
			mailHubReply(writer, capture.status, code, result.Error, nil)
			return
		}
		local, domain, valid := strings.Cut(result.Mailbox.Address, "@")
		if !valid || local == "" || domain == "" {
			mailHubReply(writer, 500, 5001, "invalid mailbox response", nil)
			return
		}
		data := map[string]any{"email_address": result.Mailbox.Address, "local_part": local, "domain": domain, "sync_status": "synced"}
		if result.Password != "" {
			data["password"] = result.Password
		}
		mailHubReply(writer, 201, 0, "created", data)
	})
}

func mailHubReply(writer http.ResponseWriter, status, code int, message string, data any) {
	envelope := map[string]any{"code": code, "message": message, "request_id": writer.Header().Get("X-Request-ID")}
	if data != nil {
		envelope["data"] = data
	}
	answer(writer, status, envelope)
}

func (api *API) mailHubCreate(writer http.ResponseWriter, request *http.Request) {
	payload, err := io.ReadAll(http.MaxBytesReader(writer, request.Body, 1024))
	if err != nil {
		fail(writer, 400, "invalid request body")
		return
	}
	if len(bytes.TrimSpace(payload)) == 0 {
		request.Header.Set("Content-Type", "application/json")
		payload = []byte("{}")
	}
	request.Body = io.NopCloser(bytes.NewReader(payload))
	request.ContentLength = int64(len(payload))
	api.openCreateDirectMailbox(writer, request)
}

func (api *API) mailHubClient(writer http.ResponseWriter, request *http.Request, address string) *stalwart.Client {
	if strings.Count(address, "@") != 1 {
		fail(writer, 400, "mailbox is required")
		return nil
	}
	_, owners, _, ok, err := api.resolveOpenScope(request.Context(), api.openKey(request), "", address)
	if err != nil {
		directoryError(writer, err)
		return nil
	}
	if !ok || owners[address] == "" {
		fail(writer, 404, "mailbox not found")
		return nil
	}
	client := api.clientForUID(address, owners[address])
	if client == nil {
		fail(writer, 409, "mailbox changed")
		return nil
	}
	api.promoteMailboxes(address)
	return client
}

func mailHubAddresses(addresses []stalwart.Address) []string {
	result := make([]string, 0, len(addresses))
	for _, address := range addresses {
		if address.Email != "" {
			result = append(result, address.Email)
		}
	}
	return result
}

func mailHubSummary(address string, msg stalwart.Message) map[string]any {
	item := inbox.Summarize(address, msg)
	attachments := make([]map[string]any, 0, len(msg.Attachments))
	for index, att := range msg.Attachments {
		attachments = append(attachments, map[string]any{
			"index": index, "filename": att.Name, "content_type": att.Type, "size": att.Size,
		})
	}
	return map[string]any{
		"message_id": msg.ID, "rfc_message_id": item.MessageID, "mailbox": address,
		"from": item.From, "to": mailHubAddresses(msg.To), "cc": mailHubAddresses(msg.Cc),
		"received_at": msg.ReceivedAt, "subject": item.Subject, "text_preview": item.Snippet,
		"is_read": msg.Seen, "has_attachments": item.HasAttachments,
		"attachments_count": len(attachments), "attachments": attachments,
	}
}

func (api *API) mailHubList(writer http.ResponseWriter, request *http.Request) {
	address := strings.ToLower(strings.TrimSpace(routeParam(request, "mailbox")))
	params := request.URL.Query()
	page, size := 1, 20
	var err error
	if params.Has("page") {
		page, err = strconv.Atoi(params.Get("page"))
	}
	if err == nil && params.Has("size") {
		size, err = strconv.Atoi(params.Get("size"))
	}
	search := params.Get("q")
	if err != nil || page < 1 || size < 1 || size > 100 || page > 2147483647/size || params.Has("cursor") || !utf8.ValidString(search) || utf8.RuneCountInString(search) > 256 {
		fail(writer, 400, "invalid page, size or search")
		return
	}
	client := api.mailHubClient(writer, request, address)
	if client == nil {
		return
	}
	messages, total, err := client.InboxPage(request.Context(), (page-1)*size, size, search)
	if err != nil {
		fail(writer, 502, "unable to list inbox")
		return
	}
	items := make([]map[string]any, 0, len(messages))
	for _, msg := range messages {
		items = append(items, mailHubSummary(address, msg))
	}
	mailHubReply(writer, 200, 0, "success", map[string]any{
		"email_address": address, "page": page, "size": size, "total": total, "messages": items,
	})
}

func (api *API) mailHubMessage(mode string) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		address := strings.ToLower(strings.TrimSpace(request.URL.Query().Get("mailbox")))
		id := routeParam(request, "id")
		index := 0
		if mode == "attachment" {
			var err error
			index, err = strconv.Atoi(routeParam(request, "index"))
			if err != nil || index < 0 {
				fail(writer, 400, "invalid attachment index")
				return
			}
		}
		if id == "" || len(id) > 255 || strings.ContainsAny(id, "/\x00\r\n") {
			fail(writer, 400, "invalid message ID")
			return
		}
		client := api.mailHubClient(writer, request, address)
		if client == nil {
			return
		}
		messages, _, err := client.Get(request.Context(), []string{id})
		if err != nil {
			fail(writer, 502, "unable to read message")
			return
		}
		if len(messages) != 1 || messages[0].ID != id {
			fail(writer, 404, "message not found")
			return
		}
		msg := messages[0]
		if mode == "body" {
			data := mailHubSummary(address, msg)
			data["text_body"], data["html_body"], data["truncated"] = msg.Text, msg.HTML, msg.BodyTruncated
			mailHubReply(writer, 200, 0, "success", data)
			return
		}
		blob, name, media := msg.BlobID, "message.eml", "message/rfc822"
		if mode == "attachment" {
			if index >= len(msg.Attachments) {
				fail(writer, 404, "attachment not found")
				return
			}
			att := msg.Attachments[index]
			blob, name, media = att.BlobID, att.Name, "application/octet-stream"
		}
		if blob == "" {
			fail(writer, 404, "content not found")
			return
		}
		stream, err := client.Download(request.Context(), blob)
		if err != nil {
			fail(writer, 502, "unable to download content")
			return
		}
		defer stream.Close()
		writer.Header().Set("Content-Type", media)
		writer.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
		copyDownload(writer, stream)
	}
}
