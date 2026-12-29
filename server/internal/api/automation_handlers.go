package api

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/ai-employee-platform/server/internal/auth"
	"github.com/ai-employee-platform/server/internal/automation"
)

func (d Deps) handleListAutomations(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.Automation == nil {
		writeErr(w, http.StatusServiceUnavailable, "automation 未启用")
		return
	}
	typ := r.URL.Query().Get("type")
	list, err := d.Automation.List(r.Context(), typ)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !d.scopeAll(r, sess, "automation.read") {
		out := list[:0]
		for _, a := range list {
			if a != nil && sess != nil && a.CreatedBy == sess.UserID {
				out = append(out, a)
			}
		}
		list = out
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": list})
}

func (d Deps) handleCreateAutomation(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.Automation == nil {
		writeErr(w, http.StatusServiceUnavailable, "automation 未启用")
		return
	}
	var in automation.CreateInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "无效 JSON")
		return
	}
	if (in.TriggerType == automation.TriggerCron || in.TriggerType == automation.TriggerWebhook) && d.denyUnlessEmployee(w, r, sess, "automation.write", in.EmployeeID) {
		return
	}
	a, secrets, err := d.Automation.Create(r.Context(), in, sess.UserID)
	if err != nil {
		if errors.Is(err, automation.ErrInvalidInput) {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := map[string]any{"item": a}
	if len(secrets) > 0 {
		out["secrets"] = secrets // 仅创建时返回一次
	}
	writeJSON(w, http.StatusCreated, out)
}

func (d Deps) handleGetAutomation(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.Automation == nil {
		writeErr(w, http.StatusServiceUnavailable, "automation 未启用")
		return
	}
	a, err := d.Automation.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if !d.scopeAll(r, sess, "automation.read") && (sess == nil || a.CreatedBy != sess.UserID) {
		writeErr(w, http.StatusNotFound, "automation 不存在")
		return
	}
	writeJSON(w, http.StatusOK, a)
}

func (d Deps) handleUpdateAutomation(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.Automation == nil {
		writeErr(w, http.StatusServiceUnavailable, "automation 未启用")
		return
	}
	var in automation.UpdateInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "无效 JSON")
		return
	}
	cur, err := d.Automation.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if !d.scopeAll(r, sess, "automation.write") && cur.CreatedBy != sess.UserID {
		writeErr(w, http.StatusForbidden, "无权修改该自动化")
		return
	}
	if cur.TriggerType == automation.TriggerCron || cur.TriggerType == automation.TriggerWebhook {
		employeeID := cur.EmployeeID
		if in.EmployeeID != nil {
			employeeID = *in.EmployeeID
		}
		if d.denyUnlessEmployee(w, r, sess, "automation.write", employeeID) {
			return
		}
	}
	a, err := d.Automation.Update(r.Context(), r.PathValue("id"), in, sess.UserID)
	if err != nil {
		if errors.Is(err, automation.ErrNotFound) {
			writeErr(w, http.StatusNotFound, err.Error())
			return
		}
		if errors.Is(err, automation.ErrInvalidInput) {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, a)
}

