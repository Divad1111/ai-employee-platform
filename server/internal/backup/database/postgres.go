package database

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// DatabaseBackupProvider 统一数据库备份与恢复接口
type DatabaseBackupProvider interface {
	Backup(ctx context.Context, output io.Writer) error
	Restore(ctx context.Context, input io.Reader) error
}

// PostgresProvider 纯 Go 实现的 PostgreSQL 备份与恢复引擎
// 零外部 CLI 依赖，适配容器及不同操作系统环境
type PostgresProvider struct {
	db *sql.DB
}

// NewPostgresProvider 初始化
func NewPostgresProvider(db *sql.DB) *PostgresProvider {
	return &PostgresProvider{db: db}
}

// TableDump 单表导出数据
type TableDump struct {
	Name        string   `json:"name"`
	Columns     []string `json:"columns"`
	ColumnTypes []string `json:"column_types,omitempty"`
	Rows        [][]any  `json:"rows"`
}

// DatabaseDump 全库导出结构
type DatabaseDump struct {
	FormatVersion int         `json:"format_version"`
	Tables        []TableDump `json:"tables"`
	Sequences     []SeqDump   `json:"sequences,omitempty"`
}

type SeqDump struct {
	Name      string `json:"name"`
	LastValue int64  `json:"last_value"`
}

// Restore 兼容旧版 JSON 快照。
func (p *PostgresProvider) Restore(ctx context.Context, input io.Reader) error {
	if p.db == nil {
		return fmt.Errorf("数据库连接不可用")
	}
	r := bufio.NewReaderSize(input, 256<<10)
	magic, err := r.Peek(len(copyMagic))
	if err != nil {
		return err
	}
	if string(magic) == copyMagic {
		r.Discard(len(copyMagic))
		return p.restoreCopy(ctx, r)
	}
	input = io.LimitReader(r, 128<<20)
	var dump DatabaseDump
	if err := json.NewDecoder(input).Decode(&dump); err != nil {
		return fmt.Errorf("解析数据库备份快照失败: %w", err)
	}

	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("开启恢复事务失败: %w", err)
	}
	defer tx.Rollback()

	// 禁用外键约束与触发器，允许按任意表序还原
	if _, err := tx.ExecContext(ctx, "SET LOCAL session_replication_role = 'replica';"); err != nil {
		return fmt.Errorf("设置 session_replication_role 失败: %w", err)
	}

	for _, td := range dump.Tables {
		// 跳过备份系统元数据表，防止还原旧快照时抹除当前正在执行的任务状态、容灾历史及恢复前刚创建的应急快照
		if td.Name == "backup_runs" || td.Name == "backup_run_destinations" || td.Name == "backup_restore_jobs" {
			continue
		}

		if _, err := tx.ExecContext(ctx, "DELETE FROM ONLY "+publicName(td.Name)); err != nil {
			return err
		}
		if len(td.Rows) == 0 {
			continue
		}

		// 构建批量插入语句
		colList := make([]string, len(td.Columns))
		for i, col := range td.Columns {
			colList[i] = fmt.Sprintf("%q", col)
		}
		colsStr := strings.Join(colList, ", ")

		colTypeMap := make(map[string]string)
		for i, c := range td.Columns {
			if i < len(td.ColumnTypes) {
				colTypeMap[c] = strings.ToUpper(td.ColumnTypes[i])
			}
		}

		// 分批插入（每次 500 行，避免超出参数限制）
		batchSize := 500
		for i := 0; i < len(td.Rows); i += batchSize {
			end := i + batchSize
			if end > len(td.Rows) {
				end = len(td.Rows)
			}
			batch := td.Rows[i:end]

			var valPlaceholders []string
			var args []any
			argIdx := 1
			for _, r := range batch {
				var phs []string
				for colIdx, val := range r {
					phs = append(phs, fmt.Sprintf("$%d", argIdx))

					colName := ""
					if colIdx < len(td.Columns) {
						colName = td.Columns[colIdx]
					}
					cType := colTypeMap[colName]

					// 专门处理 BYTEA 二进制列（包括通过类型声明识别或旧快照 fallback 识别）
					if val != nil && (cType == "BYTEA" || (td.Name == "skill_package_files" && colName == "content")) {
						if str, ok := val.(string); ok {
							if strings.HasPrefix(str, "\\x") {
								if b, err := hex.DecodeString(str[2:]); err == nil {
									args = append(args, b)
									argIdx++
									continue
								}
							}
							args = append(args, []byte(str))
							argIdx++
							continue
						}
					}

					args = append(args, val)
					argIdx++
				}
				valPlaceholders = append(valPlaceholders, fmt.Sprintf("(%s)", strings.Join(phs, ", ")))
			}

			stmt := fmt.Sprintf(`INSERT INTO %q (%s) VALUES %s;`, td.Name, colsStr, strings.Join(valPlaceholders, ", "))
			if _, err := tx.ExecContext(ctx, stmt, args...); err != nil {
				return fmt.Errorf("还原表 %s 数据失败: %w", td.Name, err)
			}
		}
	}

	// 还原序列当前值
	for _, seq := range dump.Sequences {
		if _, err := tx.ExecContext(ctx, "SELECT setval($1::regclass,$2,true)", publicName(seq.Name), seq.LastValue); err != nil {
			return err
		}
	}

	return tx.Commit()
}
