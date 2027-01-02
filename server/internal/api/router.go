// Package api 提供 Admin REST HTTP 路由与 SSE。
// 设计依据：设计文档 §77、§105、§106。
package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ai-employee-platform/server/internal/approval"
	"github.com/ai-employee-platform/server/internal/artifact"
	"github.com/ai-employee-platform/server/internal/audit"
	"github.com/ai-employee-platform/server/internal/auth"
	"github.com/ai-employee-platform/server/internal/authz"
	"github.com/ai-employee-platform/server/internal/automation"
	"github.com/ai-employee-platform/server/internal/backup"
	"github.com/ai-employee-platform/server/internal/certca"
	"github.com/ai-employee-platform/server/internal/collector"
	"github.com/ai-employee-platform/server/internal/config"
	"github.com/ai-employee-platform/server/internal/employee"

	"github.com/ai-employee-platform/server/internal/enrollment"
	"github.com/ai-employee-platform/server/internal/eventbus"
	"github.com/ai-employee-platform/server/internal/feishu"
	"github.com/ai-employee-platform/server/internal/infrastructure"
	"github.com/ai-employee-platform/server/internal/job"
	"github.com/ai-employee-platform/server/internal/jobinput"
	"github.com/ai-employee-platform/server/internal/mcp"
	"github.com/ai-employee-platform/server/internal/mcpauth"
	"github.com/ai-employee-platform/server/internal/message"
	"github.com/ai-employee-platform/server/internal/metrics"
	"github.com/ai-employee-platform/server/internal/notification"
	"github.com/ai-employee-platform/server/internal/permission"
	"github.com/ai-employee-platform/server/internal/quota"
	"github.com/ai-employee-platform/server/internal/registry"
	"github.com/ai-employee-platform/server/internal/scheduler"
	"github.com/ai-employee-platform/server/internal/secret"
	"github.com/ai-employee-platform/server/internal/session"
	"github.com/ai-employee-platform/server/internal/tokenusage"
	"github.com/ai-employee-platform/server/internal/workflowmcp"
	"github.com/ai-employee-platform/server/internal/workspace"
	"github.com/ai-employee-platform/server/internal/workstation"
	"github.com/ai-employee-platform/server/internal/wsmember"
)

// Deps HTTP API 依赖。
type Deps struct {
	Config *config.Config
	Auth   *auth.Service

	Enrollment      *enrollment.Service
	EnrollmentIPs   EnrollmentIPStore
	CA              *certca.Authority
	Employees       *employee.Service
	Workspaces      *workspace.Service
	Workstations    *workstation.Service
	Sessions        *session.Service
	Jobs            *job.Service
	InputFiles      *jobinput.Store
	TokenUsage      *tokenusage.Service
	Messages        *message.Service
	Bus             *eventbus.Bus
	Audit           audit.Store
	Feishu          *feishu.Service
	Scheduler       *scheduler.Service
	Notify          *notification.Service
	Secrets         secret.Store
	SecretMgr       *secret.Manager
	Permission      *permission.Engine
	PermissionStore permission.Store
	Approvals       *approval.Service
	Artifacts       *artifact.Service
	OutputUploaded  func(context.Context, string)
	Registry        *registry.Service
	Metrics         *metrics.Registry
	WorkflowMCP     *workflowmcp.Service
	MCPAuth         *mcpauth.Service
	MCP             *mcp.Service
	Collector       *collector.Service
	SkillSyncer     SkillSyncer
	Automation      *automation.Service
	WSMembers       wsmember.Store
	WSShare         workstation.ShareStore
	Quota           *quota.Service
	Backup          *backup.Service
	Infrastructure  *infrastructure.Service
}

// SkillSyncer 向工作站推送技能包同步命令。
type SkillSyncer interface {
	SyncSkills(ctx context.Context, workstationID, employeeID string, skillIDs []string) error
}

