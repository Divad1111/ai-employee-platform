package antigravity

import (
	"crypto/sha256"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/ai-employee-platform/workstation/internal/platform"
)

var conversationIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,159}$`)

// The platform session ID includes the employee's session generation. A
// rotation of MCP credentials should not reset a conversation.
func (s *RealSession) restore(employee string) {
	paths := platform.Detect()
	station, _ := os.ReadFile(filepath.Join(paths.IdentityDir(), "workstation-id"))
	key := sha256.Sum256([]byte(string(station) + "\x00" + employee + "\x00" + s.sessionID + "\x00" + filepath.Clean(s.workspacePath) + "\x00" + s.model))
	s.cacheFile = filepath.Join(paths.DataDir(), "antigravity-sessions", fmt.Sprintf("%x.id", key))
	st, err := os.Lstat(s.cacheFile)
	if err != nil || !st.Mode().IsRegular() || st.Size() > 160 || time.Since(st.ModTime()) > 7*24*time.Hour {
		return
	}
	if id, err := os.ReadFile(s.cacheFile); err == nil && conversationIDPattern.Match(id) {
		s.conversationID = string(id)
	}
}

func (s *RealSession) remember(id string) {
	s.mu.Lock()
	s.conversationID = id
	s.mu.Unlock()
	if s.cacheFile == "" {
		return
	}
	if id == "" {
		if err := os.Remove(s.cacheFile); err != nil && !os.IsNotExist(err) {
			log.Print("antigravity: 无法清除过期会话 ID")
		}
		return
	}
	if err := s.saveID(id); err != nil {
		log.Print("antigravity: 会话 ID 缓存写入失败，重启后将使用平台上下文")
	}
}

func (s *RealSession) saveID(id string) error {
	dir := filepath.Dir(s.cacheFile)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".session-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(id)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), s.cacheFile)
}
