package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ai-employee-platform/server/internal/audit"
	"github.com/ai-employee-platform/server/internal/auth"
	"github.com/ai-employee-platform/server/internal/authz"
	"github.com/ai-employee-platform/server/internal/employee"
	"github.com/ai-employee-platform/server/internal/job"
	"github.com/ai-employee-platform/server/internal/quota"
	"github.com/ai-employee-platform/server/internal/session"
	"github.com/ai-employee-platform/server/internal/workspace"
	"github.com/ai-employee-platform/server/internal/workstation"
	"github.com/ai-employee-platform/server/internal/wsmember"
)

func scopeLabelCN(scope string) string {
	switch strings.ToUpper(strings.TrimSpace(scope)) {
	case "ALL":
		return "全部资源"
	case "OWN":
		return "仅本人"
	case "ASSIGNED":
		return "已分配"
	case "NONE":
		return "无权限"
	default:
		if scope == "" {
			return "（空）"
		}
		return scope
	}
}

func isSuperAdmin(sess *auth.Session) bool {
	if sess == nil {
		return false
	}
	return containsRole(sess.Roles, "SUPER_ADMIN")
}

func containsRole(roles []string, target string) bool {
	for _, r := range roles {
		if strings.EqualFold(strings.TrimSpace(r), target) {
			return true
		}
	}
	return false
}

func toAuthzGrants(gs []auth.PermissionGrant) []authz.Grant {
	out := make([]authz.Grant, 0, len(gs))
	for _, g := range gs {
		out = append(out, authz.Grant{Name: g.Code, Scope: authz.Scope(strings.ToUpper(g.Scope))})
	}
	return out
}

func (d Deps) resolveScope(ctx context.Context, sess *auth.Session, perm string) authz.Scope {
	// 仅当查询的就是本次路由声明的权限码时，才复用中间件注入的 Scope。
	// 仪表盘路由是 employee.read，不能把它的 OWN 误当成 workstation.read。
	if authz.PermFrom(ctx) == perm {
		if scope := authz.ScopeFrom(ctx); scope != "" && scope != authz.ScopeNONE {
			return scope
		}
	}
	grants := authz.GrantsFrom(ctx)
	if grants == nil && d.Auth != nil && sess != nil {
		gs, _ := d.Auth.PermissionGrants(ctx, sess)
		grants = toAuthzGrants(gs)
	}
	scope := authz.Resolve(grants, perm)

	return scope
}

func (d Deps) filterEmployees(r *http.Request, sess *auth.Session, list []*employee.Employee) []*employee.Employee {
	scope := d.resolveScope(r.Context(), sess, "employee.read")
	if scope == authz.ScopeALL {
		return list
	}
	out := make([]*employee.Employee, 0)
	for _, e := range list {
		if e.OwnerUserID == sess.UserID {
			out = append(out, e)
		}
	}
	return out
}

func (d Deps) filterSessions(r *http.Request, sess *auth.Session, list []*session.Session, perm string) []*session.Session {
	if d.resolveScope(r.Context(), sess, perm) == authz.ScopeALL {
		return list
	}
	out := make([]*session.Session, 0)
	for _, s := range list {
		if d.canSeeSession(r, sess, s, perm) {
			out = append(out, s)
		}
	}
	return out
}

// canSeeSession 非全局权限时，只允许看到自己名下数字员工的会话。
func (d Deps) canSeeSession(r *http.Request, sess *auth.Session, s *session.Session, perm string) bool {
	if s == nil {
		return false
	}
	if d.resolveScope(r.Context(), sess, perm) == authz.ScopeALL {
		return true
	}
	if d.Employees == nil || s.EmployeeID == "" || sess == nil {
		return false
	}
	e, err := d.Employees.Get(r.Context(), s.EmployeeID)
	if err != nil || e == nil {
		return false
	}
	return e.OwnerUserID == sess.UserID
}

func (d Deps) canSeeEmployee(r *http.Request, sess *auth.Session, e *employee.Employee) bool {
	scope := d.resolveScope(r.Context(), sess, "employee.read")
	if scope == authz.ScopeALL {
		return true
	}
	return e != nil && e.OwnerUserID == sess.UserID
}

func (d Deps) canManageEmployee(r *http.Request, sess *auth.Session, e *employee.Employee, permCode string) bool {
	if e == nil {
		return false
	}
	scope := d.resolveScope(r.Context(), sess, permCode)
	if scope == authz.ScopeALL {
		return true
	}
	return e.OwnerUserID == sess.UserID
}

func (d Deps) canAccessWorkspace(r *http.Request, sess *auth.Session, ws *workspace.Workspace, permCode string) bool {
	if ws == nil {
		return false
	}
	scope := d.resolveScope(r.Context(), sess, permCode)
	if scope == authz.ScopeALL {
		return true
	}
	if ws.OwnerUserID != "" {
		return ws.OwnerUserID == sess.UserID
	}
	if ws.WorkstationID != "" && d.userIDMayUseWorkstation(r.Context(), sess.UserID, ws.WorkstationID, sess.Roles) {
		return true
	}
	if d.Employees != nil && ws.EmployeeID != "" {
		if emp, err := d.Employees.Get(r.Context(), ws.EmployeeID); err == nil && emp != nil {
			if emp.OwnerUserID == sess.UserID {
				return true
			}
		}
	}
	return false
}

