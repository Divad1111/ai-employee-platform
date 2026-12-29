package config

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strings"
)

// Version 为 Control Plane 构建版本号（后续可由 ldflags 注入）。
const Version = "0.0.1-dev"

// Config 表示运行时有效配置。
type Config struct {
	// Env 运行环境：development / staging / production
	Env             string
	RequireAdminMFA bool
	TrustedProxies  []*net.IPNet
	// EnrollmentLAN 保留宿主机地址，掩码限制可配置的注册来源范围。
	EnrollmentLAN netip.Prefix
	// GRPCAllowedCIDRs 在 TLS 握手前限制工作站来源。
	GRPCAllowedCIDRs []*net.IPNet
	GRPCCertHosts    []string
	// HTTPAddr Admin / Feishu Webhook 等 HTTP 监听地址
	HTTPAddr string
	// GRPCAddr Workstation gRPC（mTLS）监听地址
	GRPCAddr string
	// DatabaseURL PostgreSQL 连接串（Secret 勿写入仓库）
	DatabaseURL string
	// PublicHTTPPort 宿主机/外部访问的 HTTP 端口（优先取 AIE_HTTP_PORT，缺省从 HTTPAddr 提取）
	PublicHTTPPort string
	// PublicGRPCPort 宿主机/外部访问的 gRPC 端口（优先取 AIE_GRPC_PORT）
	PublicGRPCPort string
	// PublicServerURL 外部完整访问地址（如 http://192.168.1.100:9080，可选）
	PublicServerURL string
	// MCPPublicURL 显式配置的外部 MCP 地址；留空时从公共服务地址或导出请求推导。
	MCPPublicURL string
}

