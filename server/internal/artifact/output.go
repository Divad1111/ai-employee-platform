package artifact

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ai-employee-platform/gen/joboutput"
	"github.com/ai-employee-platform/server/internal/idgen"
)

// Only file metadata lives in the regular artifact store. Never reuse archive blobs.
type outputStore struct {
	dir, base string
	days      int
	key       []byte
	mu        sync.Mutex
}

var outputFile = regexp.MustCompile(`^([0-9]{1,12})_ART-[a-f0-9]{16}$`)

func DeliveryName(name string) (string, error) {
	if !joboutput.ValidName(name) {
		return "", ErrInvalidName
	}
	return name, nil
}

func (s *Service) ConfigureOutputs(dir, base string, days int, protected ...string) error {
	if dir == "" || days < 0 || days > 3650 {
		return fmt.Errorf("交付目录或保留天数无效")
	}
	if base != "" {
		u, err := url.Parse(base)
		if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
			return fmt.Errorf("交付链接地址无效")
		}
	}
	if err := os.MkdirAll(dir, 0750); err != nil {
		return err
	}
	resolve := func(p string) (string, error) {
		abs, err := filepath.Abs(p)
		if err != nil {
			return "", err
		}
		if real, e := filepath.EvalSymlinks(abs); e == nil {
			return real, nil
		}
		return abs, nil
	}
	dir, err := resolve(dir)
	if err != nil {
		return err
	}
	for _, p := range append(protected, s.root) {
		if p == "" {
			continue
		}
		parent, err := resolve(p)
		if err != nil {
			return err
		}
		rel, e := filepath.Rel(parent, dir)
		if e == nil && filepath.IsLocal(rel) {
			return fmt.Errorf("交付目录不能位于备份源目录内")
		}
	}
	// Stable across restarts. A restored database alone cannot recreate share links.
	path := filepath.Join(dir, ".share-key")
	key, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		key = make([]byte, 32)
		if _, err = rand.Read(key); err != nil {
			return err
		}
		f, e := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			return e
		}
		_, err = f.Write(key)
		closeErr := f.Close()
		if closeErr != nil {
			return closeErr
		}
	}
	if err != nil {
		return err
	}
	if len(key) != 32 {
		return fmt.Errorf("交付链接密钥无效")
	}
	s.outputs = &outputStore{dir: dir, base: strings.TrimRight(base, "/"), days: days, key: key}
	return nil
}

func (a *Artifact) IsDelivery() bool { return strings.HasPrefix(a.Storage, "output:") }
func (s *Service) outputPath(a *Artifact) string {
	if s.outputs == nil || !a.IsDelivery() {
		return ""
	}
	file := strings.TrimPrefix(a.Storage, "output:")
	if !outputFile.MatchString(file) || !strings.HasSuffix(file, "_"+a.ID) {
		return ""
	}
	return filepath.Join(s.outputs.dir, file)
}

func (s *Service) Describe(a *Artifact) {
	if !a.IsDelivery() {
		return
	}
	a.Delivery = true
	a.Unavailable = true
	p := s.outputPath(a)
	if p == "" {
		return
	}
	exp, _, _ := strings.Cut(filepath.Base(p), "_")
	if exp != "0" {
		n, _ := strconv.ParseInt(exp, 10, 64)
		t := time.Unix(n, 0).UTC()
		a.ExpiresAt = &t
		if !time.Now().Before(t) {
			return
		}
	}
	st, err := os.Lstat(p)
	a.Unavailable = err != nil || !st.Mode().IsRegular() || st.Size() != a.SizeBytes
}

