package supervisor

import (
	"errors"
	"io/fs"
	"path/filepath"

	"github.com/kennyjsa/kluzo/internal/prompt"
)

// externalContext lists the frozen copies of context: that the workspace
// holds, with the bytes of each. An item whose copy is not there (a workspace
// created before the item was added) is left out: the session only gets what
// was frozen.
func (s *Supervisor) externalContext() ([]prompt.ContextDir, error) {
	var out []prompt.ContextDir
	for _, it := range s.cfg.Project.Config.Context {
		dir := filepath.Join(s.layout().Context(), it.Name)
		size, err := treeBytes(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, prompt.ContextDir{Name: it.Name, Path: dir, Note: it.Note, Bytes: size})
	}
	return out, nil
}

// addDirs are the directories of the copies, for the harness to open read-only.
func addDirs(copies []prompt.ContextDir) []string {
	var dirs []string
	for _, c := range copies {
		dirs = append(dirs, c.Path)
	}
	return dirs
}

// treeBytes is the sum of the sizes of the regular files under dir.
func treeBytes(dir string) (int64, error) {
	var total int64
	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			info, err := d.Info()
			if err != nil {
				return err
			}
			total += info.Size()
		}
		return nil
	})
	return total, err
}
