package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/gitops"
)

// contextDir is the directory of the workspace that holds the frozen context.
const contextDir = "context"

// freezeContext copies each item of context: of kluzo.yaml into the context
// directory of the workspace: a repository at its fixed commit, a folder as a
// copy. It returns what was copied, with the hash of each tree, for the
// journal. On failure nothing is left in the workspace directory.
func freezeContext(ctx context.Context, h Host, p *config.Project, pl Place) (frozen []contracts.ContextFrozen, err error) {
	items := p.Config.Context
	if len(items) == 0 {
		return nil, nil
	}
	root := filepath.Join(pl.Dir, contextDir)
	defer func() {
		if err != nil {
			_ = os.RemoveAll(root)
		}
	}()
	git := gitops.New(gitops.Config{ParentEnv: h.Env})
	for _, it := range items {
		dest := filepath.Join(root, it.Name)
		f := contracts.ContextFrozen{Name: it.Name, Kind: "repo", Source: it.Repo, Commit: it.Commit}
		if it.Repo != "" {
			err = git.ExportAt(ctx, it.Repo, it.Commit, dest)
		} else {
			f.Kind, f.Source = "folder", it.Path
			err = copyFolder(pl.Repo, it.Path, dest)
		}
		if err == nil {
			f.Hash, err = hashTree(dest)
		}
		if err != nil {
			return nil, fmt.Errorf("%w: context %q: %w", ErrInvalid, it.Name, err)
		}
		frozen = append(frozen, f)
	}
	return frozen, nil
}

// copyFolder copies the folder rel of the project at repo to dest. A link or
// anything but a directory and regular files is an error: a link could lead
// out of the project.
func copyFolder(repo, rel, dest string) error {
	src := filepath.Join(repo, filepath.FromSlash(rel))
	if info, err := os.Lstat(src); err != nil {
		return err
	} else if !info.IsDir() {
		return fmt.Errorf("%s is not a folder", rel)
	}
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		sub, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		out := filepath.Join(dest, sub)
		switch {
		case d.IsDir():
			return os.MkdirAll(out, 0o755)
		case !d.Type().IsRegular():
			return fmt.Errorf("%s: only folders and regular files can be copied", filepath.Join(rel, sub))
		}
		return copyFile(path, out)
	})
}

func copyFile(src, dst string) (err error) {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm()|0o600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	_, err = io.Copy(out, in)
	return err
}

// hashTree is the sha256 of a directory: the path, the kind and the content
// of every entry in lexical order, so the same tree always has the same hash.
func hashTree(dir string) (string, error) {
	sum := sha256.New()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == dir {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		switch {
		case d.IsDir():
			_, err = fmt.Fprintf(sum, "dir %s\n", rel)
		case d.Type()&fs.ModeSymlink != 0:
			var target string
			if target, err = os.Readlink(path); err == nil {
				_, err = fmt.Fprintf(sum, "link %s %s\n", rel, strings.ReplaceAll(target, "\n", " "))
			}
		default:
			var data []byte
			if data, err = os.ReadFile(path); err == nil {
				fh := sha256.Sum256(data)
				_, err = fmt.Fprintf(sum, "file %s %s\n", rel, hex.EncodeToString(fh[:]))
			}
		}
		return err
	})
	return hex.EncodeToString(sum.Sum(nil)), err
}
