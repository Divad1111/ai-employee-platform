package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ai-employee-platform/server/internal/auth"
	"github.com/ai-employee-platform/server/internal/backup"
)

type failedStartStore struct{ backup.Store }

func (failedStartStore) GetDestination(context.Context, string) (*backup.Destination, error) {
	return &backup.Destination{Type: backup.DestTypeLocal, Enabled: true}, nil
}
func (failedStartStore) CreateRun(context.Context, *backup.BackupRun) error {
	return errors.New("storage detail not exposed")
}

func TestManualBackupRequiresPersistedRun(t *testing.T) {
	d := Deps{Backup: backup.NewService(failedStartStore{}, nil, backup.Config{
		WorkDir: t.TempDir(), MasterKey: "test-backup-secret-32-bytes-long-123",
	})}
	for _, tc := range []struct {
		body   string
		status int
	}{
		{"{", http.StatusBadRequest},
		{"{}", http.StatusBadRequest},
		{`{"destination_ids":["local"]}`, http.StatusInternalServerError},
	} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/backups/manual", strings.NewReader(tc.body))
		d.handleRunBackupManual(w, req, &auth.Session{UserID: "actor"})
		if w.Code != tc.status || strings.Contains(w.Body.String(), "storage detail") {
			t.Fatalf("unexpected response: %d %s", w.Code, w.Body.String())
		}
	}
}
