package collector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
)

var notificationChatID = regexp.MustCompile(`^oc_[A-Za-z0-9_-]+$`)

type NotificationTestResult struct {
	Channel string    `json:"channel"`
	SentAt  time.Time `json:"sent_at"`
}

// TestNotification is an explicit one-shot action. It uses only the caller's
// saved destination and credentials, independently of the automatic rule switch.
func (s *Service) TestNotification(ctx context.Context, owner string) (*NotificationTestResult, error) {
	if err := s.active(ctx, owner); err != nil {
		return nil, err
	}
	unlock, err := s.lock(ctx, "notification-test:"+owner, time.Minute)
	if err != nil {
		return nil, err
	}
	defer unlock()
	p, err := s.Profile(ctx, owner)
	if err != nil {
		return nil, err
	}
	c, err := s.credentials(ctx, p)
	if err != nil {
		return nil, err
	}
	zone, err := time.LoadLocation(p.Timezone)
	if err != nil {
		zone = time.UTC
	}
	now := time.Now()
	message := "【工作采集中心】测试通知\n收到此消息表示通知通道可用。\n发送时间：" + now.In(zone).Format("2006-01-02 15:04:05 -07:00")
	channel, err := s.sendNotification(ctx, owner, p, c, notificationBody{plainLine(message)}, "test-"+randomID())
	if err != nil {
		return nil, err
	}
	return &NotificationTestResult{Channel: channel, SentAt: time.Now().UTC()}, nil
}

// The real outbox and the test button must use the same transport and identity.
// Do not fall back to a different destination or to platform application rights.
func (s *Service) sendNotification(ctx context.Context, owner string, p Profile, c Credentials, message notificationBody, deliveryID string) (string, error) {
	msgType, payload := message.payload(c.BotWebhook != "")
	if c.BotWebhook != "" {
		key := "content"
		if msgType == "interactive" {
			key = "card"
		}
		out, err := s.request(ctx, "POST", c.BotWebhook, "", nil, map[string]any{"msg_type": msgType, key: payload})
		if err != nil {
			return "", fmt.Errorf("群机器人发送失败：%w；请检查 Webhook、关键词、IP 白名单或签名设置", err)
		}
		// Feishu webhooks have both modern code and legacy StatusCode envelopes.
		// HTTP 200 alone is not evidence that the message was accepted.
		_, modern := out["code"]
		_, legacy := out["StatusCode"]
		if (!modern && !legacy) || (modern && integer(out, "code", -1) != 0) || (legacy && integer(out, "StatusCode", -1) != 0) {
			return "", errors.New("群机器人未确认发送成功，请检查 Webhook、关键词、IP 白名单或签名设置")
		}
		return "webhook", nil
	}
	chatID := strings.TrimSpace(p.NotifyChatID)
	if chatID == "" {
		return "", errors.New("请先填写通知群 Chat ID 或群机器人 Webhook")
	}
	if len(chatID) > 256 || !notificationChatID.MatchString(chatID) {
		return "", errors.New("通知群 Chat ID 应为 oc_ 开头的群标识，请从飞书群设置复制，不要填写群名或邀请链接")
	}
	content, _ := json.Marshal(payload)
	data, err := s.Feishu(ctx, owner, "user", "POST", "/open-apis/im/v1/messages", url.Values{"receive_id_type": {"chat_id"}},
		map[string]any{"receive_id": chatID, "msg_type": msgType, "content": string(content), "uuid": digest(deliveryID)[:32]})
	if err != nil {
		return "", fmt.Errorf("通知群发送失败：%w；个人身份发消息需同时授权 im:message 和 im:message.send_as_user，并具备目标群发言权限。若无法开通，可改用群机器人 Webhook", err)
	}
	if text(data, "message_id") == "" {
		return "", errors.New("飞书未返回消息 ID，无法确认发送成功")
	}
	return "chat", nil
}
