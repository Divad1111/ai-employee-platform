package backup

import (
	"fmt"
	"io"
)

const MaxArtifactBytes int64 = 128 << 20
const MaxExpandedBytes int64 = 512 << 20

// Large limits apply only to streamed inputs. Other files and legacy buffers
// retain their original limits.
const maxDatabaseBytes int64 = 64 << 30
const maxStreamBytes int64 = 32 << 30
const databasePath = "database/database.dump"

func checkSize(path string, size int64, other *int64) error {
	if path == databasePath {
		if size > maxDatabaseBytes {
			return fmt.Errorf("数据库转储超过 64 GiB 上限")
		}
		return nil
	}
	*other += size
	if size > MaxArtifactBytes || *other > MaxExpandedBytes {
		return fmt.Errorf("非数据库文件超过备份容量上限")
	}
	return nil
}

const MaxArchiveFiles = 10000

func readBounded(r io.Reader, max int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("备份超过安全大小限制 %d MiB", max>>20)
	}
	return b, nil
}

type boundedWriter struct {
	w         io.Writer
	remaining int64
}

func (w *boundedWriter) Write(b []byte) (int, error) {
	if int64(len(b)) > w.remaining {
		return 0, fmt.Errorf("备份超过安全大小限制")
	}
	n, err := w.w.Write(b)
	w.remaining -= int64(n)
	return n, err
}
