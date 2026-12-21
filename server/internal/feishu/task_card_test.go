package feishu_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ai-employee-platform/server/internal/feishu"
)

func TestFormatEmployee(t *testing.T) {
	for _, tc := range []struct{ name, id, want string }{
		{" 小智 ", " EMP-1 ", "小智(EMP-1)"},
		{"EMP-1", "EMP-1", "EMP-1"},
		{"", "EMP-1", "EMP-1"},
		{"小智", "", "小智"},
		{"", "", ""},
	} {
		if got := feishu.FormatEmployee(tc.name, tc.id); got != tc.want {
			t.Errorf("FormatEmployee(%q, %q) = %q, want %q", tc.name, tc.id, got, tc.want)
		}
	}
}

func TestTaskNoticeStatesAndLongResult(t *testing.T) {
	for _, tc := range []struct{ status, label, color string }{
		{"TIMEOUT", "已超时", "orange"},
		{"CANCELLED", "已取消", "grey"},
		{"CREATE_FAILED", "创建失败", "red"},
		{"RUNNING", "执行中", "blue"},
	} {
		card := feishu.BuildJobResultCard("JOB-1", tc.status, "status="+tc.status)
		if card.Header.Template != tc.color || !strings.Contains(card.MustJSON(), tc.label) || strings.Contains(card.MustJSON(), "status=") {
			t.Fatal(card.MustJSON())
		}
	}
	notice := feishu.TaskNotice{
		Rule: "日历任务", Status: "FAILED", ChainStopped: true,
		Summary: "<at id=all></at> secret " + strings.Repeat("行号&版本\n", 12000),
	}
	card := notice.Card()
	data := card.MustJSON()
	if !json.Valid([]byte(data)) || len(data) > 29000 || !strings.Contains(data, "后续条目不会自动执行") || !strings.Contains(data, "完整结果") {
		t.Fatalf("invalid long result, bytes=%d", len(data))
	}
	text := card.Body.Elements[0]["content"].(string)
	if strings.Contains(text, "<at") || strings.Contains(text, "secret") || strings.Contains(text, "�") {
		t.Fatal("unsafe or broken text")
	}
}
