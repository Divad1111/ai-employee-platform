package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ai-employee-platform/workstation/internal/controlplane/heartbeat"
	"github.com/ai-employee-platform/workstation/internal/providers"
)

type modelFixture struct {
	providers.AgentProvider
	id string
}

func (f *modelFixture) Name() string { return "antigravity" }

func (f *modelFixture) ListModels(context.Context) ([]providers.Model, error) {
	if f.id == "" {
		return nil, errors.New("sensitive raw output")
	}
	return []providers.Model{{ID: f.id}}, nil
}

func TestModelFailureAndRecovery(t *testing.T) {
	f := new(modelFixture)
	d := &Daemon{Registry: providers.NewRegistry()}
	d.Registry.Register(f)
	for i, id := range []string{"", "first", "", "second"} {
		f.id = id
		items, problems := d.collectModels(context.Background())
		if (id == "") != (len(problems) > 0) || strings.Contains(problems[f.Name()], "sensitive") {
			t.Fatalf("unsafe feedback: %v", problems)
		}
		if i == 2 && (len(items) != 1 || items[0].ID != "first") {
			t.Fatalf("lost cache on failure: %v", items)
		}
		if id != "" && (len(items) != 1 || items[0].ID != id) {
			t.Fatalf("did not replace cache: %v", items)
		}
		hb := heartbeat.Build("ws", "v", "", time.Now(), heartbeat.Stats{Models: items, ModelErrors: problems})
		if len(hb.Capabilities) != len(items)+len(problems) || i == 0 && hb.Capabilities[0].Key != "model_error" {
			t.Fatalf("missing report: %v", hb)
		}
	}
}
