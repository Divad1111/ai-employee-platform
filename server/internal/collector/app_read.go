package collector

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// AppReadGrant is written only by administrators or the offline migration tool.
// Pin the resource configuration and matching identity, not editable profile aliases.
type AppReadGrant struct {
	AppID       string    `json:"app_id"`
	Fingerprint string    `json:"fingerprint"`
	Profile     Profile   `json:"profile"`
	GrantedBy   string    `json:"granted_by"`
	GrantedAt   time.Time `json:"granted_at"`
}
type readContextKey struct{}
type readIdentity struct {
	Owner, Token, Kind, TargetID string
	Grant                        AppReadGrant
}
type appTokenCache struct {
	sync.Mutex
	key, token string
	expires    time.Time
	failureKey string
	retryAfter time.Time
}

func targetFingerprint(t Target) string { return digest([]any{t.Source, t.URL, t.Config}) }

func (s *Service) SetAppReadGrant(ctx context.Context, owner, targetID, actor string, enabled bool) error {
	if err := s.active(ctx, owner); err != nil {
		return err
	}
	t, err := load[Target](ctx, s.Store, owner, "target", targetID)
	if err != nil {
		return err
	}
	if !enabled {
		return s.Store.Delete(ctx, owner, "app_read_grant", targetID)
	}
	if t.Source != "sheet" && t.Source != "wiki" && t.Source != "bitable" && t.Source != "feishu_im" {
		return errors.New("此来源不使用飞书应用身份")
	}
	if s.PlatformApp == nil {
		return errors.New("统一飞书应用未配置")
	}
	app, _, err := s.PlatformApp()
	if err != nil {
		return err
	}
	if app == "" {
		return errors.New("统一飞书应用未配置")
	}
	p, err := s.Profile(ctx, owner)
	if err != nil {
		return err
	}
	pinned := Profile{UserID: owner, DisplayName: p.DisplayName, Aliases: p.Aliases, FeishuName: p.FeishuName, FeishuOpenID: p.FeishuOpenID, JiraAccount: p.JiraAccount, MeegoUserKey: p.MeegoUserKey}
	return s.commitTargetChange(ctx, t, record(owner, "app_read_grant", targetID, AppReadGrant{app, targetFingerprint(t), pinned, actor, time.Now().UTC()}))
}
func (s *Service) appGrant(ctx context.Context, t Target) (AppReadGrant, error) {
	g, err := load[AppReadGrant](ctx, s.Store, t.OwnerID, "app_read_grant", t.ID)
	if err != nil || g.Fingerprint != targetFingerprint(t) {
		return g, errors.New("此资源或筛选条件尚未获管理员授权使用 App 读取")
	}
	if s.PlatformApp == nil {
		return g, errors.New("统一飞书应用未配置")
	}
	id, _, err := s.PlatformApp()
	if err != nil {
		return g, err
	}
	if id != g.AppID {
		return g, errors.New("统一飞书应用已变更，请管理员重新授权此资源")
	}
	return g, nil
}
func (s *Service) appTargetReadable(ctx context.Context, owner, id string) bool {
	t, err := load[Target](ctx, s.Store, owner, "target", id)
	if err != nil {
		return false
	}
	_, err = s.appGrant(ctx, t)
	return err == nil
}
func (s *Service) platformReadToken(ctx context.Context, app string) (string, error) {
	id, key, err := s.PlatformApp()
	if err != nil {
		return "", err
	}
	if id != app {
		return "", errors.New("统一应用已变更")
	}
	s.appTokens.Lock()
	defer s.appTokens.Unlock()
	fingerprint := digest([]string{id, key})
	if s.appTokens.key == fingerprint && time.Until(s.appTokens.expires) > 2*time.Minute {
		return s.appTokens.token, nil
	}
	// A single platform credential is shared across otherwise independent sources.
	if s.appTokens.failureKey == fingerprint && time.Now().Before(s.appTokens.retryAfter) {
		return "", errors.New("统一应用凭证获取失败，稍后重试")
	}
	data, err := s.request(ctx, "POST", s.FeishuURL+"/open-apis/auth/v3/tenant_access_token/internal", "", nil, map[string]any{"app_id": id, "app_secret": key})
	token := text(data, "tenant_access_token")
	if err != nil || token == "" {
		if err == nil {
			err = errors.New("统一飞书应用未返回访问凭证")
		}
		if ctx.Err() == nil {
			s.appTokens.failureKey = fingerprint
			s.appTokens.retryAfter = time.Now().Add(time.Minute)
		}
		return "", err
	}
	s.appTokens.failureKey = ""
	s.appTokens.key, s.appTokens.token, s.appTokens.expires = fingerprint, token, time.Now().Add(time.Duration(integer(data, "expire", 7200))*time.Second)
	return token, nil
}

