//go:build !windows

package codex

import (
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

func processStamp(pid int, killStamp string) (string, error) {
	p, err := os.FindProcess(pid)
	if err != nil {
		return "", err
	}
	defer p.Release()
	if err = p.Signal(syscall.Signal(0)); errors.Is(err, os.ErrProcessDone) || errors.Is(err, syscall.ESRCH) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var stamp string
	if runtime.GOOS == "linux" {
		b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		fields := strings.Fields(string(b[strings.LastIndexByte(string(b), ')')+1:]))
		if len(fields) < 20 || fields[0] == "Z" {
			return "", nil
		}
		stamp = fields[19]
	} else {
		b, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "lstart=").Output()
		if err != nil {
			return "", err
		}
		stamp = strings.TrimSpace(string(b))
	}
	if stamp != "" && stamp == killStamp {
		err = p.Kill()
	}
	return stamp, err
}
