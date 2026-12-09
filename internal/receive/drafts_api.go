package receive

import (
	"errors"
	"mcms/internal/ops"
	"net/http"
	"strconv"
)

func (api *API) draftCount(w http.ResponseWriter, r *http.Request) { api.serveDrafts(w, r, true) }
func (api *API) drafts(w http.ResponseWriter, r *http.Request)     { api.serveDrafts(w, r, false) }
func (api *API) serveDrafts(w http.ResponseWriter, r *http.Request, countOnly bool) {
	scope, ok := api.authorizedMailboxes(w, r)
	if !ok || !api.requireOps(w) {
		return
	}
	ds := ops.DraftScope{Owner: scope.draftOwner, Mailboxes: scope.owners, SenderDomains: scope.senderScope}
	ctx := r.Context()
	id := routeParam(r, "id")
	var err error
	switch r.Method {
	case http.MethodGet:
		box := r.URL.Query().Get("mailbox")
		if box != "" && !has(scope.ids, box) {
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
				answer(w, 200, d)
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
		var d ops.Draft
		if !readLimitedJSON(w, r, &d, 512<<10) {
			return
		}
		if id != "" && d.Revision < 1 {
			fail(w, 400, "需要草稿版本号")
			return
		}
		d, err = api.Ops.SaveDraft(ctx, ds, id, d)
		if err == nil {
			answer(w, 200, d)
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