// NewRouter 构造 HTTP 路由。
func NewRouter(d Deps) http.Handler {
	mux := http.NewServeMux()
	d.infrastructureRoutes(mux)
	d.collectorRoutes(mux)
	mux.HandleFunc("GET /api/integrations/workstation/jobs/{id}/inputs/{hash}", d.handleWorkstationJobInput)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	var setupMu sync.Mutex
	mux.HandleFunc("GET /api/setup/status", d.handleSetupStatus)
	mux.HandleFunc("POST /api/setup/init", func(w http.ResponseWriter, r *http.Request) {
		setupMu.Lock()
		defer setupMu.Unlock()
		d.handleSetupInit(w, r)
	})

	mux.HandleFunc("POST /api/auth/login", d.handleLogin)
	mux.HandleFunc("POST /api/auth/logout", d.requireAuth(d.handleLogout))
	mux.HandleFunc("GET /api/auth/me", d.requireAuth(d.handleMeEnhanced))
	mux.HandleFunc("GET /api/me", d.requireAuth(d.handleMeEnhanced))

	// 用户 / 角色 / 配额（§35）
	mux.HandleFunc("GET /api/users", d.requirePerm("user.read", d.handleListUsers))
	mux.HandleFunc("POST /api/users", d.requirePerm("user.create", d.onlyAll("user.create", d.handleCreateUser)))
	mux.HandleFunc("GET /api/users/{id}", d.requireSelfOrUserPerm("user.read", d.handleGetUser))
	mux.HandleFunc("PATCH /api/users/{id}", d.requireSelfOrUserPerm("user.update", d.handlePatchUser))
	mux.HandleFunc("DELETE /api/users/{id}", d.requirePerm("user.delete", d.handleDeleteUser))
	mux.HandleFunc("POST /api/users/{id}/disable", d.requirePerm("user.disable", d.handleDisableUser))
	mux.HandleFunc("POST /api/users/{id}/enable", d.requirePerm("user.disable", d.handleEnableUser))
	mux.HandleFunc("GET /api/roles", d.requirePerm("role.read", d.handleListRoles))
	mux.HandleFunc("POST /api/roles", d.requirePerm("role.create", d.onlyAll("role.create", d.handleCreateRole)))
	mux.HandleFunc("DELETE /api/roles/{name}", d.requirePerm("role.delete", d.onlyAll("role.delete", d.handleDeleteRole)))
	mux.HandleFunc("PATCH /api/roles/{name}/permissions", d.requirePerm("role.update", d.onlyAll("role.update", d.handlePatchRolePerms)))
	mux.HandleFunc("GET /api/permissions", d.requirePerm("role.read", d.handleListPermissionsCatalog))
	mux.HandleFunc("GET /api/quotas", d.requirePerm("quota.read", d.handleListQuotas))
	mux.HandleFunc("GET /api/quotas/me", d.requireAuth(d.handleMyQuota))
	mux.HandleFunc("POST /api/quotas", d.requirePerm("quota.update", d.handleUpsertQuota))
	mux.HandleFunc("PUT /api/quotas", d.requirePerm("quota.update", d.handleUpsertQuota))
	mux.HandleFunc("DELETE /api/quotas", d.requirePerm("quota.update", d.handleDeleteQuota))

	mux.HandleFunc("GET /api/enrollment/endpoint", d.handleEnrollmentEndpoint)
	mux.HandleFunc("GET /api/enrollment/allowed-ips", d.requirePerm("system.write", d.requireSuperAdmin(d.handleEnrollmentIPs)))
	mux.HandleFunc("PUT /api/enrollment/allowed-ips", d.requirePermStepUp("system.write", d.requireSuperAdmin(d.handleEnrollmentIPs)))
	mux.HandleFunc("POST /api/enrollment/tokens", d.requirePerm("enrollment.write", d.handleCreateToken))
	mux.HandleFunc("POST /api/enrollment/enroll", d.handleEnroll)

	mux.HandleFunc("POST /api/workstations/certificates/revoke", d.requirePermStepUp("workstation.write", d.handleRevoke))
	mux.HandleFunc("GET /api/system/ca", d.requirePerm("system.read", d.handleGetCA))

	// Dashboard
	mux.HandleFunc("GET /api/dashboard", d.requirePerm("employee.read", d.handleDashboard))

	// Employees
	mux.HandleFunc("GET /api/employees", d.requireEmployeeAccess("employee.read", d.handleListEmployees))
	mux.HandleFunc("POST /api/employees", d.requirePerm("employee.write", d.handleCreateEmployee))
	mux.HandleFunc("GET /api/employees/{id}", d.requireEmployeeAccess("employee.read", d.handleGetEmployee))
	mux.HandleFunc("GET /api/employees/{id}/overview", d.requireEmployeeAccess("employee.read", d.handleEmployeeOverview))
	mux.HandleFunc("PATCH /api/employees/{id}", d.requirePerm("employee.write", d.handleUpdateEmployee))
	mux.HandleFunc("POST /api/employees/{id}/disable", d.requirePerm("employee.write", d.handleDisableEmployee))
	mux.HandleFunc("DELETE /api/employees/{id}", d.requirePermStepUp("employee.delete", d.handleDeleteEmployee))

	// Workspaces
	mux.HandleFunc("GET /api/workspaces", d.requirePerm("workspace.read", d.handleListWorkspaces))
	mux.HandleFunc("POST /api/workspaces", d.requirePerm("workspace.write", d.handleCreateWorkspace))
	mux.HandleFunc("GET /api/workspaces/{id}", d.requirePerm("workspace.read", d.handleGetWorkspace))
	mux.HandleFunc("PATCH /api/workspaces/{id}", d.requirePerm("workspace.write", d.handleUpdateWorkspace))
	mux.HandleFunc("POST /api/workspaces/{id}/bind", d.requirePerm("workspace.write", d.handleBindWorkspace))
	mux.HandleFunc("DELETE /api/workspaces/{id}", d.requirePermStepUp("workspace.write", d.handleDeleteWorkspace))

	// Workstations
	mux.HandleFunc("GET /api/workstations", d.requirePerm("workstation.read", d.handleListWorkstations))
	mux.HandleFunc("GET /api/workstations/{id}", d.requirePerm("workstation.read", d.handleGetWorkstation))
	mux.HandleFunc("POST /api/workstations/{id}/models/refresh", d.requirePerm("workstation.read", d.handleRefreshWorkstationModels))
	mux.HandleFunc("PATCH /api/workstations/{id}", d.requirePerm("workstation.write", d.handleUpdateWorkstation))
	mux.HandleFunc("DELETE /api/workstations/{id}", d.requirePermStepUp("workstation.write", d.handleDeleteWorkstation))
	mux.HandleFunc("PUT /api/workstations/{id}/workspace-roots", d.requirePerm("workstation.write", d.handleWorkspaceRoots))
	mux.HandleFunc("GET /api/workstations/{id}/sharing", d.requirePerm("workstation.read", d.handleGetWSSharing))
	mux.HandleFunc("PUT /api/workstations/{id}/sharing", d.requirePerm("workstation.read", d.handlePutWSSharing))
	mux.HandleFunc("GET /api/workstations/{id}/members", d.requirePerm("workstation.read", d.handleListWSMembers))
	mux.HandleFunc("POST /api/workstations/{id}/members", d.requirePerm("workstation.write", d.handleAddWSMember))
	mux.HandleFunc("DELETE /api/workstations/{id}/members/{userId}", d.requirePerm("workstation.write", d.handleRemoveWSMember))

	// Sessions
	mux.HandleFunc("GET /api/sessions", d.requirePerm("session.read", d.handleListSessions))
	mux.HandleFunc("POST /api/sessions", d.requirePerm("session.write", d.handleCreateSession))
	mux.HandleFunc("GET /api/sessions/{id}", d.requirePerm("session.read", d.handleGetSession))
	mux.HandleFunc("POST /api/sessions/{id}/transition", d.requirePerm("session.write", d.handleSessionTransition))

	// Jobs
	mux.HandleFunc("GET /api/jobs", d.requirePerm("job.read", d.handleListJobs))
	mux.HandleFunc("POST /api/jobs", d.requirePerm("job.write", d.handleCreateJob))
	mux.HandleFunc("GET /api/jobs/{id}", d.requirePerm("job.read", d.handleGetJob))
	mux.HandleFunc("GET /api/jobs/{id}/events", d.requirePerm("job.read", d.handleJobTimeline))
	mux.HandleFunc("GET /api/jobs/{id}/token-usage", d.requirePerm("job.read", d.handleGetJobTokenUsage))
	mux.HandleFunc("POST /api/jobs/{id}/token-usage", d.requirePerm("job.write", d.handleUpsertJobTokenUsage))
	mux.HandleFunc("POST /api/jobs/{id}/transition", d.requirePerm("job.write", d.handleJobTransition))
	mux.HandleFunc("POST /api/jobs/{id}/recover", d.requirePerm("job.cancel", d.handleRecoverJob))
	mux.HandleFunc("POST /api/jobs/{id}/cancel", d.requirePerm("job.cancel", d.handleCancelJob))

	// Messages
	mux.HandleFunc("GET /api/messages", d.requirePerm("message.read", d.handleListMessages))
	mux.HandleFunc("POST /api/messages", d.requirePerm("message.write", d.handleSendMessage))

	// Audit / Settings / SSE
	mux.HandleFunc("GET /api/audit", d.requirePerm("audit.read", d.handleAuditEnhanced))
	mux.HandleFunc("GET /api/audit/export", d.requirePerm("audit.read", d.handleAuditExport))
	mux.HandleFunc("POST /api/audit/archive", d.requirePerm("system.write", d.handleAuditArchive))
	mux.HandleFunc("GET /api/settings", d.requirePerm("system.read", d.handleSettings))
	mux.HandleFunc("GET /api/events", d.requirePerm("employee.read", d.handleSSE))

	// Feishu / Secrets / Scheduler
	mux.HandleFunc("GET /api/integrations/feishu/config", d.requirePerm("system.write", d.requireSuperAdmin(d.handleFeishuGetConfig)))
	mux.HandleFunc("PUT /api/integrations/feishu/config", d.requirePermStepUp("system.write", d.requireSuperAdmin(d.handleFeishuPutConfig)))
	mux.HandleFunc("GET /api/integrations/feishu/status", d.requireAuth(d.handleFeishuStatus))
	mux.HandleFunc("POST /api/integrations/feishu/test-message", d.requirePerm("system.write", d.onlyAll("system.write", d.handleFeishuTestMessage)))
	mux.HandleFunc("GET /api/integrations/feishu/bindings", d.requireEmployeeAccess("employee.read", d.handleListFeishuBindings))
	mux.HandleFunc("POST /api/integrations/feishu/bindings", d.requireEmployeeAccess("employee.write", d.handleFeishuBinding))
	mux.HandleFunc("PUT /api/integrations/feishu/bindings", d.requireEmployeeAccess("employee.write", d.handleFeishuBinding))
	mux.HandleFunc("DELETE /api/integrations/feishu/bindings", d.requireEmployeeAccess("employee.write", d.handleDeleteFeishuBinding))
	mux.HandleFunc("POST /api/integrations/feishu/events", d.handleFeishuEvents) // 公开 Webhook

	// 工作流MCP
	mux.HandleFunc("GET /api/workflow-mcp/workflows", d.requirePerm("workflow.read", d.handleListWorkflows))
	mux.HandleFunc("POST /api/workflow-mcp/workflows", d.requirePerm("workflow.write", d.onlyAll("workflow.write", d.handleUpsertWorkflow)))
	mux.HandleFunc("GET /api/workflow-mcp/workflows/{id}", d.requirePerm("workflow.read", d.handleGetWorkflow))
	mux.HandleFunc("PUT /api/workflow-mcp/workflows/{id}", d.requirePerm("workflow.write", d.onlyAll("workflow.write", d.handleUpsertWorkflow)))
	mux.HandleFunc("DELETE /api/workflow-mcp/workflows/{id}", d.requirePerm("workflow.delete", d.onlyAll("workflow.delete", d.handleDeleteWorkflow)))

	mux.HandleFunc("GET /api/workflow-mcp/skills", d.requirePerm("workflow.read", d.handleListSkillPackages))
	mux.HandleFunc("POST /api/workflow-mcp/skills", d.requirePerm("workflow.write", d.onlyAll("workflow.write", d.handleUpsertSkillPackage)))
	mux.HandleFunc("POST /api/workflow-mcp/skills/sync", d.requirePerm("workflow.write", d.onlyAll("workflow.write", d.handleSyncSkillsToWorkstation)))
	mux.HandleFunc("GET /api/workflow-mcp/skills/{id}", d.requirePerm("workflow.read", d.handleGetSkillPackage))
	mux.HandleFunc("PUT /api/workflow-mcp/skills/{id}", d.requirePerm("workflow.write", d.onlyAll("workflow.write", d.handleUpsertSkillPackage)))
	mux.HandleFunc("DELETE /api/workflow-mcp/skills/{id}", d.requirePerm("workflow.delete", d.onlyAll("workflow.delete", d.handleDeleteSkillPackage)))
	mux.HandleFunc("GET /api/workflow-mcp/skills/{id}/export", d.requirePerm("workflow.read", d.handleExportSkillPackage))
	mux.HandleFunc("GET /api/workflow-mcp/skills/{id}/files", d.requirePerm("workflow.read", d.handleListSkillAssets))
	mux.HandleFunc("GET /api/workflow-mcp/skills/{id}/file", d.requirePerm("workflow.read", d.handleReadSkillAsset))
	mux.HandleFunc("PATCH /api/workflow-mcp/skills/{id}/assets", d.requirePerm("workflow.write", d.onlyAll("workflow.write", d.handlePatchSkillAssets)))

	mux.HandleFunc("GET /api/workflow-mcp/knowledge", d.requirePerm("workflow.read", d.handleListKnowledgeDocs))
	mux.HandleFunc("POST /api/workflow-mcp/knowledge", d.requirePerm("workflow.write", d.onlyAll("workflow.write", d.handleUpsertKnowledgeDoc)))
	mux.HandleFunc("GET /api/workflow-mcp/knowledge/search", d.requirePerm("workflow.read", d.handleSearchKnowledgeDocs))
	mux.HandleFunc("POST /api/workflow-mcp/knowledge/reindex", d.requirePerm("workflow.write", d.onlyAll("workflow.write", d.handleReindexKnowledge)))
	mux.HandleFunc("GET /api/workflow-mcp/knowledge/{id...}", d.requirePerm("workflow.read", d.handleGetKnowledgeDoc))
	mux.HandleFunc("PUT /api/workflow-mcp/knowledge/{id...}", d.requirePerm("workflow.write", d.onlyAll("workflow.write", d.handleUpsertKnowledgeDoc)))
	mux.HandleFunc("DELETE /api/workflow-mcp/knowledge/{id...}", d.requirePerm("workflow.delete", d.onlyAll("workflow.delete", d.handleDeleteKnowledgeDoc)))
	mux.HandleFunc("GET /api/workflow-mcp/search", d.requirePerm("workflow.read", d.handleUnifiedSearch))
	mux.HandleFunc("POST /api/workflow-mcp/import", d.requirePerm("workflow.write", d.onlyAll("workflow.write", d.handleImportWorkflowMCP)))

	for _, route := range []string{"GET /api/employees/{id}/knowledge-access", "PUT /api/employees/{id}/knowledge-access", "GET /api/employees/{id}/knowledge-access/history", "POST /api/employees/{id}/knowledge-access/restore"} {
		mux.HandleFunc(route, d.requirePerm("workflow.grant", d.onlyAll("workflow.write", d.handleEmployeeKnowledgeAccess)))
	}
	mux.HandleFunc("GET /api/employees/{id}/workflows", d.requirePerm("workflow.grant", d.handleListEmployeeWorkflows))
	mux.HandleFunc("POST /api/employees/{id}/workflows", d.requirePerm("workflow.grant", d.handleGrantEmployeeWorkflow))
	mux.HandleFunc("DELETE /api/employees/{id}/workflows", d.requirePerm("workflow.grant", d.handleRevokeEmployeeWorkflow))
	mux.HandleFunc("GET /api/employees/{id}/mcp-tokens", d.requirePerm("workflow.grant", d.handleListEmployeeMCPTokens))
	mux.HandleFunc("POST /api/employees/{id}/mcp-tokens", d.requirePerm("workflow.grant", d.handleIssueEmployeeMCPToken))
	mux.HandleFunc("DELETE /api/mcp-tokens/{id}", d.requirePerm("workflow.grant", d.handleRevokeMCPToken))

	// 多用户 MCP Server、凭证库与员工绑定管理 (§5, §6, §7)
	mux.HandleFunc("GET /api/mcp-servers", d.requireMCPSession(d.handleListMCPServers))
	mux.HandleFunc("GET /api/me/mcp-roles", d.requireMCPSession(d.handleRoleOptions))
	mux.HandleFunc("GET /api/me/role-options", d.requireMCPSession(d.handleRoleOptions))
	mux.HandleFunc("GET /api/me/mcp-export-options", d.requireExternalMCPSession(d.handlePersonalMCPExportOptions))
	mux.HandleFunc("POST /api/me/mcp-export", d.requireExternalMCPSession(d.handleExportMCPServers))
	mux.HandleFunc("POST /api/me/mcp-credentials", d.requireExternalMCPSession(d.handleCreatePersonalMCPCredential))
	mux.HandleFunc("POST /api/mcp-servers/export", d.requirePerm("workflow.grant", d.onlyAll("workflow.grant", d.handleExportMCPServers)))
	mux.HandleFunc("GET /api/mcp-servers/export-tokens", d.requireExternalMCPSession(d.handleListMCPExportTokens))
	mux.HandleFunc("GET /api/me/mcp-policy", d.requireExternalMCPSession(d.handleGetExternalMCPPolicy))
	mux.HandleFunc("GET /api/me/mcp-tokens", d.requireExternalMCPSession(d.handleListMCPExportTokens))
	mux.HandleFunc("POST /api/me/mcp-tokens", d.requireExternalMCPSession(d.handleCreateExternalMCPToken))
	mux.HandleFunc("DELETE /api/me/mcp-tokens/{id}", d.requireExternalMCPSession(d.handleRevokeOwnExternalMCPToken))
	mux.HandleFunc("GET /api/users/{id}/mcp-policy", d.requireExternalMCPSession(d.handleGetExternalMCPPolicy))
	mux.HandleFunc("PUT /api/users/{id}/mcp-policy", d.requireExternalMCPSession(d.handleSetExternalMCPPolicy))
	mux.HandleFunc("POST /api/mcp-servers", d.requirePerm("mcp.create", d.handleCreateMCPServer))
	mux.HandleFunc("GET /api/mcp-servers/{id}", d.requireMCPSession(d.handleGetMCPServer))
	mux.HandleFunc("PUT /api/mcp-servers/{id}", d.requireMCPSession(d.handleUpdateMCPServer))
	mux.HandleFunc("DELETE /api/mcp-servers/{id}", d.requireMCPSession(d.handleDeleteMCPServer))

	mux.HandleFunc("GET /api/credentials", d.requirePerm("workflow.read", d.handleListCredentials))
	mux.HandleFunc("GET /api/credentials/duplicates", d.requirePerm("workflow.read", d.handleCredentialDuplicates))
	mux.HandleFunc("POST /api/credentials", d.requirePerm("workflow.write", d.handleCreateCredential))
	mux.HandleFunc("GET /api/credentials/{id}", d.requirePerm("workflow.read", d.handleGetCredential))
	mux.HandleFunc("PUT /api/credentials/{id}", d.requirePerm("workflow.write", d.handleUpdateCredential))
	mux.HandleFunc("DELETE /api/credentials/{id}", d.requirePerm("workflow.delete", d.handleDeleteCredential))

	mux.HandleFunc("GET /api/employees/{id}/mcp-bindings", d.requirePerm("workflow.read", d.handleListEmployeeMCPBindings))
	mux.HandleFunc("POST /api/employees/{id}/mcp-bindings", d.requirePerm("workflow.grant", d.handleCreateEmployeeMCPBinding))
	mux.HandleFunc("PUT /api/employees/{id}/mcp-bindings/{bindingId}", d.requirePerm("workflow.grant", d.handleUpdateEmployeeMCPBinding))
	mux.HandleFunc("DELETE /api/employees/{id}/mcp-bindings/{bindingId}", d.requirePerm("workflow.grant", d.handleDeleteEmployeeMCPBinding))

	mux.HandleFunc("PUT /api/permission/profiles", d.requirePerm("system.write", d.onlyAll("system.write", d.handleUpsertPermissionProfile)))
	mux.HandleFunc("PUT /api/permission/rules", d.requirePerm("system.write", d.onlyAll("system.write", d.handleUpsertPermissionRule)))

	mux.HandleFunc("POST /api/secrets", d.requirePerm("secret.write", d.handlePutSecret))
	mux.HandleFunc("GET /api/secrets", d.requirePerm("secret.read", d.handleListSecrets))
	mux.HandleFunc("GET /api/secrets/{id}", d.requirePerm("secret.read", d.handleGetSecret))
	mux.HandleFunc("DELETE /api/secrets/{id}", d.requirePermStepUp("secret.write", d.handleDeleteSecret))
	mux.HandleFunc("POST /api/secrets/{id}/rotate", d.requirePermStepUp("secret.write", d.handleRotateSecret))
	mux.HandleFunc("POST /api/secrets/bindings", d.requirePerm("secret.write", d.handleBindSecret))
	mux.HandleFunc("POST /api/employees/{employee_id}/secrets/resolve", d.requirePerm("secret.read", d.handleResolveSecrets))
	mux.HandleFunc("POST /api/scheduler/tick", d.requirePerm("job.write", d.onlyAll("job.write", d.handleSchedulerTick)))

	// Automation（周期 / 日历 / Webhook）
	mux.HandleFunc("GET /api/jira/settings", d.requireMCPSession(d.handleJiraSettings))
	mux.HandleFunc("GET /api/jira/filters", d.requireMCPSession(d.handleJiraFilters))
	mux.HandleFunc("PUT /api/jira/settings", d.requireMCPSession(d.handleJiraSettings))
	mux.HandleFunc("POST /api/jira/search", d.requireMCPSession(d.handleJiraSearch))
	mux.HandleFunc("POST /api/automations/{id}/jira", d.requirePerm("automation.write", d.handleJiraWebhook))
	mux.HandleFunc("GET /api/automations", d.requirePerm("automation.read", d.handleListAutomations))
	mux.HandleFunc("POST /api/automations", d.requirePerm("automation.write", d.handleCreateAutomation))
	mux.HandleFunc("GET /api/automations/{id}", d.requirePerm("automation.read", d.handleGetAutomation))
	mux.HandleFunc("PATCH /api/automations/{id}", d.requirePerm("automation.write", d.handleUpdateAutomation))
	mux.HandleFunc("DELETE /api/automations/{id}", d.requirePerm("automation.write", d.handleDeleteAutomation))
	mux.HandleFunc("GET /api/automations/{id}/calendar-items", d.requirePerm("automation.read", d.handleListCalendarItems))
	mux.HandleFunc("PUT /api/automations/{id}/calendar-items", d.requirePerm("automation.write", d.handlePutCalendarItems))
	mux.HandleFunc("GET /api/automations/{id}/runs", d.requirePerm("automation.read", d.handleListAutomationRuns))
	mux.HandleFunc("GET /api/automations/{id}/runs/{runID}", d.requirePerm("automation.read", d.handleGetAutomationRun))
	mux.HandleFunc("POST /api/automations/webhook-preview", d.requirePerm("automation.write", d.handleWebhookPreview))
	mux.HandleFunc("POST /api/automations/{id}/webhook-test", d.requirePerm("automation.write", d.handleWebhookTest))
	mux.HandleFunc("POST /api/automations/{id}/runs/{runID}/review", d.requirePerm("automation.write", d.handleWebhookTest))
	mux.HandleFunc("POST /api/automations/{id}/run", d.requirePerm("automation.write", d.handleRunAutomation))
	mux.HandleFunc("POST /api/automations/{id}/rotate-secrets", d.requirePermStepUp("automation.write", d.handleRotateAutomationSecrets))
	mux.HandleFunc("POST /api/automations/tick", d.requirePerm("automation.write", d.onlyAll("automation.write", d.handleAutomationTick)))
	mux.HandleFunc("POST /api/integrations/automation/hooks/{path_token}", d.handleAutomationWebhook)

	// Permission / Approval / TOTP / Step-up（M7）
	mux.HandleFunc("POST /api/auth/step-up", d.requireAuth(d.handleStepUp))
	mux.HandleFunc("GET /api/auth/totp", d.requireAuth(d.handleTOTPStatus))
	mux.HandleFunc("GET /api/approvals/totp/status", d.requireAuth(d.handleTOTPStatus))
	mux.HandleFunc("POST /api/auth/totp/enroll", d.requireAuth(d.handleEnrollTOTP))
	mux.HandleFunc("POST /api/auth/totp/confirm", d.requireAuth(d.handleConfirmTOTP))
	mux.HandleFunc("POST /api/auth/totp/disable", d.requireAuth(d.handleDisableTOTP))
	mux.HandleFunc("GET /api/permission/profiles", d.requirePerm("system.read", d.handleListPermissionProfiles))
	mux.HandleFunc("GET /api/permission/rules", d.requirePerm("system.read", d.handleListPermissionRules))
	mux.HandleFunc("POST /api/permission/evaluate", d.requirePerm("approval.read", d.handleEvaluatePermission))
	mux.HandleFunc("GET /api/approvals", d.requirePerm("approval.read", d.handleListApprovals))
	mux.HandleFunc("GET /api/approvals/{id}", d.requirePerm("approval.read", d.handleGetApproval))
	mux.HandleFunc("POST /api/approvals/{id}/approve", d.requirePerm("approval.approve", d.handleApprove))
	mux.HandleFunc("POST /api/approvals/{id}/reject", d.requirePerm("approval.approve", d.handleRejectApproval))

	// Artifacts / Provider Registry / Metrics / Scheduler status（M9）
	mux.HandleFunc("GET /api/artifacts", d.requirePerm("job.read", d.handleListArtifacts))
	mux.HandleFunc("POST /api/artifacts", d.requirePerm("job.write", d.handleUploadArtifact))
	mux.HandleFunc("GET /api/artifacts/{id}/download", d.requirePerm("job.read", d.handleDownloadArtifact))
	// 工作站出站上传（证书+签名+Job 绑定），禁止匿名
	mux.HandleFunc("POST /api/integrations/workstation/artifacts", d.handleWorkstationUploadArtifact)
	mux.HandleFunc("GET /api/deliveries/{id}", d.handleSharedOutput)
	mux.HandleFunc("POST /api/artifacts/{id}/share", d.requirePerm("job.write", d.handleOutputAction))
	mux.HandleFunc("DELETE /api/artifacts/{id}", d.requirePerm("job.write", d.handleOutputAction))
	mux.HandleFunc("GET /api/providers", d.requirePerm("system.read", d.handleListProviders))
	mux.HandleFunc("PUT /api/providers/{id}", d.requirePerm("system.write", d.onlyAll("system.write", d.handlePutProvider)))
	mux.HandleFunc("POST /api/providers/versions", d.requirePerm("system.write", d.onlyAll("system.write", d.handleAddProviderVersion)))
	mux.HandleFunc("GET /api/providers/versions", d.requirePerm("system.read", d.handleQueryProviderVersions))
	mux.HandleFunc("GET /api/providers/signing-key", d.handleSigningKey)
	mux.HandleFunc("GET /api/scheduler/status", d.requirePerm("job.read", d.handleSchedulerStatus))
	if d.Metrics != nil {
		mux.HandleFunc("GET /metrics", d.requirePerm("system.read", d.onlyAll("system.read", func(w http.ResponseWriter, r *http.Request, _ *auth.Session) { d.Metrics.Handler()(w, r) })))
	}

	// 备份与容灾恢复 (Center Server Backup System)
	mux.HandleFunc("GET /api/backups/overview", d.requirePerm("backup.view", d.onlyAll("backup.view", d.handleBackupOverview)))
	mux.HandleFunc("GET /api/backups/destinations", d.requirePerm("backup.view", d.onlyAll("backup.view", d.handleListBackupDestinations)))
	mux.HandleFunc("POST /api/backups/destinations", d.requirePerm("backup.destination", d.onlyAll("backup.destination", d.handleCreateBackupDestination)))
	mux.HandleFunc("GET /api/backups/destinations/{id}", d.requirePerm("backup.view", d.onlyAll("backup.view", d.handleGetBackupDestination)))
	mux.HandleFunc("PUT /api/backups/destinations/{id}", d.requirePerm("backup.destination", d.onlyAll("backup.destination", d.handleUpdateBackupDestination)))
	mux.HandleFunc("DELETE /api/backups/destinations/{id}", d.requirePerm("backup.destination", d.onlyAll("backup.destination", d.handleDeleteBackupDestination)))
	mux.HandleFunc("POST /api/backups/destinations/{id}/test", d.requirePerm("backup.destination", d.onlyAll("backup.destination", d.handleTestBackupDestination)))

	mux.HandleFunc("GET /api/backups/policies", d.requirePerm("backup.view", d.onlyAll("backup.view", d.handleListBackupPolicies)))
	mux.HandleFunc("POST /api/backups/policies", d.requirePerm("backup.manage", d.onlyAll("backup.manage", d.handleCreateBackupPolicy)))
	mux.HandleFunc("GET /api/backups/policies/{id}", d.requirePerm("backup.view", d.onlyAll("backup.view", d.handleGetBackupPolicy)))
	mux.HandleFunc("PUT /api/backups/policies/{id}", d.requirePerm("backup.manage", d.onlyAll("backup.manage", d.handleUpdateBackupPolicy)))
	mux.HandleFunc("DELETE /api/backups/policies/{id}", d.requirePerm("backup.manage", d.onlyAll("backup.manage", d.handleDeleteBackupPolicy)))
	mux.HandleFunc("POST /api/backups/policies/{id}/run", d.requirePerm("backup.create", d.onlyAll("backup.create", d.handleRunBackupPolicy)))
	mux.HandleFunc("POST /api/backups/policies/{id}/enable", d.requirePerm("backup.manage", d.onlyAll("backup.manage", d.handleEnableBackupPolicy)))
	mux.HandleFunc("POST /api/backups/policies/{id}/disable", d.requirePerm("backup.manage", d.onlyAll("backup.manage", d.handleDisableBackupPolicy)))
	mux.HandleFunc("POST /api/backups/manual", d.requirePerm("backup.create", d.onlyAll("backup.create", d.handleRunBackupManual)))

	mux.HandleFunc("GET /api/backups/runs", d.requirePerm("backup.view", d.onlyAll("backup.view", d.handleListBackupRuns)))
	mux.HandleFunc("GET /api/backups/runs/{id}", d.requirePerm("backup.view", d.onlyAll("backup.view", d.handleGetBackupRun)))
	mux.HandleFunc("POST /api/backups/runs/{id}/verify", d.requirePerm("backup.verify", d.onlyAll("backup.verify", d.handleVerifyBackupRun)))
	mux.HandleFunc("DELETE /api/backups/runs/{id}", d.requirePerm("backup.delete", d.onlyAll("backup.delete", d.handleDeleteBackupRun)))

	mux.HandleFunc("POST /api/backups/runs/{id}/restore", d.requirePermStepUp("backup.restore", d.onlyAll("backup.restore", d.handleRestoreBackupRun)))
	mux.HandleFunc("GET /api/backups/restore-jobs", d.requirePerm("backup.view", d.onlyAll("backup.view", d.handleListRestoreJobs)))
	mux.HandleFunc("GET /api/backups/restore-jobs/{id}", d.requirePerm("backup.view", d.onlyAll("backup.view", d.handleGetRestoreJob)))

	return securityHeaders(mux)
}

