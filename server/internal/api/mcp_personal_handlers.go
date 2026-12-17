package api

import (
	"encoding/json"
	"github.com/ai-employee-platform/server/internal/auth"
	"github.com/ai-employee-platform/server/internal/mcp"
	"net/http"
)

func (d Deps) handlePersonalMCPExportOptions(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.MCP == nil {
		writeErr(w, 503, "MCP 服务未就绪")
		return
	}
	servers, err := d.MCP.ListServers(r.Context())
	if err != nil {
		writeErr(w, 500, "读取服务失败")
		return
	}
	credentials, err := d.MCP.ListCredentials(r.Context(), "", "")
	if err != nil {
		writeErr(w, 500, "读取本人凭证失败")
		return
	}
	items := []map[string]any{}
	principal := d.mcpPrincipal(r, sess)
	for _, s := range servers {
		if s.Status == mcp.StatusActive && s.Transport != mcp.TransportStdio && s.CanExport(principal) {
			items = append(items, map[string]any{"id": s.ID, "name": s.Name, "server_type": s.ServerType, "transport": s.Transport})
		}
	}
	owned := []map[string]any{}
	for _, c := range credentials {
		if credentialOwnedBy(c, sess.UserID) {
			owned = append(owned, map[string]any{"id": c.ID, "credential_name": c.CredentialName, "provider": c.Provider, "auth_type": c.AuthType, "status": c.Status})
		}
	}
	writeJSON(w, 200, map[string]any{"servers": items, "credentials": owned})
}

func (d Deps) handleCreatePersonalMCPCredential(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.MCP == nil {
		writeErr(w, 503, "MCP 服务未就绪")
		return
	}
	var in mcp.CreateCredentialInput
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if json.NewDecoder(r.Body).Decode(&in) != nil {
		writeErr(w, 400, "无效凭证配置")
		return
	}
	in.OwnerType, in.OwnerID, in.CreatedBy = mcp.OwnerTypeUser, sess.UserID, sess.UserID
	c, err := d.MCP.CreateCredential(r.Context(), in)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	d.auditUser(r, sess, "mcp.credential.create", map[string]string{"credential_id": c.ID})
	writeJSON(w, 201, map[string]any{"credential": map[string]any{"id": c.ID, "credential_name": c.CredentialName, "provider": c.Provider, "auth_type": c.AuthType, "status": c.Status}})
}
