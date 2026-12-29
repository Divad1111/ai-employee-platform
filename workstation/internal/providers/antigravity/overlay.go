package antigravity

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type change struct {
	Path     string
	Original []byte
	Hash     [32]byte
	Dir      bool
}
type overlay struct {
	root    *os.Root
	run     Execution
	Changes []change
}

func (o *overlay) claim() error {
	if err := o.write(".agents/.aew-running", nil, []byte(rand.Text()), 0600); err != nil {
		return fmt.Errorf("工作区已被占用或存在未清理的 AEW 配置：%w", err)
	}
	return nil
}
func (o *overlay) track(c change) error {
	o.Changes = append(o.Changes, c)
	if o.run.Key != "" {
		return o.run.put("overlay", o.Changes)
	}
	return nil
}
func (o *overlay) read(name string) ([]byte, error) {
	st, err := o.root.Lstat(name)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil || !st.Mode().IsRegular() || st.Size() > 4<<20 {
		return nil, fmt.Errorf("文件无效或过大 %s", name)
	}
	return o.root.ReadFile(name)
}
func (o *overlay) write(name string, prior, data []byte, mode os.FileMode) error {
	if len(data) > 4<<20 {
		return errors.New("工作区临时文件超过 4 MiB")
	}
	if prior == nil {
		if _, err := o.root.Lstat(name); !os.IsNotExist(err) {
			return fmt.Errorf("文件已存在 %s", name)
		}
	}
	c := change{Path: name, Original: prior, Hash: sha256.Sum256(data)}
	if err := o.track(c); err != nil {
		return err
	}
	if prior != nil {
		return o.replace(name, prior, data)
	}
	f, err := o.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	closed := f.Close()
	if err != nil {
		return err
	}
	return closed
}
func (o *overlay) replace(name string, before, after []byte) error {
	tmp := name + "." + rand.Text()
	st, err := o.root.Lstat(name)
	if err != nil || !st.Mode().IsRegular() {
		return errors.New("工作区配置已变化")
	}
	f, err := o.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer o.root.Remove(tmp)
	_, err = f.Write(after)
	if err == nil {
		err = f.Chmod(st.Mode().Perm())
	}
	closed := f.Close()
	if err != nil {
		return err
	}
	if closed != nil {
		return closed
	}
	current, err := o.read(name)
	if err != nil || !bytes.Equal(current, before) {
		return errors.New("工作区配置已变化，停止替换")
	}
	return o.root.Rename(tmp, name)
}
func (o *overlay) merge(file, key string, items map[string]any) error {
	raw, err := o.read(file)
	if err != nil {
		return err
	}
	doc := map[string]json.RawMessage{}
	if raw != nil && (json.Unmarshal(raw, &doc) != nil || doc == nil) {
		return fmt.Errorf("已有 %s 不是有效的 JSON 对象", file)
	}
	entries := doc
	if key != "" {
		entries = map[string]json.RawMessage{}
		if b, ok := doc[key]; ok && (json.Unmarshal(b, &entries) != nil || entries == nil) {
			return fmt.Errorf("%s 的 %s 无效", file, key)
		}
	}
	for k, v := range items {
		for name := range entries {
			if strings.EqualFold(name, k) {
				return fmt.Errorf("%s 已有同名配置 %s，未覆盖", file, k)
			}
		}
		data, err := json.Marshal(v)
		if err != nil {
			return err
		}
		entries[k] = data
	}
	if key != "" {
		doc[key], err = json.Marshal(entries)
		if err != nil {
			return err
		}
	}
	merged, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	return o.write(file, raw, merged, 0600)
}

func (o *overlay) mkdir(dir string, exclusive bool) error {
	st, err := o.root.Lstat(dir)
	if err == nil && !exclusive && st.IsDir() && st.Mode()&os.ModeSymlink == 0 {
		return nil
	}
	if !os.IsNotExist(err) {
		return fmt.Errorf("技能目录已存在或无效 %s", dir)
	}
	if err = o.track(change{Dir: true, Path: dir}); err != nil {
		return err
	}
	return o.root.Mkdir(dir, 0700)
}
func (o *overlay) skills() error {
	if len(o.run.Skills) == 0 {
		return nil
	}
	if err := o.mkdir(".agents/skills", false); err != nil {
		return err
	}
	for _, pkg := range o.run.Skills {
		if pkg == nil || !mcpName.MatchString(pkg.CursorName) || !filepath.IsLocal(pkg.CursorName) || strings.TrimSpace(pkg.SkillMd) == "" {
			return errors.New("技能名称或 SKILL.md 无效")
		}
		dir := filepath.Join(".agents", "skills", pkg.CursorName)
		if err := o.mkdir(dir, true); err != nil {
			return err
		}
		md := pkg.SkillMd
		if !strings.HasPrefix(strings.TrimSpace(md), "---") {
			md = "---\nname: " + pkg.CursorName + "\ndescription: AEW " + pkg.CursorName + "\n---\n" + md
		}
		if err := o.write(filepath.Join(dir, "SKILL.md"), nil, []byte(md), 0600); err != nil {
			return err
		}
		for _, f := range pkg.Files {
			if f == nil || !filepath.IsLocal(f.Path) || strings.ContainsAny(f.Path, "\\:") || filepath.ToSlash(filepath.Clean(f.Path)) != f.Path || f.Path == "." {
				return errors.New("技能附件路径无效")
			}
			if f.Sha256 != "" && !strings.EqualFold(fmt.Sprintf("%x", sha256.Sum256(f.Content)), f.Sha256) {
				return errors.New("技能附件校验失败")
			}
			if strings.EqualFold(f.Path, "SKILL.md") && string(f.Content) == pkg.SkillMd {
				continue
			}
			parts := strings.Split(f.Path, "/")
			parent := dir
			for _, part := range parts[:len(parts)-1] {
				parent = filepath.Join(parent, part)
				if err := o.mkdir(parent, false); err != nil {
					return err
				}
			}
			if err := o.write(filepath.Join(dir, f.Path), nil, f.Content, 0600|os.FileMode(f.Mode&0100)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (o *overlay) restore() error {
	var issues []error
	for i := len(o.Changes) - 1; i >= 0; i-- {
		c := o.Changes[i]
		if c.Dir {
			_ = o.root.Remove(c.Path)
			continue
		}
		data, err := o.read(c.Path)
		if err == nil && (data == nil && c.Original == nil || data != nil && bytes.Equal(data, c.Original) && c.Original != nil) {
			continue
		}
		if err != nil || data == nil || sha256.Sum256(data) != c.Hash {
			issues = append(issues, fmt.Errorf("文件已变化，请人工核实 %s", c.Path))
			continue
		}
		if c.Original == nil {
			err = o.root.Remove(c.Path)
		} else {
			err = o.replace(c.Path, data, c.Original)
		}
		if err != nil {
			issues = append(issues, err)
		}
	}
	if len(issues) == 0 && o.run.Key != "" {
		_ = os.Remove(o.run.path("overlay"))
	}
	return errors.Join(issues...)
}
