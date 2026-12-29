// Package config 的单元测试。
package config

import (
	"database/sql"
	"net/url"
	"testing"

	"github.com/jackc/pgx/v5"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// TestLoadDefaults 验证未设置环境变量时使用开发默认值。
func TestLoadDefaults(t *testing.T) {
	t.Setenv("AIE_ENV", "development")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	if cfg.Env != "development" {
		t.Fatalf("期望 Env=development，实际=%s", cfg.Env)
	}
	if cfg.HTTPAddr == "" || cfg.GRPCAddr == "" {
		t.Fatal("HTTP/gRPC 地址不应为空")
	}
}

func TestEnrollmentLAN(t *testing.T) {
	t.Setenv("AIE_ENV", "development")
	for _, raw := range []string{"192.168.4.243/24", "10.2.1.3/16", "172.16.0.1/12"} {
		t.Setenv("AIE_ENROLLMENT_LAN", raw)
		if cfg, err := Load(); err != nil || cfg.EnrollmentLAN.String() != raw {
			t.Fatal(raw, err)
		}
	}
	for _, raw := range []string{"0.0.0.0/0", "10.1.2.3/7", "192.168.4.0/24", "192.168.4.255/24", "203.0.113.1/24", "localhost"} {
		t.Setenv("AIE_ENROLLMENT_LAN", raw)
		if _, err := Load(); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}

func TestLoadGRPCAllowedCIDRs(t *testing.T) {
	t.Setenv("AIE_ENV", "development")
	t.Setenv("AIE_GRPC_ALLOWED_CIDRS", "192.168.4.0/24, 10.20.0.0/16")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	if len(cfg.GRPCAllowedCIDRs) != 2 {
		t.Fatalf("期望两个 gRPC 来源网段，实际=%d", len(cfg.GRPCAllowedCIDRs))
	}
}

func TestLoadRejectsUnboundedGRPCAllowedCIDR(t *testing.T) {
	t.Setenv("AIE_ENV", "development")
	for _, value := range []string{"0.0.0.0/0", "::/0", "::ffff:0.0.0.0/96", "127.0.0.1/32,", "invalid"} {
		t.Setenv("AIE_GRPC_ALLOWED_CIDRS", value)
		if _, err := Load(); err == nil {
			t.Fatalf("不应接受 %q", value)
		}
	}
}

func TestGRPCBindRequiresSources(t *testing.T) {
	t.Setenv("AIE_ENV", "development")
	t.Setenv("AIE_GRPC_BIND_IP", "127.0.0.1")
	t.Setenv("AIE_GRPC_LOCAL_GATEWAY", "172.30.20.1")
	t.Setenv("AIE_GRPC_ALLOWED_CIDRS", "")
	cfg, err := Load()
	if err != nil || len(cfg.GRPCAllowedCIDRs) != 3 {
		t.Fatalf("本地模式应仅允许回环和网桥网关，实际 %v %v", cfg, err)
	}
	t.Setenv("AIE_GRPC_BIND_IP", "192.0.2.10")
	if _, err := Load(); err == nil {
		t.Fatal("远程绑定需要明确的来源限制")
	}
	t.Setenv("AIE_GRPC_ALLOWED_CIDRS", "192.0.2.12/32")
	t.Setenv("AIE_GRPC_CERT_HOST", "grpc.example.com")
	cfg, err = Load()
	if err != nil || len(cfg.GRPCAllowedCIDRs) != 1 || cfg.GRPCAllowedCIDRs[0].String() != "192.0.2.12/32" ||
		len(cfg.GRPCCertHosts) != 2 || cfg.GRPCCertHosts[0] != "192.0.2.10" || cfg.GRPCCertHosts[1] != "grpc.example.com" {
		t.Fatalf("远程模式仅允许显式来源并提供证书地址，实际 %v %v", cfg, err)
	}
}

func TestGRPCStandaloneDefaults(t *testing.T) {
	t.Setenv("AIE_ENV", "development")
	t.Setenv("AIE_GRPC_ALLOWED_CIDRS", "")
	t.Setenv("AIE_GRPC_BIND_IP", "")
	t.Setenv("AIE_GRPC_ADDR", ":9090")
	if _, err := Load(); err == nil {
		t.Fatal("直接监听非回环地址必须限制来源")
	}
	t.Setenv("AIE_GRPC_ADDR", "127.0.0.1:9090")
	t.Setenv("AIE_GRPC_CERT_HOST", "*.example.com")
	if _, err := Load(); err == nil {
		t.Fatal("不应接受通配符主机名")
	}
}

func TestPgxConnString(t *testing.T) {
	rawURL := "postgres://qixia:qixia,./123@postgres:5432/aie?sslmode=disable"
	_, err := pgx.ParseConfig(rawURL)
	if err == nil {
		t.Errorf("expected rawURL to fail, but succeeded")
	} else {
		t.Logf("rawURL error as expected: %v", err)
	}

	// 1. Keyword-value format with quotes
	kvDSN := "host=postgres port=5432 user=qixia password='qixia,./123' dbname=aie sslmode=disable"
	cfgKV, err := pgx.ParseConfig(kvDSN)
	if err != nil {
		t.Errorf("kvDSN failed: %v", err)
	} else if cfgKV.Password != "qixia,./123" {
		t.Errorf("expected password 'qixia,./123', got '%s'", cfgKV.Password)
	}

	complexDSN := "host=postgres port=5432 user=qixia password='P@ssw0rd:123/abc?def#ghi' dbname=aie sslmode=disable"
	cfgComplex, err := pgx.ParseConfig(complexDSN)
	if err != nil {
		t.Errorf("complexDSN failed: %v", err)
	} else if cfgComplex.Password != "P@ssw0rd:123/abc?def#ghi" {
		t.Errorf("expected complex password, got '%s'", cfgComplex.Password)
	}

	db, err := sql.Open("pgx", kvDSN)
	if err != nil {
		t.Errorf("sql.Open failed: %v", err)
	}
	_ = db.Close()

	// 3. url.URL with UserPassword
	u := &url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword("qixia", "qixia,./123"),
		Host:     "postgres:5432",
		Path:     "/aie",
		RawQuery: "sslmode=disable",
	}
	urlStr := u.String()
	t.Logf("Generated URL: %s", urlStr)
	cfgGenerated, err := pgx.ParseConfig(urlStr)
	if err != nil {
		t.Errorf("cfgGenerated failed: %v", err)
		t.Logf("cfgGenerated parsed successfully: user=%s, password=%s, host=%s, db=%s",
			cfgGenerated.User, cfgGenerated.Password, cfgGenerated.Host, cfgGenerated.Database)
	}
}

func TestLoadDatabaseDSN(t *testing.T) {
	t.Setenv("AIE_DATABASE_URL", "")
	t.Setenv("POSTGRES_USER", "qixia")
	t.Setenv("POSTGRES_PASSWORD", "qixia,./123")
	t.Setenv("POSTGRES_HOST", "postgres")
	t.Setenv("POSTGRES_PORT", "5432")
	t.Setenv("POSTGRES_DB", "aie")

	dsn := LoadDatabaseDSN()
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("LoadDatabaseDSN returned unparseable DSN: %v", err)
	}
	if cfg.User != "qixia" || cfg.Password != "qixia,./123" {
		t.Fatalf("LoadDatabaseDSN credentials mismatch: user=%s, pass=%s", cfg.User, cfg.Password)
	}
}

func TestUnsetEnvironmentFailsClosed(t *testing.T) {
	t.Setenv("AIE_ENV", "")
	t.Setenv("AIE_SECRET_MASTER_KEY", "")
	if _, err := Load(); err == nil {
		t.Fatal("missing production secrets accepted")
	}
}
