package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unicode"

	"github.com/ai-employee-platform/workstation/internal/providers"
)

var (
	errNeedCLI = errors.New("需要 Antigravity CLI（agy），请在运行 aew 的用户下安装并登录，或配置 providers.antigravity.path 指向 agy.exe")
	errLogin   = errors.New("Antigravity 登录已过期或未授权，请在运行 aew 的用户下打开 agy 登录")
	errTimeout = errors.New("Antigravity CLI 响应超时，请检查网络或代理")
	errEmpty   = errors.New("agy models 没有返回可用模型，请检查账号权限和 CLI 版本")
	errVersion = errors.New("当前 agy 不支持所需命令或输出格式，请升级 Antigravity CLI")
	errModel   = errors.New("Antigravity 拒绝了指定模型，请刷新列表并确认账号有使用权限")
	errNetwork = errors.New("Antigravity 连接失败，请检查工作站网络与代理")
	errQuery   = errors.New("Antigravity 查询失败，请用运行 aew 的用户执行 agy models 检查")
	errQuota   = errors.New("Antigravity 配额不足或请求过于频繁，请稍后重试")
	modelID    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/+-]{0,159}$`)
	ansi       = regexp.MustCompile(`\x1b\[[0-9;?]*[a-zA-Z]`)
)

func validModelID(s string) bool { return modelID.MatchString(s) }

// ModelErrorMessage avoids forwarding terminal output and account details.
func ModelErrorMessage(err error) string {
	for _, known := range []error{errNeedCLI, errLogin, errTimeout, errEmpty, errVersion, errNetwork, errModel, errQuota} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	return errQuery.Error()
}

func isCLI(path string) bool {
	switch strings.ToLower(filepath.Base(path)) {
	case "agy", "agy.exe", "agy.cmd", "agy.bat":
		return true
	}
	return false
}

func lookupLegacy() string {
	for _, name := range []string{"antigravity", "language_server"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	return ""
}

func lookupCLI() string {
	if path := managedCLI(); path != "" {
		return path
	}
	home, _ := os.UserHomeDir()
	dirs := []string{filepath.Join(home, ".local", "bin"), filepath.Join(home, ".gemini", "bin"),
		filepath.Join(home, ".gemini", "antigravity-cli", "bin"), filepath.Join(home, ".antigravity", "bin")}
	names := []string{"agy"}
	if runtime.GOOS == "windows" {
		names = []string{"agy.exe", "agy.cmd", "agy.bat"}
		if local := os.Getenv("LOCALAPPDATA"); local != "" {
			dirs = append(dirs, filepath.Join(local, "agy", "bin"), filepath.Join(local, "antigravity", "bin"), filepath.Join(local, "Programs", "Antigravity CLI"))
		}
	} else {
		dirs = append(dirs, "/usr/local/bin", "/opt/homebrew/bin", "/usr/bin")
	}
	for _, name := range names {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
		for _, dir := range dirs {
			if !filepath.IsAbs(dir) {
				continue
			}
			if p, err := exec.LookPath(filepath.Join(dir, name)); err == nil {
				return p
			}
		}
	}
	return ""
}

func cliPath(configured string) string {
	if isCLI(configured) {
		return configured
	}
	return lookupCLI()
}

func (p *Provider) ListModels(ctx context.Context) ([]providers.Model, error) {
	if p.BinaryOverride == fakeAgentBinary {
		return nil, nil
	}
	cli := cliPath(p.BinaryOverride)
	if cli == "" {
		return nil, errNeedCLI
	}
	ctx, cancel := context.WithTimeout(ctx, 18*time.Second)
	defer cancel()
	raw, diag, err := runCommand(ctx, cli, []string{"models"}, "", nil, 1<<20)
	if err != nil {
		return nil, classifyError(ctx, err, diag+"\n"+string(raw), errQuery)
	}
	models := parseModels(string(raw))
	if len(models) == 0 {
		return nil, classifyError(ctx, nil, diag+"\n"+string(raw), errEmpty)
	}
	return models, nil
}

// Accept tabular CLI output and JSON envelopes. Do not infer IDs from prose,
// account information, warnings or display names with no usable model ID.
func parseModels(raw string) []providers.Model {
	raw = strings.TrimSpace(ansi.ReplaceAllString(raw, ""))
	seen := make(map[string]bool)
	var out []providers.Model
	add := func(id, label string) {
		id, label = strings.TrimSpace(id), strings.TrimSpace(label)
		if !validModelID(id) || seen[id] || len(out) >= 256 {
			return
		}
		seen[id] = true
		if label == "" || len(label) > 256 || strings.IndexFunc(label, unicode.IsControl) >= 0 {
			label = id
		}
		out = append(out, providers.Model{ID: id, Label: label})
	}
	if strings.HasPrefix(raw, "{") || strings.HasPrefix(raw, "[") && json.Valid([]byte(raw)) {
		var envelope struct{ Models []json.RawMessage }
		if strings.HasPrefix(raw, "[") {
			_ = json.Unmarshal([]byte(raw), &envelope.Models)
		} else if json.Unmarshal([]byte(raw), &envelope) != nil {
			return nil
		}
		for _, entry := range envelope.Models {
			var id string
			if json.Unmarshal(entry, &id) == nil {
				add(id, id)
				continue
			}
			var row struct {
				ID          string
				Name        string
				Label       string
				DisplayName string `json:"display_name"`
				Display     string `json:"displayName"`
			}
			if json.Unmarshal(entry, &row) == nil {
				label := row.DisplayName
				if label == "" {
					label = row.Display
				}
				if label == "" {
					label = row.Label
				}
				if label == "" {
					label = row.Name
				}
				add(row.ID, label)
			}
		}
		return out
	}
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimLeft(strings.TrimSpace(line), "•*| \t")
		line = strings.TrimSpace(strings.TrimPrefix(line, "- "))
		id, _, _ := strings.Cut(strings.ReplaceAll(line, "\t", " "), " ")
		if (id != "auto" && !strings.ContainsAny(id, "-_/")) || strings.HasSuffix(id, ":") || strings.Contains(id, "://") {
			continue
		}
		add(id, strings.Trim(strings.TrimPrefix(line, id), " \t|"))
	}
	return out
}

// Never include raw CLI diagnostics in the heartbeat, job log or UI.
func classifyError(ctx context.Context, err error, detail string, fallback error) error {
	detail = strings.ToLower(detail)
	has := func(words ...string) bool {
		for _, word := range words {
			if strings.Contains(detail, word) {
				return true
			}
		}
		return false
	}
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		return context.Canceled
	case errors.Is(ctx.Err(), context.DeadlineExceeded), has("timeout", "timed out", "deadline exceeded"):
		return errTimeout
	case errors.Is(err, os.ErrNotExist), errors.Is(err, exec.ErrNotFound):
		return errNeedCLI
	case has("untrusted workspace", "workspace is not trusted", "restricted mode"):
		return errors.New("Antigravity 工作区未受信任，请在工作站核实目录和配置")
	case has("permission denied", "permission required", "requires approval", "permission was denied"):
		return errors.New("Antigravity 拒绝了操作，请检查工作区和工具审批权限")
	case has("invalid model", "unknown model", "model not found", "not recognized as a known model"):
		return errModel
	case has("unauthenticated", "unauthorized", "login", "log in", "sign in", "not authenticated", "authentication", "401", "403", "oauth"):
		return errLogin
	case has("quota", "429", "resource_exhausted", "rate limit"):
		return errQuota
	case has("unknown flag", "unknown command", "not defined", "unrecognized option", "unexpected arguments"):
		return errVersion
	case has("network", "connection refused", "no such host", "proxyconnect", "dial tcp", "unavailable"):
		return errNetwork
	}
	return fallback
}
