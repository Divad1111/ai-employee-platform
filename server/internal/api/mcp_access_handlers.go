package api

import (
	"fmt"
	"net/http"

	"github.com/ai-employee-platform/server/internal/auth"
	"github.com/ai-employee-platform/server/internal/mcp"
)

func mcpPrincipal(sess *auth.Session) mcp.Principal {
	return mcp.Principal{UserID: sess.UserID, Roles: sess.Roles}
}

func (d Deps) validateMCPRoles(r *http.Request, in mcp.CreateServerInput) error {
	roles, err := d.Auth.Users().ListRoles(r.Context())
	if err != nil {
		return fmt.Errorf("读取角色失败")
	}
	known := map[string]bool{"*": true}
	for _, role := range roles {
		known[role.Name] = true
	}
	for _, list := range [][]string{in.AccessRoles, in.ExportRoles} {
		if len(list) > len(known) {
			return fmt.Errorf("角色列表过长")
		}
		seen := map[string]bool{}
		for _, name := range list {
			if !known[name] || seen[name] {
				return fmt.Errorf("角色不存在或重复：%s", name)
			}
			seen[name] = true
		}
	}
	return nil
}

func (d Deps) handleMCPRoleOptions(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	roles, err := d.Auth.Users().ListRoles(r.Context())
	if err != nil {
		writeErr(w, 500, "读取角色失败")
		return
	}
	items := []map[string]string{}
	for _, role := range roles {
		items = append(items, map[string]string{"name": role.Name, "description": role.Description})
	}
	writeJSON(w, 200, map[string]any{"items": items})
}

func (d Deps) requireMCPManager(w http.ResponseWriter, r *http.Request, sess *auth.Session, id string) bool {
	srv, err := d.MCP.GetServer(r.Context(), id)
	if err != nil || !srv.CanManage(mcpPrincipal(sess)) {
		writeErr(w, http.StatusForbidden, "仅服务创建者或管理员可修改此 MCP 服务")
		return false
	}
	return true
}

func mcpServerView(srv *mcp.MCPServer, p mcp.Principal) *mcp.MCPServer {
	copy := *srv
	copy.ManageAllowed, copy.CanUse, copy.CanDownload = srv.CanManage(p), srv.CanAccess(p), srv.CanExport(p)
	if !copy.ManageAllowed {
		copy.Config, copy.Endpoint = nil, ""
	}
	return &copy
}

func (d Deps) employeeCanAccessMCP(r *http.Request, userID, serverID string) bool {
	u, err := d.Auth.Users().FindByID(r.Context(), userID)
	if err != nil || u == nil || u.Status != auth.StatusActive {
		return false
	}
	srv, err := d.MCP.GetServer(r.Context(), serverID)
	return err == nil && srv.Status == mcp.StatusActive && srv.CanAccess(mcp.Principal{UserID: u.ID, Roles: u.Roles})
}
