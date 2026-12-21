package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/ai-employee-platform/server/internal/auth"
	"github.com/ai-employee-platform/server/internal/workflowmcp"
)

// Delegating a global document requires both global workflow.write and
// workflow.grant for this particular employee.
func (d Deps) handleEmployeeKnowledgeAccess(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	employee := r.PathValue("id")
	if d.denyUnlessEmployee(w, r, sess, "workflow.grant", employee) {
		return
	}
	if d.WorkflowMCP == nil || d.Employees == nil {
		writeErr(w, 503, "知识库服务未启用")
		return
	}
	ctx := r.Context()
	emp, err := d.Employees.Get(ctx, employee)
	if err != nil || emp == nil {
		writeErr(w, 404, "数字员工不存在")
		return
	}
	store := d.WorkflowMCP.Store()
	fail := func(err error) {
		switch {
		case errors.Is(err, workflowmcp.ErrConflict):
			writeErr(w, 409, "文档版本或授权范围已变化，请刷新后重试")
		case errors.Is(err, workflowmcp.ErrNotFound):
			writeErr(w, 404, "未找到对应文档或历史记录")
		case errors.Is(err, workflowmcp.ErrUnauthorized):
			writeErr(w, 403, "只能选择当前员工工作流可读取的文档")
		case errors.Is(err, workflowmcp.ErrInvalidInput):
			writeErr(w, 400, "授权参数不完整或重复")
		default:
			writeErr(w, 500, "知识库授权操作失败")
		}
	}
	if strings.HasSuffix(r.Pattern, "/history") {
		var before int64
		if raw := r.URL.Query().Get("before"); raw != "" {
			n, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || n < 1 {
				writeErr(w, 400, "无效的历史记录编号")
				return
			}
			before = n
		}
		events, err := store.KnowledgeHistory(ctx, employee, before)
		if err != nil {
			fail(err)
			return
		}
		// Preserve actor IDs for auditing. Resolve names once per distinct user on this page.
		type historyItem struct {
			workflowmcp.KnowledgeEvent
			ActorName string `json:"actor_name"`
		}
		names := make(map[string]string)
		items := make([]historyItem, 0, len(events))
		for _, event := range events {
			name := names[event.Actor]
			if event.Action == "update" {
				name = emp.Name
			} else if name == "" {
				if u, err := d.Auth.Users().FindByID(ctx, event.Actor); err == nil && u != nil {
					name = strings.TrimSpace(u.DisplayName)
					if name == "" {
						name = strings.TrimSpace(u.Username)
					}
				}
				if name == "" {
					name = "未知用户"
				}
				names[event.Actor] = name
			}
			items = append(items, historyItem{KnowledgeEvent: event, ActorName: name})
		}
		writeJSON(w, 200, map[string]any{"items": items})
		return
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if r.Method == http.MethodPost {
		var body struct {
			ID      int64  `json:"id"`
			Path    string `json:"path"`
			Version string `json:"expected_version"`
		}
		if decoder.Decode(&body) != nil || body.ID <= 0 || body.Path == "" || body.Version == "" {
			writeErr(w, 400, "缺少记录编号、文档路径或当前版本")
			return
		}
		doc, err := store.CommitKnowledgeEdit(ctx, workflowmcp.KnowledgeEdit{EmployeeID: employee, Actor: sess.UserID, Path: body.Path, ExpectedVersion: body.Version, RestoreID: body.ID})
		if err != nil {
			fail(err)
			return
		}
		d.auditUser(r, sess, "knowledge.restore", map[string]string{"employee_id": employee, "path": doc.Path, "version": doc.Version})
		writeJSON(w, 200, map[string]string{"version": doc.Version})
		return
	}
	var change *workflowmcp.AccessChange
	if r.Method == http.MethodPut {
		change = new(workflowmcp.AccessChange)
		if decoder.Decode(change) != nil || change.Revision == "" || change.IDs == nil {
			writeErr(w, 400, "缺少文档列表或授权版本")
			return
		}
		change.Actor = sess.UserID
	}
	view, err := store.KnowledgeAccess(ctx, employee, change)
	if err != nil {
		fail(err)
		return
	}
	if change != nil {
		d.auditUser(r, sess, "knowledge.write_grants", map[string]string{"employee_id": employee, "count": strconv.Itoa(len(change.IDs))})
	}
	writeJSON(w, 200, view)
}
