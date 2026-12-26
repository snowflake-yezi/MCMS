package receive

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"strings"

	"mcms/internal/domain"
	"mcms/internal/integration"
)

const noAllocatableDomain = "没有符合条件的可分配域名"

func (api *API) openCreateDirectMailbox(w http.ResponseWriter, r *http.Request) {
	audit := api.mutationAudit(w, r, "open.mailbox.create", "mailbox")
	w = audit.writer
	defer audit.finish()
	if api.Directory == nil {
		fail(w, 503, "目录服务未启用")
		return
	}
	var input map[string]string
	hash, ok := readOpenJSON(w, r, &input, 16<<10)
	if !ok {
		return
	}
	name, supplied := input["domain"]
	delete(input, "domain")
	if input == nil || len(input) != 0 {
		fail(w, 400, "请提交空对象或仅指定 domain")
		return
	}
	key := api.openKey(r)
	if supplied {
		var err error
		name, err = domain.Normalize(name)
		if err != nil {
			directoryError(w, err)
			return
		}
		if !key.AllowsDomain(name) {
			fail(w, 403, "此 API 密钥未授权在该域名下创建邮箱")
			return
		}
	}
	claim, ok := api.reserveOpenWithReplay(w, r, hash, func(res integration.IdempotencyReservation) {
		replayDirectMailbox(audit, key, res)
	})
	if !ok {
		return
	}
	entries, err := api.Directory.List(r.Context())
	if err != nil {
		status, msg := directoryFailure(err)
		claim.respond(w, r, status, map[string]string{"error": msg}, true)
		return
	}
	target, ok := selectDirectMailboxDomain(entries, key, name)
	if !ok {
		claim.respond(w, r, http.StatusConflict, map[string]string{"error": noAllocatableDomain}, true)
		return
	}
	api.createOpenMailbox(r, audit, claim, target, openMailboxCreateInput{
		direct:               true,
		LocalPart:            strings.ToLower(rand.Text()),
		AutoGeneratePassword: true,
	})
}

func selectDirectMailboxDomain(entries []domain.Entry, key integration.APIKey, name string) (domain.Entry, bool) {
	var best domain.Entry
	for _, item := range entries {
		if (name != "" && item.Name != name) || !item.Enabled || !item.AllocationEnabled || !key.AllowsDomain(item.Name) {
			continue
		}
		if best.ID == "" || item.MailboxCount < best.MailboxCount || (item.MailboxCount == best.MailboxCount && item.Name < best.Name) {
			best = item
		}
	}
	return best, best.ID != ""
}

func replayDirectMailbox(audit *mutationAudit, key integration.APIKey, res integration.IdempotencyReservation) {
	if res.Status == http.StatusCreated {
		var receipt struct {
			Password json.RawMessage `json:"password"`
			Mailbox  struct {
				Address string `json:"address"`
				Domain  string `json:"domain"`
			} `json:"mailbox"`
		}
		if err := json.Unmarshal(res.Body, &receipt); err != nil || receipt.Password != nil {
			fail(audit.writer, 409, "无法验证开箱回执")
			return
		}
		local, name, _ := strings.Cut(receipt.Mailbox.Address, "@")
		if local == "" || name == "" || name != receipt.Mailbox.Domain {
			fail(audit.writer, 409, "无法验证开箱回执")
			return
		}
		if !key.AllowsDomain(receipt.Mailbox.Domain) {
			fail(audit.writer, 403, "此 API 密钥未授权操作该域名")
			return
		}
		audit.id = receipt.Mailbox.Address
	}
	answer(audit.writer, res.Status, json.RawMessage(res.Body))
}
