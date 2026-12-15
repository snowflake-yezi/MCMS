package receive

import (
	"context"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"mcms/internal/inbox"
	"mcms/internal/stalwart"
)

func copyDownload(w http.ResponseWriter, stream io.Reader) {
	if _, err := io.Copy(w, stream); err != nil {
		panic(http.ErrAbortHandler)
	}
}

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
	box, id := routeParam(r, "mailbox"), routeParam(r, "id")
	scope, ok := api.authorizedBox(w, r, box)
	if !ok {
		return
	}
	if !has(scope.ids, box) {
		fail(w, 404, "找不到邮件")
		return
	}
	uid := scope.owners[box]
	expected := r.URL.Query().Get("mailboxUid")
	var form messagePatch
	if r.Method == http.MethodPatch {
		if !readJSON(w, r, &form) {
			return
		}
		expected = form.MailboxUID
	}
	if expected != "" && expected != uid {
		fail(w, 409, "邮箱身份已变更")
		return
	}
	client := api.clientForUID(box, uid)
	if client == nil {
		fail(w, 409, "邮箱身份已变更")
		return
	}
	api.promoteMailboxes(box)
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
		api.updateMessage(w, r, client, box, id, form)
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
		copyDownload(w, stream)
		return
	}
	api.writeMessageDetail(w, r, client, box, uid, msg)
}

func (api *API) writeMessageDetail(w http.ResponseWriter, r *http.Request, client *stalwart.Client, box, uid string, msg stalwart.Message) {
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
	item := inbox.Summarize(box, msg)
	item.MailboxUID = uid
	if api.Store != nil {
		seq, err := api.Store.MessageSeq(r.Context(), box, uid, msg.ID)
		if err != nil {
			mailboxReadError(w, err)
			return
		}
		item.SyncSeq = seq
	}
	// Include current roles on direct links too (the message may be outside the list page).
	if len(msg.FolderIDs) > 0 {
		folderCtx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		folders, err := client.Folders(folderCtx)
		cancel()
		if err == nil {
			for _, folder := range folders {
				if folder.Role != "" && has(msg.FolderIDs, folder.ID) {
					item.FolderRoles = append(item.FolderRoles, folder.Role)
				}
			}
		}
	}
	msg.HTML = expandInlineImages(r.Context(), msg, client.Download)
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
	}{item, emails(msg.ReplyTo), emails(msg.To), emails(msg.Cc), mid, msg.InReplyTo, msg.References, msg.DeliveredTo, msg.Text, msg.HTML, msg.BodyTruncated, attachments})
}

type messagePatch struct {
	MailboxUID string `json:"mailboxUid,omitempty"`
	Unread     *bool  `json:"unread"`
	Starred    *bool  `json:"starred"`
	Folder     string `json:"folder"`
}

func (api *API) updateMessage(w http.ResponseWriter, r *http.Request, client *stalwart.Client, box, id string, form messagePatch) {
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
		answer(w, 503, map[string]any{"code": "index_refresh_pending", "applied": true, "error": "邮件已更新，索引正在同步"})
		return
	}
	answer(w, 200, map[string]bool{"ok": true})
}

type bulkItem struct {
	MailboxID  string `json:"mailboxId"`
	MailboxUID string `json:"mailboxUid"`
	ID         string `json:"id"`
}
type bulkResult struct {
	bulkItem
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

func (api *API) bulkMessages(w http.ResponseWriter, r *http.Request) {
	timeout := api.BulkTimeout
	if timeout <= 0 {
		timeout = 75 * time.Second
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	r = r.WithContext(ctx)
	active, ok := api.mailboxSession(w, r)
	if !ok {
		return
	}
	var f struct {
		Items  []bulkItem `json:"items"`
		Action string     `json:"action"`
	}
	if !readJSON(w, r, &f) {
		return
	}
	if len(f.Items) < 1 || len(f.Items) > 50 {
		fail(w, 400, "请选择 1 至 50 封邮件")
		return
	}
	var upd stalwart.Update
	folder := ""
	switch f.Action {
	case "mark_read", "mark_unread":
		seen := f.Action == "mark_read"
		upd.Seen = &seen
	case "star", "unstar":
		flag := f.Action == "star"
		upd.Flagged = &flag
	case "inbox", "archive", "trash":
		folder = f.Action
	default:
		fail(w, 400, "操作无效")
		return
	}
	// Check the whole batch before mutating its first message.
	ids := make([]string, 0, len(f.Items))
	for _, item := range f.Items {
		ids = append(ids, item.MailboxID)
	}
	owners, ok := api.batchOwners(w, r, active, false, ids)
	if !ok {
		return
	}
	for _, item := range f.Items {
		if owners[item.MailboxID] == "" || item.ID == "" {
			fail(w, 404, "找不到邮件")
			return
		}
		if item.MailboxUID == "" || item.MailboxUID != owners[item.MailboxID] || api.clientForUID(item.MailboxID, item.MailboxUID) == nil {
			fail(w, 409, "邮箱身份已变更")
			return
		}
	}
	if api.Store == nil {
		fail(w, 503, "索引尚未就绪")
		return
	}
	results := make([]bulkResult, 0, len(f.Items))
	applied, pending, failed, unattempted := 0, 0, 0, 0
	for i, item := range f.Items {
		if ctx.Err() != nil {
			for _, remaining := range f.Items[i:] {
				results = append(results, bulkResult{remaining, "unattempted", "请求已取消"})
				unattempted++
			}
			break
		}
		result := api.applyBulkItem(ctx, item, folder, upd)
		results = append(results, result)
		switch result.Status {
		case "applied":
			applied++
		case "applied_refresh_pending":
			pending++
		case "failed":
			failed++
		}
	}
	answer(w, 200, map[string]any{"ok": failed+unattempted == 0, "appliedCount": applied + pending, "refreshPendingCount": pending, "failedCount": failed, "unattemptedCount": unattempted, "results": results})
}
func (api *API) applyBulkItem(ctx context.Context, item bulkItem, folder string, upd stalwart.Update) bulkResult {
	client := api.clientForUID(item.MailboxID, item.MailboxUID)
	if client == nil {
		return bulkResult{item, "failed", "邮箱身份已变更"}
	}
	api.promoteMailboxes(item.MailboxID)
	if folder != "" {
		id, err := client.EnsureFolder(ctx, folder)
		if err != nil {
			return bulkResult{item, "failed", "无法获取文件夹"}
		}
		upd.FolderID = id
	}
	if err := client.Update(ctx, item.ID, upd); err != nil {
		return bulkResult{item, "failed", "邮件更新失败"}
	}
	if err := api.Store.Refresh(ctx, item.MailboxID, client, item.ID); err != nil {
		return bulkResult{item, "applied_refresh_pending", "索引正在同步"}
	}
	return bulkResult{item, "applied", ""}
}