func (d Deps) handleSetupStatus(w http.ResponseWriter, r *http.Request) {
	if d.Auth == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"initialized": false,
			"needs_setup": true,
			"version":     "v1.0.0",
		})
		return
	}
	init, err := d.Auth.IsInitialized(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"initialized":          init,
		"needs_setup":          !init,
		"setup_token_required": os.Getenv("AIE_SETUP_TOKEN") != "" || d.Config == nil || d.Config.Env != "development",
		"version":              "v1.0.0",
	})
}

type setupInitReq struct {
	SetupToken  string `json:"setup_token"`
	Username    string `json:"username"`
	Password    string `json:"password"`
	DisplayName string `json:"display_name"`
	SystemName  string `json:"system_name"`
}

func (d Deps) handleSetupInit(w http.ResponseWriter, r *http.Request) {
	if !validCookieRequest(r) {
		writeErr(w, 403, "浏览器请求来源校验失败")
		return
	}
	if d.Auth == nil {
		writeErr(w, http.StatusServiceUnavailable, "认证服务未就绪")
		return
	}
	init, err := d.Auth.IsInitialized(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if init {
		writeErr(w, http.StatusConflict, "系统已完成首次部署设置，禁止重复初始化")
		return
	}

	var req setupInitReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "无效请求体数据")
		return
	}
	if strings.TrimSpace(req.Username) == "" || strings.TrimSpace(req.Password) == "" {
		writeErr(w, http.StatusBadRequest, "管理员账号和密码不能为空")
		return
	}

	expected := os.Getenv("AIE_SETUP_TOKEN")
	supplied := req.SetupToken
	if supplied == "" {
		supplied = r.Header.Get("X-Setup-Token")
	}
	local := false
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		ip := net.ParseIP(host)
		local = ip != nil && ip.IsLoopback()
	}
	if expected == "" {
		if d.Config == nil || d.Config.Env != "development" || !local {
			writeErr(w, 403, "请配置部署初始化密钥 AIE_SETUP_TOKEN")
			return
		}
	} else {
		a, b := sha256.Sum256([]byte(expected)), sha256.Sum256([]byte(supplied))
		if subtle.ConstantTimeCompare(a[:], b[:]) != 1 {
			writeErr(w, 403, "部署初始化密钥不正确")
			return
		}
	}
	sess, err := d.Auth.InitAdmin(r.Context(), req.Username, req.Password, req.DisplayName, clientIP(r))
	if err != nil {
		if err == auth.ErrAlreadyInitialized {
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
		if err == auth.ErrWeakPassword || err == auth.ErrInvalidUsername {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"status":      "ok",
		"token":       d.browserSession(w, r, sess),
		"expires_at":  sess.ExpiresAt,
		"system_name": req.SystemName,
		"user": map[string]any{
			"id":           sess.UserID,
			"username":     sess.Username,
			"display_name": req.DisplayName,
			"roles":        sess.Roles,
		},
	})
}

