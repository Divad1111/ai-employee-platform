package collector

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

// Register incoming integrations here. The HTTP endpoint, credentials,
// permission checks and admin editor are shared by all providers.
type webhookProvider struct {
	id, name, description string
	fallback              func(*Service) string
	deliver               func(*Service, context.Context, []byte) (int, error)
}

var incomingWebhooks = []webhookProvider{
	{id: "jira", name: "Jira", description: "接收事项和评论变更，按站点及负责人账号分发到飞书。", fallback: func(s *Service) string { return s.JiraWebhookSecret }, deliver: (*Service).deliverJira},
}

const webhookConfigKind = "webhook_config"

var (
	ErrWebhookAuth        = errors.New("Webhook 鉴权失败")
	ErrWebhookDisabled    = errors.New("Webhook 未启用或尚未配置密钥")
	ErrWebhookUnavailable = errors.New("Webhook 配置暂不可用")
	ErrWebhookInput       = errors.New("Webhook 请求体无效")
	ErrWebhookConflict    = errors.New("配置已更新，请刷新后重试")
)

type webhookConfig struct {
	Enabled bool      `json:"enabled"`
	Mode    string    `json:"mode"`
	Cipher  string    `json:"cipher,omitempty"`
	Version int       `json:"version"`
	Updated time.Time `json:"updated_at"`
}
type WebhookUpdate struct {
	Enabled bool   `json:"enabled"`
	Mode    string `json:"mode"`
	Token   string `json:"token"`
	Version int    `json:"version"`
}
type WebhookView struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Path        string    `json:"path"`
	Enabled     bool      `json:"enabled"`
	Mode        string    `json:"mode"`
	TokenSource string    `json:"token_source"`
	Version     int       `json:"version"`
	Updated     time.Time `json:"updated_at"`
}

func providerFor(id string) (webhookProvider, error) {
	for _, p := range incomingWebhooks {
		if p.id == id {
			return p, nil
		}
	}
	return webhookProvider{}, ErrNotFound
}
func (p webhookProvider) env(s *Service) string {
	if p.fallback == nil {
		return ""
	}
	return p.fallback(s)
}
func (s *Service) webhookConfig(ctx context.Context, p webhookProvider) (webhookConfig, error) {
	cfg, e := load[webhookConfig](ctx, s.Store, "", webhookConfigKind, p.id)
	if errors.Is(e, ErrNotFound) {
		if p.env(s) != "" {
			return webhookConfig{Enabled: true, Mode: "either"}, nil
		}
		return webhookConfig{Mode: "bearer"}, nil
	}
	if e != nil {
		return webhookConfig{}, ErrWebhookUnavailable
	}
	return cfg, nil
}
func (s *Service) describeWebhook(p webhookProvider, c webhookConfig) WebhookView {
	source := "none"
	if c.Cipher != "" {
		source = "vault"
	} else if p.env(s) != "" {
		source = "environment"
	}
	return WebhookView{ID: p.id, Name: p.name, Description: p.description, Path: "/api/collector/webhooks/" + p.id, Enabled: c.Enabled, Mode: c.Mode, TokenSource: source, Version: c.Version, Updated: c.Updated}
}
func (s *Service) Webhooks(ctx context.Context) ([]WebhookView, error) {
	result := make([]WebhookView, 0, len(incomingWebhooks))
	for _, p := range incomingWebhooks {
		cfg, e := s.webhookConfig(ctx, p)
		if e != nil {
			return nil, e
		}
		result = append(result, s.describeWebhook(p, cfg))
	}
	return result, nil
}
func (s *Service) SaveWebhook(ctx context.Context, id string, in WebhookUpdate) (WebhookView, error) {
	var empty WebhookView
	p, e := providerFor(id)
	if e != nil {
		return empty, e
	}
	if in.Mode != "bearer" && in.Mode != "hmac" && in.Mode != "either" {
		return empty, errors.New("请选择 Token 或 HMAC 验证方式")
	}
	unlock, e := s.lock(ctx, "webhook-config:"+id, time.Minute)
	if e != nil {
		return empty, e
	}
	defer unlock()
	cfg, e := s.webhookConfig(ctx, p)
	if e != nil {
		return empty, e
	}
	if in.Version != cfg.Version {
		return empty, ErrWebhookConflict
	}
	if in.Token != "" {
		if len(in.Token) < 24 || len(in.Token) > 256 || strings.IndexFunc(in.Token, func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
			return empty, errors.New("Token 需要 24 至 256 个可见 ASCII 字符，不能包含空格")
		}
		if s.Secrets == nil {
			return empty, ErrWebhookUnavailable
		}
		vault, ok := s.Secrets.Store().(interface{ Encrypt(string) (string, error) })
		if !ok {
			return empty, ErrWebhookUnavailable
		}
		// Encrypt the credential and publish it with the settings in one commit.
		// Failed writes therefore leave the old key usable.
		cfg.Cipher, e = vault.Encrypt(in.Token)
		if e != nil || !strings.HasPrefix(cfg.Cipher, "enc:v1:") {
			return empty, ErrWebhookUnavailable
		}
	}
	if in.Enabled && cfg.Cipher == "" && p.env(s) == "" {
		return empty, errors.New("启用前请先设置 Token")
	}
	cfg.Enabled, cfg.Mode, cfg.Version, cfg.Updated = in.Enabled, in.Mode, cfg.Version+1, time.Now().UTC()
	if e = s.Store.Commit(ctx, []Record{record("", webhookConfigKind, id, cfg)}); e != nil {
		return empty, ErrWebhookUnavailable
	}
	return s.describeWebhook(p, cfg), nil
}

func validWebhookAuth(h http.Header, b []byte, secret, mode string) bool {
	if secret == "" {
		return false
	}
	signatures, auth := h.Values("X-Hub-Signature"), h.Values("Authorization")
	if len(signatures)+len(auth) != 1 {
		return false
	}
	if len(signatures) == 1 && (mode == "hmac" || mode == "either") {
		sig := signatures[0]
		if !strings.HasPrefix(sig, "sha256=") {
			return false
		}
		got, e := hex.DecodeString(strings.TrimPrefix(sig, "sha256="))
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(b)
		return e == nil && hmac.Equal(mac.Sum(nil), got)
	}
	return len(auth) == 1 && (mode == "bearer" || mode == "either") && hmac.Equal([]byte(auth[0]), []byte("Bearer "+secret))
}

func (s *Service) ReceiveWebhook(ctx context.Context, id string, h http.Header, reader io.Reader) (int, error) {
	p, e := providerFor(id)
	if e != nil {
		return 0, e
	}
	cfg, e := s.webhookConfig(ctx, p)
	if e != nil {
		return 0, e
	}
	if !cfg.Enabled {
		return 0, ErrWebhookDisabled
	}
	secret := p.env(s)
	if cfg.Cipher != "" {
		if s.Secrets == nil || !strings.HasPrefix(cfg.Cipher, "enc:v1:") {
			return 0, ErrWebhookUnavailable
		}
		secret, e = s.Secrets.Store().Get(cfg.Cipher)
		if e != nil {
			return 0, ErrWebhookUnavailable
		}
	}
	if secret == "" {
		return 0, ErrWebhookDisabled
	}
	const limit = 2 << 20
	body, e := io.ReadAll(io.LimitReader(reader, limit+1))
	if e != nil || len(body) > limit {
		return 0, ErrWebhookInput
	}
	if !validWebhookAuth(h, body, secret, cfg.Mode) {
		return 0, ErrWebhookAuth
	}
	return p.deliver(s, ctx, body)
}
