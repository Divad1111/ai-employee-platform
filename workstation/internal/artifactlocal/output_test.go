package artifactlocal

import (
	"context"
	"github.com/ai-employee-platform/workstation/internal/identity"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestDeliveryExplicitOutputsOnly(t *testing.T) {
	ws := t.TempDir()
	dir := filepath.Join(ws, ".aie-outputs", "JOB-1")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(ws, "source.txt"), filepath.Join(dir, "报告 1.md"), filepath.Join(dir, "private.pem")} {
		if err := os.WriteFile(p, []byte("output"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Symlink(filepath.Join(ws, "source.txt"), filepath.Join(dir, "link.md"))
	_ = os.Link(filepath.Join(ws, "source.txt"), filepath.Join(dir, "hard.md"))
	var online atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("name") != "报告 1.md" || r.FormValue("type") != "delivery" || r.Header.Get("X-AIE-Signature") == "" {
			t.Errorf("unexpected upload: %s", r.FormValue("name"))
		}
		if !online.Load() {
			w.WriteHeader(503)
			return
		}
		w.Write([]byte(`{"artifact":{"id":"ART-1"}}`))
	}))
	defer srv.Close()
	bundle, _, _ := identity.Generate()
	bundle.CertPEM = []byte("certificate")
	u := &Uploader{Queue: New(t.TempDir()), HTTPBase: srv.URL, Bundle: bundle}
	reply := u.Deliver(context.Background(), ws, "JOB-1", filepath.Join(dir, "报告 1.md"))
	if strings.Contains(reply, ws) || !strings.Contains(reply, "暂未上传") || len(u.Queue.PendingUploads()) != 1 {
		t.Fatal(reply, u.Queue.PendingUploads())
	}
	online.Store(true)
	if n, err := u.Flush(); err != nil || n != 1 || len(u.Queue.PendingUploads()) != 0 {
		t.Fatal(n, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "报告 1.md")); err != nil {
		t.Fatal(err)
	}
}
