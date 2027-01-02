package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/ai-employee-platform/server/internal/auth"
	"github.com/ai-employee-platform/server/internal/automation"
)

func (d Deps) handleJiraSettings(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.Collector == nil {
		writeErr(w, 503, "工作采集服务未启用")
		return
	}
	if r.Method == http.MethodPut {
		var input struct{ Site, Token string }
		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		if !decodeCollector(w, r, &input) {
			return
		}
		if err := d.Collector.SetJiraSettings(r.Context(), sess.UserID, input.Site, input.Token); err != nil {
			collectorError(w, err)
			return
		}
		d.auditUser(r, sess, "collector.profile.update", map[string]string{"source": "jira"})
	}
	settings, err := d.Collector.JiraSettings(r.Context(), sess.UserID)
	if err != nil {
		collectorError(w, err)
		return
	}
	writeJSON(w, 200, settings)
}

func (d Deps) handleJiraFilters(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.Collector == nil {
		writeErr(w, 503, "工作采集服务未启用")
		return
	}
	items, err := d.Collector.JiraFilters(r.Context(), sess.UserID)
	if err != nil {
		collectorError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items})
}

func (d Deps) handleJiraSearch(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.Collector == nil {
		writeErr(w, 503, "工作采集服务未启用")
		return
	}
	var input struct {
		JQL   string `json:"jql"`
		Start int    `json:"start_at"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	if !decodeCollector(w, r, &input) {
		return
	}
	page, err := d.Collector.JiraSearch(r.Context(), sess.UserID, input.JQL, input.Start)
	if err != nil {
		collectorError(w, err)
		return
	}
	writeJSON(w, 200, page)
}

func (d Deps) handleJiraWebhook(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	w.Header().Set("Cache-Control", "no-store")
	if d.Collector == nil || d.Automation == nil {
		writeErr(w, 503, "工作采集或自动化服务未启用")
		return
	}
	var input struct {
		Key       string    `json:"key"`
		URL       string    `json:"jira_url"`
		UpdatedAt time.Time `json:"updated_at"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if !decodeCollector(w, r, &input) {
		return
	}
	// Check the rule and its permissions after the potentially slow Jira round trip.
	issue, err := d.Collector.JiraIssue(r.Context(), sess.UserID, input.Key)
	if err != nil {
		collectorError(w, err)
		return
	}
	if issue.URL != input.URL {
		writeErr(w, 409, "Jira 站点或工单已变更，请刷新列表")
		return
	}
	a, err := d.Automation.Get(r.Context(), r.PathValue("id"))
	if err != nil || a.TriggerType != automation.TriggerWebhook {
		writeErr(w, 404, "Webhook 不存在")
		return
	}
	if !d.scopeAll(r, sess, "automation.write") && a.CreatedBy != sess.UserID {
		writeErr(w, 403, "无权投递该 Webhook")
		return
	}
	if d.denyUnlessEmployee(w, r, sess, "automation.write", a.EmployeeID) {
		return
	}
	if !a.Enabled || !a.UpdatedAt.Equal(input.UpdatedAt) {
		writeErr(w, 409, "Webhook 已停用或变更，请刷新列表")
		return
	}
	run, err := d.Automation.DeliverJiraWebhook(r.Context(), a, issue.Key, issue.URL, sess.UserID, clientIP(r))
	switch {
	case errors.Is(err, automation.ErrRateLimited):
		writeErr(w, 429, "已达 Webhook 每分钟限流，请稍后重试")
	case errors.Is(err, automation.ErrForbiddenWebhook):
		writeErr(w, 403, "当前 IP 不在 Webhook 白名单内")
	case err != nil:
		writeErr(w, 400, err.Error())
	case run.Status == automation.RunSecurityBlocked:
		writeErr(w, 422, "投递已被安全策略拦截")
	default:
		writeJSON(w, 202, map[string]string{"id": run.ID, "status": run.Status, "job_id": run.JobID})
	}
}
