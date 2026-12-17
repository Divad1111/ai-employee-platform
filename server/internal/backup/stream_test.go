package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ai-employee-platform/server/internal/backup/database"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

func TestSnapshotCompatibility(t *testing.T) {
	ctx := context.Background()
	c := NewCryptoManager("test-backup-secret-32-bytes-long-123")
	for _, encrypted := range []bool{true, false} {
		res, err := CreateSnapshot(ctx, SnapshotConfig{BackupID: "backup", WorkDir: t.TempDir(), Crypto: c, EncryptionEnabled: encrypted, EncryptionKeyVer: 2})
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(res.ArtifactPath)
		if err != nil {
			t.Fatal(err)
		}
		verify := func(data []byte, checksum string) error {
			_, err := unpackVerified(ctx, bytes.NewReader(data), checksum, res.Manifest.Encryption.Algorithm, res.BackupID, t.TempDir(), c)
			return err
		}
		if err = verify(data, res.Checksum); err != nil {
			t.Fatal(err)
		}
		if err = verify(data, "wrong"); !errors.Is(err, ErrChecksumMismatch) {
			t.Fatal("checksum not checked")
		}
		if encrypted {
			truncated := data[:len(data)-20]
			if err = verify(truncated, fmt.Sprintf("%x", sha256.Sum256(truncated))); err == nil {
				t.Fatal("missing authenticated EOF accepted")
			}
			r, err := c.decryptStream(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			var legacy bytes.Buffer
			if _, err = c.EncryptArtifact(&legacy, r, true, 1); err != nil {
				t.Fatal(err)
			}
			if err = verify(legacy.Bytes(), fmt.Sprintf("%x", sha256.Sum256(legacy.Bytes()))); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestStreamAuthentication(t *testing.T) {
	c := NewCryptoManager("test-backup-secret-32-bytes-long-123")
	var buf bytes.Buffer
	w, finish, err := c.encryptStream(&buf, 2)
	if err != nil {
		t.Fatal(err)
	}
	data := bytes.Repeat([]byte("abc"), chunkSize)
	if _, err = w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err = finish(); err != nil {
		t.Fatal(err)
	}
	decode := func(b []byte) ([]byte, error) {
		r, err := c.decryptStream(bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		return io.ReadAll(r)
	}
	b := buf.Bytes()
	plain, err := decode(b)
	if err != nil || !bytes.Equal(plain, data) {
		t.Fatal(err)
	}
	for _, bad := range [][]byte{b[:len(b)-20], b[:len(b)-1], append(b, 0)} {
		if _, err := decode(bad); err == nil {
			t.Fatal("accepted invalid ending")
		}
	}
	for _, i := range []int{9, 29, 55, chunkSize + 123, len(b) - 1} {
		b[i] ^= 1
		if _, err := decode(b); err == nil {
			t.Fatal("accepted damaged data")
		}
		b[i] ^= 1
	}
}

// Opt-in only. Clone the migrated template into a unique throwaway database.
// No restore or fixture writes ever run on the supplied database.
func backupTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("AIE_BACKUP_TEST_DSN")
	if dsn == "" {
		t.Skip("set AIE_BACKUP_TEST_DSN to an isolated, migrated template")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	adminCfg := cfg.Copy()
	adminCfg.Database = "template1"
	admin := stdlib.OpenDB(*adminCfg)
	t.Cleanup(func() { admin.Close() })
	name := fmt.Sprintf("backup_test_%d", time.Now().UnixNano())
	if _, err = admin.Exec("CREATE DATABASE " + name + " TEMPLATE " + pgx.Identifier{cfg.Database}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP DATABASE " + name + " WITH (FORCE)"); err != nil {
			t.Error(err)
		}
	})
	cfg.Database = name
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { db.Close() })
	return db
}

func TestLargeBackupRoundTrip(t *testing.T) {
	db := backupTestDB(t)
	ctx := context.Background()
	work, storage := t.TempDir(), t.TempDir()
	store := NewPostgresStore(db)
	provider := database.NewPostgresProvider(db)
	svc := NewService(store, provider, Config{WorkDir: work, MasterKey: "test-backup-secret-32-bytes-long-123"})
	id := "dest-local-default"
	if _, err := svc.RunManualAdHoc(ctx, []string{id}, true, "tester"); err == nil {
		t.Fatal("accepted disabled target")
	}
	d, err := store.GetDestination(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if d.ConfigEncrypted != "" {
		t.Fatal("unmigrated local default")
	}
	if _, err := svc.GetDestination(id); err != nil {
		t.Fatal(err)
	}
	d.Enabled = true
	d.ConfigEncrypted, err = svc.Crypto.EncryptText(fmt.Sprintf(`{"path":%q}`, storage))
	if err != nil {
		t.Fatal(err)
	}
	if err = store.UpdateDestination(ctx, d); err != nil {
		t.Fatal(err)
	}
	rows := 1600
	large := os.Getenv("AIE_BACKUP_LARGE") == "1"
	if large {
		rows = 60000
		t.Log("building large fixture")
	}
	if _, err = db.Exec(fmt.Sprintf(`CREATE TABLE copy_fixture (id bigserial PRIMARY KEY,body jsonb,bin bytea);
 INSERT INTO copy_fixture(body,bin) SELECT jsonb_build_object('value',repeat('xyz',32000),'salt',(SELECT string_agg(md5((i*200+j)::text),'') FROM generate_series(1,160) j)),decode('00ff','hex') FROM generate_series(1,%d) i;
 ANALYZE copy_fixture;`, rows)); err != nil {
		t.Fatal(err)
	}
	started, err := svc.RunManualAdHoc(ctx, []string{id, id}, true, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.RunManualAdHoc(ctx, []string{id}, true, "tester"); !errors.Is(err, ErrPolicyAlreadyBusy) {
		t.Fatalf("duplicate start: %v", err)
	}
	var run *BackupRun
	var last RunProgress
	deadline := time.Now().Add(5 * time.Minute)
	for {
		run, err = store.GetRun(ctx, started.ID)
		if err != nil {
			t.Fatal(err)
		}
		var p RunProgress
		if err = json.Unmarshal(run.Progress, &p); err != nil {
			t.Fatal(err)
		}
		if p.Stage != "" {
			if p.Percent < last.Percent || p.Percent >= 100 {
				t.Fatalf("unexpected progress %+v", p)
			}
			if p.Stage != last.Stage {
				t.Logf("progress %+v", p)
			}
			last = p
		}
		if run.CompletedAt != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timeout")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if large && last.Percent == 0 {
		t.Fatal("missing heartbeat")
	}
	if run.Status != StatusSuccess || len(run.Destinations) != 1 {
		t.Fatalf("backup failed: %s %v", run.ErrorMessage, run.Destinations)
	}
	if _, err = svc.VerifyRun(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(filepath.Join(storage, run.BackupID+".backup"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	stage := t.TempDir()
	m, err := unpackVerified(ctx, file, run.Checksum, EncryptAES256GCM, run.BackupID, stage, svc.Crypto)
	if err != nil {
		t.Fatal(err)
	}
	if int64(rows)*96000 <= MaxArtifactBytes || (large && run.ArtifactSize <= MaxArtifactBytes) {
		t.Fatal("fixture too small")
	}
	t.Logf("payload bytes %d, staged bytes %d, encrypted archive bytes %d, duration %d ms", int64(rows)*96000, m.Files[0].Size, run.ArtifactSize, run.DurationMS)
	dump, err := os.Open(filepath.Join(stage, databasePath))
	if err != nil {
		t.Fatal(err)
	}
	defer dump.Close()
	if _, err = db.Exec("DELETE FROM copy_fixture"); err != nil {
		t.Fatal(err)
	}
	if err = provider.Restore(ctx, dump); err != nil {
		t.Fatal(err)
	}
	var count, next int
	if err = db.QueryRow(`SELECT count(*),nextval('copy_fixture_id_seq') FROM copy_fixture WHERE bin=decode('00ff','hex') AND length(body->>'value')=96000`).Scan(&count, &next); err != nil || count != rows || next != rows+1 {
		t.Fatalf("count=%d next=%d err=%v", count, next, err)
	}
	if after, err := store.GetRun(ctx, run.ID); err != nil || len(after.Destinations) != 1 {
		t.Fatal("lost backup history", err)
	}
	stale := &BackupRun{ID: "stale", BackupID: "stale", Status: StatusRunning}
	if err = store.CreateRun(ctx, stale); err != nil {
		t.Fatal(err)
	}
	if err = store.SaveProgress(ctx, stale.ID, estimate("DATABASE", 10, 20)); err != nil {
		t.Fatal(err)
	}
	if before, err := store.GetRun(ctx, stale.ID); err != nil || !bytes.Contains(before.Progress, []byte("DATABASE")) {
		t.Fatal("progress", err)
	}
	if _, err = db.Exec("UPDATE backup_runs SET updated_at=now()-interval '6 minutes' WHERE id='stale'"); err != nil {
		t.Fatal(err)
	}
	if err = store.RecoverInterrupted(ctx); err != nil {
		t.Fatal(err)
	}
	if after, err := store.GetRun(ctx, stale.ID); err != nil || after.ErrorCode != "ERR_INTERRUPTED" {
		t.Fatal("stale", err)
	}
}
