package antigravity

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/ai-employee-platform/workstation/internal/platform"
)

const manifestBase = "https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests/"
const maxBinary = 512 << 20

type release struct{ Version, URL, SHA512 string }

func toolDir() string { return filepath.Join(platform.Detect().DataDir(), "tools", "antigravity") }
func executable() string {
	if runtime.GOOS == "windows" {
		return "agy.exe"
	}
	return "agy"
}
func managedCLI() string {
	dir := toolDir()
	data, err := os.ReadFile(filepath.Join(dir, "active"))
	if err != nil || len(data) != 128 {
		return ""
	}
	if _, err := hex.DecodeString(string(data)); err != nil {
		return ""
	}
	path := filepath.Join(dir, string(data), executable())
	if st, err := os.Lstat(path); err == nil && st.Mode().IsRegular() {
		return path
	}
	return ""
}
func ManagedInstalled() bool { return managedCLI() != "" }
func ManagedPath() string    { return managedCLI() }
func removeCLI() error {
	path := managedCLI()
	if path == "" {
		return errors.New("未找到 AEW 管理的 agy，保留自行安装的版本")
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	_ = os.Remove(filepath.Dir(path))
	return os.Remove(filepath.Join(toolDir(), "active"))
}

func downloadCLI(ctx context.Context, version string) error {
	client := &http.Client{Timeout: 8 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(addr string) (io.ReadCloser, error) {
		req, err := http.NewRequestWithContext(ctx, "GET", addr, nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != 200 {
			resp.Body.Close()
			return nil, fmt.Errorf("agy 下载失败 HTTP %d", resp.StatusCode)
		}
		return resp.Body, nil
	}
	return fetchCLI(version, get)
}

func fetchCLI(version string, get func(string) (io.ReadCloser, error)) error {
	manifest, err := get(manifestBase + runtime.GOOS + "_" + runtime.GOARCH + ".json")
	if err != nil {
		return err
	}
	defer manifest.Close()
	var r release
	if json.NewDecoder(io.LimitReader(manifest, 65536)).Decode(&r) != nil || r.Version == "" || len(r.SHA512) != 128 {
		return errors.New("agy 发布清单无效")
	}
	u, err := url.Parse(r.URL)
	if err != nil || u.Scheme != "https" || u.Host != "storage.googleapis.com" || u.User != nil || !strings.HasPrefix(u.Path, "/antigravity-public/antigravity-cli/") || strings.Contains(u.Path, "..") {
		return errors.New("agy 发布地址不受信任")
	}
	if version != "" && version != "latest" && version != r.Version {
		return errors.New("请求版本与官方当前发布版本不一致")
	}
	src, err := get(r.URL)
	if err != nil {
		return err
	}
	defer src.Close()
	dir := toolDir()
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(dir, ".download-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	payload := filepath.Join(stage, "payload")
	f, err := os.OpenFile(payload, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	h := sha512.New()
	n, err := io.Copy(io.MultiWriter(h, f), io.LimitReader(src, maxBinary+1))
	closed := f.Close()
	hash := hex.EncodeToString(h.Sum(nil))
	if err != nil || closed != nil || n == 0 || n > maxBinary || !strings.EqualFold(hash, r.SHA512) {
		return errors.New("agy 文件校验失败，未替换现有程序")
	}
	binary := filepath.Join(stage, executable())
	if runtime.GOOS == "windows" {
		err = os.Rename(payload, binary)
	} else {
		err = unpackCLI(payload, binary)
		if err == nil {
			err = os.Remove(payload)
		}
	}
	if err != nil {
		return err
	}
	if err = os.Chmod(binary, 0700); err != nil {
		return err
	}
	old := managedCLI()
	target := filepath.Join(dir, hash)
	if old != "" && filepath.Dir(old) == target {
		a, err := fileDigest(binary)
		if err != nil {
			return err
		}
		b, err := fileDigest(old)
		if err != nil || a != b {
			return errors.New("已安装的 agy 内容变化，请先核实并卸载")
		}
		return nil
	}
	if err = os.Rename(stage, target); err != nil {
		return err
	}
	if err = atomicWrite(filepath.Join(dir, "active"), []byte(hash)); err != nil {
		_ = os.Remove(filepath.Join(target, executable()))
		_ = os.Remove(target)
		return err
	}
	if old != "" {
		_ = os.Remove(old)
		_ = os.Remove(filepath.Dir(old))
	}
	return nil
}

func fileDigest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha512.New()
	_, err = io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), err
}
func unpackCLI(path, dest string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer z.Close()
	tr := tar.NewReader(io.LimitReader(z, maxBinary+1))
	for {
		head, err := tr.Next()
		if err != nil {
			return err
		}
		name := strings.TrimPrefix(head.Name, "./")
		if head.Typeflag != tar.TypeReg || (name != "antigravity" && name != "agy") {
			continue
		}
		if head.Size <= 0 || head.Size > maxBinary {
			return errors.New("无效的 agy 文件大小")
		}
		out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
		if err != nil {
			return err
		}
		_, err = io.CopyN(out, tr, head.Size)
		closed := out.Close()
		if err != nil {
			return err
		}
		return closed
	}
}
func atomicWrite(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".aew-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}
