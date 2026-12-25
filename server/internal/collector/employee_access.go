package collector

import (
	"context"
	"errors"
	"time"

	aiev1 "github.com/ai-employee-platform/gen/go/aie/v1"
	"github.com/ai-employee-platform/server/internal/employee"
	"github.com/ai-employee-platform/server/internal/job"
	"github.com/ai-employee-platform/server/internal/mcp"
	"github.com/ai-employee-platform/server/internal/mcpauth"
	"github.com/ai-employee-platform/server/internal/mcpserver"
)

const (
	employeePolicy  = "employee_write_policy"
	employeePending = "employee_confirmation"
	ConfirmWrite    = "confirm"
	DirectWrite     = "direct"
)

var ErrEmployeeWrite = errors.New("当前任务没有有效的采集器写入授权，请检查员工绑定和工具权限后重新发起任务")

// Explicit opt-in keeps new tools, deletes and opaque uploads outside this policy.
var employeeTools = map[string]string{
	"create_feishu_docx": "创建文档", "append_feishu_docx": "追加文档内容",
	"update_feishu_docx_block": "修改文档块", "add_feishu_doc_comment": "添加评论",
	"create_feishu_wiki_node": "创建知识库节点", "move_feishu_wiki_node": "移动知识库节点",
	"update_feishu_wiki_title": "修改知识库标题",
	"write_feishu_sheet":       "写入单元格", "write_feishu_sheet_styles": "设置表格样式",
	"merge_feishu_sheet_cells": "合并单元格", "unmerge_feishu_sheet_cells": "拆分单元格",
	"create_feishu_sheet_tab": "创建工作表", "rename_feishu_sheet_tab": "重命名工作表",
	"create_bitable_record": "新增多维表记录", "update_bitable_record": "修改多维表记录",
	"send_feishu_message": "发送私聊消息", "send_feishu_group_message": "发送群消息",
	"send_feishu_card": "发送消息卡片", "reply_feishu_message": "回复消息",
	"create_feishu_task": "创建任务", "create_feishu_event": "创建日程",
	"create_feishu_meeting": "预约会议", "create_feishu_approval": "发起本人审批",
}

type EmployeeWrites struct {
	Employees *employee.Service
	MCP       *mcp.Service
	Tokens    *mcpauth.Service
	GetJob    func(context.Context, string) (*job.Job, error)
	Audit     func(context.Context, string, string, map[string]string)
	Cards     *WriteCards
}

type WritePolicy struct {
	Binding   string            `json:"binding_id"`
	Revision  string            `json:"revision"`
	Modes     map[string]string `json:"modes"`
	UpdatedBy string            `json:"updated_by"`
}

func (s *Service) binding(ctx context.Context, owner, id string) (*mcp.EmployeeMCPBinding, error) {
	w := s.EmployeeWrites
	if w == nil || w.MCP == nil || w.Employees == nil || owner == "" || owner == "*" {
		return nil, ErrEmployeeWrite
	}
	e, err := w.Employees.Get(ctx, id)
	if err != nil || e == nil || e.OwnerUserID != owner {
		return nil, ErrEmployeeWrite
	}
	bindings, err := w.MCP.ListBindingsByEmployee(ctx, id)
	if err != nil {
		return nil, err
	}
	for _, b := range bindings {
		if b.MCPServerID == "mcp-collector" && b.ID != "" {
			return b, nil
		}
	}
	return nil, ErrEmployeeWrite
}

func (s *Service) WritePolicy(ctx context.Context, owner, id string) (WritePolicy, map[string]string, error) {
	b, err := s.binding(ctx, owner, id)
	if err != nil {
		return WritePolicy{}, nil, err
	}
	p, err := load[WritePolicy](ctx, s.Store, owner, employeePolicy, id)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return WritePolicy{}, nil, err
	}
	if p.Binding != b.ID {
		p = WritePolicy{Binding: b.ID, Modes: map[string]string{}}
	}
	return p, employeeTools, nil
}

func (s *Service) SetWritePolicy(ctx context.Context, owner, id, actor string, in WritePolicy) (WritePolicy, error) {
	unlock, err := s.lock(ctx, "employee-write:"+id, time.Minute)
	if err != nil {
		return WritePolicy{}, err
	}
	defer unlock()
	old, _, err := s.WritePolicy(ctx, owner, id)
	if err != nil {
		return WritePolicy{}, err
	}
	if old.Binding != in.Binding || old.Revision != in.Revision {
		return WritePolicy{}, errors.New("绑定或授权已变化，请刷新后重试")
	}
	if in.Modes == nil {
		return WritePolicy{}, errors.New("请指定工具权限")
	}
	for tool, mode := range in.Modes {
		if employeeTools[tool] == "" || (mode != ConfirmWrite && mode != DirectWrite) {
			return WritePolicy{}, errors.New("无效的工具或授权模式")
		}
	}
	in.Revision = randomID()
	in.UpdatedBy = actor
	return in, s.Store.Commit(ctx, []Record{record(owner, employeePolicy, id, in)})
}

type writeTask struct {
	Job, Employee, Owner, Revision, Token string
	Expires                               time.Time
}

