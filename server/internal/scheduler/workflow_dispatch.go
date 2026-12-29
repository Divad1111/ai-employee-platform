package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	aiev1 "github.com/ai-employee-platform/gen/go/aie/v1"
	"github.com/ai-employee-platform/server/internal/mcp"
	"github.com/ai-employee-platform/server/internal/mcpauth"
	"github.com/ai-employee-platform/server/internal/workflowmcp"
)

// FullCommandPusher 支持结构化载荷的命令下发。
type FullCommandPusher interface {
	PushCommandFull(wsID string, typ aiev1.CommandType, employeeID, jobID, payloadJSON string, apply func(*aiev1.Command)) (*aiev1.Command, error)
}

// SetWorkflowMCP 注入工作流MCP。
func (s *Service) SetWorkflowMCP(wf *workflowmcp.Service, mcpPublicURL string) {
	s.WorkflowMCP = wf
	s.MCPPublicURL = mcpPublicURL
}

// SetMCPAuth 注入 MCP Token 服务。
func (s *Service) SetMCPAuth(a *mcpauth.Service) { s.MCPAuth = a }

// SetMCP 注入多用户 MCP 服务。
func (s *Service) SetMCP(m *mcp.Service) { s.MCP = m }

// SetFullPusher 注入支持结构化载荷的 Pusher。
func (s *Service) SetFullPusher(p FullCommandPusher) { s.FullPusher = p }

// SyncSkills 向工作站推送技能包同步命令。
func (s *Service) SyncSkills(ctx context.Context, workstationID, employeeID string, skillIDs []string) error {
	if s.WorkflowMCP == nil || s.FullPusher == nil {
		return fmt.Errorf("技能同步未就绪")
	}
	var packages []*aiev1.SkillPackage
	ids := skillIDs
	if len(ids) == 0 && employeeID != "" {
		scope, err := s.WorkflowMCP.ResolveScope(ctx, employeeID)
		if err != nil {
			return err
		}
		ids = scope.SkillIDs
	}
	for _, id := range ids {
		sp, md, err := s.WorkflowMCP.ExportSkill(ctx, id)
		if err != nil {
			continue
		}
		pkg := &aiev1.SkillPackage{
			Id: sp.ID, CursorName: sp.CursorName, Version: sp.Version,
			SkillMd: md, ContentHash: sp.ContentHash,
		}
		for _, f := range sp.Files {
			pkg.Files = append(pkg.Files, &aiev1.SkillFile{
				Path: f.Path, Content: f.Content, Sha256: f.SHA256,
			})
		}
		packages = append(packages, pkg)
	}
	provider := ""
	if s.Employees != nil && employeeID != "" {
		e, err := s.Employees.Get(ctx, employeeID)
		if err != nil {
			return err
		}
		if e != nil {
			provider = e.DefaultProvider
		}
	}
	payload, _ := json.Marshal(map[string]any{"employee_id": employeeID, "count": len(packages), "provider": provider})
	_, err := s.FullPusher.PushCommandFull(workstationID, aiev1.CommandType_COMMAND_TYPE_SYNC_SKILLS,
		employeeID, "", string(payload), func(cmd *aiev1.Command) {
			cmd.Structured = &aiev1.Command_SyncSkills{
				SyncSkills: &aiev1.SyncSkillsPayload{
					EmployeeId: employeeID,
					Packages:   packages,
				},
			}
		})
	return err
}

