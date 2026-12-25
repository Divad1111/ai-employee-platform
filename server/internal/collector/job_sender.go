package collector

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ai-employee-platform/server/internal/feishu"
)

const jobSenderKind = "job_notice_sender"

// This grant only changes the sender of scoped workflow notifications.
// It never enables the collector's general-purpose messaging tools.
type JobSender struct {
	Sender     string `json:"sender"`
	Revision   string `json:"revision"`
	AccountKey string `json:"account_key"`
}

type JobSenderStatus struct {
	JobSender
	Name    string `json:"name"`
	Problem string `json:"problem,omitempty"`
	Changed bool   `json:"changed,omitempty"`
}

func (s *Service) jobSender(ctx context.Context, owner, employee string) (JobSender, error) {
	p, err := load[JobSender](ctx, s.Store, owner, jobSenderKind, employee)
	if errors.Is(err, ErrNotFound) {
		return JobSender{Sender: "bot"}, nil
	}
	if err != nil {
		return JobSender{}, err
	}
	if p.Revision == "" || (p.Sender != "bot" && (p.Sender != "owner" || p.AccountKey == "")) {
		return JobSender{}, errors.New("任务私聊发件人配置无效，请重新设置")
	}
	return p, nil
}

func senderAccount(p Profile, app string) (string, error) {
	if app == "" || p.OAuthAppID != app || p.FeishuAppID != "" || p.FeishuOpenID == "" || p.SecretRef == "" {
		return "", errors.New("请先在个人设置中通过平台应用连接本人的飞书账号")
	}
	scopes := strings.Fields(p.GrantedScopes)
	if len(scopes) > 0 && (!slices.Contains(scopes, "im:message") || !slices.Contains(scopes, "im:message.send_as_user")) {
		return "", errors.New("请在个人设置中勾选「消息发送」和「以本人身份发送消息」，并更新飞书授权")
	}
	return digest([]string{app, p.FeishuOpenID}), nil
}

func (s *Service) JobSenderStatus(ctx context.Context, owner, employee string) (JobSenderStatus, error) {
	policy, err := s.jobSender(ctx, owner, employee)
	if err != nil {
		return JobSenderStatus{}, err
	}
	p, err := s.Profile(ctx, owner)
	if err != nil {
		return JobSenderStatus{}, err
	}
	status := JobSenderStatus{JobSender: policy, Name: p.FeishuName}
	var app string
	if s.PlatformApp != nil {
		if id, _, err := s.PlatformApp(); err == nil {
			app = id
		}
	}
	status.AccountKey, err = senderAccount(p, app)
	if err != nil {
		status.Problem = err.Error()
	} else {
		status.Changed = policy.Sender == "owner" && policy.AccountKey != status.AccountKey
	}
	return status, nil
}

func (s *Service) SetJobSender(ctx context.Context, owner, employee string, in JobSender) (JobSenderStatus, error) {
	unlock, err := s.lock(ctx, "job-sender:"+employee, time.Minute)
	if err != nil {
		return JobSenderStatus{}, err
	}
	defer unlock()
	status, err := s.JobSenderStatus(ctx, owner, employee)
	if err != nil {
		return JobSenderStatus{}, err
	}
	if in.Revision != status.Revision || in.Sender == "owner" && in.AccountKey != status.AccountKey {
		return JobSenderStatus{}, errors.New("发件人设置或飞书账号已变化，请刷新后重试")
	}
	switch in.Sender {
	case "owner":
		if status.Problem != "" {
			return JobSenderStatus{}, errors.New(status.Problem)
		}
	case "bot":
		in.AccountKey = ""
	default:
		return JobSenderStatus{}, errors.New("请选择平台机器人或本人飞书账号")
	}
	in.Revision = randomID()
	status.Sender, status.Revision, status.Changed = in.Sender, in.Revision, false
	return status, s.Store.Commit(ctx, []Record{record(owner, jobSenderKind, employee, in)})
}

func (s *Service) sendOwnerNotice(ctx context.Context, owner, accountKey string, to FeishuAccount, body, key string) (string, error) {
	if err := s.active(ctx, owner); err != nil {
		return "", err
	}
	unlock, err := s.lock(ctx, "identity:"+owner, time.Minute)
	if err != nil {
		return "", err
	}
	token, err := s.userTokenLocked(ctx, owner, func(p Profile) error {
		current, err := senderAccount(p, to.AppID)
		if err != nil {
			return err
		}
		if current != accountKey {
			return errors.New("飞书发件账号已变化，请在数字员工详情重新确认发件人")
		}
		return nil
	})
	unlock()
	if err != nil {
		return "", err
	}
	card := feishu.BuildMessageCard("任务通知", body)
	out, err := s.request(ctx, "POST", s.FeishuURL+"/open-apis/im/v1/messages?receive_id_type=open_id", token, nil,
		map[string]any{"receive_id": to.OpenID, "msg_type": "interactive", "content": card.MustJSON(), "uuid": key})
	if err != nil {
		return "", fmt.Errorf("本人飞书账号发送失败，请检查 im:message 和 im:message.send_as_user 授权：%w", err)
	}
	return text(object(out["data"]), "message_id"), nil
}
