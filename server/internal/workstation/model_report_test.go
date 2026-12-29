package workstation_test

import (
	"context"
	"testing"

	"github.com/ai-employee-platform/server/internal/certca"
	"github.com/ai-employee-platform/server/internal/reliability"
	"github.com/ai-employee-platform/server/internal/workstation"
)

func TestProviderCacheSurvivesFailureAndRestart(t *testing.T) {
	ca, err := certca.NewDevAuthority()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	const id = "test-node"
	meta := workstation.NewMemoryMeta()
	svc := workstation.NewService(ca, reliability.NewPresence(5, 15), meta)
	svc.EnsureRegistered(ctx, id, "test")
	if err := svc.CacheModelsOnRefresh(ctx, id, map[string][]workstation.ModelOption{"antigravity": {{ID: "gemini-test"}}}); err != nil {
		t.Fatal(err)
	}
	if err := svc.CacheModels(ctx, id, map[string][]workstation.ModelOption{"codex": {{ID: "other"}}}); err != nil {
		t.Fatal(err)
	}
	p := reliability.NewPresence(5, 15)
	svc = workstation.NewService(ca, p, meta)
	p.Touch(id, "1.0.1", 0, 0, 0, 0, 0)
	p.SetModelReport(id, nil, map[string]string{"antigravity": "login"})
	p.SetModelReport(id, nil, nil)
	view := svc.Get(ctx, id)
	if len(view.Models["antigravity"]) != 1 || len(view.Models["codex"]) != 1 || view.ModelErrors["antigravity"] != "login" || view.Version != "1.0.1" || p.ModelsUpdatedAt(id).IsZero() {
		t.Fatal(view)
	}
	p.SetModels(id, map[string][]reliability.ModelOption{"antigravity": {{ID: "new"}}})
	view = svc.Get(ctx, id)
	if view.Models["antigravity"][0].ID != "new" || len(view.ModelErrors) != 0 || len(view.Models["codex"]) != 1 {
		t.Fatal(view)
	}
}
