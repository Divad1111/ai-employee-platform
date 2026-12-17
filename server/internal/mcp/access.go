package mcp

import (
	"context"
	"github.com/ai-employee-platform/server/internal/auth"
)

// Principal is resolved from the current user record, never from client input.
type Principal struct {
	UserID    string
	Roles     []string
	ManageAll bool
	ManageOwn bool
}

func NewPrincipal(id string, roles []string, grants []auth.PermissionGrant) Principal {
	p := Principal{UserID: id, Roles: roles}
	for _, g := range grants {
		if g.Code == "mcp.manage" || g.Code == "*" {
			p.ManageAll = p.ManageAll || g.Scope == "ALL"
			p.ManageOwn = p.ManageOwn || g.Scope == "OWN"
		}
	}
	return p
}

func (s *MCPServer) CanManage(p Principal) bool {
	return p.UserID != "" && (p.ManageAll || p.ManageOwn && s.CreatedBy != "" && s.CreatedBy == p.UserID)
}

func roleAllowed(allowed, roles []string) bool {
	for _, a := range allowed {
		if a == "*" {
			return true
		}
		for _, r := range roles {
			if a == r {
				return true
			}
		}
	}
	return false
}

func (s *MCPServer) CanAccess(p Principal) bool {
	return p.UserID != "" && (s.CanManage(p) || roleAllowed(s.AccessRoles, p.Roles))
}

func (s *MCPServer) CanExport(p Principal) bool {
	return s.CanAccess(p) && (s.CanManage(p) || roleAllowed(s.ExportRoles, p.Roles))
}

func (s *Service) Principal(ctx context.Context, userID string) (Principal, error) {
	if s.ResolvePrincipal != nil {
		return s.ResolvePrincipal(ctx, userID)
	}
	// Without a role resolver only public grants apply.
	return Principal{UserID: userID}, nil
}

func (s *Service) UserCanAccess(ctx context.Context, userID, serverID string, export bool) bool {
	p, err := s.Principal(ctx, userID)
	if err != nil {
		return false
	}
	srv, err := s.GetServer(ctx, serverID)
	if err != nil || srv.Status != StatusActive {
		return false
	}
	if export {
		return srv.CanExport(p)
	}
	return srv.CanAccess(p)
}
