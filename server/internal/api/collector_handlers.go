package api

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ai-employee-platform/server/internal/auth"
	"github.com/ai-employee-platform/server/internal/authz"
	"github.com/ai-employee-platform/server/internal/collector"
	"github.com/ai-employee-platform/server/internal/mcpauth"
)

func (d Deps) collectorRoutes(mux *http.ServeMux) {
	authenticated := func(next authed) http.HandlerFunc {
		return d.requireExternalMCPSession(func(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
			if d.Collector == nil {
				writeErr(w, 503, "工作采集服务未启用")
				return
			}
			if perm := collectorPermission(r); perm != "" && !d.collectorAllowed(r, sess, perm) {
				writeErr(w, 403, "需要权限 "+perm)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
			next(w, r, sess)
		})
	}
	mux.HandleFunc("GET /api/auth/me/feishu", d.requireMCPSession(d.handleMyFeishuAccount))
	mux.HandleFunc("POST /api/auth/me/feishu/bind", d.requireMCPSession(d.handleMyFeishuAccount))
	mux.HandleFunc("DELETE /api/auth/me/feishu", d.requireMCPSession(d.handleMyFeishuAccount))
	mux.HandleFunc("GET /api/collector/sources", authenticated(d.handleCollectorSources))
	mux.HandleFunc("PUT /api/collector/sources/{id}", authenticated(d.handleCollectorSources))
	mux.HandleFunc("DELETE /api/collector/sources/{id}", authenticated(d.handleCollectorSources))
	mux.HandleFunc("GET /api/employees/{id}/collector-writes", authenticated(d.handleWritePolicy))
	mux.HandleFunc("PUT /api/employees/{id}/collector-writes", authenticated(d.handleWritePolicy))
	mux.HandleFunc("GET /api/employees/{id}/job-sender", authenticated(d.handleJobSender))
	mux.HandleFunc("PUT /api/employees/{id}/job-sender", authenticated(d.handleJobSender))
	mux.HandleFunc("GET /api/collector/pending-writes", authenticated(d.handlePendingWrites))
	mux.HandleFunc("POST /api/collector/pending-writes/{id}", authenticated(d.handlePendingWrites))
	mux.HandleFunc("GET /api/collector/profile", authenticated(d.handleCollectorProfile))
	mux.HandleFunc("PUT /api/collector/profile", authenticated(d.handleCollectorProfile))
	mux.HandleFunc("POST /api/collector/notifications/test", authenticated(d.handleCollectorTestNotification))
	mux.HandleFunc("PUT /api/collector/targets/{id}/app-read", authenticated(d.handleCollectorAppReadGrant))
	mux.HandleFunc("POST /api/collector/oauth/start", authenticated(d.handleCollectorOAuthStart))
	mux.HandleFunc("GET /api/collector/oauth/callback", d.handleCollectorOAuthCallback)
	mux.HandleFunc("GET /api/collector/records/{kind}", authenticated(d.handleCollectorRecords))
	mux.HandleFunc("PUT /api/collector/targets/{id}", authenticated(d.handleCollectorSaveTarget))
	mux.HandleFunc("POST /api/collector/targets", authenticated(d.handleCollectorSaveTarget))
	mux.HandleFunc("PUT /api/collector/rules/{id}", authenticated(d.handleCollectorSaveRule))
	mux.HandleFunc("POST /api/collector/rules", authenticated(d.handleCollectorSaveRule))
	mux.HandleFunc("DELETE /api/collector/records/{kind}/{id}", authenticated(d.handleCollectorDelete))
	mux.HandleFunc("POST /api/collector/preview", authenticated(d.handleCollectorPreview))
	mux.HandleFunc("POST /api/collector/targets/{id}/scan", authenticated(d.handleCollectorScan))
	mux.HandleFunc("POST /api/collector/discover", authenticated(d.handleCollectorDiscover))
	mux.HandleFunc("POST /api/collector/rules/preview", authenticated(d.handleCollectorRulePreview))
	mux.HandleFunc("GET /api/collector/items", authenticated(d.handleCollectorItems))
	mux.HandleFunc("POST /api/collector/deliveries/{id}/retry", authenticated(d.handleCollectorRetry))
	mux.HandleFunc("POST /api/collector/import", authenticated(d.handleCollectorImport))
	webhookWriter := func(next authed) http.HandlerFunc {
		return authenticated(func(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
			if !d.canWriteCollector(r, sess) {
				writeErr(w, 403, "需要个人工作采集 MCP 的写权限")
				return
			}
			next(w, r, sess)
		})
	}
	mux.HandleFunc("GET /api/collector/webhooks", authenticated(d.handleWebhookCatalog))
	mux.HandleFunc("PUT /api/collector/webhooks/{provider}", webhookWriter(d.handleWebhookUpdate))
	mux.HandleFunc("POST /api/collector/webhooks/{provider}", d.handleCollectorPush)
	mux.HandleFunc("GET /api/collector/webhooks/jira/bindings", webhookWriter(d.handleJiraBindings))
	mux.HandleFunc("GET /api/collector/jira-route", webhookWriter(d.handleJiraRoute))
	mux.HandleFunc("PUT /api/collector/jira-route", webhookWriter(d.handleJiraRoute))
	mux.HandleFunc("POST /api/collector/webhooks/{owner}/{target}", d.handleCollectorWebhook)
}
func (d Deps) collectorOwner(w http.ResponseWriter, r *http.Request, sess *auth.Session, write bool) string {
	owner := r.URL.Query().Get("owner_id")
	if owner == "" || owner == sess.UserID {
		return sess.UserID
	}
	permission := collectorPermission(r)
	if permission == "" || !d.scopeAll(r, sess, permission) {
		writeErr(w, 403, "无权管理其他用户的采集配置")
		return ""
	}
	u, err := d.Auth.Users().FindByID(r.Context(), owner)
	if err != nil || u == nil {
		writeErr(w, 404, "用户不存在")
		return ""
	}
	return owner
}
func collectorError(w http.ResponseWriter, err error) {
	status := 400
	if errors.Is(err, collector.ErrWebhookUnavailable) {
		status = 503
	}
	if errors.Is(err, collector.ErrEmployeeWrite) || errors.Is(err, collector.ErrSourceCreate) {
		status = 403
	}
	if errors.Is(err, collector.ErrNotFound) {
		status = 404
	}
	if errors.Is(err, collector.ErrBusy) || errors.Is(err, collector.ErrWebhookConflict) {
		status = 409
	}
	writeErr(w, status, err.Error())
}
func decodeCollector(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if dec.Decode(v) != nil {
		writeErr(w, 400, "配置格式无效，请检查字段")
		return false
	}
	return true
}
func (d Deps) handleCollectorProfile(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	// Personal OAuth secrets can only be changed by the credential owner.
	if r.Method == "PUT" {
		var in collector.ProfileInput
		if !decodeCollector(w, r, &in) {
			return
		}
		if err := d.Collector.UpdateProfile(r.Context(), sess.UserID, in); err != nil {
			collectorError(w, err)
			return
		}
		d.auditUser(r, sess, "collector.profile.update", nil)
	}
	out, err := d.Collector.ProfileStatus(r.Context(), sess.UserID)
	if err != nil {
		collectorError(w, err)
		return
	}
	endpoint, _ := d.collectorCallbackURL(r)
	u, _ := url.Parse(endpoint)
	if u != nil {
		u.Path = "/api/collector/oauth/callback"
		u.RawQuery = ""
		u.Fragment = ""
		out["redirect_uri"] = u.String()
		if route, e := d.Collector.JiraRoute(r.Context(), sess.UserID); e == nil {
			out["jira_route"] = route
		}
	}
	writeJSON(w, 200, out)
}

func (d Deps) handleCollectorTestNotification(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	// This personal action cannot borrow another user's identity or destination.
	if owner := r.URL.Query().Get("owner_id"); owner != "" && owner != sess.UserID {
		writeErr(w, http.StatusForbidden, "只能测试本人的通知配置")
		return
	}
	if r.ContentLength != 0 {
		var in struct{}
		if !decodeCollector(w, r, &in) {
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	result, err := d.Collector.TestNotification(ctx, sess.UserID)
	if err != nil {
		collectorError(w, err)
		return
	}
	d.auditUser(r, sess, "collector.notification.test", map[string]string{"channel": result.Channel})
	writeJSON(w, http.StatusOK, result)
}
func (d Deps) collectorCallbackURL(r *http.Request) (string, error) {
	// OAuth redirects must share the browser's cookie origin. A separately
	// hosted public MCP endpoint is not necessarily the management site.
	if d.Config != nil && d.Config.PublicServerURL != "" {
		return strings.TrimRight(d.Config.PublicServerURL, "/") + "/api/collector/oauth/callback", nil
	}
	copyDeps := d
	copyDeps.Config = nil
	endpoint, err := copyDeps.externalMCPURL(r)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	u.Path, u.RawQuery, u.Fragment = "/api/collector/oauth/callback", "", ""
	return u.String(), nil
}
func (d Deps) handleMyFeishuAccount(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.Collector == nil {
		writeErr(w, http.StatusServiceUnavailable, "飞书账号服务未启用")
		return
	}
	if r.URL.Query().Has("owner_id") || r.ContentLength != 0 {
		writeErr(w, http.StatusBadRequest, "只能通过飞书授权管理本人账号，无需提交身份信息")
		return
	}
	switch r.Method {
	case http.MethodPost:
		d.startFeishuOAuth(w, r, sess, true)
		return
	case http.MethodDelete:
		if err := d.Collector.UnbindFeishuAccount(r.Context(), sess.UserID); err != nil {
			collectorError(w, err)
			return
		}
		d.auditUser(r, sess, "feishu.account.delete", nil)
	}
	status, err := d.Collector.FeishuAccountStatus(r.Context(), sess.UserID)
	if err != nil {
		collectorError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (d Deps) handleCollectorOAuthStart(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	d.startFeishuOAuth(w, r, sess, false)
}

func (d Deps) startFeishuOAuth(w http.ResponseWriter, r *http.Request, sess *auth.Session, accountOnly bool) {
	endpoint, err := d.collectorCallbackURL(r)
	if err != nil {
		collectorError(w, err)
		return
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		collectorError(w, err)
		return
	}
	u.Path = "/api/collector/oauth/callback"
	u.RawQuery = ""
	u.Fragment = ""
	if origin := r.Header.Get("Origin"); origin != "" && strings.TrimRight(origin, "/") != u.Scheme+"://"+u.Host {
		writeErr(w, 400, "请从 "+u.Scheme+"://"+u.Host+" 登录平台后连接飞书，以确保授权回调与当前浏览器会话一致")
		return
	}
	nonce := make([]byte, 32)
	if _, err = rand.Read(nonce); err != nil {
		writeErr(w, 500, "生成授权会话失败")
		return
	}
	browser := base64.RawURLEncoding.EncodeToString(nonce)
	begin := d.Collector.BeginOAuth
	if accountOnly {
		begin = d.Collector.BeginAccountBinding
	}
	authorize, err := begin(r.Context(), sess.UserID, u.String(), browser)
	if err != nil {
		collectorError(w, err)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: "aie_collector_oauth", Value: browser, Path: "/api/collector/oauth", HttpOnly: true, Secure: cookieSecure(r, d.Config), SameSite: http.SameSiteLaxMode, MaxAge: 600})
	writeJSON(w, 200, map[string]string{"authorize_url": authorize, "redirect_uri": u.String()})
}
func (d Deps) handleCollectorOAuthCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if d.Collector == nil {
		writeErr(w, 503, "工作采集服务未启用")
		return
	}
	cookie, err := r.Cookie("aie_collector_oauth")
	if err != nil {
		writeErr(w, 400, "授权浏览器会话已过期，请回个人设置重新发起")
		return
	}
	accountOnly := strings.HasPrefix(r.URL.Query().Get("state"), "account.")
	if r.URL.Query().Get("error") != "" {
		if accountOnly {
			http.Redirect(w, r, "/profile?account=cancelled#feishu-account", http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, "/profile?feishu=cancelled", http.StatusSeeOther)
		return
	}
	code, state := r.URL.Query().Get("code"), r.URL.Query().Get("state")
	if code == "" || state == "" {
		writeErr(w, 400, "缺少授权回调参数")
		return
	}
	owner, err := d.Collector.CompleteOAuth(r.Context(), state, code, cookie.Value)
	if err != nil {
		collectorError(w, err)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: "aie_collector_oauth", Value: "", Path: "/api/collector/oauth", HttpOnly: true, Secure: cookieSecure(r, d.Config), SameSite: http.SameSiteLaxMode, MaxAge: -1})
	if accountOnly {
		d.auditUser(r, &auth.Session{UserID: owner}, "feishu.account.bind", nil)
		http.Redirect(w, r, "/profile?account=bound#feishu-account", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/profile?feishu=authorized", http.StatusSeeOther)
}
func (d Deps) handleCollectorRecords(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	owner := d.collectorOwner(w, r, sess, false)
	if owner == "" {
		return
	}
	rows, err := d.Collector.Recent(r.Context(), owner, r.PathValue("kind"))
	if err != nil {
		collectorError(w, err)
		return
	}
	// Bounded view; scanning and aggregation use the full persisted data.
	items := []json.RawMessage{}
	for _, row := range rows[:min(500, len(rows))] {
		items = append(items, row.Body)
	}
	writeJSON(w, 200, map[string]any{"items": items, "total": len(rows)})
}
func (d Deps) handleCollectorSaveTarget(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	owner := d.collectorOwner(w, r, sess, true)
	if owner == "" {
		return
	}
	var t collector.Target
	if !decodeCollector(w, r, &t) {
		return
	}
	if id := r.PathValue("id"); id != "" {
		t.ID = id
	}
	ctx := collector.WithSourceCreation(r.Context(), d.collectorAllowed(r, sess, "collector.source.create"))
	result, err := d.Collector.SaveTarget(ctx, owner, t)
	if err != nil {
		collectorError(w, err)
		return
	}
	d.auditUser(r, sess, "collector.target.save", map[string]string{"owner_id": owner, "target_id": result.ID})
	writeJSON(w, 200, result)
}
func (d Deps) handleCollectorSaveRule(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	owner := d.collectorOwner(w, r, sess, true)
	if owner == "" {
		return
	}
	var rule collector.Rule
	if !decodeCollector(w, r, &rule) {
		return
	}
	if id := r.PathValue("id"); id != "" {
		rule.ID = id
	}
	result, err := d.Collector.SaveRule(r.Context(), owner, rule)
	if err != nil {
		collectorError(w, err)
		return
	}
	d.auditUser(r, sess, "collector.rule.save", map[string]string{"owner_id": owner, "rule_id": result.ID})
	writeJSON(w, 200, result)
}
func (d Deps) handleCollectorDelete(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	owner := d.collectorOwner(w, r, sess, true)
	if owner == "" {
		return
	}
	if err := d.Collector.Delete(r.Context(), owner, r.PathValue("kind"), r.PathValue("id")); err != nil {
		collectorError(w, err)
		return
	}
	d.auditUser(r, sess, "collector.config.delete", map[string]string{"owner_id": owner, "id": r.PathValue("id")})
	w.WriteHeader(204)
}
func (d Deps) handleCollectorPreview(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	owner := d.collectorOwner(w, r, sess, false)
	if owner == "" {
		return
	}
	var t collector.Target
	if !decodeCollector(w, r, &t) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	run, err := d.Collector.Scan(ctx, owner, t.ID, true, &t)
	if err != nil {
		collectorError(w, err)
		return
	}
	writeJSON(w, 200, run)
}
func (d Deps) handleCollectorScan(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	owner := d.collectorOwner(w, r, sess, true)
	if owner == "" {
		return
	}
	run, err := d.Collector.RequestScan(r.Context(), owner, r.PathValue("id"))
	if err != nil {
		collectorError(w, err)
		return
	}
	d.auditUser(r, sess, "collector.scan", map[string]string{"owner_id": owner, "target_id": run.TargetID})
	writeJSON(w, http.StatusAccepted, run)
}
func (d Deps) handleCollectorDiscover(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	owner := d.collectorOwner(w, r, sess, false)
	if owner == "" {
		return
	}
	var t collector.Target
	if !decodeCollector(w, r, &t) {
		return
	}
	t.OwnerID = owner
	result, err := d.Collector.Discover(r.Context(), t)
	if err != nil {
		collectorError(w, err)
		return
	}
	writeJSON(w, 200, result)
}
func (d Deps) handleCollectorRulePreview(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	owner := d.collectorOwner(w, r, sess, false)
	if owner == "" {
		return
	}
	var rule collector.Rule
	if !decodeCollector(w, r, &rule) {
		return
	}
	out, err := d.Collector.PreviewRule(r.Context(), owner, rule)
	if err != nil {
		collectorError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": out})
}
func (d Deps) handleCollectorItems(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	owner := d.collectorOwner(w, r, sess, false)
	if owner == "" {
		return
	}
	items, err := d.Collector.Items(r.Context(), owner)
	if err != nil {
		collectorError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items})
}
func (d Deps) handleCollectorRetry(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	owner := d.collectorOwner(w, r, sess, true)
	if owner == "" {
		return
	}
	if err := d.Collector.RetryDelivery(r.Context(), owner, r.PathValue("id")); err != nil {
		collectorError(w, err)
		return
	}
	w.WriteHeader(204)
}
func (d Deps) handleCollectorImport(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	var in struct {
		Kind    string `json:"kind"`
		Content string `json:"content"`
		Apply   bool   `json:"apply"`
	}
	if !decodeCollector(w, r, &in) {
		return
	}
	perm := "collector.subscription.manage"
	if in.Kind == "rules" {
		perm = "collector.rule.manage"
	}
	if !d.collectorAllowed(r, sess, perm) || (in.Kind == "sheets" || in.Kind == "wiki") && !d.collectorAllowed(r, sess, "collector.source.create") {
		writeErr(w, 403, "无权导入此类采集配置")
		return
	}
	result, err := d.Collector.Import(r.Context(), sess.UserID, in.Kind, in.Content, in.Apply)
	if err != nil {
		collectorError(w, err)
		return
	}
	writeJSON(w, 200, result)
}
func (d Deps) handleCollectorWebhook(w http.ResponseWriter, r *http.Request) {
	if d.Collector == nil {
		writeErr(w, 503, "服务不可用")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	if err := d.Collector.Webhook(r.Context(), r.PathValue("owner"), r.PathValue("target"), r.Header, r.Body); err != nil {
		if strings.Contains(err.Error(), "签名") {
			writeErr(w, 401, "签名校验失败")
		} else {
			collectorError(w, err)
		}
		return
	}
	w.WriteHeader(202)
}

func (d Deps) handleCollectorAppReadGrant(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if !d.scopeAll(r, sess, "collector.grant") {
		writeErr(w, 403, "需要采集 App 读取授权权限（collector.grant，全部资源）")
		return
	}
	owner := d.collectorOwner(w, r, sess, true)
	if owner == "" {
		return
	}
	var in struct {
		Enabled bool `json:"enabled"`
	}
	if !decodeCollector(w, r, &in) {
		return
	}
	if err := d.Collector.SetAppReadGrant(r.Context(), owner, r.PathValue("id"), sess.UserID, in.Enabled); err != nil {
		collectorError(w, err)
		return
	}
	d.auditUser(r, sess, "collector.app_read.grant", map[string]string{"owner_id": owner, "target_id": r.PathValue("id")})
	writeJSON(w, 200, map[string]bool{"enabled": in.Enabled})
}

func collectorPermission(r *http.Request) string {
	switch r.Pattern {
	case "GET /api/collector/sources":
		return "collector.source.read"
	case "PUT /api/collector/sources/{id}":
		return "collector.source.update"
	case "DELETE /api/collector/sources/{id}":
		return "collector.source.delete"
	case "PUT /api/collector/targets/{id}/app-read":
		return "collector.grant"
	case "POST /api/collector/targets/{id}/scan":
		return "collector.source.run"
	case "GET /api/collector/records/{kind}", "DELETE /api/collector/records/{kind}/{id}":
		switch r.PathValue("kind") {
		case "target", "snapshot":
			return "collector.subscription.manage"
		case "rule":
			return "collector.rule.manage"
		default:
			return "collector.history.read"
		}
	case "POST /api/collector/rules", "PUT /api/collector/rules/{id}", "POST /api/collector/rules/preview":
		return "collector.rule.manage"
	case "POST /api/collector/targets", "PUT /api/collector/targets/{id}", "POST /api/collector/discover", "POST /api/collector/preview", "GET /api/collector/items", "POST /api/collector/deliveries/{id}/retry":
		return "collector.subscription.manage"
	}
	return ""
}
func (d Deps) collectorAllowed(r *http.Request, sess *auth.Session, perm string) bool {
	scope := d.resolveScope(r.Context(), sess, perm)
	owner := r.URL.Query().Get("owner_id")
	if perm == "collector.source.update" || perm == "collector.source.delete" || perm == "collector.grant" || owner != "" && owner != sess.UserID {
		return scope == authz.ScopeALL
	}
	return scope == authz.ScopeALL || scope == authz.ScopeOWN
}
func (d Deps) handleCollectorSources(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if r.Method == http.MethodGet {
		owner := d.collectorOwner(w, r, sess, false)
		if owner == "" {
			return
		}
		all := d.scopeAll(r, sess, "collector.source.read")
		items, e := d.Collector.Sources(r.Context(), owner, all)
		if e != nil {
			collectorError(w, e)
			return
		}
		out := map[string]any{"items": items}
		if all {
			out["stats"] = d.Collector.PublicStats(r.Context())
		}
		writeJSON(w, 200, out)
		return
	}
	var in collector.PublicSource
	if r.Method == http.MethodPut && !decodeCollector(w, r, &in) {
		return
	}
	id := r.PathValue("id")
	if e := d.Collector.ChangeSource(r.Context(), id, in, r.Method == http.MethodDelete); e != nil {
		collectorError(w, e)
		return
	}
	d.auditUser(r, sess, collectorPermission(r), map[string]string{"source_id": id})
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// This capability belongs to the signed-in user, never the selected owner,
// a platform role or the workflow MCP service.
func (d Deps) canWriteCollector(r *http.Request, sess *auth.Session) bool {
	p, e := d.MCPAuth.ExternalPolicy(r.Context(), sess.UserID)
	return e == nil && p != nil && p.CanWriteService(mcpauth.Collector)
}
func (d Deps) handleWebhookCatalog(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	items, e := d.Collector.Webhooks(r.Context())
	if e != nil {
		collectorError(w, e)
		return
	}
	origin := ""
	if raw, e := d.collectorCallbackURL(r); e == nil {
		if u, e := url.Parse(raw); e == nil && u.Host != "" {
			origin = u.Scheme + "://" + u.Host
		}
	}
	writeJSON(w, 200, map[string]any{"items": items, "origin": origin, "can_write": d.canWriteCollector(r, sess)})
}
func (d Deps) handleWebhookUpdate(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	var in collector.WebhookUpdate
	if !decodeCollector(w, r, &in) {
		return
	}
	id := r.PathValue("provider")
	view, e := d.Collector.SaveWebhook(r.Context(), id, in)
	if e != nil {
		collectorError(w, e)
		return
	}
	d.auditUser(r, sess, "collector.webhook.update", map[string]string{"provider": id, "mode": view.Mode, "enabled": strconv.FormatBool(view.Enabled), "token_changed": strconv.FormatBool(in.Token != "")})
	writeJSON(w, 200, view)
}
func (d Deps) handleCollectorPush(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if d.Collector == nil {
		writeErr(w, 503, "采集服务未就绪")
		return
	}
	n, e := d.Collector.ReceiveWebhook(r.Context(), r.PathValue("provider"), r.Header, r.Body)
	switch e {
	case nil:
		writeJSON(w, 200, map[string]int{"sent": n})
	case collector.ErrNotFound:
		writeErr(w, 404, "未注册的 Webhook")
	case collector.ErrWebhookAuth:
		writeErr(w, 401, e.Error())
	case collector.ErrJiraInput, collector.ErrWebhookInput:
		writeErr(w, 400, e.Error())
	case collector.ErrWebhookDisabled, collector.ErrWebhookUnavailable:
		writeErr(w, 503, e.Error())
	default:
		writeJSON(w, 502, map[string]any{"sent": n, "error": "存在未成功转发的通知"})
	}
}
func (d Deps) handleJiraBindings(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	rows, e := d.Collector.Store.List(r.Context(), "*", "jira_route")
	if e != nil {
		writeErr(w, 500, "读取绑定失败")
		return
	}
	users, e := d.Auth.Users().List(r.Context())
	if e != nil {
		writeErr(w, 500, "读取绑定账号失败")
		return
	}
	names := map[string]string{}
	for _, u := range users {
		names[u.ID] = u.Username
	}
	items := []map[string]string{}
	for _, row := range rows {
		var binding collector.JiraRoute
		if json.Unmarshal(row.Body, &binding) != nil {
			writeErr(w, 500, "分发配置格式错误")
			return
		}
		items = append(items, map[string]string{"owner_id": row.Owner, "username": names[row.Owner], "site": binding.Site, "account": binding.Account})
	}
	writeJSON(w, 200, map[string]any{"items": items})
}
func (d Deps) handleJiraRoute(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	owner := r.URL.Query().Get("owner_id")
	if name := strings.TrimSpace(r.URL.Query().Get("username")); name != "" {
		if owner != "" {
			writeErr(w, 400, "请选择一个平台用户")
			return
		}
		u, e := d.Auth.Users().FindByUsername(r.Context(), name)
		if e != nil || u == nil || u.Username != name {
			writeErr(w, 404, "未找到平台用户")
			return
		}
		owner = u.ID
	} else if owner == "" {
		owner = sess.UserID
	}
	if owner == "*" {
		writeErr(w, 400, "无效平台用户")
		return
	}
	if u, e := d.Auth.Users().FindByID(r.Context(), owner); e != nil || u == nil {
		writeErr(w, 404, "未找到平台用户")
		return
	}
	if r.Method == http.MethodPut {
		var route collector.JiraRoute
		if !decodeCollector(w, r, &route) {
			return
		}
		if e := d.Collector.SetJiraRoute(r.Context(), owner, route); e != nil {
			collectorError(w, e)
			return
		}
		d.auditUser(r, sess, "collector.jira.route", map[string]string{"owner_id": owner})
	}
	route, e := d.Collector.JiraRoute(r.Context(), owner)
	if e != nil {
		collectorError(w, e)
		return
	}
	writeJSON(w, 200, route)
}