type loginReq struct {
	Username string `json:"username"`
	Password string `json:"password"`
	TOTP     string `json:"totp,omitempty"`
}

func (d Deps) handleLogin(w http.ResponseWriter, r *http.Request) {
	if !validCookieRequest(r) {
		writeErr(w, 403, "浏览器请求来源校验失败")
		return
	}
	var req loginReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "无效请求体")
		return
	}
	sess, err := d.Auth.Login(r.Context(), req.Username, req.Password, clientIP(r))
	if err != nil {
		if err == auth.ErrUserLocked {
			writeErr(w, http.StatusLocked, err.Error())
			return
		}
		if err == auth.ErrUserDisabled {
			writeErr(w, http.StatusForbidden, err.Error())
			return
		}
		writeErr(w, http.StatusUnauthorized, "登录失败: 用户名或密码错误")
		return
	}

	// 若该账号已绑定开启 TOTP 双因子认证
	if d.Approvals != nil && d.Approvals.TOTPEnabled(r.Context(), sess.UserID) {
		if req.TOTP == "" {
			_ = d.Auth.Logout(r.Context(), sess.Token, clientIP(r))
			writeJSON(w, http.StatusUnauthorized, map[string]any{
				"error":      "该账号已启用 TOTP 双因子认证，请输入 6 位动态验证码",
				"needs_totp": true,
			})
			return
		}
		if err := d.Approvals.VerifyUserTOTP(r.Context(), sess.UserID, req.TOTP, clientIP(r)); err != nil {
			_ = d.Auth.Logout(r.Context(), sess.Token, clientIP(r))
			writeJSON(w, http.StatusUnauthorized, map[string]any{
				"error":      "TOTP 动态验证码错误或已失效，请重新输入",
				"needs_totp": true,
			})
			return
		}
	}

	if req.TOTP != "" && d.Approvals != nil && d.Approvals.TOTPEnabled(r.Context(), sess.UserID) {
		if err := d.Auth.ConfirmMFA(r.Context(), sess.Token); err != nil {
			writeErr(w, 500, "会话更新失败")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"token":      d.browserSession(w, r, sess),
		"expires_at": sess.ExpiresAt,
		"user": map[string]any{
			"id":       sess.UserID,
			"username": sess.Username,
			"roles":    sess.Roles,
		},
	})
}

