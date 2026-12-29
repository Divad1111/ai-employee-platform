// Package main 是 Workstation 程序 aew 的入口。
// 同一二进制既可作为 CLI，也可作为 Daemon / 系统服务进程。
// 设计依据：设计文档 §40、§122–§123。
package main

import (
	"fmt"
	"os"

	"github.com/ai-employee-platform/workstation/internal/app"
	"github.com/ai-employee-platform/workstation/internal/providers/antigravity"
	"github.com/ai-employee-platform/workstation/internal/providers/codex"
)

// main 解析子命令并交给 app 层执行（若作为 Windows 服务启动则进入 SCM Dispatcher）。
func main() {
	if len(os.Args) == 4 && os.Args[1] == "internal-agy-approval" {
		antigravity.RunApproval(os.Args[2], os.Args[3])
		return
	}
	if len(os.Args) == 4 && os.Args[1] == "internal-agy-mcp" {
		if err := antigravity.RunBridge(os.Args[2], os.Args[3]); err != nil {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "internal-agy-worker" {
		if err := antigravity.RunWorker(os.Stdin); err != nil {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "internal-codex-relay" {
		if err := codex.RunRelay(os.Args[2]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	codex.RelayExecutable, _ = os.Executable()
	if handled, err := checkWindowsService(); handled {
		if err != nil {
			fmt.Fprintf(os.Stderr, "Windows 服务错误: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if err := app.Run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "aew 错误: %v\n", err)
		os.Exit(1)
	}
}