func (d Deps) canAccessJob(r *http.Request, sess *auth.Session, j *job.Job, permCode string) bool {
	if j == nil {
		return false
	}
	scope := d.resolveScope(r.Context(), sess, permCode)
	if scope == authz.ScopeALL {
		return true
	}
	if j.CreatedBy == sess.UserID {
		return true
	}
	if d.Employees != nil && j.EmployeeID != "" {
		if emp, err := d.Employees.Get(r.Context(), j.EmployeeID); err == nil && emp != nil {
			return d.canSeeEmployee(r, sess, emp)
		}
	}
	return false
}

func (d Deps) filterWorkstationIDs(r *http.Request, sess *auth.Session, ids []string) []string {
	scope := d.resolveScope(r.Context(), sess, "workstation.read")
	if scope == authz.ScopeALL {
		return ids
	}
	allowed := map[string]struct{}{}
	if d.WSMembers != nil {
		mems, _ := d.WSMembers.ListByUser(r.Context(), sess.UserID)
		for _, m := range mems {
			allowed[m.WorkstationID] = struct{}{}
		}
	}
	if d.WSShare != nil {
		pubs, _ := d.WSShare.ListPublic(r.Context())
		for _, sh := range pubs {
			if sh.CreatedBy == sess.UserID || workstation.RoleGranted(sess.Roles, sh.Roles) {
				allowed[sh.WorkstationID] = struct{}{}
			}
		}
	}
	var out []string
	for _, id := range ids {
		if _, ok := allowed[id]; ok {
			out = append(out, id)
		}
	}
	return out
}

func (d Deps) userIDMayUseWorkstation(ctx context.Context, userID, wsID string, roles []string) bool {
	if userID == "" || wsID == "" {
		return false
	}
	if d.WSMembers != nil {
		if ok, _ := d.WSMembers.HasAccess(ctx, wsID, userID); ok {
			return true
		}
	}
	if d.WSShare == nil {
		return false
	}
	share, err := d.WSShare.Get(ctx, wsID)
	if err != nil {
		return false
	}
	if share.CreatedBy != "" && share.CreatedBy == userID {
		return true
	}
	if !share.IsPublic {
		return false
	}
	if len(roles) == 0 && d.Auth != nil {
		if u, err := d.Auth.Users().FindByID(ctx, userID); err == nil && u != nil {
			roles = u.Roles
		}
	}
	return workstation.RoleGranted(roles, share.Roles)
}

func (d Deps) canAccessWorkstation(r *http.Request, sess *auth.Session, wsID string) bool {
	scope := d.resolveScope(r.Context(), sess, "workstation.read")
	if scope == authz.ScopeALL {
		return true
	}
	if wsID == "" {
		return false
	}
	return d.userIDMayUseWorkstation(r.Context(), sess.UserID, wsID, sess.Roles)
}

func (d Deps) ensureWSAccessForEmployee(ctx context.Context, sess *auth.Session, wsID, ownerID string) error {
	if wsID == "" {
		return nil
	}
	if d.resolveScope(ctx, sess, "employee.write") == authz.ScopeALL {
		return nil
	}
	uid := ownerID
	if uid == "" {
		uid = sess.UserID
	}
	if !d.userIDMayUseWorkstation(ctx, uid, wsID, nil) {
		return employee.ErrWSAccessDenied
	}
	return nil
}

func (d Deps) handleMeEnhanced(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	grants, err := d.Auth.PermissionGrants(r.Context(), sess)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	u, _ := d.Auth.Users().FindByID(r.Context(), sess.UserID)
	display, email, status := "", "", auth.StatusActive
	if u != nil {
		display, email, status = u.DisplayName, u.Email, u.Status
	}
	perms := make([]map[string]string, 0, len(grants))
	for _, g := range grants {
		if g.Scope == "OWN" || g.Scope == "ASSIGNED" || g.Scope == "ALL" {
			perms = append(perms, map[string]string{"name": g.Code, "scope": g.Scope})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id": sess.UserID, "username": sess.Username, "display_name": display,
		"email": email, "status": status, "roles": sess.Roles, "permissions": perms,
		"user": map[string]any{
			"id": sess.UserID, "username": sess.Username, "display_name": display,
			"email": email, "status": status, "roles": sess.Roles,
		},
	})
}