func (d Deps) handleLogout(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	_ = d.Auth.Logout(r.Context(), sess.Token, clientIP(r))
	clearBrowserSession(w, r, d.Config)
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (d Deps) handleMe(w http.ResponseWriter, _ *http.Request, sess *auth.Session) {
	writeJSON(w, http.StatusOK, map[string]any{
		"id":       sess.UserID,
		"username": sess.Username,
		"roles":    sess.Roles,
	})
}

type createTokenReq struct {
	Label      string   `json:"label"`
	TTLMinutes int      `json:"ttl_minutes"`
	TTLHours   int      `json:"ttl_hours"`
	Public     bool     `json:"public"`
	GrantRoles []string `json:"grant_roles"`
}

func (d Deps) resolveEnrollmentEndpoint(r *http.Request) (port, host, urlStr, grpcPort string) {
	port = "8080"
	if d.Config != nil && d.Config.PublicHTTPPort != "" {
		port = d.Config.PublicHTTPPort
	}
	grpcPort = "9090"
	if d.Config != nil && d.Config.PublicGRPCPort != "" {
		grpcPort = d.Config.PublicGRPCPort
	}
	urlStr = ""
	if d.Config != nil {
		urlStr = d.Config.PublicServerURL
	}
	host = detectHost(r)
	if urlStr == "" && port != "" {
		urlStr = fmt.Sprintf("http://%s:%s", host, port)
	}
	return
}

func detectHost(r *http.Request) string {
	h := r.Header.Get("X-Forwarded-Host")
	if h == "" {
		h = r.Host
	}
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	h = strings.TrimSpace(h)
	if h == "" || h == "localhost" || h == "127.0.0.1" || h == "control-plane" {
		return "127.0.0.1"
	}
	return h
}

func (d Deps) handleEnrollmentEndpoint(w http.ResponseWriter, r *http.Request) {
	serverPort, serverHost, serverURL, grpcPort := d.resolveEnrollmentEndpoint(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"server_port": serverPort,
		"server_host": serverHost,
		"server_url":  serverURL,
		"grpc_port":   grpcPort,
		"source_ip":   clientIP(r),
	})
}

func (d Deps) handleCreateToken(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	var req createTokenReq
	_ = json.NewDecoder(r.Body).Decode(&req)
	ttl := 0
	if req.TTLHours > 0 {
		ttl = req.TTLHours
	}
	grantRoles := cleanGrantRoles(req.GrantRoles)
	if req.Public && len(grantRoles) == 0 {
		writeErr(w, http.StatusBadRequest, "公用工作站请至少选择一个默认授权角色")
		return
	}
	if !req.Public {
		grantRoles = nil
	}
	lifetime := time.Duration(ttl) * time.Hour
	if req.TTLMinutes > 0 {
		lifetime = time.Duration(req.TTLMinutes) * time.Minute
	}
	if lifetime > time.Hour {
		writeErr(w, 400, "注册令牌有效期不能超过 60 分钟")
		return
	}
	plain, meta, err := d.Enrollment.CreateToken(r.Context(), req.Label, sess.UserID, clientIP(r), lifetime, req.Public, grantRoles)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	serverPort, serverHost, serverURL, _ := d.resolveEnrollmentEndpoint(r)
	writeJSON(w, http.StatusCreated, map[string]any{
		"token":       plain,
		"id":          meta.ID,
		"expires_at":  meta.ExpiresAt,
		"label":       meta.Label,
		"server_port": serverPort,
		"server_host": serverHost,
		"server_url":  serverURL,
	})
}

type enrollReq struct {
	Token         string `json:"token"`
	WorkstationID string `json:"workstation_id"`
	CSRPEM        string `json:"csr_pem"`
}

func (d Deps) handleEnroll(w http.ResponseWriter, r *http.Request) {
	if !d.allowEnrollment(w, r) {
		return
	}
	var req enrollReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "无效请求体")
		return
	}
	caPEM, certPEM, rec, tokenLabel, createdBy, publicWS, grantRoles, err := d.Enrollment.Enroll(r.Context(), req.Token, req.WorkstationID, []byte(req.CSRPEM), clientIP(r))
	if err != nil {
		writeErr(w, http.StatusForbidden, err.Error())
		return
	}
	if d.Workstations != nil {
		wsName := strings.TrimSpace(tokenLabel)
		if wsName == "" {
			suffix := req.WorkstationID
			if len(suffix) > 6 {
				suffix = suffix[len(suffix)-6:]
			}
			wsName = "工作站-" + suffix
		}
		d.Workstations.EnsureRegistered(r.Context(), req.WorkstationID, wsName)
		if createdBy != "" {
			if setter, ok := d.Workstations.Meta.(interface {
				SetCreatedBy(ctx context.Context, id, userID string) error
			}); ok {
				_ = setter.SetCreatedBy(r.Context(), req.WorkstationID, createdBy)
			}
			if d.WSMembers != nil {
				_ = d.WSMembers.Upsert(r.Context(), &wsmember.Membership{
					WorkstationID: req.WorkstationID,
					UserID:        createdBy,
					Role:          wsmember.RoleOwner,
				})
			}
		}
		if d.WSShare != nil {
			share := workstation.Share{
				WorkstationID: req.WorkstationID,
				IsPublic:      publicWS,
				CreatedBy:     createdBy,
				Roles:         grantRoles,
			}
			if !publicWS {
				share.Roles = nil
			}
			_ = d.WSShare.Save(r.Context(), share)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ca_pem": caPEM, "certificate": certPEM, "fingerprint": rec.Fingerprint,
		"workstation_id": rec.WorkstationID, "expires_at": rec.ExpiresAt, "status": rec.Status,
	})
}

type updateWorkstationReq struct {
	Name string `json:"name"`
}

func (d Deps) handleUpdateWorkstation(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	id := r.PathValue("id")
	if id == "" {
		writeErr(w, http.StatusBadRequest, "缺少工作站 ID")
		return
	}
	var req updateWorkstationReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "无效请求体")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeErr(w, http.StatusBadRequest, "工作站名称不能为空")
		return
	}
	if !d.canWriteWorkstation(r, sess, id) {
		writeErr(w, http.StatusForbidden, "无权修改该工作站")
		return
	}
	oldName := ""
	if d.Workstations != nil && d.Workstations.Meta != nil {
		oldName = d.Workstations.Meta.GetName(r.Context(), id)
	}
	if d.Workstations != nil && d.Workstations.Meta != nil {
		if err := d.Workstations.Meta.Upsert(r.Context(), id, req.Name); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	d.auditUser(r, sess, "workstation.update", map[string]string{
		"id": id, "name": req.Name,
		"summary": audit.FormatChange("名称", oldName, req.Name),
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id, "name": req.Name})
}

func (d Deps) handleDeleteWorkstation(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	id := r.PathValue("id")
	if id == "" {
		writeErr(w, http.StatusBadRequest, "缺少工作站 ID")
		return
	}
	if d.Workstations == nil {
		writeErr(w, http.StatusServiceUnavailable, "工作站服务不可用")
		return
	}
	if !d.canWriteWorkstation(r, sess, id) {
		writeErr(w, http.StatusForbidden, "无权删除该工作站")
		return
	}
	if err := d.Workstations.Delete(r.Context(), id); err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	if d.Audit != nil {
		d.Audit.Log(r.Context(), "USER", sess.UserID, "workstation.delete", "success", clientIP(r), map[string]string{"id": id})
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

type revokeReq struct {
	Fingerprint string `json:"fingerprint"`
}

func (d Deps) handleRevoke(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	var req revokeReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Fingerprint == "" {
		writeErr(w, http.StatusBadRequest, "需要 fingerprint")
		return
	}
	if d.CA != nil && !d.scopeAll(r, sess, "workstation.write") {
		wsID := ""
		for _, rec := range d.CA.ListRecords() {
			if rec.Fingerprint == req.Fingerprint {
				wsID = rec.WorkstationID
				break
			}
		}
		if !d.canWriteWorkstation(r, sess, wsID) {
			writeErr(w, http.StatusForbidden, "无权吊销该工作站证书")
			return
		}
	}
	if err := d.CA.Revoke(req.Fingerprint); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	d.auditUser(r, sess, "workstation.cert.revoke", map[string]string{"fingerprint": req.Fingerprint})
	writeJSON(w, http.StatusOK, map[string]string{"status": "revoked"})
}

func (d Deps) handleGetCA(w http.ResponseWriter, _ *http.Request, _ *auth.Session) {
	writeJSON(w, http.StatusOK, map[string]string{"ca_pem": string(d.CA.CAPEM())})
}

func (d Deps) handleListEmployees(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	list, err := d.Employees.List(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": d.filterEmployees(r, sess, list)})
}

// resolveEmployeeWorkspace 校验工作区 id；本机路径会登记成工作区并返回新 id。
func (d Deps) resolveEmployeeWorkspace(ctx context.Context, ref, workstationID, employeeID, actorID, ip string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" || d.Workspaces == nil {
		return ref, nil
	}
	if _, err := d.Workspaces.Get(ctx, ref); err != nil {
		return "", errors.New("请先选择根目录并登记工作区，再按工作区 ID 绑定")
	}
	return d.Workspaces.ResolveBinding(ctx, ref, workstationID, employeeID, actorID, ip)
}

func (d Deps) handleCreateEmployee(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	var in employee.CreateInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "无效请求体")
		return
	}
	if !d.scopeAll(r, sess, "employee.write") && in.OwnerUserID != "" && in.OwnerUserID != sess.UserID {
		writeErr(w, 403, "不能为其他用户创建员工")
		return
	}
	if in.OwnerUserID == "" {
		in.OwnerUserID = sess.UserID
	}
	if err := d.ensureWSAccessForEmployee(r.Context(), sess, in.WorkstationID, in.OwnerUserID); err != nil {
		writeErr(w, http.StatusForbidden, err.Error())
		return
	}
	if !d.authorizeWorkspaceRef(w, r, sess, in.WorkspaceID, in.WorkstationID, "employee.write", in.OwnerUserID) {
		return
	}
	if resolved, err := d.resolveEmployeeWorkspace(r.Context(), in.WorkspaceID, in.WorkstationID, "", sess.UserID, clientIP(r)); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	} else {
		in.WorkspaceID = resolved
	}
	e, err := d.Employees.Create(r.Context(), in, sess.UserID, clientIP(r))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if e.WorkspaceID != "" && d.Workspaces != nil {
		if ws, err := d.Workspaces.Get(r.Context(), e.WorkspaceID); err == nil && ws.OwnerUserID != "" {
			writeJSON(w, http.StatusCreated, e)
			return
		}
		if _, berr := d.Workspaces.BindEmployee(r.Context(), e.WorkspaceID, e.ID, sess.UserID, clientIP(r)); berr != nil {
			writeErr(w, http.StatusConflict, berr.Error())
			return
		}
		if refreshed, gerr := d.Employees.Get(r.Context(), e.ID); gerr == nil && refreshed != nil {
			e = refreshed
		}
	}
	writeJSON(w, http.StatusCreated, e)
}

