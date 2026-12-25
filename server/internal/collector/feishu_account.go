package collector

import (
	"context"
	"errors"
	"strings"
	"time"
)

// Notification addresses are independent of the collector's delegated access.
// Only a successful platform OAuth callback creates a direct binding.
type FeishuAccount struct {
	AppID  string `json:"app_id"`
	OpenID string `json:"open_id"`
	Name   string `json:"name"`
}

type FeishuAccountStatus struct {
	FeishuAccount
	Source      string `json:"source"`
	Available   bool   `json:"available"`
	NeedsRebind bool   `json:"needs_rebind"`
}

const accountKind = "feishu_account"

func (s *Service) FeishuAccountStatus(ctx context.Context, owner string) (FeishuAccountStatus, error) {
	var out FeishuAccountStatus
	if err := s.active(ctx, owner); err != nil {
		return out, err
	}
	if s.PlatformApp != nil {
		id, _, err := s.PlatformApp()
		out.AppID = id
		out.Available = err == nil && id != ""
	}
	account, err := load[FeishuAccount](ctx, s.Store, owner, accountKind, "self")
	if err == nil {
		out.Source = "direct"
		// A stale explicit choice must never silently redirect to a different person.
		if account.AppID == "" || account.AppID != out.AppID || account.OpenID == "" {
			out.NeedsRebind = true
		} else if out.Available {
			out.OpenID, out.Name = account.OpenID, account.Name
		}
		return out, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return out, err
	}
	p, err := s.Profile(ctx, owner)
	if err != nil {
		return out, err
	}
	if p.FeishuOpenID == "" {
		return out, nil
	}
	// A notification address does not require using or refreshing the recipient's tokens.
	if p.OAuthAppID == "" || p.OAuthAppID != out.AppID || p.FeishuAppID != "" {
		out.NeedsRebind = true
		return out, nil
	}
	if out.Available {
		out.Source, out.OpenID, out.Name = "collector", p.FeishuOpenID, p.FeishuName
	}
	return out, nil
}

func (s *Service) UnbindFeishuAccount(ctx context.Context, owner string) error {
	if err := s.active(ctx, owner); err != nil {
		return err
	}
	unlock, err := s.lock(ctx, "identity:"+owner, time.Minute)
	if err != nil {
		return err
	}
	defer unlock()
	return s.Store.Delete(ctx, owner, accountKind, "self")
}

// Resolve a recipient without granting access to their profile or OAuth tokens.
func (s *Service) recipientByUsername(ctx context.Context, username string) (FeishuAccount, error) {
	account, _, err := s.resolveRecipient(ctx, username)
	return account, err
}

func (s *Service) resolveRecipient(ctx context.Context, username string) (FeishuAccount, string, error) {
	unavailable := errors.New("该平台用户名没有可用的飞书收件账号，请检查用户名及个人绑定")
	if s.UserIDByUsername == nil || strings.TrimSpace(username) == "" {
		return FeishuAccount{}, "", unavailable
	}
	owner, err := s.UserIDByUsername(ctx, strings.TrimSpace(username))
	if err != nil || owner == "" {
		return FeishuAccount{}, "", unavailable
	}
	status, err := s.FeishuAccountStatus(ctx, owner)
	if err != nil || status.OpenID == "" {
		return FeishuAccount{}, "", unavailable
	}
	return status.FeishuAccount, owner, nil
}