// Load 从环境变量加载配置，缺省启用生产安全要求。
func Load() (*Config, error) {
	cfg := &Config{
		Env:         getenv("AIE_ENV", "production"),
		HTTPAddr:    getenv("AIE_HTTP_ADDR", "127.0.0.1:8080"),
		GRPCAddr:    getenv("AIE_GRPC_ADDR", "127.0.0.1:9090"),
		DatabaseURL: LoadDatabaseDSN(),
	}
	httpPort := getenv("AIE_HTTP_PORT", "")
	if httpPort == "" {
		if _, p, err := net.SplitHostPort(cfg.HTTPAddr); err == nil {
			httpPort = p
		} else {
			httpPort = strings.TrimPrefix(cfg.HTTPAddr, ":")
		}
	}
	cfg.PublicHTTPPort = httpPort
	cfg.PublicGRPCPort = getenv("AIE_GRPC_PORT", "9090")
	cfg.PublicServerURL = getenv("AIE_PUBLIC_SERVER_URL", "")
	cfg.MCPPublicURL = getenv("AIE_MCP_PUBLIC_URL", "")
	cfg.RequireAdminMFA = strings.EqualFold(cfg.Env, "production") || getenv("AIE_REQUIRE_ADMIN_MFA", "0") == "1"
	for _, raw := range strings.Split(os.Getenv("AIE_TRUSTED_PROXIES"), ",") {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		_, network, err := net.ParseCIDR(raw)
		if err != nil {
			return nil, fmt.Errorf("AIE_TRUSTED_PROXIES 必须为 CIDR 网段")
		}
		if ones, _ := network.Mask.Size(); ones == 0 {
			return nil, fmt.Errorf("不允许信任所有代理地址")
		}
		cfg.TrustedProxies = append(cfg.TrustedProxies, network)
	}
	if raw := strings.TrimSpace(os.Getenv("AIE_ENROLLMENT_LAN")); raw != "" {
		p, err := netip.ParsePrefix(raw)
		if err != nil || !validEnrollmentLAN(p) {
			return nil, fmt.Errorf("AIE_ENROLLMENT_LAN 必须是内网主机 IPv4 地址及前缀长度")
		}
		cfg.EnrollmentLAN = p
	}
	if err := cfg.loadGRPCNetwork(); err != nil {
		return nil, err
	}
	if err := cfg.validateSecurity(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func validEnrollmentLAN(p netip.Prefix) bool {
	if !p.Addr().Is4() || p.Bits() < 31 && (p == p.Masked() || !p.Contains(p.Addr().Next())) {
		return false
	}
	for _, block := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"} {
		private := netip.MustParsePrefix(block)
		if private.Contains(p.Addr()) && p.Bits() >= private.Bits() {
			return true
		}
	}
	return false
}

func (cfg *Config) loadGRPCNetwork() error {
	allowed := strings.TrimSpace(os.Getenv("AIE_GRPC_ALLOWED_CIDRS"))
	bind := os.Getenv("AIE_GRPC_BIND_IP")
	if bind == "" && allowed == "" {
		// 非 Compose 启动时检查实际监听地址。
		host, _, err := net.SplitHostPort(cfg.GRPCAddr)
		if err != nil || (host != "localhost" && !net.ParseIP(host).IsLoopback()) {
			return fmt.Errorf("非回环监听必须设置 AIE_GRPC_ALLOWED_CIDRS")
		}
	}
	if bind != "" {
		ip := net.ParseIP(bind)
		if ip == nil {
			return fmt.Errorf("AIE_GRPC_BIND_IP 必须为 IP 地址")
		}
		if !ip.IsUnspecified() {
			cfg.GRPCCertHosts = append(cfg.GRPCCertHosts, bind)
		}
		if allowed == "" && !ip.IsLoopback() {
			return fmt.Errorf("非回环地址必须设置 AIE_GRPC_ALLOWED_CIDRS")
		}
		// Compose 仅在宿主机回环绑定时允许固定网桥网关转发本机连接。
		if gateway := os.Getenv("AIE_GRPC_LOCAL_GATEWAY"); allowed == "" && gateway != "" {
			allowed = "127.0.0.1/32,::1/128," + gateway + "/32"
		}
	}
	if host := strings.TrimSpace(os.Getenv("AIE_GRPC_CERT_HOST")); host != "" {
		if net.ParseIP(host) == nil && !validGRPCHostname(host) {
			return fmt.Errorf("AIE_GRPC_CERT_HOST 必须为单个主机名或 IP 地址")
		}
		cfg.GRPCCertHosts = append(cfg.GRPCCertHosts, host)
	}
	if allowed == "" {
		allowed = "127.0.0.1/32,::1/128"
	}
	for _, raw := range strings.Split(allowed, ",") {
		_, network, err := net.ParseCIDR(strings.TrimSpace(raw))
		if err != nil {
			return fmt.Errorf("AIE_GRPC_ALLOWED_CIDRS 必须为 CIDR 网段")
		}
		if ones, bits := network.Mask.Size(); ones == 0 || (bits == 128 && network.IP.To4() != nil) {
			return fmt.Errorf("AIE_GRPC_ALLOWED_CIDRS 不允许全网段或 IPv4 映射地址")
		}
		cfg.GRPCAllowedCIDRs = append(cfg.GRPCAllowedCIDRs, network)
	}
	return nil
}

func validGRPCHostname(host string) bool {
	if len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

// LoadDatabaseDSN 加载 PostgreSQL DSN。
// 优先使用 AIE_DATABASE_URL；若未设置，则根据 POSTGRES_* 环境变量进行安全 URL 编码组装，
// 避免密码中包含 /、@、:、?、# 等特殊字符导致解析失败。
func LoadDatabaseDSN() string {
	if raw := os.Getenv("AIE_DATABASE_URL"); raw != "" {
		return raw
	}
	user := getenv("POSTGRES_USER", "aie")
	pass := getenv("POSTGRES_PASSWORD", "aie")
	host := getenv("POSTGRES_HOST", "localhost")
	port := getenv("POSTGRES_PORT", "5432")
	dbName := getenv("POSTGRES_DB", "aie")
	sslMode := getenv("POSTGRES_SSLMODE", "disable")

	u := &url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(user, pass),
		Host:     fmt.Sprintf("%s:%s", host, port),
		Path:     "/" + dbName,
		RawQuery: "sslmode=" + sslMode,
	}
	return u.String()
}

// getenv 读取环境变量，空则返回默认值。
func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
