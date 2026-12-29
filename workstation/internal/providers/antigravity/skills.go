package antigravity

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	aiev1 "github.com/ai-employee-platform/gen/go/aie/v1"
	"github.com/ai-employee-platform/workstation/internal/platform"
	"google.golang.org/protobuf/proto"
)

func skillPath(employee, name string) string {
	return filepath.Join(platform.Detect().DataDir(), "antigravity-skills", fmt.Sprintf("%x", sha256.Sum256([]byte(employee))), fmt.Sprintf("%x.pb", sha256.Sum256([]byte(name))))
}

// Manual sync prepares a private cache, never a globally executable skill.
// Each task must still be explicitly granted the skill by the control plane.
func StageSkills(employee string, packages []*aiev1.SkillPackage) error {
	if employee == "" {
		return errors.New("Antigravity 技能同步缺少员工")
	}
	for _, pkg := range packages {
		if pkg == nil || !mcpName.MatchString(pkg.CursorName) || pkg.SkillMd == "" {
			return errors.New("无效的 Antigravity 技能")
		}
		file := skillPath(employee, pkg.CursorName)
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			return err
		}
		data, err := proto.Marshal(pkg)
		if err != nil {
			return err
		}
		if err = atomicWrite(file, data); err != nil {
			return err
		}
	}
	return nil
}

func ScopedSkills(employee string, granted []*aiev1.SkillPackage) []*aiev1.SkillPackage {
	out := make([]*aiev1.SkillPackage, 0, len(granted))
	for _, pkg := range granted {
		if pkg == nil {
			continue
		}
		var cached aiev1.SkillPackage
		data, err := os.ReadFile(skillPath(employee, pkg.CursorName))
		if err == nil && proto.Unmarshal(data, &cached) == nil && proto.Equal(pkg, &cached) {
			out = append(out, &cached)
		} else {
			out = append(out, pkg)
		}
	}
	return out
}
