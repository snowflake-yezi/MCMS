package receive

import (
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"
	"mcms/internal/inbox"
	"mcms/internal/stalwart"
)

func routeParam(r *http.Request, name string) string {
	value := chi.URLParam(r, name)
	if r.URL.RawPath != "" {
		decoded, err := url.PathUnescape(value)
		if err != nil {
			return ""
		}
		return decoded
	}
	return value
}
func (api *API) message(w http.ResponseWriter, r *http.Request) {
	scope, ok := api.authorizedMailboxes(w, r)
	if !ok {
		return
	}
	box, id := routeParam(r, "mailbox"), routeParam(r, "id")
	if !has(scope.ids, box) {
		fail(w, 404, "找不到邮件")
		return
	}
	client := api.clientForUID(box, scope.owners[box])
	if client == nil {
		fail(w, 409, "邮箱身份已变更")
		return
	}
	messages, _, err := client.Get(r.Context(), []string{id})
	if err != nil {
		fail(w, 502, "暂时无法读取邮件")
		return
	}
	if len(messages) != 1 || messages[0].ID != id {
		fail(w, 404, "邮件已不存在")
		return
	}
	msg := messages[0]
	if r.Method == http.MethodPatch {
		api.updateMessage(w, r, client, box, id)
		return
	}
	part := routeParam(r, "part")
	if part != "" || strings.HasSuffix(r.URL.Path, "/raw") {
		blob, name := msg.BlobID, "message.eml"
		if part != "" {
			blob = ""
			for _, att := range msg.Attachments {
				if att.BlobID == part {
					blob, name = att.BlobID, att.Name
					break
				}
			}
		}
		if blob == "" {
			fail(w, 404, "找不到附件")
			return
		}
		stream, err := client.Download(r.Context(), blob)
		if err != nil {
			fail(w, 502, "暂时无法下载邮件内容")
			return
		}
		defer stream.Close()
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = io.Copy(w, stream)
		return
	}
	attachments := make([]map[string]any, 0, len(msg.Attachments))
	for _, att := range msg.Attachments {
		attachments = append(attachments, map[string]any{"id": att.BlobID, "name": att.Name, "type": att.Type, "size": att.Size})
	}
	emails := func(addresses []stalwart.Address) []string {
		result := []string{}
		for _, a := range addresses {
			if a.Email != "" {
				result = append(result, a.Email)
			}
		}
		return result
	}
	mid := ""
	if len(msg.MessageID) > 0 {
		mid = msg.MessageID[0]
	}
	answer(w, 200, struct {
		inbox.Item
		ReplyTo     []string         `json:"replyTo"`
		ToAddresses []string         `json:"toAddresses"`
		Cc          []string         `json:"cc"`
		MessageID   string           `json:"messageId"`
		InReplyTo   []string         `json:"inReplyTo"`
		References  []string         `json:"references"`
		DeliveredTo []string         `json:"deliveredTo"`
		Text        string           `json:"text"`
		HTML        string           `json:"html,omitempty"`
		Truncated   bool             `json:"truncated"`
		Attachments []map[string]any `json:"attachments"`
	}{inbox.Summarize(box, msg), emails(msg.ReplyTo), emails(msg.To), emails(msg.Cc), mid, msg.InReplyTo, msg.References, msg.DeliveredTo, msg.Text, msg.HTML, msg.BodyTruncated, attachments})
}
func (api *API) updateMessage(w http.ResponseWriter, r *http.Request, client *stalwart.Client, box, id string) {
	var form struct {
		Unread  *bool  `json:"unread"`
		Starred *bool  `json:"starred"`
		Folder  string `json:"folder"`
	}
	if !readJSON(w, r, &form) {
		return
	}
	update := stalwart.Update{Flagged: form.Starred}
	if form.Unread != nil {
		seen := !*form.Unread
		update.Seen = &seen
	}
	if form.Folder != "" {
		if !has([]string{"inbox", "trash", "archive", "junk"}, form.Folder) {
			fail(w, 400, "文件夹无效")
			return
		}
		folderID, err := client.EnsureFolder(r.Context(), form.Folder)
		if err != nil {
			fail(w, 502, "暂时无法获取文件夹")
			return
		}
		update.FolderID = folderID
	}
	if update.Seen == nil && update.Flagged == nil && update.FolderID == "" {
		fail(w, 400, "请选择操作")
		return
	}
	if err := client.Update(r.Context(), id, update); err != nil {
		fail(w, 502, "邮件更新失败")
		return
	}
	if err := api.Store.Refresh(r.Context(), box, client, id); err != nil {
		fail(w, 503, "邮件已更新，索引正在同步")
		return
	}
	answer(w, 200, map[string]bool{"ok": true})
}
