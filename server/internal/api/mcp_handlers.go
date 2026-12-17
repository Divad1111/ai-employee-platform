package api

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/ai-employee-platform/server/internal/auth"
	"github.com/ai-employee-platform/server/internal/mcp"
)

// ---------- MCP Server API ----------

func (d Deps) handleListMCPServers(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.MCP == nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": []any{}})
		return
	}
	items, err := d.MCP.ListServers(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	principal := d.mcpPrincipal(r, sess)
	visible := make([]*mcp.MCPServer, 0, len(items))
	for _, srv := range items {
		if srv.CanAccess(principal) {
			visible = append(visible, mcpServerView(srv, principal))
		}
	}
	items = visible
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (d Deps) handleGetMCPServer(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.MCP == nil {
		writeErr(w, http.StatusNotFound, "MCP 服务未就绪")
		return
	}
	srv, err := d.MCP.GetServer(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	principal := d.mcpPrincipal(r, sess)
	if !srv.CanAccess(principal) {
		writeErr(w, 404, "MCP 服务不存在")
		return
	}
	srv = mcpServerView(srv, principal)
	writeJSON(w, http.StatusOK, map[string]any{"server": srv})
}

func (d Deps) handleCreateMCPServer(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.MCP == nil {
		writeErr(w, http.StatusInternalServerError, "MCP 服务未就绪")
		return
	}
	var in mcp.CreateServerInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "无效 JSON 数据")
		return
	}
	in.CreatedBy = sess.UserID
	if err := d.validateMCPRoles(r, in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	srv, err := d.MCP.CreateServer(r.Context(), in)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if d.Audit != nil {
		d.Audit.Log(r.Context(), "USER", sess.UserID, "mcp.server.create", "success", clientIP(r), map[string]string{
			"mcp_server_id": srv.ID, "name": srv.Name, "transport": srv.Transport,
		})
	}
	writeJSON(w, http.StatusCreated, map[string]any{"server": srv})
}

func (d Deps) handleUpdateMCPServer(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.MCP == nil {
		writeErr(w, http.StatusInternalServerError, "MCP 服务未就绪")
		return
	}
	id := r.PathValue("id")
	if !d.requireMCPManager(w, r, sess, id) {
		return
	}
	var in mcp.CreateServerInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "无效 JSON 数据")
		return
	}
	if err := d.validateMCPRoles(r, in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	srv, err := d.MCP.UpdateServer(r.Context(), id, in)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if d.Audit != nil {
		d.Audit.Log(r.Context(), "USER", sess.UserID, "mcp.server.update", "success", clientIP(r), map[string]string{
			"mcp_server_id": srv.ID, "name": srv.Name,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"server": srv})
}

func (d Deps) handleDeleteMCPServer(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.MCP == nil {
		writeErr(w, http.StatusInternalServerError, "MCP 服务未就绪")
		return
	}
	id := r.PathValue("id")
	if !d.requireMCPManager(w, r, sess, id) {
		return
	}
	if err := d.MCP.DeleteServer(r.Context(), id); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if d.Audit != nil {
		d.Audit.Log(r.Context(), "USER", sess.UserID, "mcp.server.delete", "success", clientIP(r), map[string]string{
			"mcp_server_id": id,
		})
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": id})
}

// ---------- Credentials API ----------

func (d Deps) handleListCredentials(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.MCP == nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": []any{}})
		return
	}
	ownerType := r.URL.Query().Get("owner_type")
	ownerID := r.URL.Query().Get("owner_id")
	items, err := d.MCP.ListCredentials(r.Context(), ownerType, ownerID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !d.scopeAll(r, sess, "workflow.read") {
		out := items[:0]
		for _, c := range items {
			if credentialOwnedBy(c, sess.UserID) {
				out = append(out, c)
			}
		}
		items = out
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (d Deps) handleCredentialDuplicates(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	w.Header().Set("Cache-Control", "no-store")
	for _, code := range []string{"workflow.read", "workflow.write", "secret.read", "user.read"} {
		if !d.scopeAll(r, sess, code) {
			writeErr(w, http.StatusForbidden, "需要全部范围的凭证管理、密钥读取和用户查看权限")
			return
		}
	}
	if d.MCP == nil {
		writeErr(w, http.StatusServiceUnavailable, "MCP 服务未就绪")
		return
	}
	report, err := d.MCP.CredentialDuplicates(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "凭证比对失败，请重试")
		return
	}
	if d.Audit != nil {
		d.Audit.Log(r.Context(), "USER", sess.UserID, "mcp.credential.duplicates", "success", clientIP(r), nil)
	}
	writeJSON(w, http.StatusOK, report)
}

func (d Deps) handleGetCredential(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.MCP == nil {
		writeErr(w, http.StatusNotFound, "MCP 服务未就绪")
		return
	}
	c, err := d.MCP.GetCredential(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if !d.scopeAll(r, sess, "workflow.read") && !credentialOwnedBy(c, sess.UserID) {
		writeErr(w, http.StatusNotFound, "凭证不存在")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"credential": c})
}

func (d Deps) handleCreateCredential(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.MCP == nil {
		writeErr(w, http.StatusInternalServerError, "MCP 服务未就绪")
		return
	}
	var in mcp.CreateCredentialInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "无效 JSON 数据")
		return
	}
	in.CreatedBy = sess.UserID
	if !d.scopeAll(r, sess, "workflow.write") {
		in.OwnerType = mcp.OwnerTypeUser
		in.OwnerID = sess.UserID
	} else if in.OwnerID == "" && strings.EqualFold(in.OwnerType, mcp.OwnerTypeUser) {
		in.OwnerID = sess.UserID
	}
	c, err := d.MCP.CreateCredential(r.Context(), in)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if d.Audit != nil {
		d.Audit.Log(r.Context(), "USER", sess.UserID, "mcp.credential.create", "success", clientIP(r), map[string]string{
			"credential_id": c.ID, "name": c.CredentialName, "provider": c.Provider,
		})
	}
	writeJSON(w, http.StatusCreated, map[string]any{"credential": c})
}

func (d Deps) handleUpdateCredential(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.MCP == nil {
		writeErr(w, http.StatusInternalServerError, "MCP 服务未就绪")
		return
	}
	id := r.PathValue("id")
	cur, err := d.MCP.GetCredential(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if !d.scopeAll(r, sess, "workflow.write") && !credentialOwnedBy(cur, sess.UserID) {
		writeErr(w, http.StatusForbidden, "无权修改该凭证")
		return
	}
	var in mcp.CreateCredentialInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "无效 JSON 数据")
		return
	}
	in.CreatedBy = sess.UserID
	if !d.scopeAll(r, sess, "workflow.write") &&
		((in.OwnerType != "" && strings.ToUpper(strings.TrimSpace(in.OwnerType)) != cur.OwnerType) ||
			(in.OwnerID != "" && strings.TrimSpace(in.OwnerID) != cur.OwnerID)) {
		writeErr(w, http.StatusForbidden, "无权变更凭证归属")
		return
	}
	c, err := d.MCP.UpdateCredential(r.Context(), id, in)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if d.Audit != nil {
		d.Audit.Log(r.Context(), "USER", sess.UserID, "mcp.credential.update", "success", clientIP(r), map[string]string{
			"credential_id": c.ID, "name": c.CredentialName,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"credential": c})
}

func (d Deps) handleDeleteCredential(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.MCP == nil {
		writeErr(w, http.StatusInternalServerError, "MCP 服务未就绪")
		return
	}
	id := r.PathValue("id")
	cur, err := d.MCP.GetCredential(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if !d.scopeAll(r, sess, "workflow.delete") && !credentialOwnedBy(cur, sess.UserID) {
		writeErr(w, http.StatusForbidden, "无权删除该凭证")
		return
	}
	if err := d.MCP.DeleteCredential(r.Context(), id); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if d.Audit != nil {
		d.Audit.Log(r.Context(), "USER", sess.UserID, "mcp.credential.delete", "success", clientIP(r), map[string]string{
			"credential_id": id,
		})
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": id})
}

// ---------- Employee MCP Bindings API ----------

func (d Deps) handleListEmployeeMCPBindings(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.MCP == nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": []any{}})
		return
	}
	empID := r.PathValue("id")
	if d.denyUnlessEmployee(w, r, sess, "workflow.read", empID) {
		return
	}
	items, err := d.MCP.ListBindingsByEmployee(r.Context(), empID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (d Deps) handleCreateEmployeeMCPBinding(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.MCP == nil {
		writeErr(w, http.StatusInternalServerError, "MCP 服务未就绪")
		return
	}
	empID := r.PathValue("id")
	if d.denyUnlessEmployee(w, r, sess, "workflow.grant", empID) {
		return
	}
	var in mcp.BindEmployeeInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "无效 JSON 数据")
		return
	}
	e, err := d.Employees.Get(r.Context(), empID)
	if err != nil || e == nil || d.MCP.CredentialForOwner(r.Context(), in.CredentialID, e.OwnerUserID) != nil {
		writeErr(w, http.StatusForbidden, "凭证不属于该员工的归属用户")
		return
	}
	if !d.employeeCanAccessMCP(r, e.OwnerUserID, in.MCPServerID) {
		writeErr(w, 403, "员工归属用户无权访问此 MCP 服务")
		return
	}
	b, err := d.MCP.BindEmployee(r.Context(), empID, in)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if d.Audit != nil {
		d.Audit.Log(r.Context(), "USER", sess.UserID, "mcp.binding.create", "success", clientIP(r), map[string]string{
			"binding_id": b.ID, "employee_id": empID, "mcp_server_id": b.MCPServerID,
		})
	}
	writeJSON(w, http.StatusCreated, map[string]any{"binding": b})
}

func (d Deps) handleUpdateEmployeeMCPBinding(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.MCP == nil {
		writeErr(w, http.StatusInternalServerError, "MCP 服务未就绪")
		return
	}
	if d.denyUnlessEmployee(w, r, sess, "workflow.grant", r.PathValue("id")) {
		return
	}
	bindingID := r.PathValue("bindingId")
	binding, err := d.MCP.GetBinding(r.Context(), bindingID)
	if err != nil || binding == nil || binding.EmployeeID != r.PathValue("id") {
		writeErr(w, http.StatusNotFound, "员工绑定不存在")
		return
	}
	var in mcp.BindEmployeeInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "无效 JSON 数据")
		return
	}
	e, err := d.Employees.Get(r.Context(), binding.EmployeeID)
	credentialID := in.CredentialID
	if credentialID == "" {
		credentialID = binding.CredentialID
	}
	if err != nil || e == nil || d.MCP.CredentialForOwner(r.Context(), credentialID, e.OwnerUserID) != nil {
		writeErr(w, http.StatusForbidden, "凭证不属于该员工的归属用户")
		return
	}
	if !d.employeeCanAccessMCP(r, e.OwnerUserID, binding.MCPServerID) {
		writeErr(w, 403, "员工归属用户无权访问此 MCP 服务")
		return
	}
	b, err := d.MCP.UpdateBinding(r.Context(), bindingID, in)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if d.Audit != nil {
		d.Audit.Log(r.Context(), "USER", sess.UserID, "mcp.binding.update", "success", clientIP(r), map[string]string{
			"binding_id": b.ID, "employee_id": b.EmployeeID, "mcp_server_id": b.MCPServerID,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"binding": b})
}

func (d Deps) handleDeleteEmployeeMCPBinding(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.MCP == nil {
		writeErr(w, http.StatusInternalServerError, "MCP 服务未就绪")
		return
	}
	if d.denyUnlessEmployee(w, r, sess, "workflow.grant", r.PathValue("id")) {
		return
	}
	bindingID := r.PathValue("bindingId")
	binding, err := d.MCP.GetBinding(r.Context(), bindingID)
	if err != nil || binding == nil || binding.EmployeeID != r.PathValue("id") {
		writeErr(w, http.StatusNotFound, "员工绑定不存在")
		return
	}
	if err := d.MCP.UnbindEmployee(r.Context(), bindingID); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if d.Audit != nil {
		d.Audit.Log(r.Context(), "USER", sess.UserID, "mcp.binding.delete", "success", clientIP(r), map[string]string{
			"binding_id": bindingID,
		})
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": bindingID})
}
