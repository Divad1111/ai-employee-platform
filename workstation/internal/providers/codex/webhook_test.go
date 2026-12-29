package codex

import (
	"encoding/json"
	"testing"
)

func TestWebhookRequiresSandboxConfirmation(t *testing.T) {
	if !verifiedReadOnly(json.RawMessage(`{"approvalPolicy":"never","sandbox":{"type":"readOnly","networkAccess":false}}`)) {
		t.Fatal("read only refused")
	}
	for _, raw := range []string{`{}`, `{"approvalPolicy":"never","sandbox":{"type":"workspaceWrite","networkAccess":false}}`, `{"approvalPolicy":"never","sandbox":{"type":"readOnly","networkAccess":true}}`, `{"approvalPolicy":"on-request","sandbox":{"type":"readOnly","networkAccess":false}}`} {
		if verifiedReadOnly(json.RawMessage(raw)) {
			t.Fatal(raw)
		}
	}
}
