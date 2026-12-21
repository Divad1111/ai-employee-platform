package codex

import (
	"errors"
	"fmt"
	"golang.org/x/sys/windows"
)

// Check creation time and terminate through the same handle to avoid PID reuse.
func processStamp(pid int, killStamp string) (string, error) {
	access := uint32(windows.PROCESS_QUERY_LIMITED_INFORMATION | windows.SYNCHRONIZE)
	if killStamp != "" {
		access |= windows.PROCESS_TERMINATE
	}
	h, err := windows.OpenProcess(access, false, uint32(pid))
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h)
	var created, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &created, &exit, &kernel, &user); err != nil {
		return "", err
	}
	if exit.LowDateTime != 0 || exit.HighDateTime != 0 {
		return "", nil
	}
	stamp := fmt.Sprint(created.Nanoseconds())
	if killStamp == stamp {
		if err := windows.TerminateProcess(h, 1); err != nil {
			return "", err
		}
		_, err = windows.WaitForSingleObject(h, 5000)
	}
	return stamp, err
}