// Only a scheduler-dispatched job belonging to the owner can use a policy.
// The session token alone, including a manually issued token, never suffices.
func (s *Service) PrepareCollector(ctx context.Context, j *job.Job, owner string, start *aiev1.StartJobPayload, endpoint string) error {
	if owner == "" || owner != j.CreatedBy || j.ID == "" || endpoint == "" {
		return nil
	}
	for _, spec := range start.McpServers {
		if spec.Name != mcpauth.Collector || spec.Type != "http" || spec.Url != mcpauth.Endpoint(endpoint, mcpauth.Collector) || spec.Headers["Authorization"] == "" {
			continue
		}
		p, _, err := s.WritePolicy(ctx, owner, j.EmployeeID)
		if err != nil {
			return err
		}
		if len(p.Modes) == 0 {
			return nil
		}
		secret := randomID()
		task := writeTask{Job: j.ID, Employee: j.EmployeeID, Owner: owner, Revision: p.Revision, Expires: time.Now().Add(time.Hour)}
		if err = s.Store.Commit(ctx, []Record{record(owner, "state", digest(secret), task)}); err != nil {
			return err
		}
		spec.Headers[mcpauth.CollectorJobHeader] = secret
		return nil
	}
	return nil
}

func (s *Service) taskPolicy(ctx context.Context, t writeTask, phase string) (WritePolicy, error) {
	var empty WritePolicy
	w := s.EmployeeWrites
	if w == nil || w.GetJob == nil || w.Tokens == nil || w.Employees == nil || w.MCP == nil || t.Revision == "" || !time.Now().Before(t.Expires) || s.active(ctx, t.Owner) != nil {
		return empty, ErrEmployeeWrite
	}
	token, err := w.Tokens.Get(ctx, t.Token)
	if err != nil || token == nil || token.SubjectType != mcpauth.SubjectEmployee || token.SubjectID != t.Employee || token.Scope != mcpauth.ScopeEmployeeCollector || token.Service != mcpauth.Collector || token.RevokedAt != nil || token.ExpiresAt != nil && !time.Now().Before(*token.ExpiresAt) {
		return empty, ErrEmployeeWrite
	}
	j, err := w.GetJob(ctx, t.Job)
	if err != nil || j == nil || j.EmployeeID != t.Employee || j.CreatedBy != t.Owner {
		return empty, ErrEmployeeWrite
	}
	listing := phase == "list" && (j.Status == job.StatusStarting || j.Status == job.StatusAssigned)
	confirming := phase == "confirm" && (j.Status == job.StatusSuccess || j.Status == job.StatusWaitingApproval)
	if j.Status != job.StatusRunning && !listing && !confirming {
		return empty, ErrEmployeeWrite
	}
	e, err := w.Employees.Get(ctx, t.Employee)
	if err != nil || e == nil || e.OwnerUserID != t.Owner || e.Status == employee.StatusDisabled || !w.MCP.UserCanAccess(ctx, t.Owner, "mcp-collector", false) {
		return empty, ErrEmployeeWrite
	}
	p, err := load[WritePolicy](ctx, s.Store, t.Owner, employeePolicy, t.Employee)
	if err != nil || p.Revision != t.Revision {
		return empty, ErrEmployeeWrite
	}
	b, err := w.MCP.GetBinding(ctx, p.Binding)
	if err != nil || b == nil || b.EmployeeID != t.Employee || b.MCPServerID != "mcp-collector" || !b.Enabled {
		return empty, ErrEmployeeWrite
	}
	filter := &mcpserver.Caller{AllowedTools: b.AllowedTools, DeniedTools: b.DeniedTools}
	for name := range p.Modes {
		if !filter.AllowsTool(name) || employeeTools[name] == "" {
			delete(p.Modes, name)
		}
	}
	return p, nil
}

func (s *Service) writeSession(ctx context.Context, c *mcpserver.Caller, phase string) (writeTask, WritePolicy, error) {
	if c.Scope != mcpauth.ScopeEmployeeCollector || c.JobGrant == "" {
		return writeTask{}, WritePolicy{}, ErrEmployeeWrite
	}
	t, err := load[writeTask](ctx, s.Store, c.UserID, "state", digest(c.JobGrant))
	if err != nil || t.Employee != c.SubjectID || t.Owner != c.UserID {
		return writeTask{}, WritePolicy{}, ErrEmployeeWrite
	}
	t.Token = c.TokenID
	p, err := s.taskPolicy(ctx, t, phase)
	return t, p, err
}

func (p *Provider) ToolsFor(ctx context.Context, c *mcpserver.Caller) []map[string]any {
	defs := p.Tools()
	if c == nil || c.Kind != "employee" {
		return defs
	}
	_, policy, _ := p.Service.writeSession(ctx, c, "list")
	out := defs[:0]
	for _, d := range defs {
		if !boolean(object(d["annotations"]), "readOnlyHint", true) {
			name := text(d, "name")
			mode := policy.Modes[name]
			if mode != ConfirmWrite && mode != DirectWrite {
				continue
			}
			props := object(object(d["inputSchema"])["properties"])
			delete(props, "confirm_token")
			identity := "user"
			if name == "create_feishu_approval" {
				identity = "app"
			}
			props["identity"] = map[string]any{"type": "string", "enum": []string{identity}}
			d["description"] = employeeTools[name] + "。提交后由所有者在飞书或平台确认，请勿重复提交。"
			if mode == DirectWrite {
				d["description"] = employeeTools[name] + "。已获直接执行权限，调用即写入。"
			}
		}
		out = append(out, d)
	}
	return out
}
