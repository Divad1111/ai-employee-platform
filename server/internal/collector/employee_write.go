package collector

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/ai-employee-platform/server/internal/mcpserver"
)

type WritePreview struct {
	ID       string         `json:"id"`
	Employee string         `json:"employee_id"`
	Name     string         `json:"employee_name"`
	Job      string         `json:"job_id"`
	Tool     string         `json:"tool"`
	Label    string         `json:"label"`
	Args     map[string]any `json:"arguments"`
	Expires  time.Time      `json:"expires_at"`
}

type employeeRequest struct {
	Preview                        WritePreview
	Task                           writeTask
	Identity, Recipient, GrantedBy string
}

func (s *Service) auditWrite(ctx context.Context, r employeeRequest, via, status string) {
	w := s.EmployeeWrites
	if w == nil || w.Audit == nil {
		return
	}
	p := r.Preview
	meta := map[string]string{"employee_id": p.Employee, "job_id": p.Job, "request_id": p.ID, "tool": p.Tool, "via": via, "granted_by": r.GrantedBy}
	if via == "web" || via == "feishu" {
		meta["confirmed_by"] = r.Task.Owner
	}
	// Record the resource, never message text, document content or credentials.
	for _, key := range []string{"username", "open_id", "chat_id", "message_id", "document_id", "block_id", "spreadsheet_token", "sheet_id", "range_a1", "table_id", "record_id", "calendar_id", "node_token", "file_token", "folder_token", "space_id", "approval_code"} {
		if v := text(p.Args, key); v != "" && len(v) <= 256 {
			meta[key] = v
		}
	}
	meta["arguments_digest"] = digest(p.Args)
	w.Audit(context.WithoutCancel(ctx), r.Task.Owner, status, meta)
}

func writeIdentity(p Profile) string {
	return digest([]string{p.FeishuAppID, p.OAuthAppID, p.FeishuOpenID, p.GrantID})
}

func (s *Service) employeeWrite(ctx context.Context, c *mcpserver.Caller, name string, def, args map[string]any) (any, error) {
	t, p, err := s.writeSession(ctx, c, "call")
	mode := p.Modes[name]
	if err != nil || !c.AllowsTool(name) || (mode != ConfirmWrite && mode != DirectWrite) {
		return nil, ErrEmployeeWrite
	}
	if _, ok := args["confirm_token"]; ok {
		return nil, errors.New("数字员工不能自行确认")
	}
	if err = validateArgs(def, args); err != nil {
		return nil, err
	}
	profile, err := s.Profile(ctx, t.Owner)
	if err != nil {
		return nil, err
	}
	if profile.FeishuOpenID == "" {
		return nil, errors.New("请先在个人设置中连接本人的飞书账号")
	}
	if name == "create_feishu_approval" {
		if profile.FeishuAppID == "" || text(args, "identity") != "app" || valueOr(text(args, "user_open_id"), profile.FeishuOpenID) != profile.FeishuOpenID {
			return nil, errors.New("仅支持使用本人管理的应用为本人发起审批")
		}
	} else if valueOr(text(args, "identity"), "user") != "user" {
		return nil, errors.New("仅允许使用员工所有者的飞书用户身份")
	}
	e, err := s.EmployeeWrites.Employees.Get(ctx, t.Employee)
	if err != nil || e == nil {
		return nil, ErrEmployeeWrite
	}
	r := employeeRequest{Task: t, Identity: writeIdentity(profile), GrantedBy: p.UpdatedBy,
		Preview: WritePreview{ID: randomID(), Employee: t.Employee, Name: e.Name, Job: t.Job, Tool: name, Label: employeeTools[name], Args: args, Expires: time.Now().UTC().Add(5 * time.Minute)}}
	if name == "send_feishu_message" && args["username"] != nil {
		if text(args, "open_id") != "" || text(args, "to_person") != "" {
			return nil, errors.New("平台用户名与其他收件人参数不能同时填写")
		}
		a, err := s.recipientByUsername(ctx, text(args, "username"))
		if err != nil {
			return nil, err
		}
		if a.AppID != profile.OAuthAppID || profile.FeishuAppID != "" {
			return nil, errors.New("按用户名发送需连接同一平台飞书应用")
		}
		r.Recipient = digest([]string{a.AppID, a.OpenID})
	}
	if mode == DirectWrite {
		return s.runEmployeeWrite(ctx, r, "direct")
	}
	if err = s.Store.Commit(ctx, []Record{record(t.Owner, employeePending, r.Preview.ID, r)}); err != nil {
		return nil, err
	}
	s.auditWrite(ctx, r, "preview", "pending")
	sent := s.sendWriteCard(ctx, r)
	return map[string]any{"status": "confirmation_required", "preview": r.Preview, "feishu_sent": sent,
		"message": "尚未执行。请员工所有者在平台「个人设置 → 待确认写入」或收到的飞书卡片中处理，有效期 5 分钟。请勿重复提交。"}, nil
}

