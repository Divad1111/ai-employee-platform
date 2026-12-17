package database

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/klauspost/compress/zstd"
)

// AIEPG02: zstd-compressed bounded JSON catalog and framed PostgreSQL text COPY
// per table. COPY escapes newlines inside fields, including JSON and bytea.
const copyMagic = "AIEPG02\n"
const blockSize = 256 << 10
const catalogLimit = 8 << 20
const maxCopyBytes int64 = 128 << 30

// Compress before staging so a large, highly compressible JSONB table does
// not fill the host page cache or require its full text size on disk.
type copyLimit struct {
	w    io.Writer
	left int64
}

func (l *copyLimit) Write(p []byte) (int, error) {
	if int64(len(p)) > l.left {
		return 0, fmt.Errorf("数据库原始导出超过 128 GiB 上限")
	}
	n, err := l.w.Write(p)
	l.left -= int64(n)
	return n, err
}

type copyTable struct {
	Name    string
	Columns []string
	Rows    int64
}

type sequence struct {
	Name   string
	Value  int64
	Called bool
}

type catalog struct {
	Tables    []copyTable
	Sequences []sequence
}

func publicName(name string) string { return pgx.Identifier{"public", name}.Sanitize() }
func (t copyTable) sql() string {
	cols := make([]string, len(t.Columns))
	for i, name := range t.Columns {
		cols[i] = pgx.Identifier{name}.Sanitize()
	}
	return publicName(t.Name) + " (" + strings.Join(cols, ",") + ")"
}

func (p *PostgresProvider) withTx(ctx context.Context, opts pgx.TxOptions, fn func(pgx.Tx) error) error {
	if p.db == nil {
		return fmt.Errorf("数据库连接不可用")
	}
	conn, err := p.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return conn.Raw(func(raw any) error {
		c, ok := raw.(*stdlib.Conn)
		if !ok {
			return fmt.Errorf("数据库快照需要 pgx 驱动")
		}
		tx, err := c.Conn().BeginTx(ctx, opts)
		if err != nil {
			return err
		}
		defer tx.Rollback(context.Background())
		if err = fn(tx); err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
}

func readCatalog(ctx context.Context, tx pgx.Tx) (catalog, error) {
	var c catalog
	rows, err := tx.Query(ctx, `SELECT t.relname,array_agg(a.attname::text ORDER BY a.attnum),
 greatest(t.reltuples::bigint,1)
 FROM pg_class t JOIN pg_attribute a ON a.attrelid=t.oid
 WHERE t.relnamespace='public'::regnamespace AND t.relkind='r'
 AND a.attnum>0 AND NOT a.attisdropped AND a.attgenerated=''
 AND t.relname NOT IN ('backup_runs','backup_run_destinations','backup_restore_jobs')
 GROUP BY t.oid ORDER BY t.relname`)
	if err != nil {
		return c, err
	}
	c.Tables, err = pgx.CollectRows(rows, pgx.RowToStructByPos[copyTable])
	if err != nil {
		return c, err
	}
	rows, err = tx.Query(ctx, "SELECT relname FROM pg_class WHERE relnamespace='public'::regnamespace AND relkind='S' ORDER BY relname")
	if err != nil {
		return c, err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return c, err
	}
	for _, name := range names {
		s := sequence{Name: name}
		if err = tx.QueryRow(ctx, "SELECT last_value,is_called FROM "+publicName(name)).Scan(&s.Value, &s.Called); err != nil {
			return c, err
		}
		c.Sequences = append(c.Sequences, s)
	}
	return c, nil
}

func (p *PostgresProvider) Backup(ctx context.Context, output io.Writer) error {
	return p.BackupWithProgress(ctx, output, nil)
}

func (p *PostgresProvider) BackupWithProgress(ctx context.Context, output io.Writer, progress func(int64, int64)) error {
	return p.withTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		c, err := readCatalog(ctx, tx)
		if err != nil {
			return err
		}
		data, err := json.Marshal(c)
		if err != nil {
			return err
		}
		if len(data) > catalogLimit {
			return fmt.Errorf("备份表结构超过大小限制")
		}
		if _, err = io.WriteString(output, copyMagic); err != nil {
			return err
		}
		encoder, err := zstd.NewWriter(output, zstd.WithEncoderConcurrency(1), zstd.WithEncoderLevel(zstd.SpeedFastest))
		if err != nil {
			return err
		}
		output = &copyLimit{encoder, maxCopyBytes}
		if err = writeFrame(output, data); err != nil {
			return err
		}
		var total, done int64
		for _, t := range c.Tables {
			total += t.Rows
		}
		if progress != nil {
			progress(0, total)
		}
		for _, t := range c.Tables {
			var rows int64
			writer := bufio.NewWriterSize(frameWriter{output, func(n int64) {
				rows += n
				if progress != nil {
					progress(done+min(rows, t.Rows), total)
				}
			}}, blockSize)
			if _, err = tx.Conn().PgConn().CopyTo(ctx, writer, "COPY "+t.sql()+" TO STDOUT"); err != nil {
				return fmt.Errorf("导出表 %s 失败: %w", t.Name, err)
			}
			if err = writer.Flush(); err != nil {
				return err
			}
			if err = writeFrame(output, nil); err != nil {
				return err
			}
			done += t.Rows
		}
		return encoder.Close()
	})
}

