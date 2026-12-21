package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ai-employee-platform/workstation/internal/runtime"
)

func TestJobFailureTimeoutMetadata(t *testing.T) {
	for _, tc := range []struct {
		limit        time.Duration
		kind, reason string
	}{
		{0, "idle", "30 分钟"},
		{15 * time.Second, "total", "15 秒"},
	} {
		synctest.Test(t, func(t *testing.T) {
			ctx, stop := runtime.WithJobTimeout(context.Background(), tc.limit)
			defer stop()
			<-ctx.Done()
			fields := map[string]string{"reply": "partial"}
			raw := jobFailurePayload(ctx, ctx.Err(), fields)
			var decoded map[string]string
			if json.Unmarshal([]byte(raw), &decoded) != nil || decoded["timeout_kind"] != tc.kind || !strings.Contains(decoded["error"], tc.reason) || decoded["reply"] != "partial" {
				t.Fatal(raw)
			}
		})
	}
	if raw := jobFailurePayload(context.Background(), context.DeadlineExceeded, map[string]string{}); strings.Contains(raw, "timeout_kind") {
		t.Fatal("provider deadline was classified as job timeout", raw)
	}
}
