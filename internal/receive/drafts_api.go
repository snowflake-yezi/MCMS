package receive

import (
	"errors"
	"mcms/internal/ops"
	"net/http"
	"slices"
	"strconv"
)

func (api *API) draftCount(w http.ResponseWriter, r *http.Request) { api.serveDrafts(w, r, true) }
func (api *API) drafts(w http.ResponseWriter, r *http.Request)     { api.serveDrafts(w, r, false) }
func (api *API) draftScope(w http.ResponseWriter, r *http.Request, active session, id, box, key string) (ops.DraftScope, bool) {
	s := api.sessionMailboxScope(active, false)
	if !api.persisted(s) {
		scope, ok := api.authorizedMailboxes(w, r)
		return ops.DraftScope{Owner: scope.draftOwner, Mailboxes: scope.owners, SenderDomains: scope.senderScope}, ok
	}
	ds := ops.DraftScope{Owner: api.principal(active), Mailboxes: map[string]string{}}
	ds.SenderDomains = active.senderDomains()
	if s.MailboxSessionCheck != nil {
		ds.CredVersion = &s.MailboxSessionCheck.CredVersion
	}
	if r.Method == http.MethodDelete && id == "" {
		ds.Directory = &s
		return ds, true
	}
	var ids []string
	var err error
	// Include the old sender when updating a draft or replaying a create key.
	if id != "" || key != "" || box == "" {
		ids, err = api.Ops.DraftMailboxes(r.Context(), ds.Owner, id, key)
		if err != nil {
			mailboxReadError(w, err)
			return ds, false
		}
	}
	if box != "" && !slices.Contains(ids, box) {
		ids = append(ids, box)
	}
	if len(ids) == 1 {
		b, found, e := api.Store.ResolveMailbox(r.Context(), s, ids[0])
		err = e
		if found {
			ds.Mailboxes[b.Address] = b.MailboxUID
		}
	} else {
		ds.Mailboxes, err = api.Store.ResolveOwners(r.Context(), s, ids)
	}
	if err != nil {
		mailboxReadError(w, err)
		return ds, false
	}
	return ds, true
}

type draftPayload struct {
	ops.Draft
	MailboxUID *string `json:"mailboxUid"`
}

func answerDraft(w http.ResponseWriter, ds ops.DraftScope, d ops.Draft) {
	uid := ds.Mailboxes[d.MailboxID]
	answer(w, 200, draftPayload{Draft: d, MailboxUID: &uid})
}

func (api *API) serveDrafts(w http.ResponseWriter, r *http.Request, countOnly bool) {
	active, ok := api.mailboxSession(w, r)
	if !ok || !api.requireOps(w) {
		return
	}
	ctx := r.Context()
	id := routeParam(r, "id")
	var form draftPayload
	var box, key string
	switch r.Method {
	case http.MethodGet:
		box = r.URL.Query().Get("mailbox")
	case http.MethodDelete:
		if id == "" {
			key = r.URL.Query().Get("createKey")
		}
	default:
		if !readLimitedJSON(w, r, &form, 16<<20) {
			return
		}
		box = form.MailboxID
		if id == "" {
			key = form.CreateKey
		}
	}
	ds, ok := api.draftScope(w, r, active, id, box, key)
	if !ok {
		return
	}
	var err error
	switch r.Method {
	case http.MethodGet:
		if box != "" && ds.Mailboxes[box] == "" {
			fail(w, 404, "找不到邮箱")
			return
		}
		if countOnly {
			var n int
			n, err = api.Ops.CountDrafts(ctx, ds, box)
			if err == nil {
				answer(w, 200, map[string]int{"count": n})
				return
			}
			break
		}
		if id != "" {
			var d ops.Draft
			d, err = api.Ops.GetDraft(ctx, ds, id)
			if err == nil {
				answerDraft(w, ds, d)
				return
			}
			break
		}
		var items []ops.DraftSummary
		items, err = api.Ops.ListDrafts(ctx, ds, box)
		if err == nil {
			answer(w, 200, map[string]any{"items": items, "total": len(items)})
			return
		}
	case http.MethodDelete:
		if id == "" {
			key := r.URL.Query().Get("createKey")
			if key == "" {
				fail(w, 400, "需要草稿创建标识")
				return
			}
			err = api.Ops.DeleteDraftByCreateKey(ctx, ds, key)
			if err == nil {
				answer(w, 200, map[string]bool{"ok": true})
				return
			}
			break
		}
		var revision int64
		if r.URL.Query().Has("revision") {
			revision, err = strconv.ParseInt(r.URL.Query().Get("revision"), 10, 64)
			if err != nil || revision < 1 {
				fail(w, 400, "revision 无效")
				return
			}
		}
		err = api.Ops.DeleteDraft(ctx, ds, id, revision)
		if err == nil {
			answer(w, 200, map[string]bool{"ok": true})
			return
		}
	default:
		if uid := ds.Mailboxes[box]; uid != "" && !checkSenderUID(w, form.MailboxUID, uid) {
			return
		}
		if id != "" && form.Revision < 1 {
			fail(w, 400, "需要草稿版本号")
			return
		}
		var d ops.Draft
		d, err = api.Ops.SaveDraft(ctx, ds, id, form.Draft)
		if err == nil {
			answerDraft(w, ds, d)
			return
		}
	}
	switch {
	case errors.Is(err, ops.ErrNotFound):
		fail(w, 404, "找不到草稿")
	case errors.Is(err, ops.ErrDraftLimit), errors.Is(err, ops.ErrDraftConflict), errors.Is(err, ops.ErrDraftCanceled):
		fail(w, 409, err.Error())
	case errors.Is(err, ops.ErrUnauthorizedSender):
		fail(w, 403, "不可使用该发件身份")
	default:
		fail(w, 500, "草稿操作失败")
	}
}
