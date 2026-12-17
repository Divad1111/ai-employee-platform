package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"sync"
	"time"

	"github.com/ai-employee-platform/server/internal/backup/database"
	"github.com/ai-employee-platform/server/internal/backup/destination"
)

// BackupExecutor 备份执行编排器
type BackupExecutor struct {
	operation  sync.Mutex
	store      Store
	dbProvider database.DatabaseBackupProvider
	crypto     *CryptoManager
	caDir      string
	secretDir  string
	artDir     string
	workDir    string
}

// NewBackupExecutor 初始化执行器
func NewBackupExecutor(
	store Store,
	db database.DatabaseBackupProvider,
	crypto *CryptoManager,
	caDir, secretDir, artDir, workDir string,
) *BackupExecutor {
	if workDir == "" {
		workDir = "/data/backup_work"
	}
	_ = os.MkdirAll(workDir, 0o750)
	return &BackupExecutor{
		store:      store,
		dbProvider: db,
		crypto:     crypto,
		caDir:      caDir,
		secretDir:  secretDir,
		artDir:     artDir,
		workDir:    workDir,
	}
}

// RunOptions 备份启动选项
type RunOptions struct {
	PolicyID          string
	TriggerType       string // MANUAL | SCHEDULED
	CreatedBy         string
	EncryptionEnabled *bool // 可选手动覆盖策略中的加密开关
	DestinationIDs    []string
}

type destinationLookup func(string) (destination.BackupDestination, error)

// Start acknowledges only after validation and durable run creation.
func (e *BackupExecutor) Start(ctx context.Context, opts RunOptions, getDest destinationLookup) (*BackupRun, error) {
	return e.start(ctx, opts, getDest, true)
}

func (e *BackupExecutor) Execute(ctx context.Context, opts RunOptions, getDest destinationLookup) (*BackupRun, error) {
	return e.start(ctx, opts, getDest, false)
}

func (e *BackupExecutor) start(ctx context.Context, opts RunOptions, getDest destinationLookup, async bool) (*BackupRun, error) {
	if !e.operation.TryLock() {
		return nil, ErrPolicyAlreadyBusy
	}
	handedOff := false
	defer func() {
		if !handedOff {
			e.operation.Unlock()
		}
	}()
	var pol *Policy
	if opts.PolicyID != "" {
		var err error
		pol, err = e.store.GetPolicy(ctx, opts.PolicyID)
		if err != nil {
			return nil, fmt.Errorf("读取备份策略失败: %w", err)
		}
	}

	// 汇总目标 ID
	destIDs := opts.DestinationIDs
	if len(destIDs) == 0 && pol != nil {
		destIDs = pol.DestinationIDs
	}
	if len(destIDs) == 0 {
		return nil, errors.New("备份策略未配置任何有效存储目标")
	}

	// 加密配置：优先手动选项，若无则使用策略配置（默认开启）
	encEnabled := true
	if pol != nil {
		encEnabled = pol.EncryptionEnabled
	}
	if opts.EncryptionEnabled != nil {
		encEnabled = *opts.EncryptionEnabled
	}

	if encEnabled && e.crypto != nil && e.crypto.initErr != nil {
		return nil, e.crypto.initErr
	}
	targets := make(map[string]destination.BackupDestination)
	for _, id := range destIDs {
		if _, ok := targets[id]; ok {
			continue
		}
		d, err := e.store.GetDestination(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("读取存储目标失败: %w", err)
		}
		if !d.Enabled {
			return nil, fmt.Errorf("存储目标「%s」已停用，请先在存储目标中启用", d.Name)
		}
		target, err := getDest(id)
		if err != nil {
			return nil, err
		}
		if err = target.Validate(ctx); err != nil {
			return nil, err
		}
		targets[id] = target
	}
	backupID := fmt.Sprintf("backup-%s-%d", time.Now().UTC().Format("20060102T150405Z"), time.Now().UnixNano()%1000000)
	runID := "run-" + backupID

	run := &BackupRun{
		ID:          runID,
		PolicyID:    opts.PolicyID,
		PolicyName:  "",
		BackupID:    backupID,
		Scope:       ScopeCenterFull,
		Status:      StatusRunning,
		TriggerType: opts.TriggerType,
		CreatedBy:   opts.CreatedBy,
	}
	if pol != nil {
		run.PolicyName = pol.Name
	}

	startTime := time.Now().UTC()
	run.StartedAt = &startTime
	if err := e.store.CreateRun(ctx, run); err != nil {
		log.Printf("创建备份记录失败: %v", err)
		return nil, ErrRunCreate
	}

	handedOff = true
	work := func(workerCtx context.Context) (*BackupRun, error) {
		defer e.operation.Unlock()
		report, stop := track(e.store, run.ID)
		defer stop()
		return e.perform(workerCtx, run, pol, targets, encEnabled, getDest, report)
	}
	if !async {
		return work(ctx)
	}
	started := *run
	go func() {
		if _, err := work(context.Background()); err != nil {
			log.Printf("备份 %s 失败: %v", started.ID, err)
		}
	}()
	return &started, nil
}

