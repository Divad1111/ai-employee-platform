package mcp

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"time"
)

var (
	ErrCredentialInactive      = errors.New("凭证已停用或吊销")
	ErrCredentialExpired       = errors.New("凭证已过期，请更新凭证；暂不支持自动续期")
	ErrCredentialSecretMissing = errors.New("凭证密钥不可用")
)

// Authentication 仅供运行时下发和显式授权导出使用，不得输出到日志或普通查询 API。
type Authentication struct {
	Headers map[string]string `json:"-"`
	Env     map[string]string `json:"-"`
}

// ResolveAuthentication 根据凭证类型和 metadata 生成 HTTP 头或 STDIO 环境变量。
// 旧凭证未配置 metadata 时保留 Bearer 行为；Token、Basic 和自定义头显式适配。
func (s *Service) ResolveAuthentication(ctx context.Context, credentialID, transport string) (*Authentication, error) {
	return s.resolveAuthentication(ctx, credentialID, transport, "SYSTEM", "scheduler", "mcp_dispatch")
}

func (s *Service) resolveAuthentication(ctx context.Context, credentialID, transport, actorType, actorID, purpose string) (*Authentication, error) {
	cred, err := s.usableCredential(ctx, credentialID)
	if err != nil {
		return nil, err
	}
	// Export must check ownership on the same credential snapshot that is
	// decrypted, even if ownership changed after selecting a registry binding.
	if actorType == "USER" && credentialOwnerCheck(cred, actorID) != nil {
		return nil, errors.New("无权导出其他用户的凭证")
	}
	kind, metadata, err := credentialAuth(cred.Provider, cred.AuthType, cred.Metadata, "")
	if err != nil {
		return nil, err
	}
	value, err := s.credentialSecretFor(ctx, cred, actorType, actorID, purpose)
	if err != nil {
		return nil, err
	}
	if strings.EqualFold(strings.TrimSpace(cred.Provider), "jira") && transport != TransportStdio {
		if err := validateJiraPAT(value); err != nil {
			return nil, err
		}
	}
	result := &Authentication{Headers: map[string]string{}, Env: map[string]string{}}
	envName, _, _ := authOption(metadata, "env_name")
	if transport == TransportStdio {
		if envName == "" {
			return nil, errors.New("STDIO 凭证必须配置 env_name")
		}
		result.Env[envName] = value
		return result, nil
	}
	if envName != "" {
		return nil, errors.New("env_name 仅适用于 STDIO MCP")
	}
	header, explicitHeader, _ := authOption(metadata, "header_name")
	if !explicitHeader {
		header = "Authorization"
	}
	prefix, explicitPrefix, _ := authOption(metadata, "header_prefix")
	if !explicitPrefix {
		switch kind {
		case AuthTypeBasic:
			prefix = "Basic"
		case AuthTypeToken:
			prefix = "Token"
		default:
			prefix = "Bearer"
			if explicitHeader && !strings.EqualFold(header, "Authorization") {
				prefix = ""
			}
		}
	}
	if kind == AuthTypeBasic {
		if !strings.Contains(value, ":") {
			return nil, errors.New("Basic 凭证密钥必须使用 用户名:密码 格式")
		}
		value = base64.StdEncoding.EncodeToString([]byte(value))
	}
	if prefix != "" {
		value = prefix + " " + value
	}
	if strings.ContainsAny(value, "\r\n\x00") {
		return nil, errors.New("凭证不能包含非法请求头字符")
	}
	result.Headers[http.CanonicalHeaderKey(header)] = value
	return result, nil
}

func (s *Service) usableCredential(ctx context.Context, id string) (*Credential, error) {
	cred, err := s.store.GetCredential(ctx, id)
	if err != nil {
		return nil, err
	}
	if cred.Status == StatusExpired {
		return nil, ErrCredentialExpired
	}
	if cred.Status != StatusActive {
		return nil, ErrCredentialInactive
	}
	if cred.ExpiresAt != nil && !time.Now().Before(*cred.ExpiresAt) {
		return nil, ErrCredentialExpired
	}
	return cred, nil
}

