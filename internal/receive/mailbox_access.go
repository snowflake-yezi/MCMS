package receive

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"mcms/internal/domain"
	"mcms/internal/domaincore"
)

func validMailboxUID(uid string) bool {
	return len(uid) == 36 && strings.HasPrefix(uid, "mbx_") && strings.Trim(uid[4:], "0123456789abcdef") == ""
}

func (api *API) adminMailboxAccess(w http.ResponseWriter, r *http.Request) {
	uids := r.URL.Query()["uid"]
	if len(uids) == 0 || len(uids) > 50 {
		fail(w, 400, "每次可查询 1 到 50 个邮箱")
		return
	}
	for _, uid := range uids {
		if !validMailboxUID(uid) {
			fail(w, 400, "邮箱身份无效")
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	access, err := api.Directory.MailboxAccesses(ctx, uids)
	if err != nil {
		fail(w, 502, "无法核实邮箱权限，请刷新后重试")
		return
	}
	answer(w, 200, map[string]any{"access": access})
}

func (api *API) adminSetMailboxAccess(w http.ResponseWriter, r *http.Request) {
	if !requireSessionKey(w, r, adminSession(r)) {
		return
	}
	address := strings.ToLower(strings.TrimSpace(routeParam(r, "address")))
	var input struct {
		UID     string `json:"mailboxUid"`
		Enabled *bool  `json:"enabled"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	if input.Enabled == nil || !validMailboxUID(input.UID) || len(address) > 320 || strings.Count(address, "@") != 1 || strings.ContainsAny(address, " \t\r\n\x00") {
		fail(w, 400, "请提供有效的邮箱身份和启用状态")
		return
	}
	if api.Auth == nil || api.Ops == nil {
		fail(w, 503, "邮箱会话或发信服务尚未初始化")
		return
	}
	action, summary := "mailbox.disable", "停用邮箱"
	if *input.Enabled {
		action, summary = "mailbox.enable", "启用邮箱"
	}
	status := "error"
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Second)
		defer cancel()
		api.audit(r.WithContext(ctx), "", "admin", action, "mailbox", address, summary, status, map[string]any{"mailboxUid": input.UID})
	}()
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	err := api.Directory.SetMailboxEnabled(ctx, address, input.UID, *input.Enabled)
	switch {
	case errors.Is(err, domain.ErrPartialMutation):
		status = "partial"
		fail(w, 502, "邮箱状态未确认，MCMS 登录和发信可能仍受限。请刷新核对后重试")
	case errors.Is(err, domaincore.ErrMailboxPolicy):
		fail(w, 409, "邮箱身份或权限不属于可切换的默认账号，请核实内核配置")
	case errors.Is(err, domain.ErrChanged), errors.Is(err, domaincore.ErrConflict):
		fail(w, 409, "邮箱身份或权限已变更，请刷新后重试")
	case err != nil:
		directoryError(w, err)
	default:
		status = "ok"
		answer(w, 200, map[string]any{"mailboxUid": input.UID, "enabled": *input.Enabled})
	}
}