// buildStartJobPayload 组装 START_JOB 结构化载荷。
func (s *Service) buildStartJobPayload(ctx context.Context, employeeID, prompt, workspaceID, workspacePath, workflowID string) (*aiev1.StartJobPayload, error) {
	start := &aiev1.StartJobPayload{
		Prompt:        prompt,
		WorkspaceId:   workspaceID,
		WorkspacePath: workspacePath,
		Provider:      "cursor",
	}
	if s.Employees != nil {
		if e, err := s.Employees.Get(ctx, employeeID); err == nil && e != nil && e.DefaultProvider != "" {
			start.Provider = e.DefaultProvider
		}
	}
	if s.WorkflowMCP != nil {
		scope, err := s.WorkflowMCP.ResolveScope(ctx, employeeID)
		if err != nil {
			return nil, err
		}
		if workflowID != "" {
			if !scope.InScopeWorkflow(workflowID) {
				return nil, fmt.Errorf("员工未授权工作流 %s", workflowID)
			}
			wf, err := s.WorkflowMCP.GetWorkflow(ctx, workflowID)
			if err != nil {
				return nil, err
			}
			yamlOut, _ := workflowmcp.WorkflowToYAML(wf)
			start.WorkflowId = wf.ID
			start.WorkflowVersion = wf.Version
			start.WorkflowYaml = yamlOut
		}
		// 技能包
		for _, sid := range scope.SkillIDs {
			sp, md, err := s.WorkflowMCP.ExportSkill(ctx, sid)
			if err != nil {
				continue
			}
			start.SkillCursorNames = append(start.SkillCursorNames, sp.CursorName)
			pkg := &aiev1.SkillPackage{
				Id: sp.ID, CursorName: sp.CursorName, Version: sp.Version,
				SkillMd: md, ContentHash: sp.ContentHash,
			}
			for _, f := range sp.Files {
				pkg.Files = append(pkg.Files, &aiev1.SkillFile{
					Path: f.Path, Content: f.Content, Sha256: f.SHA256,
				})
			}
			start.SkillPackages = append(start.SkillPackages, pkg)
		}
	}
	// 多用户 MCP 绑定下发：查询当前员工启用的所有 MCP 绑定 (§7, §30)
	hasWorkflowMCP := false
	ownerID := ""
	if s.Employees != nil {
		if e, err := s.Employees.Get(ctx, employeeID); err == nil && e != nil {
			ownerID = e.OwnerUserID
		}
	}
	if s.MCP != nil {
		if bnds, err := s.MCP.ListBindingsByEmployee(ctx, employeeID); err == nil && len(bnds) > 0 {
			for _, b := range bnds {
				if !b.Enabled {
					continue
				}
				srv, err := s.MCP.GetServer(ctx, b.MCPServerID)
				if err != nil || srv.Status != mcp.StatusActive || !s.MCP.UserCanAccess(ctx, ownerID, srv.ID, false) {
					continue
				}
				if builtin, ok := mcpauth.FindBuiltin(srv.ID); ok {
					if builtin.Name == mcpauth.Workflow {
						hasWorkflowMCP = true
						continue
					}
					secret, err := s.sessionMCPSecretFor(ctx, employeeID, builtin.Name)
					if err != nil {
						return nil, err
					}
					start.McpServers = append(start.McpServers, &aiev1.MCPServerSpec{
						Name: builtin.Name, Type: "http", Url: mcpauth.Endpoint(s.MCPPublicURL, builtin.Name),
						Headers: map[string]string{"Authorization": "Bearer " + secret},
					})
					continue
				}
				spec := &aiev1.MCPServerSpec{
					Name:    srv.Name,
					Type:    srv.Transport,
					Url:     srv.Endpoint,
					Headers: map[string]string{},
					Env:     map[string]string{},
				}
				if srv.Config != nil {
					if h, ok := srv.Config["headers"].(map[string]any); ok {
						for k, v := range h {
							if str, ok := v.(string); ok {
								spec.Headers[k] = str
							}
						}
					}
					if e, ok := srv.Config["env"].(map[string]any); ok {
						for k, v := range e {
							if str, ok := v.(string); ok {
								spec.Env[k] = str
							}
						}
					}
					if args, ok := srv.Config["args"].([]any); ok {
						for _, a := range args {
							if str, ok := a.(string); ok {
								spec.Args = append(spec.Args, str)
							}
						}
					}
					if cmd, ok := srv.Config["command"].(string); ok && cmd != "" {
						spec.Command = cmd
					}
				}
				if spec.Type == "" {
					spec.Type = "http"
				}
				if spec.Type == "stdio" && spec.Command == "" {
					spec.Command = srv.Endpoint
				}
				// 注入已绑定的身份凭证（若有）
				if b.CredentialID != "" {
					if s.Employees == nil {
						return nil, fmt.Errorf("员工身份不可用")
					}
					e, err := s.Employees.Get(ctx, employeeID)
					if err != nil || e == nil {
						return nil, fmt.Errorf("员工身份不可用")
					}
					if err := s.MCP.CredentialForOwner(ctx, b.CredentialID, e.OwnerUserID); err != nil {
						return nil, err
					}
					authn, err := s.MCP.ResolveAuthentication(ctx, b.CredentialID, spec.Type)
					if err != nil {
						return nil, fmt.Errorf("MCP 服务 %s 的凭证不可用: %w", srv.Name, err)
					}
					for key, value := range authn.Headers {
						// 请求头不区分大小写，避免旧配置与绑定凭证同时携带两份认证。
						for existing := range spec.Headers {
							if strings.EqualFold(existing, key) {
								delete(spec.Headers, existing)
							}
						}
						spec.Headers[key] = value
					}
					for key, value := range authn.Env {
						spec.Env[key] = value
					}
				}
				start.McpServers = append(start.McpServers, spec)
			}
		} else {
			// 若无任何绑定记录，保持向下兼容：默认启用 workflow-mcp
			hasWorkflowMCP = true
		}
	} else {
		hasWorkflowMCP = true
	}

	if s.MCP != nil && !s.MCP.UserCanAccess(ctx, ownerID, "mcp-workflow", false) {
		hasWorkflowMCP = false
	}

	// 若绑定了 workflow-mcp（或兜底）：下发系统内置 workflow-mcp，携带员工动态 Token
	if hasWorkflowMCP && s.MCPPublicURL != "" && s.MCPAuth != nil {
		secret, err := s.sessionMCPSecret(ctx, employeeID)
		if err == nil && secret != "" {
			start.McpServers = append(start.McpServers, &aiev1.MCPServerSpec{
				Name: "workflow-mcp",
				Type: "http",
				Url:  s.MCPPublicURL,
				Headers: map[string]string{
					"Authorization": "Bearer " + secret,
				},
			})
		}
	}
	return start, nil
}