func (s *Service) PendingWrites(ctx context.Context, owner string) ([]WritePreview, error) {
	if err := s.active(ctx, owner); err != nil {
		return nil, err
	}
	rows, err := list[employeeRequest](ctx, s.Store, owner, employeePending)
	if err != nil {
		return nil, err
	}
	out := []WritePreview{}
	for _, r := range rows {
		if r.Task.Owner == owner && time.Now().Before(r.Preview.Expires) {
			p, err := s.taskPolicy(ctx, r.Task, ConfirmWrite)
			if err == nil && p.Modes[r.Preview.Tool] == ConfirmWrite {
				out = append(out, r.Preview)
			}
		}
	}
	return out, nil
}

func (s *Service) DecideWrite(ctx context.Context, owner, id string, approve bool) (any, error) {
	return s.decideWrite(ctx, owner, id, approve, "web")
}

func (s *Service) decideWrite(ctx context.Context, owner, id string, approve bool, via string) (any, error) {
	if err := s.active(ctx, owner); err != nil {
		return nil, err
	}
	// DELETE RETURNING (or the memory store mutex) arbitrates concurrent card and Web clicks.
	raw, err := s.Store.Take(ctx, owner, employeePending, id)
	if err != nil {
		return nil, err
	}
	var r employeeRequest
	if json.Unmarshal(raw, &r) != nil || r.Task.Owner != owner || r.Preview.ID != id {
		return nil, ErrEmployeeWrite
	}
	if !approve {
		s.auditWrite(ctx, r, via, "rejected")
		s.finishWriteCard(ctx, r, "已拒绝")
		return nil, nil
	}
	out, err := s.runEmployeeWrite(ctx, r, via)
	status := "已执行"
	if err != nil {
		status = "执行未成功，请核对结果和授权后重新发起"
	}
	s.finishWriteCard(ctx, r, status)
	return out, err
}

func (s *Service) runEmployeeWrite(ctx context.Context, r employeeRequest, via string) (out any, err error) {
	defer func() {
		status := "success"
		if err != nil {
			status = "failed"
		}
		s.auditWrite(ctx, r, via, status)
	}()
	p, t := r.Preview, r.Task
	if !time.Now().Before(p.Expires) {
		return nil, errors.New("确认已过期，请重新发起")
	}
	profile, err := s.Profile(ctx, t.Owner)
	if err != nil || writeIdentity(profile) != r.Identity {
		return nil, errors.New("飞书账号已变化，请重新发起")
	}
	if r.Recipient != "" {
		account, err := s.recipientByUsername(ctx, text(p.Args, "username"))
		if err != nil || digest([]string{account.AppID, account.OpenID}) != r.Recipient {
			return nil, errors.New("收件人已变化，请重新发起")
		}
		p.Args["open_id"] = account.OpenID
	}
	mode := ConfirmWrite
	if via == "direct" {
		mode = DirectWrite
	}
	policy, err := s.taskPolicy(ctx, t, mode)
	if err != nil || policy.Modes[p.Tool] != mode {
		return nil, ErrEmployeeWrite
	}
	return s.execute(ctx, &mcpserver.Caller{Kind: "employee", SubjectID: t.Employee, UserID: t.Owner, TokenID: t.Token}, p.Tool, p.Args)
}
