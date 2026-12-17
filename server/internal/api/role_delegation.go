package api

import (
	"net/http"
	"strings"

	"github.com/ai-employee-platform/server/internal/auth"
	"github.com/ai-employee-platform/server/internal/authz"
)

// Delegates can only confer grants they hold. OWN and ASSIGNED are not
// interchangeable, even where the scope resolver ranks one above the other.
func canDelegate(have []authz.Grant, grant auth.PermissionGrant) bool {
	if grant.Code == "" || grant.Code == "*" {
		return false
	}
	switch authz.Scope(grant.Scope) {
	case authz.ScopeNONE:
		return true
	case authz.ScopeOWN, authz.ScopeASSIGNED, authz.ScopeALL:
		current := authz.Resolve(have, grant.Code)
		return current == authz.ScopeALL || current == authz.Scope(grant.Scope)
	}
	return false
}

func canDelegateRole(have []authz.Grant, role auth.RoleInfo) bool {
	if role.Name == "SUPER_ADMIN" {
		return false
	}
	for _, g := range role.Grants {
		if !canDelegate(have, g) {
			return false
		}
	}
	return true
}

func (d Deps) validateDelegation(r *http.Request, sess *auth.Session, selected []string) bool {
	roles, err := d.Auth.Users().ListRoles(r.Context())
	if err != nil {
		return false
	}
	have, err := d.Auth.PermissionGrants(r.Context(), sess)
	if err != nil {
		return false
	}
	grants := toAuthzGrants(have)
	known := map[string]auth.RoleInfo{}
	for _, role := range roles {
		known[role.Name] = role
	}
	for _, name := range selected {
		role, ok := known[name]
		if !ok || !canDelegateRole(grants, role) {
			return false
		}
	}
	return len(selected) > 0
}

func (d Deps) validateRoleGrants(r *http.Request, sess *auth.Session, requested []auth.PermissionGrant) bool {
	catalog, err := d.Auth.Users().ListAllPermissions(r.Context())
	if err != nil {
		return false
	}
	known := map[string]bool{}
	for _, p := range catalog {
		known[p.Code] = true
	}
	have, err := d.Auth.PermissionGrants(r.Context(), sess)
	if err != nil {
		return false
	}
	grants := toAuthzGrants(have)
	for _, g := range requested {
		if !known[g.Code] || !canDelegate(grants, g) {
			return false
		}
		switch g.Code {
		case "user.grant", "mcp.grant", "collector.grant":
			if g.Scope != "ALL" && g.Scope != "NONE" {
				return false
			}
		case "mcp.manage":
			if g.Scope == "ASSIGNED" {
				return false
			}
		}
		delete(known, g.Code)
	}
	return true
}

func normalizedRoles(roles []string) []string {
	var out []string
	for _, name := range roles {
		name = strings.ToUpper(strings.TrimSpace(name))
		if name != "" && !containsRole(out, name) {
			out = append(out, name)
		}
	}
	if len(out) == 0 {
		return []string{"USER"}
	}
	return out
}