// sessionMCPSecret keeps MCP configuration stable for one employee session.
// ACP sessions receive MCP servers only at session creation, so issuing a new
// credential for every job would otherwise discard the agent context.
func (s *Service) sessionMCPSecret(ctx context.Context, employeeID string) (string, error) {
	return s.sessionMCPSecretFor(ctx, employeeID, mcpauth.Workflow)
}

func (s *Service) sessionMCPSecretFor(ctx context.Context, employeeID, service string) (string, error) {
	if s.MCPAuth == nil {
		return "", fmt.Errorf("MCP token service is unavailable")
	}
	generation := int64(0)
	if s.Employees != nil {
		if e, err := s.Employees.Get(ctx, employeeID); err == nil && e != nil {
			generation = e.SessionGeneration
		}
	}
	key := fmt.Sprintf("%s:%d:%s", employeeID, generation, service)
	s.mcpTokenMu.Lock()
	defer s.mcpTokenMu.Unlock()
	if s.mcpTokens == nil {
		s.mcpTokens = map[string]sessionMCPToken{}
	}
	if cached, ok := s.mcpTokens[key]; ok && (cached.expiresAt.IsZero() || time.Until(cached.expiresAt) > time.Hour) {
		return cached.secret, nil
	}
	// Employee workflow sessions can use explicit per-document grants.
	// Collector sessions can request individual owner approvals. Manual tokens stay read-only.
	scope := mcpauth.ScopeRead
	if service == mcpauth.Workflow {
		scope = mcpauth.ScopeEmployeeWorkflow
	} else if service == mcpauth.Collector {
		scope = mcpauth.ScopeEmployeeCollector
	}
	issued, err := s.MCPAuth.IssueFor(ctx, service, mcpauth.SubjectEmployee, employeeID,
		scope, "employee-session", "scheduler", 0)
	if err != nil || issued == nil {
		return "", err
	}
	var expiresAt time.Time
	if issued.Token != nil && issued.Token.ExpiresAt != nil {
		expiresAt = *issued.Token.ExpiresAt
	}
	s.mcpTokens[key] = sessionMCPToken{secret: issued.Secret, expiresAt: expiresAt}
	return issued.Secret, nil
}
