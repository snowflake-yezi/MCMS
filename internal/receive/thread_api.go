package receive

import (
	"net/http"
	"slices"
	"strings"

	"mcms/internal/inbox"
	"mcms/internal/stalwart"
)

type readerMessage struct {
	box, uid string
	scope    mailboxScope
	client   *stalwart.Client
	msg      stalwart.Message
}

func (api *API) readerMessage(w http.ResponseWriter, r *http.Request) (*readerMessage, bool) {
	box, id := routeParam(r, "mailbox"), routeParam(r, "id")
	scope, ok := api.authorizedBox(w, r, box)
	if !ok {
		return nil, false
	}
	uid := scope.owners[box]
	if !has(scope.ids, box) || id == "" {
		fail(w, 404, "找不到邮件")
		return nil, false
	}
	client := api.clientForUID(box, uid)
	if expected := r.URL.Query().Get("mailboxUid"); client == nil || expected != "" && expected != uid {
		fail(w, 409, "邮箱身份已变更")
		return nil, false
	}
	api.promoteMailboxes(box)
	messages, _, err := client.Get(r.Context(), []string{id})
	if err != nil {
		fail(w, 502, "暂时无法读取邮件")
		return nil, false
	}
	if len(messages) != 1 || messages[0].ID != id {
		fail(w, 404, "邮件已不存在")
		return nil, false
	}
	return &readerMessage{box, uid, scope, client, messages[0]}, true
}

type relatedResult struct {
	Items           []inbox.RelatedMessage `json:"items"`
	AnchorMessageID string                 `json:"anchorMessageId"`
	HasMore         bool                   `json:"hasMore"`
}

func (api *API) relatedMessages(w http.ResponseWriter, r *http.Request) {
	anchor, ok := api.readerMessage(w, r)
	if !ok {
		return
	}
	msg := anchor.msg
	result := relatedResult{Items: []inbox.RelatedMessage{}}
	// JMAP has already normalized these headers and removed invalid IDs.
	if len(msg.MessageID) == 0 {
		answer(w, 200, result)
		return
	}
	result.AnchorMessageID = msg.MessageID[0]
	ids := []string{result.AnchorMessageID}
	for _, group := range [][]string{msg.InReplyTo, msg.References} {
		for _, id := range group {
			if slices.Contains(ids, id) {
				continue
			}
			if len(ids) == 20 {
				result.HasMore = true
				break
			}
			ids = append(ids, id)
		}
	}
	if api.Store == nil {
		fail(w, 503, "索引尚未就绪")
		return
	}
	var credential *inbox.MailboxCredentialCheck
	if anchor.scope.directory != nil {
		credential = anchor.scope.directory.MailboxSessionCheck
	}
	incoming, moreIn, err := api.Store.Related(r.Context(), anchor.box, anchor.uid, msg.ID, ids, credential)
	if err != nil {
		mailboxReadError(w, err)
		return
	}
	result.Items = append(result.Items, incoming...)
	result.HasMore = result.HasMore || moreIn
	if api.Ops != nil {
		outgoing, moreOut, err := api.Ops.RelatedSent(r.Context(), anchor.scope.receipts(), anchor.box, anchor.uid, ids)
		if err != nil {
			sentError(w, err)
			return
		}
		result.Items = append(result.Items, outgoing...)
		result.HasMore = result.HasMore || moreOut || len(result.Items) > 30
		slices.SortStableFunc(result.Items, func(a, b inbox.RelatedMessage) int { return a.Timestamp.Compare(b.Timestamp) })
		result.Items = result.Items[:min(len(result.Items), 30)]
	}
	answer(w, 200, result)
}

func (api *API) recentRecipients(w http.ResponseWriter, r *http.Request) {
	params := r.URL.Query()
	box, q := params.Get("mailbox"), strings.TrimSpace(params.Get("q"))
	if box == "" || len(q) > 320 || strings.ContainsRune(q, 0) {
		fail(w, 400, "邮箱或关键词无效")
		return
	}
	scope, ok := api.sendScope(w, r, box)
	if !ok {
		return
	}
	uid := scope.owners[box]
	if !has(scope.ids, box) || uid == "" {
		fail(w, 404, "找不到邮箱")
		return
	}
	if expected, provided := params["mailboxUid"]; provided && (len(expected) != 1 || expected[0] != uid) {
		fail(w, 409, "邮箱身份已变更")
		return
	}
	if !api.requireOps(w) {
		return
	}
	items, err := api.Ops.RecentRecipients(r.Context(), scope.receipts(), box, uid, q)
	if err != nil {
		sentError(w, err)
		return
	}
	answer(w, 200, map[string]any{"items": items})
}
