package api_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/ai-employee-platform/server/internal/api"
	"github.com/ai-employee-platform/server/internal/audit"
	"github.com/ai-employee-platform/server/internal/auth"
	"github.com/ai-employee-platform/server/internal/certca"
	"github.com/ai-employee-platform/server/internal/config"
	"github.com/ai-employee-platform/server/internal/enrollment"
)

type enrollmentIPFixture struct {
	value []byte
	fail  bool
}

func (s *enrollmentIPFixture) Get(_ context.Context, _ string, dst any) error {
	if s.fail {
		return errors.New("offline")
	}
	if s.value == nil {
		return sql.ErrNoRows
	}
	return json.Unmarshal(s.value, dst)
}

func (s *enrollmentIPFixture) Put(_ context.Context, _ string, v any) error {
	b, err := json.Marshal(v)
	s.value = b
	return err
}

func TestEnrollmentSourcePolicy(t *testing.T) {
	ctx := context.Background()
	_, proxy, _ := net.ParseCIDR("172.30.20.10/32")
	cfg := &config.Config{EnrollmentLAN: netip.MustParsePrefix("192.168.4.243/24"), TrustedProxies: []*net.IPNet{proxy}}
	store := new(enrollmentIPFixture)
	users := auth.NewMemoryUserStore()
	if err := users.SeedAdmin("admin", "admin123", "Admin"); err != nil {
		t.Fatal(err)
	}
	a := audit.NewMemory()
	d := api.Deps{Config: cfg, Auth: auth.NewService(users, auth.NewMemorySessionStore(), a), Audit: a, EnrollmentIPs: store}
	h := api.SecureHTTP(api.NewRouter(d), cfg)
	const path = "/api/enrollment/allowed-ips"
	check := func(peer, forwarded string, want int) {
		t.Helper()
		// Invalid JSON returns 400 only after passing the IP gate, before token use.
		r := httptest.NewRequest("POST", "/api/enrollment/enroll", strings.NewReader("{"))
		r.RemoteAddr = net.JoinHostPort(peer, "1234")
		r.Header.Set("X-Forwarded-For", forwarded)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("peer=%s forwarded=%s: got %d want %d: %s", peer, forwarded, w.Code, want, w.Body)
		}
	}
	check("192.168.4.25", "127.0.0.1", 403)
	check("172.30.20.1", "", 403)
	check("127.0.0.1", "", 400)
	check("::1", "", 400)
	check("172.30.20.10", "192.168.4.243", 400)
	tok := login(t, h)
	if code, _ := doJSON(t, h, "GET", path, tok, nil); code != 403 {
		t.Fatalf("ordinary admin got %d", code)
	}
	u, _ := users.FindByUsername(ctx, "admin")
	u.Roles = []string{"SUPER_ADMIN"}
	if err := users.Update(ctx, u); err != nil {
		t.Fatal(err)
	}
	tok = login(t, h)
	put := func(items []string, want int) {
		t.Helper()
		code, body := doJSON(t, h, "PUT", path, tok, map[string]any{"items": items})
		if code != want {
			t.Fatalf("PUT %v: %d %v", items, code, body)
		}
	}
	put([]string{}, 403)
	if code, body := doJSON(t, h, "POST", "/api/auth/step-up", tok, map[string]string{"password": "admin123"}); code != 200 {
		t.Fatal(code, body)
	}
	put(nil, 400)
	for _, item := range []string{"0.0.0.0/0", "192.168.4.25/24", "192.168.4.0/23", "192.168.5.1", "::ffff:192.168.4.25", "test"} {
		put([]string{item}, 400)
	}
	put([]string{"192.168.4.25", "192.168.4.25/32", "192.168.4.32/28"}, 200)
	h = api.SecureHTTP(api.NewRouter(d), cfg)
	if code, body := doJSON(t, h, "GET", path, tok, nil); code != 200 || len(body["items"].([]any)) != 2 {
		t.Fatal(code, body)
	}
	check("172.30.20.10", "192.168.4.25", 400)
	check("172.30.20.10", "192.168.4.25, 192.168.4.27", 403)
	check("192.168.4.33", "", 400)
	check("192.168.4.48", "", 403)
	store.fail = true
	check("192.168.4.25", "", 503)
	store.fail = false
	put([]string{}, 200)
	check("192.168.4.25", "", 403)
	check("192.168.4.243", "", 400)
}

func TestDeniedSourcePreservesOneTimeToken(t *testing.T) {
	ctx := context.Background()
	ca, err := certca.NewDevAuthority()
	if err != nil {
		t.Fatal(err)
	}
	a := audit.NewMemory()
	svc := enrollment.NewService(enrollment.NewMemoryStore(), ca, a)
	token, _, err := svc.CreateToken(ctx, "test", "test", "127.0.0.1", 0, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{EnrollmentLAN: netip.MustParsePrefix("192.168.4.243/24")}
	store := new(enrollmentIPFixture)
	h := api.SecureHTTP(api.NewRouter(api.Deps{Config: cfg, Enrollment: svc, EnrollmentIPs: store, Audit: a}), cfg)
	fromPC := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr = "192.168.4.25:1234"
		h.ServeHTTP(w, r)
	})
	const path = "/api/enrollment/enroll"
	req := map[string]string{"token": token, "workstation_id": "test-node"}
	if code, _ := doJSON(t, fromPC, "POST", path, "", req); code != 403 {
		t.Fatalf("unlisted source got %d", code)
	}
	if err := store.Put(ctx, "allowed_ips", []string{"192.168.4.25"}); err != nil {
		t.Fatal(err)
	}
	enrollWS(t, fromPC, token, "test-node")
	req["workstation_id"] = "second-node"
	if code, _ := doJSON(t, fromPC, "POST", path, "", req); code != 403 {
		t.Fatalf("replay got %d", code)
	}
}
