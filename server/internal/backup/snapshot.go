package backup

import (
	"archive/tar"
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ai-employee-platform/server/internal/backup/database"
	"github.com/ai-employee-platform/server/internal/backup/internal/disk"
	"github.com/klauspost/compress/zstd"
)

// SnapshotConfig 快照打包配置
type SnapshotConfig struct {
	BackupID          string
	ServerVersion     string
	CADir             string
	SecretDir         string
	ArtifactDir       string
	DBProvider        database.DatabaseBackupProvider
	WorkDir           string
	CompressionAlgo   string
	CompressionLevel  int
	EncryptionEnabled bool // 是否加密开关
	EncryptionKeyVer  int
	Crypto            *CryptoManager
	Progress          func(stage string, done, total int64)
}

// SnapshotResult 打包完成结果
type SnapshotResult struct {
	BackupID     string
	ArtifactPath string
	ArtifactSize int64
	FileCount    int
	Checksum     string // 最终产物 SHA-256
	Manifest     Manifest
}

// CreateSnapshot 执行 Center Server 全量快照构建
func CreateSnapshot(ctx context.Context, cfg SnapshotConfig) (*SnapshotResult, error) {
	if cfg.WorkDir == "" {
		cfg.WorkDir = "/data/backup_work"
	}
	stageDir := filepath.Join(cfg.WorkDir, "stage_"+cfg.BackupID)
	if err := os.MkdirAll(stageDir, 0o750); err != nil {
		return nil, fmt.Errorf("创建快照临时目录失败: %w", err)
	}
	defer os.RemoveAll(stageDir) // 最终清理临时暂存目录

	report := cfg.Progress
	if report == nil {
		report = func(string, int64, int64) {}
	}
	report("DATABASE", 0, 0)
	var manifestFiles []ManifestFile

	// 1. 导出数据库
	dbDir := filepath.Join(stageDir, "database")
	_ = os.MkdirAll(dbDir, 0o750)
	dbDumpPath := filepath.Join(dbDir, "database.dump")
	dbFile, err := os.OpenFile(dbDumpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("创建数据库转储文件失败: %w", err)
	}
	dbHash := sha256.New()
	dump := &boundedWriter{io.MultiWriter(disk.NewWriter(dbFile), dbHash), maxDatabaseBytes}
	if provider, ok := cfg.DBProvider.(interface {
		BackupWithProgress(context.Context, io.Writer, func(int64, int64)) error
	}); ok {
		err = provider.BackupWithProgress(ctx, dump, func(done, total int64) { report("DATABASE", done, total) })
	} else if cfg.DBProvider != nil {
		err = cfg.DBProvider.Backup(ctx, dump)
	}
	closeErr := dbFile.Close()
	if err != nil {
		return nil, fmt.Errorf("导出数据库快照失败: %w", err)
	}
	if closeErr != nil {
		return nil, closeErr
	}
	manifestFiles = append(manifestFiles, ManifestFile{Path: databasePath, Size: maxDatabaseBytes - dump.remaining, SHA256: hex.EncodeToString(dbHash.Sum(nil))})
	report("FILES", 0, 0)
	// 2. 复制 CA 目录
	if cfg.CADir != "" {
		caFiles, err := copyDirIntoStage(cfg.CADir, filepath.Join(stageDir, "ca"), stageDir)
		if err != nil {
			return nil, err
		}
		manifestFiles = append(manifestFiles, caFiles...)
	}

	// 3. 复制 Secrets 目录
	if cfg.SecretDir != "" {
		secFiles, err := copyDirIntoStage(cfg.SecretDir, filepath.Join(stageDir, "secrets"), stageDir)
		if err != nil {
			return nil, err
		}
		manifestFiles = append(manifestFiles, secFiles...)
	}

	// 4. 复制 Artifacts 目录
	if cfg.ArtifactDir != "" {
		artFiles, err := copyDirIntoStage(cfg.ArtifactDir, filepath.Join(stageDir, "artifacts"), stageDir)
		if err != nil {
			return nil, err
		}
		manifestFiles = append(manifestFiles, artFiles...)
	}

	// 5. 生成 manifest.json
	encAlgo := EncryptNone
	if cfg.EncryptionEnabled {
		encAlgo = EncryptAES256GCM
	}
	compAlgo := CompressZstd
	if cfg.CompressionAlgo == CompressGzip {
		compAlgo = CompressGzip
	}

	manifest := Manifest{
		FormatVersion: FormatVersion,
		BackupID:      cfg.BackupID,
		CreatedAt:     time.Now().UTC().Format(time.RFC3339),
		BackupType:    ScopeCenterFull,
		ServerVersion: cfg.ServerVersion,
		DatabaseType:  "postgresql",
		Encryption: EncryptionInfo{
			Algorithm:  encAlgo,
			KeyVersion: cfg.EncryptionKeyVer,
		},
		Compression: CompressionInfo{
			Algorithm: compAlgo,
			Level:     cfg.CompressionLevel,
		},
		Files: manifestFiles,
	}

	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("序列化 Manifest 失败: %w", err)
	}
	if len(manifestBytes) > 2<<20 {
		return nil, fmt.Errorf("备份清单过大")
	}
	manifestPath := filepath.Join(stageDir, "manifest.json")
	if err := os.WriteFile(manifestPath, manifestBytes, 0o600); err != nil {
		return nil, fmt.Errorf("写入 Manifest 失败: %w", err)
	}

	// 6. 打包为 Tar 流并使用 Zstd 压缩
	total := int64(len(manifestBytes))
	for _, mf := range manifestFiles {
		total += mf.Size
	}
	packed := &meter{ctx: ctx, report: func(n int64) { report("PACKAGING", n, total) }}
	report("PACKAGING", 0, total)
	finalArtifactPath := filepath.Join(cfg.WorkDir, cfg.BackupID+".backup")
	outFile, err := os.OpenFile(finalArtifactPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, fmt.Errorf("创建备份产物文件失败: %w", err)
	}
	complete := false
	defer func() {
		if !complete {
			outFile.Close()
			os.Remove(finalArtifactPath)
		}
	}()
	hasher := sha256.New()
	buf := bufio.NewWriterSize(disk.NewWriter(outFile), 256<<10)
	target := &boundedWriter{io.MultiWriter(buf, hasher), maxStreamBytes}
	var stream io.Writer = target
	finish := func() error { return nil }
	if cfg.EncryptionEnabled {
		crypto := cfg.Crypto
		if crypto == nil {
			crypto = NewCryptoManager("")
		}
		stream, finish, err = crypto.encryptStream(target, cfg.EncryptionKeyVer)
		if err != nil {
			return nil, err
		}
	}
	zstdWriter, err := zstd.NewWriter(stream, zstd.WithEncoderConcurrency(1), zstd.WithEncoderLevel(zstd.SpeedDefault))
	if err != nil {
		return nil, fmt.Errorf("初始化 Zstd 压缩器失败: %w", err)
	}
	tarWriter := tar.NewWriter(zstdWriter)

	var expanded int64
	var fileCount int
	err = filepath.Walk(stageDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("备份只支持普通文件")
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		fileCount++
		if fileCount > MaxArchiveFiles {
			return fmt.Errorf("快照超过安全容量或文件数量上限")
		}
		rel, err := filepath.Rel(stageDir, path)
		if err != nil {
			return err
		}
		rel = strings.ReplaceAll(rel, "\\", "/")

		if err := checkSize(rel, info.Size(), &expanded); err != nil {
			return err
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = rel
		if err := tarWriter.WriteHeader(hdr); err != nil {
			return err
		}

		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(io.MultiWriter(tarWriter, packed), f)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("Tar 打包失败: %w", err)
	}

	if err := tarWriter.Close(); err != nil {
		return nil, err
	}
	if err := zstdWriter.Close(); err != nil {
		return nil, err
	}

	if err = finish(); err != nil {
		return nil, err
	}
	if err = buf.Flush(); err != nil {
		return nil, err
	}
	if err = outFile.Close(); err != nil {
		return nil, err
	}
	complete = true
	written := maxStreamBytes - target.remaining
	checksum := hex.EncodeToString(hasher.Sum(nil))

	return &SnapshotResult{
		BackupID:     cfg.BackupID,
		ArtifactPath: finalArtifactPath,
		ArtifactSize: written,
		FileCount:    len(manifestFiles) + 1, // 加上 manifest.json 本身
		Checksum:     checksum,
		Manifest:     manifest,
	}, nil
}