func (e *BackupExecutor) perform(ctx context.Context, run *BackupRun, pol *Policy, targets map[string]destination.BackupDestination, encEnabled bool, getDest destinationLookup, report func(string, int64, int64)) (*BackupRun, error) {
	startTime, backupID := *run.StartedAt, run.BackupID
	// 1. 生成快照
	snapResult, err := CreateSnapshot(ctx, SnapshotConfig{
		BackupID:          backupID,
		Progress:          report,
		ServerVersion:     "v1.0.0",
		CADir:             e.caDir,
		SecretDir:         e.secretDir,
		ArtifactDir:       e.artDir,
		DBProvider:        e.dbProvider,
		WorkDir:           e.workDir,
		CompressionAlgo:   CompressZstd,
		CompressionLevel:  3,
		EncryptionEnabled: encEnabled, // 用户设置的加密开关生效
		EncryptionKeyVer:  2,
		Crypto:            e.crypto,
	})

	if err != nil {
		endTime := time.Now().UTC()
		run.Status = StatusFailed
		run.CompletedAt = &endTime
		run.DurationMS = endTime.Sub(startTime).Milliseconds()
		run.ErrorCode = "ERR_SNAPSHOT"
		run.ErrorMessage = err.Error()
		if pol != nil {
			_ = e.store.UpdatePolicyRunStatus(context.WithoutCancel(ctx), pol.ID, endTime, run.Status, pol.NextRunAt)
		}
		return run, errors.Join(err, e.store.UpdateRun(context.WithoutCancel(ctx), run))
	}

	run.ArtifactSize = snapResult.ArtifactSize
	run.FileCount = snapResult.FileCount
	run.Checksum = snapResult.Checksum
	mBytes, _ := json.Marshal(snapResult.Manifest)
	run.ManifestJSON = mBytes
	run.Status = StatusUploading
	defer os.Remove(snapResult.ArtifactPath)
	if err := e.store.UpdateRun(ctx, run); err != nil {
		log.Printf("更新上传状态失败: %v", err)
	}
	total := snapResult.ArtifactSize * int64(len(targets))
	report("UPLOADING", 0, total)
	uploaded := &meter{ctx: ctx, report: func(done int64) {
		if done >= total {
			report("VERIFYING", total, total)
		} else {
			report("UPLOADING", done, total)
		}
	}}

	// 2. 分发上传到存储目标 (去重处理)
	var uploadSuccessCount int
	var destWg sync.WaitGroup
	var destMu sync.Mutex

	// 控制最大并发上传目标数 = 2
	sem := make(chan struct{}, 2)

	for destID, destObj := range targets {
		destWg.Add(1)
		go func() {
			defer destWg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			rd := &RunDestination{
				ID:            fmt.Sprintf("rd-%s-%s", run.ID, destID),
				BackupRunID:   run.ID,
				DestinationID: destID,
				Status:        StatusRunning,
			}
			if err := e.store.CreateRunDestination(ctx, rd); err != nil {
				log.Printf("创建分发记录失败: %v", err)
				return
			}
			defer func() {
				if err := e.store.UpdateRunDestination(ctx, rd); err != nil {
					log.Printf("更新分发记录失败: %v", err)
					return
				}
				if rd.Status == StatusSuccess {
					destMu.Lock()
					uploadSuccessCount++
					destMu.Unlock()
				}
			}()
			// 打开本地生成的快照文件进行流式上传
			f, err := os.Open(snapResult.ArtifactPath)
			if err != nil {
				rd.Status = StatusFailed
				rd.ErrorCode = "ERR_OPEN_ARTIFACT"
				rd.ErrorMessage = err.Error()

				return
			}
			defer f.Close()

			remotePath, err := destObj.Put(ctx, backupID, io.TeeReader(f, uploaded), snapResult.ArtifactSize)
			if err != nil {
				rd.Status = StatusFailed
				rd.ErrorCode = "ERR_UPLOAD"
				rd.ErrorMessage = err.Error()

				return
			}

			upTime := time.Now().UTC()
			rd.RemotePath = remotePath
			rd.RemoteSize = snapResult.ArtifactSize
			rd.UploadedAt = &upTime

			// 验证存在性
			exists, err := destObj.Exists(ctx, backupID)
			if err == nil && exists {
				rd.Status = StatusSuccess
				verified := time.Now().UTC()
				rd.VerifiedAt = &verified
			} else {
				rd.Status = StatusFailed
				rd.ErrorCode = "ERR_VERIFY_EXISTS"
				rd.ErrorMessage = "上传后目标端未能成功校验到对象"
				if err != nil {
					rd.ErrorMessage = err.Error()
				}
			}

		}()
	}

	destWg.Wait()

	endTime := time.Now().UTC()
	run.CompletedAt = &endTime
	run.DurationMS = endTime.Sub(startTime).Milliseconds()

	if uploadSuccessCount == len(targets) {
		run.Status = StatusSuccess
	} else if uploadSuccessCount > 0 {
		run.Status = StatusPartialSuccess
	} else {
		run.Status = StatusFailed
		run.ErrorCode = "ERR_ALL_DEST_FAILED"
		run.ErrorMessage = "所有目标存储分发均失败"
	}

	if err := e.store.UpdateRun(context.WithoutCancel(ctx), run); err != nil {
		return run, err
	}

	// 更新策略的最后运行状态
	if pol != nil {
		_ = e.store.UpdatePolicyRunStatus(ctx, pol.ID, endTime, run.Status, pol.NextRunAt)
		// 3. 执行超期保留清理 (Retention Cleanup)
		if pol.RetentionKeepLast > 0 && run.Status == StatusSuccess {
			go e.cleanupRetention(context.Background(), pol, getDest)
		}
	}

	return run, nil
}

// cleanupRetention 清理超过 keep_last 的历史快照物理文件
func (e *BackupExecutor) cleanupRetention(ctx context.Context, pol *Policy, getDest func(destID string) (destination.BackupDestination, error)) {
	runs, _, err := e.store.ListRuns(ctx, 100, 0, StatusSuccess, pol.ID)
	if err != nil || len(runs) <= pol.RetentionKeepLast {
		return
	}

	// 超过数量的旧记录
	expiredRuns := runs[pol.RetentionKeepLast:]
	for _, oldRun := range expiredRuns {
		for _, rd := range oldRun.Destinations {
			if d, err := getDest(rd.DestinationID); err == nil {
				_ = d.Delete(ctx, oldRun.BackupID)
			}
		}
	}
}
