package artifactlocal

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ai-employee-platform/gen/joboutput"
)

func OutputPrompt(jobID string) string {
	return "\n\n【文件交付】本轮生成且需要交给用户的报告、Markdown、图片或其他成品，请将最终副本放到当前工作区的 .aie-outputs/" + jobID + "/ 直属目录（需要时创建）。不要放入源码目录、原始输入、凭据、内部日志或临时文件。仅支持普通文件，不要创建链接。最多 10 个，单个不超过 32 MiB，合计不超过 64 MiB。文件名以字母、汉字或数字开头，可含空格、点、短横线、下划线、加号和圆括号。系统会自动上传并在飞书生成限时链接，回复中只写文件名，不要输出本机路径。无需交付文件时不要创建目录。"
}

// Collect only explicit task outputs. Never interpret paths supplied in a model reply as read requests.
func (u *Uploader) Deliver(ctx context.Context, workspace, jobID, reply string) string {
	if u == nil || workspace == "" || !filepath.IsLocal(jobID) || filepath.Base(jobID) != jobID || jobID == "." {
		return reply
	}
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return reply + "\n\n无法检查工作区交付目录。"
	}
	defer root.Close()
	rel := filepath.Join(".aie-outputs", jobID)
	for _, part := range []string{".aie-outputs", rel} {
		st, e := root.Lstat(part)
		if os.IsNotExist(e) {
			return reply
		}
		if e != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return reply + "\n\n交付目录无效，未上传。"
		}
	}
	dir, err := root.OpenRoot(rel)
	if err != nil {
		return reply + "\n\n打开交付目录失败。"
	}
	defer dir.Close()
	f, err := dir.Open(".")
	if err != nil {
		return reply + "\n\n打开交付目录失败。"
	}
	entries, err := f.ReadDir(joboutput.MaxFiles + 1)
	f.Close()
	if err != nil && err != io.EOF {
		return reply + "\n\n读取交付目录失败。"
	}
	if len(entries) > joboutput.MaxFiles {
		return reply + "\n\n交付文件超过 10 个，未上传。"
	}
	ctx, cancel := context.WithTimeout(ctx, 75*time.Second)
	defer cancel()
	var total int64
	var skipped, pending int
	for _, entry := range entries {
		name := entry.Name()
		if !joboutput.ValidName(name) || !entry.Type().IsRegular() || sensitive(name) {
			skipped++
			continue
		}
		data, e := readOutput(dir, name, min(joboutput.MaxBytes, joboutput.MaxTotal-total))
		if e != nil {
			skipped++
			continue
		}
		total += int64(len(data))
		for _, path := range []string{filepath.Join(workspace, rel, name), filepath.Join(rel, name)} {
			for _, p := range []string{path, filepath.ToSlash(path)} {
				reply = strings.ReplaceAll(reply, "]("+p+")", "]")
				reply = strings.ReplaceAll(reply, p, name)
			}
		}
		if _, err := u.stageAndUpload(ctx, jobID, name, joboutput.Type, data); err != nil {
			pending++
		}
	}
	if skipped > 0 {
		reply += fmt.Sprintf("\n\n有 %d 个交付项因名称、类型、大小或读取限制未上传。", skipped)
	}
	if pending > 0 {
		reply += fmt.Sprintf("\n\n有 %d 个交付文件暂未上传成功，请稍后在制品中心查看。", pending)
	}
	return reply
}

func sensitive(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".key", ".pem", ".env", ".p12", ".pfx", ".kdbx", ".jks", ".ppk":
		return true
	}
	return strings.HasPrefix(strings.ToLower(name), "id_rsa")
}
func readOutput(dir *os.Root, name string, limit int64) ([]byte, error) {
	st, err := dir.Lstat(name)
	if err != nil || !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > limit {
		return nil, os.ErrInvalid
	}
	file, err := dir.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !os.SameFile(info, st) || !singleLink(file) {
		return nil, os.ErrInvalid
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if int64(len(data)) != st.Size() {
		return nil, os.ErrInvalid
	}
	return data, err
}