// A personal credential is tried first. Resource permission failures never trigger fallback.
func (s *Service) targetReadContext(ctx context.Context, t Target) (context.Context, string, error) {
	if v, ok := ctx.Value(readContextKey{}).(*readIdentity); ok && v.Owner == t.OwnerID {
		return ctx, v.Kind, nil
	}
	identity := text(t.Config, "identity")
	if identity != "auto" {
		return ctx, valueOr(identity, "user"), nil
	}
	token, err := s.accessToken(ctx, t.OwnerID, "user")
	if err == nil {
		return context.WithValue(ctx, readContextKey{}, &readIdentity{Owner: t.OwnerID, Token: token, Kind: "user", TargetID: t.ID}), "user", nil
	}
	if !errors.Is(err, errPersonalAuthorization) {
		return ctx, "", err
	}
	g, err := s.appGrant(ctx, t)
	if err != nil {
		return ctx, "", err
	}
	token, err = s.platformReadToken(ctx, g.AppID)
	if err != nil {
		return ctx, "", err
	}
	return context.WithValue(ctx, readContextKey{}, &readIdentity{Owner: t.OwnerID, Token: token, Kind: "app", TargetID: t.ID, Grant: g}), "app", nil
}
func readProfile(ctx context.Context, p Profile) Profile {
	if v, ok := ctx.Value(readContextKey{}).(*readIdentity); ok && v.Kind == "app" {
		g := v.Grant.Profile
		p.DisplayName, p.Aliases, p.FeishuName, p.FeishuOpenID, p.JiraAccount, p.MeegoUserKey = g.DisplayName, g.Aliases, g.FeishuName, g.FeishuOpenID, g.JiraAccount, g.MeegoUserKey
	}
	return p
}
func readKind(ctx context.Context) string {
	if v, ok := ctx.Value(readContextKey{}).(*readIdentity); ok {
		return v.Kind
	}
	return ""
}
func allowedAppRead(method, path string) bool {
	if method == http.MethodPost {
		return strings.HasPrefix(path, "/open-apis/bitable/v1/apps/") && strings.HasSuffix(path, "/records/search")
	}
	if method != http.MethodGet {
		return false
	}
	for _, prefix := range []string{"/open-apis/wiki/v2/spaces/", "/open-apis/sheets/", "/open-apis/docx/v1/documents/", "/open-apis/doc/v2/", "/open-apis/bitable/v1/apps/", "/open-apis/board/v1/whiteboards/", "/open-apis/im/v1/messages"} {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}
func (s *Service) scopedReadToken(ctx context.Context, owner, method, path string) (string, bool, error) {
	v, ok := ctx.Value(readContextKey{}).(*readIdentity)
	if !ok {
		return "", false, nil
	}
	if v.Owner != owner || !allowedAppRead(method, path) {
		return "", true, errors.New("此读取授权不能用于当前操作")
	}
	if err := s.active(ctx, owner); err != nil {
		return "", true, err
	}
	if v.Kind == "app" {
		grant, err := load[AppReadGrant](ctx, s.Store, owner, "app_read_grant", v.TargetID)
		if err != nil || digest(grant) != digest(v.Grant) || !s.appTargetReadable(ctx, owner, v.TargetID) {
			return "", true, errors.New("App 读取授权已撤销或配置已改变")
		}
	}
	return v.Token, true, nil
}

// Raw URL tools can inherit only an exactly configured resource. Descendant traversal
// happens inside the authorized target workflow; no caller-supplied path is trusted.
func (s *Service) configuredReadContext(ctx context.Context, owner, raw string) (context.Context, error) {
	targets, err := list[Target](ctx, s.Store, owner, "target")
	if err != nil {
		return ctx, err
	}
	for _, t := range targets {
		if sameResource(t.URL, raw) && text(t.Config, "identity") == "auto" {
			next, _, err := s.targetReadContext(ctx, t)
			return next, err
		}
	}
	return ctx, nil
}
func sameResource(a, b string) bool {
	u, e := url.Parse(a)
	v, f := url.Parse(b)
	return e == nil && f == nil && u.Scheme == v.Scheme && u.Host == v.Host && strings.TrimRight(u.Path, "/") == strings.TrimRight(v.Path, "/") && u.RawQuery == v.RawQuery
}

func (s *Service) visibleRecords(ctx context.Context, owner, kind string, rows []Record) []Record {
	out := []Record{}
	allowedTarget := map[string]bool{}
	for _, row := range rows {
		var body map[string]any
		_ = json.Unmarshal(row.Body, &body)
		allowed := true
		check := func(m map[string]any) {
			if text(m, "read_identity") != "app" {
				return
			}
			id := text(m, "target_id")
			ok, known := allowedTarget[id]
			if !known {
				ok = s.appTargetReadable(ctx, owner, id)
				allowedTarget[id] = ok
			}
			if !ok {
				allowed = false
			}
		}
		check(body)
		check(object(body["item"]))
		for _, v := range array(body["items"]) {
			check(object(v))
		}
		for _, v := range array(body["events"]) {
			check(object(object(v)["item"]))
		}
		if allowed {
			out = append(out, row)
		}
	}
	return out
}

func visibleList[T any](ctx context.Context, s *Service, owner, kind string) ([]T, error) {
	rows, err := s.List(ctx, owner, kind)
	if err != nil {
		return nil, err
	}
	out := []T{}
	for _, row := range rows {
		var v T
		if err = json.Unmarshal(row.Body, &v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}