func (d Deps) handleDeleteAutomation(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.Automation == nil {
		writeErr(w, http.StatusServiceUnavailable, "automation 未启用")
		return
	}
	cur, err := d.Automation.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if !d.scopeAll(r, sess, "automation.write") && cur.CreatedBy != sess.UserID {
		writeErr(w, http.StatusForbidden, "无权删除该自动化")
		return
	}
	if err := d.Automation.Delete(r.Context(), r.PathValue("id"), sess.UserID); err != nil {
		if errors.Is(err, automation.ErrNotFound) {
			writeErr(w, http.StatusNotFound, err.Error())
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (d Deps) handleListCalendarItems(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.Automation == nil {
		writeErr(w, http.StatusServiceUnavailable, "automation 未启用")
		return
	}
	if !d.allowAutomation(w, r, sess, r.PathValue("id"), "automation.read") {
		return
	}
	runDate := r.URL.Query().Get("date")
	items, err := d.Automation.ListCalendarItems(r.Context(), r.PathValue("id"), runDate)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (d Deps) handlePutCalendarItems(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.Automation == nil {
		writeErr(w, http.StatusServiceUnavailable, "automation 未启用")
		return
	}
	if !d.allowAutomation(w, r, sess, r.PathValue("id"), "automation.write") {
		return
	}
	var body struct {
		Date     string                         `json:"date"`
		RunClock string                         `json:"run_clock"`
		Items    []automation.CalendarItemInput `json:"items"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Date == "" {
		writeErr(w, http.StatusBadRequest, "需要 date 与 items")
		return
	}
	for _, item := range body.Items {
		if d.denyUnlessEmployee(w, r, sess, "automation.write", item.EmployeeID) {
			return
		}
	}
	if body.RunClock != "" {
		for i := range body.Items {
			body.Items[i].RunClock = body.RunClock
		}
	}
	items, err := d.Automation.ReplaceCalendarItems(r.Context(), r.PathValue("id"), body.Date, body.Items, sess.UserID)
	if err != nil {
		if errors.Is(err, automation.ErrInvalidInput) || errors.Is(err, automation.ErrNotFound) {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (d Deps) handleListAutomationRuns(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.Automation == nil {
		writeErr(w, http.StatusServiceUnavailable, "automation 未启用")
		return
	}
	if !d.allowAutomation(w, r, sess, r.PathValue("id"), "automation.read") {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	runs, err := d.Automation.ListRuns(r.Context(), r.PathValue("id"), limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": runs})
}

func (d Deps) handleGetAutomationRun(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.Automation == nil {
		writeErr(w, http.StatusServiceUnavailable, "automation 未启用")
		return
	}
	id := r.PathValue("id")
	if !d.allowAutomation(w, r, sess, id, "automation.read") {
		return
	}
	run, err := d.Automation.Store.GetRun(r.Context(), r.PathValue("runID"))
	if err != nil || run.AutomationID != id {
		writeErr(w, http.StatusNotFound, "投递记录不存在")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, run)
}

// Keep the JSON sample as text to preserve integer IDs through the browser.
type webhookSample struct {
	Security  automation.WebhookSecurity `json:"security"`
	UpdatedAt string                     `json:"updated_at"`
	Prompt    string                     `json:"prompt"`
	Body      string                     `json:"body"`
}

func readWebhookSample(w http.ResponseWriter, r *http.Request) (*webhookSample, bool) {
	var sample webhookSample
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
	if err != nil || json.Unmarshal(data, &sample) != nil {
		writeErr(w, http.StatusBadRequest, "无效的预览或测试请求")
		return nil, false
	}
	w.Header().Set("Cache-Control", "no-store")
	return &sample, true
}

func (d Deps) handleWebhookPreview(w http.ResponseWriter, r *http.Request, _ *auth.Session) {
	sample, ok := readWebhookSample(w, r)
	if !ok {
		return
	}
	delivery, err := automation.RenderWebhook(sample.Prompt, []byte(sample.Body), clientIP(r), time.Now(), true, sample.Security)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, delivery)
}

func (d Deps) handleWebhookTest(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.Automation == nil {
		writeErr(w, http.StatusServiceUnavailable, "automation 未启用")
		return
	}
	a, err := d.Automation.Get(r.Context(), r.PathValue("id"))
	if err != nil || a.TriggerType != automation.TriggerWebhook {
		writeErr(w, http.StatusNotFound, "Webhook 不存在")
		return
	}
	if !d.scopeAll(r, sess, "automation.write") && a.CreatedBy != sess.UserID {
		writeErr(w, http.StatusForbidden, "无权测试该 Webhook")
		return
	}
	if d.denyUnlessEmployee(w, r, sess, "automation.write", a.EmployeeID) {
		return
	}
	if runID := r.PathValue("runID"); runID != "" {
		var decision struct {
			Action string `json:"action"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&decision) != nil || (decision.Action != "approve" && decision.Action != "reject") {
			writeErr(w, http.StatusBadRequest, "审核操作无效")
			return
		}
		run, err := d.Automation.ReviewWebhook(r.Context(), a, runID, decision.Action == "approve", sess.UserID, clientIP(r))
		if err != nil {
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, run)
		return
	}
	sample, ok := readWebhookSample(w, r)
	if !ok {
		return
	}
	if a.Prompt != sample.Prompt || (sample.UpdatedAt != "" && a.UpdatedAt.Format(time.RFC3339Nano) != sample.UpdatedAt) {
		writeErr(w, http.StatusConflict, "规则已变更，请刷新并重新预览")
		return
	}
	run, err := d.Automation.TestWebhook(r.Context(), a, []byte(sample.Body), sess.UserID, clientIP(r))
	if errors.Is(err, automation.ErrRateLimited) {
		writeErr(w, http.StatusTooManyRequests, "已达 Webhook 每分钟限流，请稍后重试")
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, run)
}

func (d Deps) handleRotateAutomationSecrets(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.Automation == nil {
		writeErr(w, http.StatusServiceUnavailable, "automation 未启用")
		return
	}
	if !d.allowAutomation(w, r, sess, r.PathValue("id"), "automation.write") {
		return
	}
	secrets, err := d.Automation.RotateWebhookSecrets(r.Context(), r.PathValue("id"), sess.UserID)
	if err != nil {
		if errors.Is(err, automation.ErrNotFound) {
			writeErr(w, http.StatusNotFound, err.Error())
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"secrets": secrets})
}

func (d Deps) handleRunAutomation(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.Automation == nil {
		writeErr(w, http.StatusServiceUnavailable, "automation 未启用")
		return
	}
	a, err := d.Automation.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "自动化任务不存在")
		return
	}
	if !d.scopeAll(r, sess, "automation.write") && a.CreatedBy != sess.UserID {
		writeErr(w, http.StatusForbidden, "无权执行该自动化任务")
		return
	}
	if a.TriggerType != automation.TriggerCron {
		writeErr(w, http.StatusBadRequest, "仅定时任务支持立即执行")
		return
	}
	if d.denyUnlessEmployee(w, r, sess, "automation.write", a.EmployeeID) {
		return
	}
	run, _, err := d.Automation.Fire(r.Context(), automation.FireRequest{
		Automation: a, TriggerSource: automation.SourceManual,
	}, sess.UserID, clientIP(r))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, run)
}

