package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"strings"

	"github.com/ai-employee-platform/server/internal/auth"
)

// EnrollmentIPStore uses security_state so changes take effect across replicas.
type EnrollmentIPStore interface {
	Get(context.Context, string, any) error
	Put(context.Context, string, any) error
}

const enrollmentIPKey = "allowed_ips"

func normalizeEnrollmentIPs(lan netip.Prefix, entries []string) ([]string, error) {
	if entries == nil || len(entries) > 256 {
		return nil, errors.New("请提供 IP 列表，最多 256 项。空列表只允许本机")
	}
	result := make([]string, 0, len(entries))
	seen := make(map[netip.Prefix]bool)
	for i, raw := range entries {
		raw = strings.TrimSpace(raw)
		p, err := netip.ParsePrefix(raw)
		if err != nil {
			ip, e := netip.ParseAddr(raw)
			if e != nil || !ip.Is4() {
				return nil, fmt.Errorf("第 %d 项须为 IPv4 或 CIDR 网段", i+1)
			}
			p = netip.PrefixFrom(ip, 32)
		}
		if !lan.Contains(p.Addr()) || p.Bits() < lan.Bits() || p.Masked() != p {
			return nil, fmt.Errorf("第 %d 项必须是 %s 内的 IP 或规范网段", i+1, lan.Masked())
		}
		if seen[p] || p.Bits() == 32 && p.Addr() == lan.Addr() {
			continue
		}
		seen[p] = true
		value := p.String()
		if p.Bits() == 32 {
			value = p.Addr().String()
		}
		result = append(result, value)
	}
	return result, nil
}

func (d Deps) enrollmentIPs(ctx context.Context) ([]string, error) {
	if d.EnrollmentIPs == nil {
		return nil, errors.New("未配置注册来源存储")
	}
	var items []string
	err := d.EnrollmentIPs.Get(ctx, enrollmentIPKey, &items)
	if errors.Is(err, sql.ErrNoRows) {
		return []string{}, nil
	}
	if err != nil {
		return nil, err
	}
	return normalizeEnrollmentIPs(d.Config.EnrollmentLAN, items)
}

func (d Deps) handleEnrollmentIPs(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	w.Header().Set("Cache-Control", "no-store")
	if d.Config == nil || !d.Config.EnrollmentLAN.IsValid() {
		writeJSON(w, 200, map[string]bool{"enabled": false})
		return
	}
	lan := d.Config.EnrollmentLAN
	var items []string
	var err error
	if r.Method == http.MethodPut {
		var req struct {
			Items []string `json:"items"`
		}
		if err := decodeJSON(r, &req); err != nil {
			writeErr(w, 400, "无效的 IP 列表")
			return
		}
		items, err = normalizeEnrollmentIPs(lan, req.Items)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		if d.EnrollmentIPs == nil || d.EnrollmentIPs.Put(r.Context(), enrollmentIPKey, items) != nil {
			writeErr(w, 503, "注册白名单保存失败")
			return
		}
		d.auditUser(r, sess, "enrollment.ip_update", map[string]string{"allowed_ips": strings.Join(items, ",")})
	} else {
		items, err = d.enrollmentIPs(r.Context())
		if err != nil {
			writeErr(w, 503, "注册白名单读取失败")
			return
		}
	}
	writeJSON(w, 200, map[string]any{
		"enabled": true, "network": lan.Masked().String(), "local_ip": lan.Addr().String(),
		"source_ip": clientIP(r), "items": items,
	})
}

// Check the effective peer before reading a CSR or consuming a one-time token.
func (d Deps) allowEnrollment(w http.ResponseWriter, r *http.Request) bool {
	if d.Config == nil || !d.Config.EnrollmentLAN.IsValid() {
		return true
	}
	lan := d.Config.EnrollmentLAN
	ip, err := netip.ParseAddr(clientIP(r))
	if err == nil && (ip.IsLoopback() || ip == lan.Addr()) {
		return true
	}
	if err == nil && lan.Contains(ip) {
		items, err := d.enrollmentIPs(r.Context())
		if err != nil {
			writeErr(w, 503, "注册来源校验暂不可用")
			return false
		}
		for _, item := range items {
			p, _ := netip.ParsePrefix(item)
			if item == ip.String() || p.Contains(ip) {
				return true
			}
		}
	}
	if d.Audit != nil {
		d.Audit.Log(r.Context(), "ANONYMOUS", "", "enrollment.ip_denied", "denied", clientIP(r), nil)
	}
	writeErr(w, 403, "当前来源 IP 未获准注册，请联系超级管理员添加工作站 IP")
	return false
}
