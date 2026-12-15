package receive

import (
	"errors"
	"mcms/internal/receiveconfig"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"mcms/internal/auth"
	"mcms/internal/domain"
)

func (api *API) registerUsers(super chi.Router) {
	r := super.With(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if api.Auth == nil {
				fail(w, 503, "用户服务未初始化")
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	r.Get("/users", api.listUsers)
	r.Post("/users", api.createUser)
	r.Patch("/users/{id}", api.updateUser)
	r.Patch("/users/{id}/password", api.resetPassword)
	r.Post("/users/{id}/revoke-sessions", api.revokeUserSessions)
	r.Delete("/users/{id}", api.deleteUser)
}
func userError(w http.ResponseWriter, err error) {
	var dbErr *pgconn.PgError
	switch {
	case errors.Is(err, domain.ErrChanged):
		fail(w, 409, "邮箱身份已变更")
	case errors.Is(err, auth.ErrSelfAdmin), errors.Is(err, auth.ErrLastAdmin), errors.Is(err, auth.ErrInput), errors.Is(err, auth.ErrCredentials):
		fail(w, 400, err.Error())
	case errors.Is(err, pgx.ErrNoRows):
		fail(w, 404, "找不到用户")
	case errors.As(err, &dbErr) && dbErr.Code == "23505":
		fail(w, 409, "用户名已存在")
	default:
		fail(w, 503, "用户服务暂不可用")
	}
}
func (api *API) listUsers(w http.ResponseWriter, r *http.Request) {
	users, err := api.Auth.ListUsers(r.Context())
	if err != nil {
		userError(w, err)
		return
	}
	answer(w, 200, map[string]any{"users": users})
}
func (api *API) grantResolver(r *http.Request, grants []string) (auth.Resolver, error) {
	if len(grants) == 0 {
		return nil, nil
	}
	for _, addr := range grants {
		if err := api.verifyStaticAccount(r.Context(), strings.ToLower(strings.TrimSpace(addr))); err != nil {
			return nil, err
		}
	}
	records, err := api.mailboxRecords(r)
	return func(addr string) (string, bool) { return api.mailboxIdentity(addr, records) }, err
}
func (api *API) createUser(w http.ResponseWriter, r *http.Request) {
	var in auth.CreateUserInput
	if !readJSON(w, r, &in) {
		return
	}
	for _, u := range api.Config.Users {
		if strings.EqualFold(strings.TrimSpace(in.Username), u.Name) {
			userError(w, auth.ErrInput)
			return
		}
	}
	resolve, err := api.grantResolver(r, in.MailboxGrants)
	if err != nil {
		userError(w, err)
		return
	}
	u, err := api.Auth.CreateUser(r.Context(), in, resolve)
	if err != nil {
		userError(w, err)
		return
	}
	api.auditUser(r, u.ID, "user.create")
	answer(w, 201, map[string]any{"user": u})
}
func (api *API) updateUser(w http.ResponseWriter, r *http.Request) {
	var in auth.UpdateUserInput
	if !readJSON(w, r, &in) {
		return
	}
	var grants []string
	if in.MailboxGrants != nil {
		grants = *in.MailboxGrants
	}
	resolve, err := api.grantResolver(r, grants)
	if err != nil {
		userError(w, err)
		return
	}
	u, err := api.Auth.UpdateUser(r.Context(), routeParam(r, "id"), in, resolve, api.adminActor(r))
	if err != nil {
		userError(w, err)
		return
	}
	api.auditUser(r, u.ID, "user.update")
	answer(w, 200, map[string]any{"user": u})
}
func (api *API) auditUser(r *http.Request, id, action string) {
	api.audit(r, adminSession(r).user.Name, "admin", action, "user", id, action, "ok", nil)
}
func (api *API) userMutation(w http.ResponseWriter, r *http.Request, id, action string, err error) {
	if err != nil {
		userError(w, err)
		return
	}
	api.auditUser(r, id, action)
	answer(w, 200, map[string]bool{"ok": true})
}
func (api *API) resetPassword(w http.ResponseWriter, r *http.Request) {
	var in struct{ Password string }
	if !readJSON(w, r, &in) {
		return
	}
	id := routeParam(r, "id")
	api.userMutation(w, r, id, "user.password.reset", api.Auth.ResetUserPassword(r.Context(), id, in.Password))
}
func (api *API) revokeUserSessions(w http.ResponseWriter, r *http.Request) {
	id := routeParam(r, "id")
	_, err := api.Auth.RevokeUserSessions(r.Context(), id, "")
	api.userMutation(w, r, id, "user.sessions.revoke", err)
}
func (api *API) adminActor(r *http.Request) auth.AdminActor {
	return auth.AdminActor{ID: adminSession(r).identity.UserID, BootstrapAdmin: slices.ContainsFunc(api.Config.Users, func(u receiveconfig.User) bool { return u.Admin })}
}
func (api *API) deleteUser(w http.ResponseWriter, r *http.Request) {
	id := routeParam(r, "id")
	api.userMutation(w, r, id, "user.delete", api.Auth.DeleteUser(r.Context(), id, api.adminActor(r)))
}
func (api *API) databaseAccount(w http.ResponseWriter, r *http.Request) (auth.SessionRecord, bool) {
	s, ok := api.currentSession(r)
	if !ok {
		fail(w, 401, "请先登录")
		return auth.SessionRecord{}, false
	}
	if api.Auth == nil || s.identity.AuthSource != auth.DBUser {
		fail(w, 403, "需要平台用户账号")
		return auth.SessionRecord{}, false
	}
	return s.identity, true
}
func (api *API) accountPassword(w http.ResponseWriter, r *http.Request) {
	s, ok := api.databaseAccount(w, r)
	if !ok {
		return
	}
	var in struct{ CurrentPassword, NewPassword string }
	if !readJSON(w, r, &in) {
		return
	}
	if !api.admitAuth(w, r, s.Username) || !api.hashSlot(w) {
		return
	}
	defer func() { <-api.loginSlots }()
	token, err := api.Auth.ChangeOwnPassword(r.Context(), s.UserID, in.CurrentPassword, in.NewPassword, s.TokenHash)
	if err != nil {
		if errors.Is(err, auth.ErrCredentials) {
			api.authFailure(r, s.Username)
		}
		userError(w, err)
		return
	}
	api.cookie(w, token, sessionCookieSeconds)
	api.audit(r, s.Username, "user", "account.password.change", "user", s.UserID, "修改密码", "ok", nil)
	s.TokenHash = auth.TokenHash(token)
	answer(w, 200, map[string]any{"ok": true, "user": api.publicUser(sessionFromRecord(s))})
}
func (api *API) accountRevokeOthers(w http.ResponseWriter, r *http.Request) {
	s, ok := api.databaseAccount(w, r)
	if !ok {
		return
	}
	token, err := api.Auth.RevokeUserSessions(r.Context(), s.UserID, s.TokenHash)
	if err != nil {
		userError(w, err)
		return
	}
	api.cookie(w, token, sessionCookieSeconds)
	api.audit(r, s.Username, "user", "user.sessions.revoke", "user", s.UserID, "撤销其他会话", "ok", nil)
	s.TokenHash = auth.TokenHash(token)
	answer(w, 200, map[string]any{"ok": true, "user": api.publicUser(sessionFromRecord(s))})
}
