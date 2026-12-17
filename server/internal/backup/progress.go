package backup

import (
	"context"
	"encoding/json"
	"log"
	"sync"
	"time"
)

type RunProgress struct {
	Stage   string `json:"stage"`
	Percent int64  `json:"percent"`
	Done    int64  `json:"done"`
	Total   int64  `json:"total"`
}

// Estimate by actual rows during COPY and actual bytes for packaging/upload.
// Statistics may be stale, so only a successful final write means 100%.
func estimate(stage string, done, total int64) RunProgress {
	var start, weight int64
	switch stage {
	case "DATABASE":
		start, weight = 1, 69
	case "FILES":
		start = 70
	case "PACKAGING":
		start, weight = 72, 10
	case "UPLOADING":
		start, weight = 82, 16
	case "VERIFYING":
		start = 99
	}
	if total > 0 {
		start += weight * min(done, total) / total
	}
	return RunProgress{stage, start, done, total}
}

type meter struct {
	ctx    context.Context
	mu     sync.Mutex
	n      int64
	report func(int64)
}

func (m *meter) Write(b []byte) (int, error) {
	if err := m.ctx.Err(); err != nil {
		return 0, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.n += int64(len(b))
	m.report(m.n)
	return len(b), nil
}

// Coalesce high-frequency COPY writes. Keep heartbeating while a target is slow.
func track(store Store, id string) (func(string, int64, int64), func()) {
	var mu sync.Mutex
	latest := estimate("DATABASE", 0, 0)
	stop := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				mu.Lock()
				p := latest
				mu.Unlock()
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				err := store.SaveProgress(ctx, id, p)
				cancel()
				if err != nil {
					log.Printf("保存备份进度 %s: %v", id, err)
				}
			}
		}
	}()
	return func(stage string, done, total int64) {
		mu.Lock()
		latest = estimate(stage, done, total)
		mu.Unlock()
	}, func() { close(stop); <-stopped }
}

func (s *PostgresStore) SaveProgress(ctx context.Context, id string, p RunProgress) error {
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE backup_runs SET progress=$2,updated_at=NOW()
 WHERE id=$1 AND completed_at IS NULL`, id, data)
	return err
}

func (s *PostgresStore) RecoverInterrupted(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `WITH interrupted AS (
 UPDATE backup_runs SET status='FAILED',error_code='ERR_INTERRUPTED',
 error_message='备份心跳中断，任务未正常结束，请检查服务日志后重试',
 completed_at=updated_at,duration_ms=GREATEST(0,EXTRACT(EPOCH FROM (updated_at-started_at))*1000)::bigint,
 progress=NULL,updated_at=NOW()
 WHERE completed_at IS NULL AND status IN ('PENDING','RUNNING','PACKAGING','ENCRYPTING','UPLOADING','VERIFYING')
 AND updated_at<NOW()-INTERVAL '5 minutes' RETURNING id)
 UPDATE backup_run_destinations SET status='FAILED',error_code='ERR_INTERRUPTED',error_message='备份中断'
 WHERE backup_run_id IN (SELECT id FROM interrupted) AND status='RUNNING'`)
	return err
}
