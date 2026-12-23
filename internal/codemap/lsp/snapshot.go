package lsp

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/kennyjsa/kluzo/internal/platform/exec"
	"github.com/kennyjsa/kluzo/internal/ports"
)

// git runs git in the repository and returns its standard output.
func (m *Mapper) git(ctx context.Context, args ...string) (exec.Output, error) {
	return exec.Run(ctx, exec.Spec{Bin: "git", Args: append([]string{"-C", m.cfg.Repo}, args...), Env: m.cfg.Env})
}

// resolve returns the full id of the commit, or ports.ErrNotFound.
func (m *Mapper) resolve(ctx context.Context, tip string) (string, error) {
	out, err := m.git(ctx, "rev-parse", "--verify", "--quiet", tip+"^{commit}")
	if err != nil {
		return "", err
	}
	if out.Status.Code != 0 {
		return "", fmt.Errorf("commit %s: %w", tip, ports.ErrNotFound)
	}
	return strings.TrimSpace(out.Stdout), nil
}

// extract writes the files of the commit under the snapshot directory and
// returns their paths.
func (m *Mapper) extract(ctx context.Context, tip string) ([]string, error) {
	p, err := exec.Start(exec.Spec{Bin: "git", Args: []string{"-C", m.cfg.Repo, "archive", "--format=tar", tip}, Env: m.cfg.Env})
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { p.Terminate(0) })
	defer stop()
	var files []string
	tr := tar.NewReader(p.Stdout())
	for {
		h, err := tr.Next()
		if err != nil {
			if !errors.Is(err, io.EOF) {
				_, _ = io.Copy(io.Discard, p.Stdout())
				p.Wait()
				return nil, err
			}
			break
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		if err := m.write(h.Name, tr); err != nil {
			_, _ = io.Copy(io.Discard, p.Stdout())
			p.Wait()
			return nil, err
		}
		files = append(files, h.Name)
	}
	if st := p.Wait(); st.Code != 0 {
		return nil, fmt.Errorf("git archive %s: exit %d: %s", tip, st.Code, p.Stderr())
	}
	return files, ctx.Err()
}

// changes brings the snapshot from one commit to another and returns the
// paths that were written and those that were removed.
func (m *Mapper) changes(ctx context.Context, from, to string) (written, removed []string, err error) {
	out, err := m.git(ctx, "diff", "--name-only", "-z", "--no-renames", from, to)
	if err != nil {
		return nil, nil, err
	}
	if out.Status.Code != 0 {
		return nil, nil, fmt.Errorf("git diff %s %s: exit %d: %s", from, to, out.Status.Code, out.Stderr)
	}
	for _, path := range strings.Split(out.Stdout, "\x00") {
		if path == "" {
			continue
		}
		blob, err := m.git(ctx, "cat-file", "blob", to+":"+path)
		if err != nil {
			return nil, nil, err
		}
		if blob.Status.Code != 0 { // not in the new commit
			if err := os.Remove(filepath.Join(m.cfg.Dir, path)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, nil, err
			}
			removed = append(removed, path)
			continue
		}
		if err := m.write(path, strings.NewReader(blob.Stdout)); err != nil {
			return nil, nil, err
		}
		written = append(written, path)
	}
	return written, removed, nil
}

func (m *Mapper) write(path string, r io.Reader) error {
	dst := filepath.Join(m.cfg.Dir, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
