//go:build !windows

package artifactlocal

import (
	"os"
	"syscall"
)

func singleLink(f *os.File) bool {
	info, err := f.Stat()
	if err != nil {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Nlink == 1
}
