package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ai-employee-platform/workstation/internal/acp"
	"github.com/ai-employee-platform/workstation/internal/runtime"
)

func TestJobFailureReportsStructuredIncompleteResult(t *testing.T) {
	raw := jobFailurePayload(context.Background(), &acp.IncompleteError{Provider: "Codex", Evidence: "待回写"}, map[string]string{"reply": "6 merged"})
	var fields map[string]string
	if json.Unmarshal([]byte(raw), &fields) != nil || fields["outcome"] != "BLOCKED" || fields["evidence"] != "待回写" || fields["reply"] != "6 merged" || fields["recovered"] != "" {
		t.Fatal(raw)
	}
	if raw := jobFailurePayload(context.Background(), context.Canceled, map[string]string{"reply": "incomplete"}); strings.Contains(raw, "BLOCKED") {
		t.Fatal(raw)
	}
}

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