func (d Deps) handleGetEmployee(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	e, err := d.Employees.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if !d.canSeeEmployee(r, sess, e) {
		writeErr(w, http.StatusNotFound, "employee 不存在")
		return
	}
	writeJSON(w, http.StatusOK, e)
}

func (d Deps) handleUpdateEmployee(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	existing, err := d.Employees.Get(r.Context(), r.PathValue("id"))
	if err != nil || existing == nil {
		writeErr(w, http.StatusNotFound, "数字员工不存在")
		return
	}
	if !d.canManageEmployee(r, sess, existing, "employee.write") {
		writeErr(w, http.StatusForbidden, "无权修改其他用户的数字员工")
		return
	}

	var raw map[string]any
	if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
		writeErr(w, http.StatusBadRequest, "无效请求体")
		return
	}
	in := employee.UpdateInput{}
	if v, ok := raw["name"].(string); ok {
		in.Name = &v
	}
	if v, ok := raw["description"].(string); ok {
		in.Description = &v
	}
	if v, ok := raw["role_summary"].(string); ok {
		in.RoleSummary = &v
	}
	if v, ok := raw["default_provider"].(string); ok {
		in.DefaultProvider = &v
	}
	if v, ok := raw["default_model"].(string); ok {
		in.DefaultModel = &v
	}
	if v, ok := raw["workstation_id"].(string); ok {
		in.WorkstationID = &v
	}
	node := existing.WorkstationID
	if in.WorkstationID != nil {
		node = *in.WorkstationID
	}
	if err := d.ensureWSAccessForEmployee(r.Context(), sess, node, sess.UserID); err != nil {
		writeErr(w, 403, err.Error())
		return
	}
	ref := existing.WorkspaceID
	if v, ok := raw["workspace_id"].(string); ok {
		ref = v
	}
	if !d.authorizeWorkspaceRef(w, r, sess, ref, node, "employee.write", existing.OwnerUserID) {
		return
	}
	if v, ok := raw["workspace_id"].(string); ok {
		node := existing.WorkstationID
		if in.WorkstationID != nil {
			node = *in.WorkstationID
		}
		resolved, rerr := d.resolveEmployeeWorkspace(r.Context(), v, node, existing.ID, sess.UserID, clientIP(r))
		if rerr != nil {
			writeErr(w, http.StatusBadRequest, rerr.Error())
			return
		}
		in.WorkspaceID = &resolved
	}
	if v, ok := raw["permission_profile"].(string); ok {
		in.PermissionProfile = &v
	}
	if v, ok := raw["status"].(string); ok {
		in.Status = &v
	}
	e, err := d.Employees.Update(r.Context(), r.PathValue("id"), in, sess.UserID, clientIP(r))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if e.WorkspaceID != "" && d.Workspaces != nil && in.WorkspaceID != nil {
		if _, berr := d.Workspaces.BindEmployee(r.Context(), e.WorkspaceID, e.ID, sess.UserID, clientIP(r)); berr != nil {
			writeErr(w, http.StatusConflict, berr.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, e)
}

func (d Deps) handleDisableEmployee(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	existing, err := d.Employees.Get(r.Context(), r.PathValue("id"))
	if err != nil || existing == nil {
		writeErr(w, http.StatusNotFound, "数字员工不存在")
		return
	}
	if !d.canManageEmployee(r, sess, existing, "employee.write") {
		writeErr(w, http.StatusForbidden, "无权禁用其他用户的数字员工")
		return
	}

	e, err := d.Employees.Disable(r.Context(), r.PathValue("id"), sess.UserID, clientIP(r))
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, e)
}

