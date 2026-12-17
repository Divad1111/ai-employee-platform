package mcp

import (
	"context"
	"testing"
)

func TestServiceAccessAndExportAreSeparate(t *testing.T) {
	s := &MCPServer{CreatedBy: "owner", AccessRoles: []string{"READER"}, ExportRoles: []string{"EXPORTER"}}
	for _, tc := range []struct {
		name                   string
		p                      Principal
		manage, access, export bool
	}{
		{"anonymous", Principal{}, false, false, false},
		{"owner", Principal{UserID: "owner", ManageOwn: true}, true, true, true},
		{"admin without grant", Principal{UserID: "admin", Roles: []string{"ADMIN"}}, false, false, false},
		{"custom manager", Principal{UserID: "other", ManageAll: true}, true, true, true},
		{"reader", Principal{UserID: "reader", Roles: []string{"READER"}}, false, true, false},
		{"export only", Principal{UserID: "exporter", Roles: []string{"EXPORTER"}}, false, false, false},
		{"both", Principal{UserID: "both", Roles: []string{"READER", "EXPORTER"}}, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if s.CanManage(tc.p) != tc.manage || s.CanAccess(tc.p) != tc.access || s.CanExport(tc.p) != tc.export {
				t.Fatal("incorrect service grants")
			}
		})
	}
	registry := NewService(NewMemoryStore(), nil)
	for _, id := range []string{"mcp-workflow", "mcp-collector"} {
		builtin, err := registry.GetServer(context.Background(), id)
		if err != nil || !builtin.CanExport(Principal{UserID: "new-user", Roles: []string{"future-role"}}) {
			t.Fatal("builtin must default to all roles")
		}
	}
}