func (d Deps) handleAutomationTick(w http.ResponseWriter, r *http.Request, _ *auth.Session) {
	if d.Automation == nil {
		writeErr(w, http.StatusServiceUnavailable, "automation 未启用")
		return
	}
	d.Automation.Tick(r.Context(), time.Now().UTC())
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (d Deps) handleAutomationWebhook(w http.ResponseWriter, r *http.Request) {
	if d.Automation == nil {
		writeErr(w, http.StatusServiceUnavailable, "automation 未启用")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, automation.MaxWebhookBody))
	if err != nil {
		writeErr(w, http.StatusRequestEntityTooLarge, "请求体超过限制或读取失败")
		return
	}
	forwarded := r.Clone(r.Context())
	forwarded.RemoteAddr = net.JoinHostPort(clientIP(r), "0")
	forwarded.Header.Del("X-Forwarded-For")
	run, j, err := d.Automation.HandleWebhook(r.Context(), r.PathValue("path_token"), forwarded, body)
	if err != nil {
		switch {
		case errors.Is(err, automation.ErrWebhookReplay):
			writeErr(w, http.StatusConflict, "请求已使用")
		case errors.Is(err, automation.ErrNotFound):
			writeErr(w, http.StatusNotFound, "webhook 不存在")
		case errors.Is(err, automation.ErrRateLimited):
			writeErr(w, http.StatusTooManyRequests, "限流")
		case errors.Is(err, automation.ErrForbiddenWebhook):
			writeErr(w, http.StatusUnauthorized, "校验失败")
		default:
			writeErr(w, http.StatusBadRequest, err.Error())
		}
		return
	}
	if run.Status == automation.RunSecurityBlocked {
		writeErr(w, http.StatusUnprocessableEntity, "投递已被安全策略拦截")
		return
	}
	// Never disclose the rule's rendered prompt to an external sender.
	summary := *run
	summary.Payload, _ = json.Marshal(map[string]string{"ip": clientIP(r)})
	out := map[string]any{"run": summary}
	if j != nil {
		out["job_id"] = j.ID
	}
	writeJSON(w, http.StatusAccepted, out)
}

func (d Deps) allowAutomation(w http.ResponseWriter, r *http.Request, sess *auth.Session, id, perm string) bool {
	a, err := d.Automation.Get(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "automation 不存在")
		return false
	}
	if !d.scopeAll(r, sess, perm) && (sess == nil || a.CreatedBy != sess.UserID) {
		writeErr(w, http.StatusForbidden, "无权访问该自动化")
		return false
	}
	return true
}