func (d Deps) handleListUsers(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	list, err := d.Auth.Users().List(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	items := make([]map[string]any, 0, len(list))
	for _, u := range list {
		if !d.scopeAll(r, sess, "user.read") && (sess == nil || u.ID != sess.UserID) {
			continue
		}
		wsCount, empCount := 0, 0
		if d.WSMembers != nil {
			ms, _ := d.WSMembers.ListByUser(r.Context(), u.ID)
			wsCount = len(ms)
		}
		if d.Employees != nil {
			emps, _ := d.Employees.List(r.Context())
			for _, e := range emps {
				if e.OwnerUserID == u.ID {
					empCount++
				}
			}
		}
		items = append(items, map[string]any{
			"id": u.ID, "username": u.Username, "display_name": u.DisplayName,
			"email": u.Email, "status": u.Status, "roles": u.Roles,
			"workstation_count": wsCount, "employee_count": empCount,
			"last_login_at": u.LastLoginAt, "created_at": u.CreatedAt,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (d Deps) handleCreateUser(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	var req struct {
		Username    string   `json:"username"`
		Password    string   `json:"password"`
		DisplayName string   `json:"display_name"`
		Email       string   `json:"email"`
		Roles       []string `json:"roles"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "无效请求体")
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	if len(req.Username) < 3 || len(req.Password) < 8 {
		writeErr(w, http.StatusBadRequest, "用户名至少 3 位，密码至少 8 位")
		return
	}
	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	roles := normalizedRoles(req.Roles)
	if !d.validateDelegation(r, sess, roles) {
		writeErr(w, http.StatusForbidden, "角色不存在或超出可分配范围")
		return
	}
	u := &auth.User{
		Username: req.Username, PasswordHash: hash, DisplayName: req.DisplayName,
		Email: req.Email, Status: auth.StatusActive, Roles: roles,
	}
	if err := d.Auth.Users().Create(r.Context(), u); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if d.Audit != nil {
		d.Audit.Log(r.Context(), "USER", sess.UserID, "user.create", "success", clientIP(r), map[string]string{"id": u.ID, "username": u.Username})
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"id": u.ID, "username": u.Username, "display_name": u.DisplayName, "roles": u.Roles, "status": u.Status,
	})
}

// Users can access their own profile without account-management permissions.
// Existing MFA requirements still apply to administrator accounts.
func (d Deps) requireSelfOrUserPerm(code string, next authed) http.HandlerFunc {
	protected := d.requirePerm(code, next)
	return d.requireAuth(func(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
		mfaComplete := !sess.MFARequired || (sess.MFAAuthenticated && d.Approvals != nil && d.Approvals.TOTPEnabled(r.Context(), sess.UserID))
		if r.PathValue("id") == sess.UserID && mfaComplete {
			next(w, r, sess)
			return
		}
		protected(w, r)
	})
}

func (d Deps) handleGetUser(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	u, err := d.Auth.Users().FindByID(r.Context(), r.PathValue("id"))
	if err != nil || u == nil {
		writeErr(w, http.StatusNotFound, "用户不存在")
		return
	}
	if !d.scopeAll(r, sess, "user.read") && (sess == nil || u.ID != sess.UserID) {
		writeErr(w, http.StatusNotFound, "用户不存在")
		return
	}
	type wsGrant struct {
		WorkstationID string `json:"workstation_id"`
		Name          string `json:"name"`
		Role          string `json:"role"`
	}
	var members []wsGrant
	if d.WSMembers != nil {
		rows, _ := d.WSMembers.ListByUser(r.Context(), u.ID)
		for _, m := range rows {
			name := m.WorkstationID
			if d.Workstations != nil && d.Workstations.Meta != nil {
				if n := d.Workstations.Meta.GetName(r.Context(), m.WorkstationID); n != "" {
					name = n
				}
			}
			members = append(members, wsGrant{WorkstationID: m.WorkstationID, Name: name, Role: m.Role})
		}
	}
	if d.WSShare != nil {
		seen := map[string]struct{}{}
		for _, m := range members {
			seen[m.WorkstationID] = struct{}{}
		}
		pubs, _ := d.WSShare.ListPublic(r.Context())
		for _, sh := range pubs {
			if _, ok := seen[sh.WorkstationID]; ok || !workstation.RoleGranted(u.Roles, sh.Roles) {
				continue
			}
			name := sh.WorkstationID
			if d.Workstations != nil && d.Workstations.Meta != nil {
				if n := d.Workstations.Meta.GetName(r.Context(), sh.WorkstationID); n != "" {
					name = n
				}
			}
			members = append(members, wsGrant{WorkstationID: sh.WorkstationID, Name: name, Role: "角色授权"})
		}
	}
	var emps []*employee.Employee
	if d.Employees != nil {
		all, _ := d.Employees.List(r.Context())
		for _, e := range all {
			if e.OwnerUserID == u.ID {
				emps = append(emps, e)
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id": u.ID, "username": u.Username, "display_name": u.DisplayName,
		"email": u.Email, "status": u.Status, "roles": u.Roles,
		"last_login_at": u.LastLoginAt, "created_at": u.CreatedAt,
		"workstations": members, "employees": emps,
	})
}

func (d Deps) handlePatchUser(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	u, err := d.Auth.Users().FindByID(r.Context(), r.PathValue("id"))
	if err != nil || u == nil {
		writeErr(w, http.StatusNotFound, "用户不存在")
		return
	}
	// 防垂直提权与账号夺取：
	// 1. 若目标账号是超级管理员，操作者必须也是超级管理员
	if containsRole(u.Roles, "SUPER_ADMIN") && !isSuperAdmin(sess) {
		writeErr(w, http.StatusForbidden, "只有超级管理员可以修改超级管理员账号")
		return
	}
	if !d.scopeAll(r, sess, "user.update") && u.ID != sess.UserID {
		writeErr(w, http.StatusForbidden, "无权修改其他用户")
		return
	}
	oldName, oldEmail := u.DisplayName, u.Email
	oldRoles := append([]string(nil), u.Roles...)
	var req struct {
		DisplayName *string  `json:"display_name"`
		Email       *string  `json:"email"`
		Roles       []string `json:"roles"`
		Password    *string  `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "无效请求体")
		return
	}
	if req.Roles != nil {
		req.Roles = normalizedRoles(req.Roles)
		if u.ID == sess.UserID || containsRole(u.Roles, "SUPER_ADMIN") || !d.scopeAll(r, sess, "user.grant") || !d.validateDelegation(r, sess, req.Roles) || !d.validateDelegation(r, sess, u.Roles) {
			writeErr(w, 403, "无权调整此账号的角色或所选角色超出可分配范围")
			return
		}
	}
	if req.DisplayName != nil {
		u.DisplayName = *req.DisplayName
	}
	if req.Email != nil {
		u.Email = *req.Email
	}
	if req.Password != nil && *req.Password != "" {
		if len(*req.Password) < 8 || len(*req.Password) > 72 {
			writeErr(w, http.StatusBadRequest, "密码长度需为 8 至 72 字节")
			return
		}
		hash, err := auth.HashPassword(*req.Password)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		u.PasswordHash = hash
		u.FailedAttempts = 0
		u.LockedUntil = time.Time{}
	}
	if err := d.Auth.Users().Update(r.Context(), u); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if req.Roles != nil {
		if err := d.Auth.Users().SetRoles(r.Context(), u.ID, req.Roles); err != nil {
			writeErr(w, 400, "角色更新失败")
			return
		}
		u.Roles = req.Roles
	}
	if d.Audit != nil {
		parts := []string{
			audit.FormatChange("显示名", oldName, u.DisplayName),
			audit.FormatChange("邮箱", oldEmail, u.Email),
		}
		if req.Roles != nil {
			parts = append(parts, audit.FormatChange("角色", strings.Join(oldRoles, ","), strings.Join(u.Roles, ",")))
		}
		if req.Password != nil && *req.Password != "" {
			parts = append(parts, "密码：已重置（不记录明文）")
		}
		d.Audit.Log(r.Context(), "USER", sess.UserID, "user.update", "success", clientIP(r), map[string]string{
			"id": u.ID, "username": u.Username, "summary": audit.JoinSummary(parts...),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": u.ID, "username": u.Username, "roles": u.Roles, "status": u.Status})
}

func (d Deps) handleDisableUser(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	d.setUserStatus(w, r, sess, auth.StatusDisabled)
}

func (d Deps) handleEnableUser(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	d.setUserStatus(w, r, sess, auth.StatusActive)
}

func (d Deps) handleDeleteUser(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	id := r.PathValue("id")
	if id == sess.UserID {
		writeErr(w, http.StatusBadRequest, "不能删除当前登录用户")
		return
	}
	u, err := d.Auth.Users().FindByID(r.Context(), id)
	if err != nil || u == nil {
		writeErr(w, http.StatusNotFound, "用户不存在")
		return
	}
	// 防垂直越权：只有超级管理员可以删除超级管理员账号
	if containsRole(u.Roles, "SUPER_ADMIN") && !isSuperAdmin(sess) {
		writeErr(w, http.StatusForbidden, "只有超级管理员可以删除超级管理员账号")
		return
	}
	if !d.scopeAll(r, sess, "user.delete") && u.ID != sess.UserID {
		writeErr(w, http.StatusForbidden, "无权删除其他用户")
		return
	}
	if err := d.Auth.Users().SoftDelete(r.Context(), id); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if d.Audit != nil {
		d.Audit.Log(r.Context(), "USER", sess.UserID, "user.delete", "success", clientIP(r),
			map[string]string{
				"id": id, "username": u.Username,
				"summary": fmt.Sprintf("删除用户 %s", u.Username),
			})
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true", "id": id})
}

func (d Deps) setUserStatus(w http.ResponseWriter, r *http.Request, sess *auth.Session, status string) {
	u, err := d.Auth.Users().FindByID(r.Context(), r.PathValue("id"))
	if err != nil || u == nil {
		writeErr(w, http.StatusNotFound, "用户不存在")
		return
	}
	oldStatus := u.Status
	if !d.scopeAll(r, sess, "user.disable") && u.ID != sess.UserID {
		writeErr(w, http.StatusForbidden, "无权变更其他用户状态")
		return
	}
	if u.ID == sess.UserID && status == auth.StatusDisabled {
		writeErr(w, http.StatusBadRequest, "不能禁用当前登录用户")
		return
	}
	// 防垂直越权：只有超级管理员可以修改超级管理员账号状态
	if containsRole(u.Roles, "SUPER_ADMIN") && !isSuperAdmin(sess) {
		writeErr(w, http.StatusForbidden, "只有超级管理员可以修改超级管理员账号状态")
		return
	}
	u.Status = status
	if err := d.Auth.Users().Update(r.Context(), u); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	action := "user.enable"
	if status == auth.StatusDisabled {
		action = "user.disable"
	}
	if d.Audit != nil {
		d.Audit.Log(r.Context(), "USER", sess.UserID, action, "success", clientIP(r), map[string]string{
			"id": u.ID, "username": u.Username,
			"summary": audit.FormatChange("状态", oldStatus, status),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": u.ID, "status": u.Status})
}

func (d Deps) handleListRoles(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	roles, err := d.Auth.Users().ListRoles(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !d.scopeAll(r, sess, "role.read") && sess != nil {
		mine := map[string]struct{}{}
		for _, name := range sess.Roles {
			mine[name] = struct{}{}
		}
		filtered := roles[:0]
		for _, role := range roles {
			if _, ok := mine[role.Name]; ok {
				filtered = append(filtered, role)
			}
		}
		roles = filtered
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": roles})
}

func (d Deps) handleCreateRole(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	var req struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Grants      []struct {
			Permission string `json:"permission"`
			Code       string `json:"code"`
			Scope      string `json:"scope"`
		} `json:"grants"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "无效请求体")
		return
	}
	name := strings.ToUpper(strings.TrimSpace(req.Name))
	if len(name) < 2 || len(name) > 32 {
		writeErr(w, http.StatusBadRequest, "角色标识需 2–32 个字符")
		return
	}
	for _, c := range name {
		if !((c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
			writeErr(w, http.StatusBadRequest, "角色标识仅允许大写字母、数字与下划线")
			return
		}
	}
	grants := make([]auth.PermissionGrant, 0, len(req.Grants))
	for _, g := range req.Grants {
		code := strings.TrimSpace(g.Permission)
		if code == "" {
			code = strings.TrimSpace(g.Code)
		}
		if code == "" {
			continue
		}
		scope := strings.ToUpper(strings.TrimSpace(g.Scope))
		if scope == "" {
			scope = "NONE"
		}
		grants = append(grants, auth.PermissionGrant{Code: code, Scope: scope})
	}
	if !d.validateRoleGrants(r, sess, grants) {
		writeErr(w, 403, "权限码、范围无效或超出可授予范围")
		return
	}
	if err := d.Auth.Users().CreateRole(r.Context(), name, strings.TrimSpace(req.Description), grants); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if d.Audit != nil {
		d.Audit.Log(r.Context(), "USER", sess.UserID, "role.create", "success", clientIP(r),
			map[string]string{
				"role":    name,
				"summary": fmt.Sprintf("新建角色 %s（%s），权限 %d 项", name, strings.TrimSpace(req.Description), len(grants)),
			})
	}
	writeJSON(w, http.StatusCreated, map[string]any{"name": name, "description": req.Description, "grants": grants})
}

func (d Deps) handleDeleteRole(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	name := strings.ToUpper(strings.TrimSpace(r.PathValue("name")))
	if name == "" {
		writeErr(w, http.StatusBadRequest, "需要角色名")
		return
	}
	if auth.IsBuiltInRole(name) {
		writeErr(w, http.StatusBadRequest, "内置角色不可删除")
		return
	}
	if !d.validateDelegation(r, sess, []string{name}) {
		writeErr(w, 403, "无权删除此角色")
		return
	}
	if err := d.Auth.Users().DeleteRole(r.Context(), name); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if d.Audit != nil {
		d.Audit.Log(r.Context(), "USER", sess.UserID, "role.delete", "success", clientIP(r),
			map[string]string{"role": name})
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true", "name": name})
}

func (d Deps) handleListPermissionsCatalog(w http.ResponseWriter, r *http.Request, _ *auth.Session) {
	perms, err := d.Auth.Users().ListAllPermissions(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": perms})
}

func (d Deps) handlePatchRolePerms(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	var req struct {
		Permission string `json:"permission"`
		Scope      string `json:"scope"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Permission == "" {
		writeErr(w, http.StatusBadRequest, "需要 permission 与 scope")
		return
	}
	role := strings.ToUpper(strings.TrimSpace(r.PathValue("name")))
	if role == "SUPER_ADMIN" || !d.validateDelegation(r, sess, []string{role}) {
		writeErr(w, 403, "无权调整此角色")
		return
	}
	oldScope := "（未授权）"
	if roles, err := d.Auth.Users().ListRoles(r.Context()); err == nil {
		for _, ri := range roles {
			if !strings.EqualFold(ri.Name, role) {
				continue
			}
			for _, g := range ri.Grants {
				if g.Code == req.Permission {
					if g.Scope != "" {
						oldScope = scopeLabelCN(g.Scope)
					}
				}
			}
		}
	}
	newScope := strings.ToUpper(strings.TrimSpace(req.Scope))
	if !d.validateRoleGrants(r, sess, []auth.PermissionGrant{{Code: req.Permission, Scope: newScope}}) {
		writeErr(w, 403, "权限码、范围无效或超出可授予范围")
		return
	}
	if err := d.Auth.Users().SetRolePermissionScope(r.Context(), role, req.Permission, newScope); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if d.Audit != nil {
		d.Audit.Log(r.Context(), "USER", sess.UserID, "role.update", "success", clientIP(r), map[string]string{
			"role": role, "permission": req.Permission,
			"before": oldScope, "after": scopeLabelCN(newScope),
			"summary": fmt.Sprintf("角色 %s 的权限 %s：范围 %s → %s", role, req.Permission, oldScope, scopeLabelCN(newScope)),
		})
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

func cleanGrantRoles(roles []string) []string {
	seen := map[string]struct{}{}
	var out []string
	for _, role := range roles {
		role = strings.TrimSpace(role)
		if role == "" {
			continue
		}
		key := strings.ToUpper(role)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, role)
	}
	return out
}

func (d Deps) workstationCreatedBy(ctx context.Context, wsID string) string {
	if d.WSShare == nil || wsID == "" {
		return ""
	}
	share, err := d.WSShare.Get(ctx, wsID)
	if err != nil {
		return ""
	}
	return share.CreatedBy
}

func (d Deps) canManageWorkstationShare(ctx context.Context, sess *auth.Session, wsID string) bool {
	createdBy := d.workstationCreatedBy(ctx, wsID)
	return createdBy != "" && sess != nil && createdBy == sess.UserID && d.resolveScope(ctx, sess, "workstation.write") != authz.ScopeNONE
}

// canWriteWorkstation 按 workstation.write 的范围判断。ALL 可写全部；OWN 只能写自己创建的。
func (d Deps) canWriteWorkstation(r *http.Request, sess *auth.Session, wsID string) bool {
	switch d.resolveScope(r.Context(), sess, "workstation.write") {
	case authz.ScopeALL:
		return true
	case authz.ScopeOWN, authz.ScopeASSIGNED:
		createdBy := d.workstationCreatedBy(r.Context(), wsID)
		return createdBy != "" && sess != nil && createdBy == sess.UserID
	default:
		return false
	}
}

func (d Deps) handleGetWSSharing(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	wsID := r.PathValue("id")
	if !d.canAccessWorkstation(r, sess, wsID) && !d.canManageWorkstationShare(r.Context(), sess, wsID) {
		writeErr(w, http.StatusNotFound, "工作站不存在或无权限")
		return
	}
	share := workstation.Share{WorkstationID: wsID}
	if d.WSShare != nil {
		if got, err := d.WSShare.Get(r.Context(), wsID); err == nil {
			share = got
		}
	}
	canManage := d.canManageWorkstationShare(r.Context(), sess, wsID)
	type memberView struct {
		UserID      string `json:"user_id"`
		DisplayName string `json:"display_name"`
		Username    string `json:"username"`
		Role        string `json:"role"`
	}
	var members []memberView
	if d.WSMembers != nil {
		rows, _ := d.WSMembers.ListByWorkstation(r.Context(), wsID)
		for _, m := range rows {
			item := memberView{UserID: m.UserID, Role: m.Role}
			if d.Auth != nil {
				if u, err := d.Auth.Users().FindByID(r.Context(), m.UserID); err == nil && u != nil {
					item.DisplayName = u.DisplayName
					item.Username = u.Username
				}
			}
			members = append(members, item)
		}
	}
	var users []map[string]string
	if canManage && d.Auth != nil {
		list, _ := d.Auth.Users().List(r.Context())
		for _, u := range list {
			users = append(users, map[string]string{
				"id": u.ID, "username": u.Username, "display_name": u.DisplayName,
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"workstation_id":     wsID,
		"is_public":          share.IsPublic,
		"grant_roles":        share.Roles,
		"created_by_user_id": share.CreatedBy,
		"can_manage":         canManage,
		"members":            members,
		"users":              users,
	})
}

func (d Deps) handlePutWSSharing(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	wsID := r.PathValue("id")
	if !d.canManageWorkstationShare(r.Context(), sess, wsID) {
		writeErr(w, http.StatusForbidden, "只有工作站创建者可以调整授权")
		return
	}
	var req struct {
		Public        bool     `json:"public"`
		GrantRoles    []string `json:"grant_roles"`
		MemberUserIDs []string `json:"member_user_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "无效请求体")
		return
	}
	roles := cleanGrantRoles(req.GrantRoles)
	if req.Public && len(roles) == 0 {
		writeErr(w, http.StatusBadRequest, "公用工作站请至少选择一个默认授权角色")
		return
	}
	if !req.Public {
		roles = nil
	}
	if d.WSShare != nil {
		share, _ := d.WSShare.Get(r.Context(), wsID)
		share.WorkstationID = wsID
		share.IsPublic = req.Public
		share.Roles = roles
		if share.CreatedBy == "" {
			share.CreatedBy = sess.UserID
		}
		if err := d.WSShare.Save(r.Context(), share); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	if d.WSMembers != nil {
		want := map[string]struct{}{sess.UserID: {}}
		for _, id := range req.MemberUserIDs {
			id = strings.TrimSpace(id)
			if id != "" {
				want[id] = struct{}{}
			}
		}
		current, _ := d.WSMembers.ListByWorkstation(r.Context(), wsID)
		for _, m := range current {
			if _, ok := want[m.UserID]; ok || m.UserID == shareCreator(d, r, wsID) {
				continue
			}
			_ = d.WSMembers.Remove(r.Context(), wsID, m.UserID)
		}
		creator := d.workstationCreatedBy(r.Context(), wsID)
		if creator == "" {
			creator = sess.UserID
		}
		_ = d.WSMembers.Upsert(r.Context(), &wsmember.Membership{
			WorkstationID: wsID, UserID: creator, Role: wsmember.RoleOwner, Status: wsmember.StatusActive,
		})
		for id := range want {
			if id == creator {
				continue
			}
			_ = d.WSMembers.Upsert(r.Context(), &wsmember.Membership{
				WorkstationID: wsID, UserID: id, Role: wsmember.RoleMember, Status: wsmember.StatusActive,
			})
		}
	}
	d.auditUser(r, sess, "workstation.sharing.update", map[string]string{
		"workstation_id": wsID,
		"public":         fmt.Sprintf("%v", req.Public),
		"roles":          strings.Join(roles, ","),
	})
	d.handleGetWSSharing(w, r, sess)
}

func shareCreator(d Deps, r *http.Request, wsID string) string {
	return d.workstationCreatedBy(r.Context(), wsID)
}

func (d Deps) handleListWSMembers(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	wsID := r.PathValue("id")
	if !d.canAccessWorkstation(r, sess, wsID) {
		writeErr(w, http.StatusNotFound, "工作站不存在或无权限")
		return
	}
	if d.WSMembers == nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": []any{}})
		return
	}
	items, err := d.WSMembers.ListByWorkstation(r.Context(), wsID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (d Deps) handleAddWSMember(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	wsID := r.PathValue("id")
	if !d.canManageWorkstationShare(r.Context(), sess, wsID) {
		writeErr(w, http.StatusForbidden, "只有工作站创建者可以调整授权")
		return
	}
	var req struct {
		UserID string `json:"user_id"`
		Role   string `json:"role"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.UserID == "" {
		writeErr(w, http.StatusBadRequest, "需要 user_id")
		return
	}
	if req.Role == "" {
		req.Role = wsmember.RoleMember
	}
	if d.WSMembers == nil {
		writeErr(w, http.StatusServiceUnavailable, "成员存储未就绪")
		return
	}
	m := &wsmember.Membership{WorkstationID: wsID, UserID: req.UserID, Role: req.Role, Status: wsmember.StatusActive}
	if err := d.WSMembers.Upsert(r.Context(), m); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	d.auditUser(r, sess, "workstation.member.add", map[string]string{
		"workstation_id": wsID, "user_id": req.UserID, "role": req.Role,
	})
	writeJSON(w, http.StatusCreated, m)
}

func (d Deps) handleRemoveWSMember(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.WSMembers == nil {
		writeErr(w, http.StatusServiceUnavailable, "成员存储未就绪")
		return
	}
	wsID := r.PathValue("id")
	userID := r.PathValue("userId")
	if !d.canManageWorkstationShare(r.Context(), sess, wsID) {
		writeErr(w, http.StatusForbidden, "只有工作站创建者可以调整授权")
		return
	}
	if userID == d.workstationCreatedBy(r.Context(), wsID) {
		writeErr(w, http.StatusBadRequest, "不能取消创建者自己的授权")
		return
	}
	if err := d.WSMembers.Remove(r.Context(), wsID, userID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	d.auditUser(r, sess, "workstation.member.remove", map[string]string{
		"workstation_id": wsID, "user_id": userID,
	})
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

func (d Deps) handleListQuotas(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.Quota == nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": []any{}})
		return
	}
	items, err := d.Quota.Store().ListPolicies(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !d.scopeAll(r, sess, "quota.read") {
		visible := items[:0]
		for _, p := range items {
			if p != nil && d.quotaVisible(r, sess, "quota.read", p.ResourceType, p.ResourceID) {
				visible = append(visible, p)
			}
		}
		items = visible
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// handleMyQuota 当前登录用户的月度 Token 用量与有效限额。
func (d Deps) handleMyQuota(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	writeJSON(w, http.StatusOK, d.buildMyQuota(r, sess))
}

// buildMyQuota 组装当前用户配额快照（仪表盘 /me 共用）。
func (d Deps) buildMyQuota(r *http.Request, sess *auth.Session) map[string]any {
	out := map[string]any{
		"user_id":               sess.UserID,
		"period_type":           quota.PeriodMonthly,
		"tokens_used":           int64(0),
		"requests_used":         int64(0),
		"token_limit":           int64(0),
		"request_limit":         int64(0),
		"role_token_limit":      int64(0),
		"exception_token_limit": int64(0),
		"extra_token_limit":     int64(0),
		"has_exception":         false,
		"has_extra":             false,
		"unlimited":             true,
		"source":                "none",
		"source_role":           "",
		"usage_percent":         float64(0),
		"remaining":             int64(0),
	}
	if d.Quota == nil || sess == nil || sess.UserID == "" {
		return out
	}
	ctx := r.Context()
	roles := sess.Roles
	if u, err := d.Auth.Users().FindByID(ctx, sess.UserID); err == nil && u != nil && len(u.Roles) > 0 {
		roles = u.Roles
	}
	usage, err := d.Quota.Store().GetUsage(ctx, quota.TypeUser, sess.UserID, quota.PeriodMonthly)
	if err == nil && usage != nil {
		out["tokens_used"] = usage.TokensUsed
		out["requests_used"] = usage.RequestsUsed
		out["period_key"] = usage.PeriodKey
	}
	eff, err := d.Quota.ResolveEffective(ctx, sess.UserID, roles)
	if err != nil || eff == nil {
		return out
	}
	out["unlimited"] = eff.Unlimited
	out["token_limit"] = eff.TokenLimit
	out["request_limit"] = eff.RequestLimit
	out["role_token_limit"] = eff.RoleTokenLimit
	out["exception_token_limit"] = eff.ExceptionTokenLimit
	out["extra_token_limit"] = eff.ExtraTokenLimit
	out["has_exception"] = eff.HasException
	out["has_extra"] = eff.HasExtra
	out["source"] = eff.Source
	out["source_role"] = eff.SourceRole
	used, _ := out["tokens_used"].(int64)
	if eff.TokenLimit > 0 {
		pct := float64(used) / float64(eff.TokenLimit) * 100
		if pct > 100 {
			pct = 100
		}
		out["usage_percent"] = pct
		rem := eff.TokenLimit - used
		if rem < 0 {
			rem = 0
		}
		out["remaining"] = rem
		out["unlimited"] = false
	}
	return out
}

func (d Deps) handleUpsertQuota(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.Quota == nil {
		writeErr(w, http.StatusServiceUnavailable, "配额服务未就绪")
		return
	}
	var p quota.Policy
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeErr(w, http.StatusBadRequest, "无效请求体")
		return
	}
	if p.ResourceType == "" || p.ResourceID == "" {
		writeErr(w, http.StatusBadRequest, "需要 resource_type 与 resource_id")
		return
	}
	switch p.ResourceType {
	case quota.TypeUser, quota.TypeUserBonus, quota.TypeWorkstation, quota.TypeEmployee, quota.TypeRole:
	default:
		writeErr(w, http.StatusBadRequest, "resource_type 须为 USER / USER_BONUS / WORKSTATION / DIGITAL_EMPLOYEE / ROLE")
		return
	}
	if p.ResourceType == quota.TypeRole {
		p.ResourceID = strings.ToUpper(strings.TrimSpace(p.ResourceID))
	}
	if !d.quotaVisible(r, sess, "quota.update", p.ResourceType, p.ResourceID) {
		writeErr(w, http.StatusForbidden, "无权修改该配额")
		return
	}
	p.Enabled = true
	beforeLimit := "（未设置）"
	if old, err := d.Quota.Store().GetPolicy(r.Context(), p.ResourceType, p.ResourceID, quota.PeriodMonthly); err == nil && old != nil {
		beforeLimit = strconv.FormatInt(old.TokenLimit, 10)
	}
	if err := d.Quota.Store().UpsertPolicy(r.Context(), &p); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	afterLimit := strconv.FormatInt(p.TokenLimit, 10)
	d.auditUser(r, sess, "quota.upsert", map[string]string{
		"resource_type": p.ResourceType,
		"resource_id":   p.ResourceID,
		"token_limit":   afterLimit,
		"before":        beforeLimit,
		"after":         afterLimit,
		"summary":       fmt.Sprintf("%s %s 月度 Token 限额：%s → %s", p.ResourceType, p.ResourceID, beforeLimit, afterLimit),
	})
	writeJSON(w, http.StatusOK, p)
}

func (d Deps) handleDeleteQuota(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.Quota == nil {
		writeErr(w, http.StatusServiceUnavailable, "配额服务未就绪")
		return
	}
	resourceType := strings.TrimSpace(r.URL.Query().Get("resource_type"))
	resourceID := strings.TrimSpace(r.URL.Query().Get("resource_id"))
	period := strings.TrimSpace(r.URL.Query().Get("period_type"))
	if period == "" {
		period = quota.PeriodMonthly
	}
	if resourceType == "" || resourceID == "" {
		writeErr(w, http.StatusBadRequest, "需要 resource_type 与 resource_id")
		return
	}
	if resourceType == quota.TypeRole {
		writeErr(w, http.StatusBadRequest, "角色预设不可删除，请直接改限额")
		return
	}
	switch resourceType {
	case quota.TypeUser, quota.TypeUserBonus, quota.TypeWorkstation, quota.TypeEmployee:
	default:
		writeErr(w, http.StatusBadRequest, "resource_type 无效")
		return
	}
	if !d.quotaVisible(r, sess, "quota.update", resourceType, resourceID) {
		writeErr(w, http.StatusForbidden, "无权删除该配额")
		return
	}
	detail := fmt.Sprintf("删除 %s %s 的 %s 配额策略", resourceType, resourceID, period)
	if old, err := d.Quota.Store().GetPolicy(r.Context(), resourceType, resourceID, period); err == nil && old != nil {
		detail = fmt.Sprintf("删除 %s %s 的 %s 配额（原 Token 限额 %d）", resourceType, resourceID, period, old.TokenLimit)
	}
	if err := d.Quota.Store().DeletePolicy(r.Context(), resourceType, resourceID, period); err != nil {
		if err == quota.ErrNotFound {
			writeErr(w, http.StatusNotFound, "策略不存在")
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	d.auditUser(r, sess, "quota.delete", map[string]string{
		"resource_type": resourceType,
		"resource_id":   resourceID,
		"period_type":   period,
		"summary":       detail,
	})
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}