func writeFrame(w io.Writer, b []byte) error {
	if err := binary.Write(w, binary.BigEndian, uint32(len(b))); err != nil {
		return err
	}
	if len(b) == 0 {
		return nil
	}
	_, err := w.Write(b)
	return err
}

type frameWriter struct {
	w     io.Writer
	count func(int64)
}

func (w frameWriter) Write(b []byte) (int, error) {
	n := 0
	for len(b) > 0 {
		part := b[:min(len(b), blockSize)]
		if err := writeFrame(w.w, part); err != nil {
			return n, err
		}
		w.count(int64(bytes.Count(part, []byte{'\n'})))
		n += len(part)
		b = b[len(part):]
	}
	return n, nil
}

type tableReader struct {
	r         io.Reader
	remaining uint32
	done      bool
}

func (r *tableReader) Read(b []byte) (int, error) {
	if r.done {
		return 0, io.EOF
	}
	if r.remaining == 0 {
		if err := binary.Read(r.r, binary.BigEndian, &r.remaining); err != nil {
			return 0, io.ErrUnexpectedEOF
		}
		if r.remaining > blockSize {
			return 0, fmt.Errorf("数据库备份数据块过大")
		}
		if r.remaining == 0 {
			r.done = true
			return 0, io.EOF
		}
	}
	n, err := io.ReadFull(r.r, b[:min(len(b), int(r.remaining))])
	r.remaining -= uint32(n)
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

func (p *PostgresProvider) restoreCopy(ctx context.Context, r *bufio.Reader) error {
	decoder, err := zstd.NewReader(r, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(64<<20), zstd.WithDecoderMaxWindow(32<<20))
	if err != nil {
		return err
	}
	defer decoder.Close()
	input := &io.LimitedReader{R: decoder, N: maxCopyBytes + 1}
	r = bufio.NewReaderSize(input, blockSize)
	var size uint32
	if err := binary.Read(r, binary.BigEndian, &size); err != nil {
		return err
	}
	if size > catalogLimit {
		return fmt.Errorf("数据库备份目录过大")
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(r, data); err != nil {
		return err
	}
	var c catalog
	if err := json.Unmarshal(data, &c); err != nil {
		return err
	}
	if len(c.Tables) == 0 {
		return fmt.Errorf("备份缺少数据表")
	}
	return p.withTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL session_replication_role='replica'"); err != nil {
			return err
		}
		seen := map[string]bool{"backup_runs": true, "backup_run_destinations": true, "backup_restore_jobs": true}
		for _, t := range c.Tables {
			if seen[t.Name] || strings.ContainsRune(t.Name, 0) || len(t.Columns) == 0 {
				return fmt.Errorf("数据库备份表无效")
			}
			seen[t.Name] = true
			// Never cascade into live backup/restore history via destination foreign keys.
			if _, err := tx.Exec(ctx, "DELETE FROM ONLY "+publicName(t.Name)); err != nil {
				return err
			}
			stream := &tableReader{r: r}
			if _, err := tx.Conn().PgConn().CopyFrom(ctx, stream, "COPY "+t.sql()+" FROM STDIN"); err != nil {
				return fmt.Errorf("恢复表 %s 失败: %w", t.Name, err)
			}
			if !stream.done {
				return io.ErrUnexpectedEOF
			}
		}
		if _, err := r.ReadByte(); err != io.EOF || input.N == 0 {
			return fmt.Errorf("数据库快照尾部无效")
		}
		for _, s := range c.Sequences {
			if _, err := tx.Exec(ctx, "SELECT setval($1::regclass,$2,$3)", publicName(s.Name), s.Value, s.Called); err != nil {
				return err
			}
		}
		return nil
	})
}
