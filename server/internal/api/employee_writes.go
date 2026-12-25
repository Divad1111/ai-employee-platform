package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/ai-employee-platform/server/internal/auth"
	"github.com/ai-employee-platform/server/internal/collector"
)

func (d Deps) handleWritePolicy(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.Employees == nil || d.Collector.EmployeeWrites == nil {
		writeErr(w, 503, "员工授权服务未启用")
		return
	}
	ctx := r.Context()
	id := r.PathValue("id")
	e, err := d.Employees.Get(ctx, id)
	if err != nil || e == nil || e.OwnerUserID == "" {
		writeErr(w, 404, "数字员工不存在")
		return
	}
	owner := e.OwnerUserID
	if owner != sess.UserID {
		if !d.scopeAll(r, sess, "mcp.grant") {
			writeErr(w, 403, "只能管理自己的数字员工")
			return
		}
		u, err := d.Auth.Users().FindByID(ctx, owner)
		if err != nil || u == nil || containsRole(u.Roles, "SUPER_ADMIN") && !isSuperAdmin(sess) {
			writeErr(w, 403, "无权代管此账号")
			return
		}
	}
	policy, tools, err := d.Collector.WritePolicy(ctx, owner, id)
	if err != nil {
		collectorError(w, err)
		return
	}
	if r.Method == http.MethodPut {
		var input collector.WritePolicy
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if decoder.Decode(&input) != nil {
			writeErr(w, 400, "无效的工具权限")
			return
		}
		policy, err = d.Collector.SetWritePolicy(ctx, owner, id, sess.UserID, input)
		if err != nil {
			collectorError(w, err)
			return
		}
		modes, _ := json.Marshal(policy.Modes)
		d.auditUser(r, sess, "collector.employee.policy", map[string]string{"owner_id": owner, "employee_id": id, "modes": string(modes)})
	}
	writeJSON(w, 200, map[string]any{"policy": policy, "tools": tools})
}

func (d Deps) handlePendingWrites(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if r.Method == http.MethodGet {
		items, err := d.Collector.PendingWrites(r.Context(), sess.UserID)
		if err != nil {
			collectorError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"items": items})
		return
	}
	var in struct {
		Approve *bool `json:"approve"`
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if decoder.Decode(&in) != nil || in.Approve == nil {
		writeErr(w, 400, "请选择确认或拒绝")
		return
	}
	out, err := d.Collector.DecideWrite(r.Context(), sess.UserID, r.PathValue("id"), *in.Approve)
	if errors.Is(err, collector.ErrNotFound) {
		writeErr(w, 409, "该申请已处理或已过期")
		return
	}
	if err != nil {
		collectorError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"result": out})
}
