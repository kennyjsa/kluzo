package gitops

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kennyjsa/kluzo/internal/contracts"
)

// ExportAt writes the tree of commit of the repository at url into dest, with
// no .git: a frozen copy. The commit is fetched by its full id into a scratch
// repository, so nothing of the project's repository is read or changed, and
// no credential is sent (a private repository is not reachable from here).
// A commit the repository does not have is an error.
func (g *Git) ExportAt(ctx context.Context, url, commit, dest string) error {
	if !contracts.IsFullCommitID(commit) {
		return fmt.Errorf("%q is not a full commit id", commit)
	}
	root, err := os.MkdirTemp("", "kluzo-export-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(root) }()
	sc := &scratch{root: root, gitDir: filepath.Join(root, "git")}
	sc.objects = filepath.Join(sc.gitDir, "objects")
	if _, err := g.run(ctx, root, "init", "--quiet", "--bare", sc.gitDir); err != nil {
		return err
	}
	const ref = "refs/kluzo/context"
	if _, err := g.remoteIn(ctx, sc, Remote{}, "fetch", "--no-tags", "--no-write-fetch-head", "--end-of-options", url, "+"+commit+":"+ref); err != nil {
		return fmt.Errorf("fetch %s at %s: %w", url, commit, err)
	}
	got, err := g.run(ctx, root, gitDir(sc.gitDir, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")...)
	if err != nil {
		return err
	}
	if strings.TrimSpace(got) != commit {
		return fmt.Errorf("%s: fetched %s, not the commit %s", url, strings.TrimSpace(got), commit)
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	_, err = g.run(ctx, root, "--git-dir", sc.gitDir, "--work-tree", dest, "checkout", "--force", commit, "--", ".")
	return err
}