func (s *Service) credentialSecret(ctx context.Context, cred *Credential) (string, error) {
	return s.credentialSecretFor(ctx, cred, "SYSTEM", "scheduler", "mcp_dispatch")
}

func (s *Service) credentialSecretFor(ctx context.Context, cred *Credential, actorType, actorID, purpose string) (string, error) {
	if cred.SecretRef == "" || s.secretMgr == nil {
		return "", ErrCredentialSecretMissing
	}
	value, err := s.secretMgr.Access(ctx, cred.SecretRef, actorType, actorID, "", purpose)
	if err != nil {
		return "", err
	}
	if value == "" {
		return "", ErrCredentialSecretMissing
	}
	return value, nil
}

// Older personal exports used api_key even for Jira PATs. Normalize these
// aliases at the write boundary and reject incompatible explicit headers.
func credentialAuth(provider, kind string, metadata map[string]any, value string) (string, map[string]any, error) {
	if err := validateAuthConfig(kind, metadata); err != nil {
		return "", nil, err
	}
	if !strings.EqualFold(strings.TrimSpace(provider), "jira") {
		return kind, metadata, nil
	}
	if _, stdio := metadata["env_name"]; stdio {
		return kind, metadata, nil
	}
	switch kind {
	case AuthTypeAPIKey, AuthTypeBearer, AuthTypePAT:
	default:
		return "", nil, errors.New("Jira HTTP 凭证请使用个人访问令牌（PAT）")
	}
	if name, set, _ := authOption(metadata, "header_name"); set && !strings.EqualFold(name, "Authorization") {
		return "", nil, errors.New("Jira 请求头必须为 Authorization")
	}
	if prefix, set, _ := authOption(metadata, "header_prefix"); set && !strings.EqualFold(prefix, "Bearer") {
		return "", nil, errors.New("Jira 认证前缀必须为 Bearer")
	}
	if value != "" {
		if err := validateJiraPAT(value); err != nil {
			return "", nil, err
		}
	}
	clean := maps.Clone(metadata)
	delete(clean, "header_name")
	delete(clean, "header_prefix")
	return AuthTypePAT, clean, nil
}

func validateJiraPAT(value string) error {
	if strings.IndexFunc(value, func(r rune) bool { return r < 33 || r > 126 }) >= 0 || strings.EqualFold(value, "Bearer") {
		return errors.New("请仅填写 Jira 个人访问令牌，不要包含 Bearer 前缀、空格或换行")
	}
	return nil
}

// authOption 只接受非敏感的字符串配置，避免把 JSON 类型错误静默解释为默认认证。
func authOption(metadata map[string]any, key string) (string, bool, error) {
	v, exists := metadata[key]
	if !exists {
		return "", false, nil
	}
	value, ok := v.(string)
	if !ok {
		return "", true, fmt.Errorf("%s 必须是字符串", key)
	}
	return strings.TrimSpace(value), true, nil
}

func validateAuthConfig(authType string, metadata map[string]any) error {
	switch authType {
	case AuthTypeOAuth, AuthTypeAPIKey, AuthTypeBearer, AuthTypeToken, AuthTypePAT, AuthTypeBasic:
	default:
		return errors.New("不支持的凭证认证类型")
	}
	for _, key := range []string{"header_name", "header_prefix", "env_name"} {
		value, exists, err := authOption(metadata, key)
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		if key == "header_prefix" && value == "" {
			continue
		}
		if value == "" {
			return fmt.Errorf("%s 不能为空", key)
		}
		if key == "env_name" {
			for i, ch := range value {
				if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch == '_' || i > 0 && ch >= '0' && ch <= '9') {
					return errors.New("env_name 必须是合法的环境变量名")
				}
			}
			continue
		}
		for _, ch := range value {
			if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", ch)) {
				return fmt.Errorf("%s 包含非法字符", key)
			}
		}
	}
	if _, hasEnv := metadata["env_name"]; hasEnv {
		if _, hasHeader := metadata["header_name"]; hasHeader {
			return errors.New("环境变量注入不能同时配置请求头")
		}
		if _, hasPrefix := metadata["header_prefix"]; hasPrefix {
			return errors.New("环境变量注入不能同时配置认证前缀")
		}
	}
	return nil
}