func (d Deps) handleDeleteEmployee(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	existing, err := d.Employees.Get(r.Context(), r.PathValue("id"))
	if err != nil || existing == nil {
		writeErr(w, http.StatusNotFound, "数字员工不存在")
		return
	}
	if !d.canManageEmployee(r, sess, existing, "employee.delete") {
		writeErr(w, http.StatusForbidden, "无权删除其他用户的数字员工")
		return
	}

	if err := d.Employees.Delete(r.Context(), r.PathValue("id"), sess.UserID, clientIP(r)); err != nil {
		if errors.Is(err, employee.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "数字员工不存在")
			return
		}
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	if d.Feishu != nil {
		d.Feishu.DeleteBinding(existing.ID, "")
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (d Deps) handleListWorkspaces(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	list, _ := d.Workspaces.List(r.Context())
	items := make([]workspaceListItem, 0, len(list))
	for _, ws := range list {
		if !d.canAccessWorkspace(r, sess, ws, "workspace.read") {
			continue
		}
		items = append(items, workspaceListItem{Workspace: ws, CanWrite: d.canWriteWorkspace(r, sess, ws)})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

type workspaceListItem struct {
	*workspace.Workspace
	CanWrite bool `json:"can_write"`
}

func (d Deps) handleCreateWorkspace(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	var in workspace.CreateInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "无效请求体")
		return
	}
	if !d.scopeAll(r, sess, "workspace.write") {
		if in.WorkstationID == "" || !d.userIDMayUseWorkstation(r.Context(), sess.UserID, in.WorkstationID, sess.Roles) {
			writeErr(w, http.StatusForbidden, "无权在该工作站创建工作区")
			return
		}
	}
	if !d.authorizeWorkspaceEmployee(w, r, sess, in.EmployeeID, in.WorkstationID) {
		return
	}
	if !d.checkWorkspaceLocation(w, r, in.WorkstationID, in.RootPath, in.Path) {
		return
	}
	in.OwnerUserID = sess.UserID
	if in.EmployeeID != "" {
		e, err := d.Employees.Get(r.Context(), in.EmployeeID)
		if err != nil {
			writeErr(w, 400, "员工不存在")
			return
		}
		in.OwnerUserID = e.OwnerUserID
	}
	account, err := d.Auth.Users().FindByID(r.Context(), in.OwnerUserID)
	if err != nil || account == nil {
		writeErr(w, 400, "找不到工作区所有者")
		return
	}
	in.UserDirectory = account.Username
	ws, err := d.Workspaces.Create(r.Context(), in, sess.UserID, clientIP(r))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, ws)
}

func (d Deps) handleGetWorkspace(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	ws, err := d.Workspaces.Get(r.Context(), r.PathValue("id"))
	if err != nil || ws == nil {
		writeErr(w, http.StatusNotFound, "工作区不存在")
		return
	}
	if !d.canAccessWorkspace(r, sess, ws, "workspace.read") {
		writeErr(w, http.StatusNotFound, "工作区不存在或无权限")
		return
	}
	writeJSON(w, http.StatusOK, ws)
}

func (d Deps) handleUpdateWorkspace(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	ws, err := d.Workspaces.Get(r.Context(), r.PathValue("id"))
	if err != nil || ws == nil {
		writeErr(w, http.StatusNotFound, "工作区不存在")
		return
	}
	if !d.canWriteWorkspace(r, sess, ws) {
		writeErr(w, http.StatusForbidden, "无权修改该工作区")
		return
	}
	var body struct {
		RootPath      string `json:"root_path"`
		WorkstationID string `json:"workstation_id"`
		Path          string `json:"path"`
		Repository    string `json:"repository"`
		Branch        string `json:"branch"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, 400, "无效请求体")
		return
	}
	node := body.WorkstationID
	if node == "" {
		node = ws.WorkstationID
	}
	if !d.scopeAll(r, sess, "workspace.write") && !d.userIDMayUseWorkstation(r.Context(), sess.UserID, node, sess.Roles) {
		writeErr(w, 403, "无权使用目标工作站")
		return
	}
	if !d.authorizeWorkspaceEmployee(w, r, sess, ws.EmployeeID, node) {
		return
	}
	if ws.OwnerUserID != "" {
		if body.RootPath == "" {
			body.RootPath = ws.RootPath
		}
		if body.Path == "" {
			body.Path = ws.Path
		}
		if !d.checkWorkspaceLocation(w, r, node, body.RootPath, body.Path) {
			return
		}
		if node != ws.WorkstationID {
			employees, err := d.Employees.List(r.Context())
			if err != nil {
				writeErr(w, 503, "无法核验已绑定员工")
				return
			}
			for _, e := range employees {
				if e.WorkspaceID == ws.ID && e.WorkstationID != "" && e.WorkstationID != node {
					writeErr(w, 409, "请先解除其他工作站的员工绑定")
					return
				}
			}
		}
	} else if body.RootPath != "" {
		writeErr(w, 400, "请选择新建工作区以使用用户根目录")
		return
	}
	res, err := d.Workspaces.Update(r.Context(), r.PathValue("id"), body.WorkstationID, body.RootPath, body.Path, body.Repository, body.Branch, sess.UserID, clientIP(r))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (d Deps) handleBindWorkspace(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	ws, err := d.Workspaces.Get(r.Context(), r.PathValue("id"))
	if err != nil || ws == nil {
		writeErr(w, http.StatusNotFound, "工作区不存在")
		return
	}
	if !d.canWriteWorkspace(r, sess, ws) {
		writeErr(w, http.StatusForbidden, "无权修改该工作区")
		return
	}
	var body struct {
		Detach     bool   `json:"detach"`
		EmployeeID string `json:"employee_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "无效请求体")
		return
	}
	if !d.authorizeWorkspaceEmployee(w, r, sess, ws.EmployeeID, ws.WorkstationID) || !d.authorizeWorkspaceEmployee(w, r, sess, body.EmployeeID, ws.WorkstationID) {
		return
	}
	var res *workspace.Workspace
	if ws.OwnerUserID != "" {
		if body.EmployeeID == "" {
			writeErr(w, 400, "请指定员工")
			return
		}
		e, eerr := d.Employees.Get(r.Context(), body.EmployeeID)
		if eerr != nil || e.OwnerUserID != ws.OwnerUserID {
			writeErr(w, 403, "只允许绑定工作区所有者的数字员工")
			return
		}
		if body.Detach {
			if e.WorkspaceID != ws.ID {
				writeErr(w, 409, "员工当前未绑定该工作区")
				return
			}
			res, err = d.Workspaces.DetachManaged(r.Context(), ws, e.ID, sess.UserID, clientIP(r))
		} else {
			res, err = d.Workspaces.BindEmployee(r.Context(), ws.ID, e.ID, sess.UserID, clientIP(r))
		}
	} else if strings.TrimSpace(body.EmployeeID) == "" {
		res, err = d.Workspaces.UnbindEmployee(r.Context(), r.PathValue("id"), sess.UserID, clientIP(r))
	} else {
		res, err = d.Workspaces.BindEmployee(r.Context(), r.PathValue("id"), body.EmployeeID, sess.UserID, clientIP(r))
	}
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (d Deps) handleDeleteWorkspace(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	ws, err := d.Workspaces.Get(r.Context(), r.PathValue("id"))
	if err != nil || ws == nil {
		writeErr(w, http.StatusNotFound, "工作区不存在")
		return
	}
	if !d.canWriteWorkspace(r, sess, ws) {
		writeErr(w, http.StatusForbidden, "无权删除该工作区")
		return
	}
	if !d.authorizeWorkspaceEmployee(w, r, sess, ws.EmployeeID, ws.WorkstationID) {
		return
	}
	if err := d.Workspaces.Delete(r.Context(), r.PathValue("id"), sess.UserID, clientIP(r)); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (d Deps) handleListWorkstations(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	all := d.Workstations.List(r.Context())
	ids := make([]string, 0, len(all))
	byID := make(map[string]workstation.View, len(all))
	for _, v := range all {
		ids = append(ids, v.ID)
		byID[v.ID] = v
	}
	allowed := d.filterWorkstationIDs(r, sess, ids)
	items := make([]workstationListItem, 0, len(allowed))
	for _, id := range allowed {
		items = append(items, workstationListItem{
			View:            byID[id],
			CreatedByUserID: d.workstationCreatedBy(r.Context(), id),
			CanWrite:        d.canWriteWorkstation(r, sess, id),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

type workstationListItem struct {
	workstation.View
	CreatedByUserID string `json:"created_by_user_id,omitempty"`
	CanWrite        bool   `json:"can_write"`
}

func (d Deps) handleGetWorkstation(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	id := r.PathValue("id")
	if !d.canAccessWorkstation(r, sess, id) {
		writeErr(w, http.StatusNotFound, "工作站不存在或无权限")
		return
	}
	writeJSON(w, http.StatusOK, d.Workstations.Get(r.Context(), id))
}

func (d Deps) handleRefreshWorkstationModels(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	id := r.PathValue("id")
	if d.Workstations == nil {
		writeErr(w, http.StatusServiceUnavailable, "工作站服务未启用")
		return
	}
	if !d.canAccessWorkstation(r, sess, id) {
		writeErr(w, http.StatusNotFound, "工作站不存在或无权限")
		return
	}
	before := d.Workstations.ModelsUpdatedAt(id)
	if err := d.Workstations.RequestModelRefresh(id); err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	deadline := time.Now().Add(28 * time.Second)
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		if d.Workstations.ModelsUpdatedAt(id).After(before) {
			view := d.Workstations.Get(r.Context(), id)
			writeJSON(w, http.StatusOK, map[string]any{
				"models":       view.Models,
				"providers":    view.Providers,
				"model_errors": view.ModelErrors,
				"version":      view.Version,
			})
			return
		}
		select {
		case <-r.Context().Done():
			writeErr(w, http.StatusRequestTimeout, "请求已取消")
			return
		case <-ticker.C:
			if time.Now().After(deadline) {
				writeErr(w, http.StatusGatewayTimeout, "工作站未在时限内返回模型列表")
				return
			}
		}
	}
}

func (d Deps) handleListSessions(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	list, _ := d.Sessions.List(r.Context())
	items := d.filterSessions(r, sess, list, "session.read")
	if d.Employees != nil {
		for _, s := range items {
			if s == nil || s.Provider != "" {
				continue
			}
			if e, err := d.Employees.Get(r.Context(), s.EmployeeID); err == nil && e != nil && e.DefaultProvider != "" {
				s.Provider = e.DefaultProvider
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (d Deps) handleCreateSession(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	var in session.CreateInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "无效请求体")
		return
	}
	if !d.scopeAll(r, sess, "session.write") {
		if in.EmployeeID != "" && !d.employeeOwnedBy(r, sess, in.EmployeeID, "session.write") {
			writeErr(w, http.StatusForbidden, "无权为该数字员工创建会话")
			return
		}
		if in.EmployeeID == "" && (in.WorkstationID == "" || !d.userIDMayUseWorkstation(r.Context(), sess.UserID, in.WorkstationID, sess.Roles)) {
			writeErr(w, http.StatusForbidden, "无权在该工作站创建会话")
			return
		}
	}
	if in.EmployeeID != "" && d.Employees != nil {
		e, err := d.Employees.Get(r.Context(), in.EmployeeID)
		if err != nil {
			writeErr(w, 400, "员工不存在")
			return
		}
		if in.WorkstationID != "" && e.WorkstationID != "" && in.WorkstationID != e.WorkstationID {
			writeErr(w, 403, "工作站与员工不一致")
			return
		}
		ref := in.WorkspaceID
		if ref == "" {
			ref = e.WorkspaceID
		}
		if !d.authorizeWorkspaceRef(w, r, sess, ref, e.WorkstationID, "session.write", e.OwnerUserID) {
			return
		}
	}
	s, err := d.Sessions.Create(r.Context(), in, sess.UserID, clientIP(r))
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, s)
}

func (d Deps) handleGetSession(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	s, err := d.Sessions.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if !d.canSeeSession(r, sess, s, "session.read") {
		writeErr(w, http.StatusNotFound, "session 不存在")
		return
	}
	writeJSON(w, http.StatusOK, s)
}

func (d Deps) handleSessionTransition(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	var body struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Status == "" {
		writeErr(w, http.StatusBadRequest, "需要 status")
		return
	}
	cur, err := d.Sessions.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if !d.canSeeSession(r, sess, cur, "session.write") {
		writeErr(w, http.StatusNotFound, "session 不存在")
		return
	}
	s, err := d.Sessions.Transition(r.Context(), r.PathValue("id"), body.Status, sess.UserID, clientIP(r))
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s)
}

func (d Deps) handleListJobs(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	list, _ := d.Jobs.List(r.Context())
	scope := d.resolveScope(r.Context(), sess, "job.read")
	if scope == authz.ScopeALL {
		writeJSON(w, http.StatusOK, map[string]any{"items": list})
		return
	}
	emps, _ := d.Employees.List(r.Context())
	visible := d.filterEmployees(r, sess, emps)
	allowed := map[string]struct{}{}
	for _, e := range visible {
		allowed[e.ID] = struct{}{}
	}
	out := make([]*job.Job, 0)
	for _, j := range list {
		if _, ok := allowed[j.EmployeeID]; ok {
			out = append(out, j)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (d Deps) ensureUserQuota(w http.ResponseWriter, r *http.Request, sess *auth.Session) error {
	if d.Quota == nil || sess == nil || sess.UserID == "" {
		return nil
	}
	roles := sess.Roles
	if u, err := d.Auth.Users().FindByID(r.Context(), sess.UserID); err == nil && u != nil && len(u.Roles) > 0 {
		roles = u.Roles
	}
	if err := d.Quota.CheckUser(r.Context(), sess.UserID, roles, 1, 1); err != nil {
		if err == quota.ErrExceeded {
			writeErr(w, http.StatusTooManyRequests, "本月 Token 配额已用尽，无法创建新任务")
			return err
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return err
	}
	return nil
}

func (d Deps) handleCreateJob(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	var in job.CreateInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "无效请求体")
		return
	}
	switch job.NormalizeSource(in.Source) {
	case job.SourceWebhookReviewed, job.SourceWebhookTrusted:
		writeErr(w, http.StatusBadRequest, "该来源只允许通过 Webhook 安全策略创建")
		return
	}
	if in.CreatedBy == "" || !d.scopeAll(r, sess, "job.write") {
		in.CreatedBy = sess.UserID
	}
	if !d.scopeAll(r, sess, "job.write") {
		if in.EmployeeID != "" && !d.employeeOwnedBy(r, sess, in.EmployeeID, "job.write") {
			writeErr(w, http.StatusForbidden, "无权为该数字员工创建任务")
			return
		}
		if in.EmployeeID == "" && (in.WorkstationID == "" || !d.userIDMayUseWorkstation(r.Context(), sess.UserID, in.WorkstationID, sess.Roles)) {
			writeErr(w, http.StatusForbidden, "无权在该工作站创建任务")
			return
		}
	}
	if in.EmployeeID != "" && d.Employees != nil {
		e, err := d.Employees.Get(r.Context(), in.EmployeeID)
		if err != nil {
			writeErr(w, 400, "员工不存在")
			return
		}
		node := e.WorkstationID
		if in.WorkstationID != "" && in.WorkstationID != node {
			writeErr(w, 403, "任务工作站与员工不一致")
			return
		}
		ref := in.WorkspaceID
		if ref == "" {
			ref = e.WorkspaceID
		}
		if !d.authorizeWorkspaceRef(w, r, sess, ref, node, "job.write", e.OwnerUserID) {
			return
		}
	}
	if in.Source == "" {
		in.Source = job.SourceWeb
	}
	if err := d.ensureUserQuota(w, r, sess); err != nil {
		return
	}
	j, dup, err := d.Jobs.Create(r.Context(), in, sess.UserID, clientIP(r))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	code := http.StatusCreated
	if dup {
		code = http.StatusOK
	}
	writeJSON(w, code, map[string]any{"job": j, "idempotent": dup})
}

func (d Deps) handleGetJob(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	j, err := d.Jobs.Get(r.Context(), r.PathValue("id"))
	if err != nil || j == nil {
		writeErr(w, http.StatusNotFound, "任务不存在")
		return
	}
	if !d.canAccessJob(r, sess, j, "job.read") {
		writeErr(w, http.StatusNotFound, "任务不存在或无权限")
		return
	}
	writeJSON(w, http.StatusOK, j)
}

func (d Deps) handleJobTimeline(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	j, err := d.Jobs.Get(r.Context(), r.PathValue("id"))
	if err != nil || j == nil {
		writeErr(w, http.StatusNotFound, "任务不存在")
		return
	}
	if !d.canAccessJob(r, sess, j, "job.read") {
		writeErr(w, http.StatusNotFound, "任务不存在或无权限")
		return
	}
	evs, err := d.Jobs.Timeline(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": evs})
}

func (d Deps) handleJobTransition(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	existing, err := d.Jobs.Get(r.Context(), r.PathValue("id"))
	if err != nil || existing == nil {
		writeErr(w, http.StatusNotFound, "任务不存在")
		return
	}
	if !d.canAccessJob(r, sess, existing, "job.write") {
		writeErr(w, http.StatusForbidden, "无权推进该任务状态")
		return
	}
	var body struct {
		Status  string            `json:"status"`
		Payload map[string]string `json:"payload"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Status == "" {
		writeErr(w, http.StatusBadRequest, "需要 status")
		return
	}
	j, err := d.Jobs.Transition(r.Context(), r.PathValue("id"), body.Status, sess.UserID, clientIP(r), body.Payload)
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	_ = d.Notify.DispatchTerminal(r.Context(), j, d.Automation)
	if d.Scheduler != nil && j.WorkstationID != "" {
		d.Scheduler.Release(j.WorkstationID)
	}
	writeJSON(w, http.StatusOK, j)
}

func (d Deps) handleRecoverJob(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	j, err := d.Jobs.Get(r.Context(), r.PathValue("id"))
	if err != nil || j == nil {
		writeErr(w, http.StatusNotFound, "任务不存在")
		return
	}
	if !d.canAccessJob(r, sess, j, "job.cancel") {
		writeErr(w, http.StatusForbidden, "无权核实该任务")
		return
	}
	if d.Scheduler == nil {
		writeErr(w, http.StatusServiceUnavailable, "调度器不可用")
		return
	}
	if err := d.Scheduler.RecoverJob(r.Context(), j.ID, sess.UserID); err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"requested": true})
}

func (d Deps) handleCancelJob(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	existing, err := d.Jobs.Get(r.Context(), r.PathValue("id"))
	if err != nil || existing == nil {
		writeErr(w, http.StatusNotFound, "任务不存在")
		return
	}
	if !d.canAccessJob(r, sess, existing, "job.cancel") {
		writeErr(w, http.StatusForbidden, "无权取消该任务")
		return
	}
	var j *job.Job
	if d.Scheduler != nil {
		j, err = d.Scheduler.CancelJob(r.Context(), r.PathValue("id"), sess.UserID, clientIP(r))
	} else {
		j, err = d.Jobs.Cancel(r.Context(), r.PathValue("id"), sess.UserID, clientIP(r))
	}
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	_ = d.Notify.DispatchTerminal(r.Context(), j, d.Automation)
	writeJSON(w, http.StatusOK, j)
}

func (d Deps) handleListMessages(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	list, _ := d.Messages.List(r.Context(), limit)
	if !d.scopeAll(r, sess, "message.read") {
		out := list[:0]
		for _, msg := range list {
			if d.canSeeMessage(r, sess, msg) {
				out = append(out, msg)
			}
		}
		list = out
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": list})
}

func (d Deps) handleSendMessage(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	var in message.SendInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "无效请求体")
		return
	}
	if !d.scopeAll(r, sess, "message.write") {
		in.SenderType = message.TypeUser
		in.SenderID = sess.UserID
		if in.ReceiverType == message.TypeEmployee && !d.employeeOwnedBy(r, sess, in.ReceiverID, "message.write") {
			writeErr(w, http.StatusForbidden, "无权向该数字员工发消息")
			return
		}
	}
	msg, err := d.Messages.Send(r.Context(), in, sess.UserID, clientIP(r))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, msg)
}

func (d Deps) handleAudit(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	d.handleAuditEnhanced(w, r, sess)
}

func (d Deps) handleSettings(w http.ResponseWriter, _ *http.Request, _ *auth.Session) {
	writeJSON(w, http.StatusOK, map[string]any{
		"heartbeat_interval_sec":    5,
		"offline_after_sec":         15,
		"max_sessions_per_employee": 1,
		"note":                      "Secret 类配置不在此回显",
	})
}

func (d Deps) handleSSE(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, 500, "不支持 SSE")
		return
	}
	if !acquireEventStream(sess.UserID) {
		writeErr(w, 429, "事件连接数量超过上限")
		return
	}
	defer releaseEventStream(sess.UserID)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	ch := d.Bus.Subscribe(32)
	defer d.Bus.Unsubscribe(ch)
	send := func(ev eventbus.Event) bool {
		current, err := d.Auth.Authenticate(r.Context(), bearer(r))
		if err != nil || current.MFARequired && !current.MFAAuthenticated {
			return false
		}
		grants, err := d.Auth.PermissionGrants(r.Context(), current)
		if err != nil {
			return false
		}
		request := r.WithContext(authz.WithAuthz(r.Context(), "", authz.ScopeNONE, toAuthzGrants(grants)))
		if d.visibleBusEvent(request, current, ev) {
			_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(15 * time.Second))
			writeSSE(w, flusher, ev)
		}
		return true
	}
	for _, ev := range d.Bus.Recent(5) {
		if !send(ev) {
			return
		}
	}
	timer := time.NewTicker(30 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-timer.C:
			if _, err := d.Auth.Authenticate(r.Context(), bearer(r)); err != nil {
				return
			}
			_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(15 * time.Second))
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case ev, ok := <-ch:
			if !ok || !send(ev) {
				return
			}
		}
	}
}

func writeSSE(w http.ResponseWriter, flusher http.Flusher, ev eventbus.Event) {
	payload, _ := json.Marshal(ev)
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, payload)
	flusher.Flush()
}

type authed func(http.ResponseWriter, *http.Request, *auth.Session)

func (d Deps) requireSuperAdmin(next authed) authed {
	return func(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
		for _, role := range sess.Roles {
			if role == "SUPER_ADMIN" {
				next(w, r, sess)
				return
			}
		}
		writeErr(w, http.StatusForbidden, "此操作仅限超级管理员")
	}
}

func (d Deps) requireAuth(next authed) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !validCookieRequest(r) {
			writeErr(w, 403, "浏览器请求来源校验失败")
			return
		}
		sess, err := d.Auth.Authenticate(r.Context(), bearer(r))
		if err != nil {
			if err == auth.ErrUserDisabled {
				writeErr(w, http.StatusForbidden, err.Error())
				return
			}
			writeErr(w, http.StatusUnauthorized, "未登录")
			return
		}
		if !d.checkReauthRate(w, r, sess) {
			return
		}
		next(w, r, sess)
	}
}

func (d Deps) requirePerm(code string, next authed) http.HandlerFunc {
	return d.requireScopedPermission(code, false, next)
}

// 员工档案和飞书绑定支持本人自助，处理函数仍须逐一校验员工归属。
func (d Deps) requireEmployeeAccess(code string, next authed) http.HandlerFunc {
	return d.requireScopedPermission(code, true, next)
}

func (d Deps) requireScopedPermission(code string, allowOwner bool, next authed) http.HandlerFunc {
	// 上层 AuthZ 管道：鉴权 → 权限码 → Scope 注入 → 业务 handler（§18/§46）
	return d.requireAuth(func(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
		if sess.MFARequired && (!sess.MFAAuthenticated || d.Approvals == nil || !d.Approvals.TOTPEnabled(r.Context(), sess.UserID)) {
			writeJSON(w, 403, map[string]any{"error": "管理员必须先完成双因子验证，请前往审批中心绑定 TOTP", "needs_mfa_enrollment": true})
			return
		}
		grants, err := d.Auth.PermissionGrants(r.Context(), sess)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		az := toAuthzGrants(grants)
		scope := authz.Resolve(az, code)
		if scope == authz.ScopeNONE && allowOwner {
			scope = authz.ScopeOWN
		}
		if scope == authz.ScopeNONE {
			writeErr(w, 403, "权限不足")
			return
		}
		ctx := authz.WithAuthz(r.Context(), code, scope, az)
		next(w, r.WithContext(ctx), sess)
	})
}

// requirePermStepUp 权限 + 短时二次认证（吊销证书/删 Employee 等）。
func (d Deps) requirePermStepUp(code string, next authed) http.HandlerFunc {
	return d.requirePerm(code, func(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
		if err := d.Auth.RequireStepUp(sess); err != nil {
			writeErr(w, http.StatusForbidden, err.Error())
			return
		}
		next(w, r, sess)
	})
}

func bearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if strings.HasPrefix(strings.ToLower(h), "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	if token := r.Header.Get("X-Session-Token"); token != "" {
		return token
	}
	if c, err := r.Cookie(sessionCookie); err == nil {
		return c.Value
	}
	return ""
}

func (d Deps) auditUser(r *http.Request, sess *auth.Session, action string, meta map[string]string) {
	if d.Audit == nil || sess == nil || sess.UserID == "" {
		return
	}
	d.Audit.Log(r.Context(), "USER", sess.UserID, action, "success", clientIP(r), meta)
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("X-XSS-Protection", "1; mode=block")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		next.ServeHTTP(w, r)
	})
}

func clientIP(r *http.Request) string {
	if ip, ok := r.Context().Value(addressKey{}).(string); ok && ip != "" {
		return ip
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && host != "" {
		return host
	}
	return r.RemoteAddr
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}