func copyDirIntoStage(srcDir, destDir, stageDir string) ([]ManifestFile, error) {
	if _, err := os.Stat(srcDir); os.IsNotExist(err) {
		return nil, nil
	}
	var res []ManifestFile
	var copied int64
	_ = os.MkdirAll(destDir, 0o750)

	err := filepath.Walk(srcDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		targetPath := filepath.Join(destDir, rel)

		if info.IsDir() {
			return os.MkdirAll(targetPath, 0o750)
		}

		if !info.Mode().IsRegular() || info.Size() > MaxArtifactBytes {
			return fmt.Errorf("不支持的备份文件或文件过大")
		}
		copied += info.Size()
		if copied > MaxExpandedBytes || len(res) >= MaxArchiveFiles {
			return fmt.Errorf("备份超过解压容量或数量上限")
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()

		out, err := os.OpenFile(targetPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode())
		if err != nil {
			return err
		}
		defer out.Close()

		hasher := sha256.New()
		mw := io.MultiWriter(out, hasher)
		if _, err := io.Copy(mw, io.LimitReader(in, MaxArtifactBytes+1)); err != nil {
			return err
		}

		stageRel, _ := filepath.Rel(stageDir, targetPath)
		res = append(res, ManifestFile{
			Path:   strings.ReplaceAll(stageRel, "\\", "/"),
			Size:   info.Size(),
			SHA256: hex.EncodeToString(hasher.Sum(nil)),
		})
		return nil
	})

	return res, err
}