func (s *Service) putOutput(ctx context.Context, in PutInput, name string, data []byte, sum string) (*Artifact, bool, error) {
	o := s.outputs
	o.mu.Lock()
	defer o.mu.Unlock()
	list, err := s.store.ListByJob(ctx, in.JobID)
	if err != nil {
		return nil, false, err
	}
	var count int
	var size int64
	for _, old := range list {
		if !old.IsDelivery() {
			continue
		}
		if old.Name == name && old.SHA256 == sum && old.WorkstationID == in.WorkstationID {
			s.Describe(old)
			if old.Unavailable {
				return nil, false, ErrNotFound
			}
			return old, true, nil
		}
		count++
		size += old.SizeBytes
	}
	if count >= joboutput.MaxFiles || size+int64(len(data)) > joboutput.MaxTotal {
		return nil, false, ErrTooLarge
	}
	now := time.Now().UTC()
	exp := int64(0)
	if o.days != 0 {
		exp = now.AddDate(0, 0, o.days).Unix()
	}
	a := &Artifact{ID: idgen.New("ART"), JobID: in.JobID, Name: name, Type: "bin", SizeBytes: int64(len(data)), SHA256: sum, WorkstationID: in.WorkstationID, UploadedBy: in.UploadedBy, CreatedAt: now}
	a.Storage = fmt.Sprintf("output:%d_%s", exp, a.ID)
	p := s.outputPath(a)
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, false, err
	}
	_, err = f.Write(data)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = s.store.Save(ctx, a)
	}
	if err != nil {
		_ = os.Remove(p)
		return nil, false, err
	}
	s.Describe(a)
	return a, false, nil
}

func (s *Service) RemoveOutput(a *Artifact) error {
	p := s.outputPath(a)
	if p == "" {
		return ErrNotFound
	}
	return os.Remove(p)
}

func (s *Service) CleanOutputs(now time.Time) error {
	entries, err := os.ReadDir(s.outputs.dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		m := outputFile.FindStringSubmatch(e.Name())
		if m == nil || !e.Type().IsRegular() {
			continue
		}
		exp, _ := strconv.ParseInt(m[1], 10, 64)
		if exp > 0 && exp <= now.Unix() {
			if err := os.Remove(filepath.Join(s.outputs.dir, e.Name())); err != nil && !os.IsNotExist(err) {
				log.Printf("清理交付文件失败: %v", err)
			}
		}
	}
	return nil
}
func (s *Service) RunOutputCleanup(ctx context.Context) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		if err := s.CleanOutputs(time.Now()); err != nil {
			log.Printf("扫描交付目录失败: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Service) signature(a *Artifact, exp int64) string {
	mac := hmac.New(sha256.New, s.outputs.key)
	fmt.Fprintf(mac, "delivery-v1\n%s\n%s\n%d", a.ID, a.SHA256, exp)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Service) Share(a *Artifact, days int) (string, int64) {
	s.Describe(a)
	if !a.Delivery || a.Unavailable || s.outputs.base == "" || days < 1 || days > 90 {
		return "", 0
	}
	exp := time.Now().UTC().AddDate(0, 0, days).Unix()
	if a.ExpiresAt != nil {
		exp = min(exp, a.ExpiresAt.Unix())
	}
	return fmt.Sprintf("%s/delivery/%s#%d.%s", s.outputs.base, a.ID, exp, s.signature(a, exp)), exp
}
func (s *Service) DeliveryLinks(ctx context.Context, jobID string) string {
	list, err := s.ListByJob(ctx, jobID)
	if err != nil {
		return ""
	}
	var links []string
	for _, a := range list {
		if !a.IsDelivery() {
			continue
		}
		link, exp := s.Share(a, 30)
		if link == "" {
			links = append(links, a.Name+"（已失效或未配置访问地址）")
			continue
		}
		name := strings.ReplaceAll(a.Name, "_", "\\_")
		links = append(links, fmt.Sprintf("[%s](%s) · %s 到期", name, link, time.Unix(exp, 0).Local().Format("2006-01-02 15:04")))
	}
	if len(links) == 0 {
		return ""
	}
	return "**交付文件 · 点击预览或下载**\n" + strings.Join(links, "\n")
}

func (s *Service) ValidShare(a *Artifact, token string) bool {
	if s.outputs == nil || !a.IsDelivery() {
		return false
	}
	raw, sig, _ := strings.Cut(token, ".")
	exp, err := strconv.ParseInt(raw, 10, 64)
	return err == nil && exp > time.Now().Unix() && hmac.Equal([]byte(sig), []byte(s.signature(a, exp)))
}
