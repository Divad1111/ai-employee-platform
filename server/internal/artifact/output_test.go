package artifact_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ai-employee-platform/server/internal/artifact"
	"github.com/ai-employee-platform/server/internal/backup"
)

func TestOutputIsolation(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	archive := filepath.Join(root, "artifacts")
	dir := filepath.Join(root, "outputs")
	store := artifact.NewMemoryStore()
	svc := artifact.New(store, archive)
	svc.SetJobLookup(memJobs{"j": {ID: "j", WorkstationID: "w"}})
	if svc.ConfigureOutputs(filepath.Join(archive, "nested"), "", 7) == nil {
		t.Fatal("accepted backup source")
	}
	if err := svc.ConfigureOutputs(dir, "https://example.test", 7); err != nil {
		t.Fatal(err)
	}
	upload := func(name string) (*artifact.Artifact, bool) {
		t.Helper()
		a, dup, err := svc.PutSecure(ctx, artifact.PutInput{JobID: "j", Name: name, Body: strings.NewReader("same"), Delivery: true, RequireWSBind: true, WorkstationID: "w"})
		if err != nil {
			t.Fatal(err)
		}
		return a, dup
	}
	a, _ := upload("报告.md")
	if b, dup := upload("报告.md"); !dup || a.ID != b.ID {
		t.Fatal("retry created a second file")
	}
	second, _ := upload("表格.xlsx")
	old, dup, err := svc.Put(ctx, "j", "result.md", "md", strings.NewReader("same"))
	if err != nil || dup || old.IsDelivery() {
		t.Fatal("archive reused delivery", err)
	}
	if err := svc.RemoveOutput(old); err == nil {
		t.Fatal("allowed archive deletion")
	}
	snap, err := backup.CreateSnapshot(ctx, backup.SnapshotConfig{BackupID: "isolation", ArtifactDir: archive, WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Manifest.Files) != 2 || snap.Manifest.Files[1].Path != "artifacts/"+old.SHA256 {
		t.Fatal(snap.Manifest.Files)
	}
	if !strings.Contains(svc.DeliveryLinks(ctx, "j"), "[报告.md](https://example.test/delivery/") {
		t.Fatal("missing link")
	}
	link, exp := svc.Share(a, 30)
	_, sig, _ := strings.Cut(link, "#")
	if exp != a.ExpiresAt.Unix() || svc.ValidShare(second, sig) || svc.ValidShare(old, sig) {
		t.Fatal("share not scoped")
	}
	if err := svc.ConfigureOutputs(dir, "https://example.test", 0); err != nil || !svc.ValidShare(a, sig) {
		t.Fatal("lost link after restart", err)
	}
	permanent, _ := upload("永久.pdf")
	if err := os.WriteFile(filepath.Join(dir, "other"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := svc.CleanOutputs(time.Now().AddDate(0, 0, 8)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Open(ctx, a.ID); err == nil {
		t.Fatal("expired output available")
	}
	if _, err := os.Stat(filepath.Join(dir, "other")); err != nil {
		t.Fatal(err)
	}
	for _, item := range []*artifact.Artifact{old, permanent} {
		f, _, err := svc.Open(ctx, item.ID)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(f)
		f.Close()
		if err != nil || string(data) != "same" {
			t.Fatal("other file damaged")
		}
	}
}
