package supervisor

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/platform/docker"
	"github.com/kennyjsa/kluzo/internal/platform/paths"
	"github.com/kennyjsa/kluzo/internal/platform/sessionenv"
	"github.com/kennyjsa/kluzo/internal/store"
)

// The cleanup by lifecycle (ADR 0025), as effects of the outbox: it removes
// only what Kluzo can prove it created, and every step may run again.

// defaultBuildCache is retention.docker_build_cache when it is not set.
const defaultBuildCache = "10GB"

// defaultLogDays is retention.logs when it is not set.
const defaultLogDays = 90

// cleanLogs applies retention.logs to the logs of sessions and of gates, and
// logs a failure: a log that cannot be cleaned never fails the run.
func (s *Supervisor) cleanLogs() {
	l := s.layout()
	err := pruneLogs(s.cfg.Project.Config.Retention.Logs, s.d.Clock.Now(), l.SessionLogs(), l.GateLogs())
	if err != nil {
		s.d.Log.Warn("the cleanup of the logs failed", "workspace", s.cfg.Workspace, "err", err)
	}
}

// pruneLogs applies retention.logs (days, like 90d; empty is 90d, 0d turns it
// off) to the files of dirs: one older than half the term is compressed to
// .gz, one older than the term, compressed or not, is removed. It looks at
// the modification time only, and never leaves its dirs.
func pruneLogs(retention string, now time.Time, dirs ...string) error {
	days := defaultLogDays
	if retention != "" {
		n, err := strconv.Atoi(strings.TrimSuffix(retention, "d"))
		if err != nil {
			return fmt.Errorf("retention.logs %q is not a duration in days", retention)
		}
		days = n
	}
	if days == 0 {
		return nil
	}
	term := time.Duration(days) * 24 * time.Hour
	var errs []error
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			if !os.IsNotExist(err) {
				errs = append(errs, err)
			}
			continue
		}
		for _, e := range entries {
			if !e.Type().IsRegular() {
				continue
			}
			if err := pruneLog(filepath.Join(dir, e.Name()), now, term); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// pruneLog removes or compresses one log by its age.
func pruneLog(path string, now time.Time, term time.Duration) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	age := now.Sub(info.ModTime())
	switch {
	case age > term:
		return os.Remove(path)
	case age > term/2 && filepath.Ext(path) != ".gz":
		return compressLog(path, info.ModTime())
	}
	return nil
}

// compressLog replaces a file with its .gz, which keeps the modification time
// so the file still ages toward the removal.
func compressLog(path string, mod time.Time) (err error) {
	in, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	tmp := path + ".gz.tmp"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	zw := gzip.NewWriter(out)
	_, err = io.Copy(zw, in)
	if cerr := zw.Close(); err == nil {
		err = cerr
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chtimes(tmp, mod, mod)
	}
	if err == nil {
		err = os.Rename(tmp, path+".gz")
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Remove(path)
}

// gatesCheckout is the clean checkout the gates of a node run in.
func (s *Supervisor) gatesCheckout(n store.NodeRow) string {
	return s.layout().GatesCheckout(n.IssueRef)
}

// removeCheckouts removes the local git state of a node: its worktree, its
// local branch and the checkout of its gates.
func (s *Supervisor) removeCheckouts(ctx context.Context, n store.NodeRow) error {
	if err := s.d.Git.RemoveWorktree(ctx, s.cfg.Repo, s.worktree(n), s.branch(n)); err != nil {
		return err
	}
	return s.d.Git.RemoveCheckout(ctx, s.cfg.Repo, s.gatesCheckout(n))
}

// cleanupNode removes what an integrated or cancelled node leaves: its
// worktree and local branch, the checkout of its gates, its compose project
// (by name, or by a working directory in those checkouts) with volumes and
// local images, and the images built under its project name. The branch of an
// integrated node is deleted on the remote too (its work is in the
// milestone); a cancelled node keeps it, the only copy of its work. Logs and
// journal stay.
func (s *Supervisor) cleanupNode(ctx context.Context, p effectPayload) error {
	n, err := s.node(ctx, p.Node)
	if err != nil {
		return err
	}
	if err := s.removeCheckouts(ctx, n); err != nil {
		return err
	}
	if n.State == core.NodeIntegrated {
		if _, err := s.deleteRemoteBranches(ctx, s.branch(n)); err != nil {
			return err
		}
	}
	dirs := []string{s.worktree(n), s.gatesCheckout(n)}
	project := sessionenv.ComposeProject(s.cfg.Workspace, n.IssueRef)
	return s.docker(ctx, func(d *docker.Docker) error {
		if err := s.downProjects(ctx, d, []string{project}, dirs); err != nil {
			return err
		}
		return d.RemoveImages(ctx, docker.LabelProject+"="+project)
	})
}

// cleanupWorkspace runs cleanup.workspace f: when the workspace is merged or
// cancelled it removes every worktree and node branch, the checkouts of the
// gates, the synthetic HOMEs and the build caches of the workspace, its
// compose projects and images, the dangling images and the Docker build cache
// above retention.docker_build_cache. A merged workspace deletes the node
// branches left on the remote and the milestone branch, which the merge on
// main made redundant (the local one stays); a cancelled one keeps them all and lists them in a
// notify effect, queued in the transaction that completes f, so a crash never
// sends it twice. It also applies retention.logs to the logs of sessions and gates. state.db and the download caches of the project
// stay.
func (s *Supervisor) cleanupWorkspace(ctx context.Context, f store.Effect) error {
	snap, err := s.d.DB.Snapshot(ctx)
	if err != nil {
		return err
	}
	var names []string
	for _, n := range snap.Nodes {
		if err := s.removeCheckouts(ctx, n); err != nil {
			return err
		}
		names = append(names, sessionenv.ComposeProject(s.cfg.Workspace, n.IssueRef))
	}
	s.cleanLogs()
	l := s.layout()
	for _, d := range append([]string{l.Worktrees(), l.Gates()}, l.Leftovers()...) {
		if err := os.RemoveAll(d); err != nil {
			return err
		}
	}
	if err := s.dockerWorkspace(ctx, names); err != nil {
		return err
	}
	var kept, deleted []string
	merged := snap.Workspace.State == core.WorkspaceMerged
	switch snap.Workspace.State {
	case core.WorkspaceMerged:
		deleted, err = s.deleteRemoteBranches(ctx, append(s.branches(snap.Nodes), s.cfg.Branch)...)
	case core.WorkspaceCancelled:
		kept, err = s.keptBranches(ctx, snap.Nodes)
	}
	if err != nil {
		return err
	}
	now := s.d.Clock.Now()
	var notify []store.EffectSpec
	if len(kept) > 0 {
		h := store.Header{TS: now}
		if notify, err = s.effectSpecs(h, "", "", []core.Effect{{Kind: core.EffectNotify, Key: "kept",
			Title: "Milestone " + s.cfg.Milestone + " cancelled: node branches kept",
			Body:  "These branches stay on the remote, with the work of the cancelled nodes: " + strings.Join(kept, ", ") + ". Delete them when you no longer need them."}}); err != nil {
			return err
		}
	}
	var closed *store.Event
	if merged {
		h, err := s.header()
		if err != nil {
			return err
		}
		body, _ := json.Marshal(contracts.BranchesDeleted{Branches: append([]string{}, deleted...)}) // plain data
		closed = &store.Event{Header: h, Kind: contracts.EventBranchesDeleted, Payload: body}
	}
	return s.d.DB.Tx(ctx, func(t *store.Tx) error {
		if closed != nil {
			if _, err := t.Append(*closed); err != nil {
				return err
			}
		}
		if err := t.FollowEffect(f.ID, now, notify...); err != nil {
			return err
		}
		return completed(f)(t, now)
	})
}

// keptBranches are the node branches a cancelled workspace leaves on the
// remote: they hold the only copy of the work.
func (s *Supervisor) keptBranches(ctx context.Context, nodes []store.NodeRow) ([]string, error) {
	r, err := s.remote(ctx)
	if err != nil {
		return nil, err
	}
	return s.d.Git.RemoteBranches(ctx, r, s.branches(nodes)...)
}

// branches are the branch names of the nodes.
func (s *Supervisor) branches(nodes []store.NodeRow) []string {
	out := make([]string, len(nodes))
	for i, n := range nodes {
		out[i] = s.branch(n)
	}
	return out
}

// deleteRemoteBranches deletes the branches on the remote, with the
// credentials of the bot, and returns the ones it deleted; a branch already
// absent counts as deleted.
func (s *Supervisor) deleteRemoteBranches(ctx context.Context, branches ...string) ([]string, error) {
	r, err := s.remote(ctx)
	if err != nil {
		return nil, err
	}
	return s.d.Git.DeleteRemoteBranches(ctx, s.cfg.Repo, r, branches...)
}

// dockerWorkspace removes the Docker resources of the workspace: its compose
// projects, the images of every project kluzo-<workspace>-*, the dangling
// images and the build cache above retention.docker_build_cache.
func (s *Supervisor) dockerWorkspace(ctx context.Context, names []string) error {
	return s.docker(ctx, func(d *docker.Docker) error {
		if err := s.downProjects(ctx, d, names, []string{s.cfg.Dir}); err != nil {
			return err
		}
		if err := s.removeImages(ctx, d); err != nil {
			return err
		}
		if err := d.PruneDangling(ctx); err != nil {
			return err
		}
		limit := s.cfg.Project.Config.Retention.DockerBuildCache
		switch limit {
		case "off":
			return nil
		case "":
			limit = defaultBuildCache
		}
		return d.PruneBuildCache(ctx, limit)
	})
}

// removeImages removes the images of every compose project of the workspace,
// kluzo-<workspace>-<issue>: the label compose writes is their proof of
// authorship (docs/contracts/data-model.md, cleanup rules).
func (s *Supervisor) removeImages(ctx context.Context, d *docker.Docker) error {
	images, err := d.Images(ctx)
	if err != nil {
		return err
	}
	var ids []string
	for _, im := range images {
		if ws, _, ok := sessionenv.ParseComposeProject(im.Project); ok && ws == strings.ToLower(s.cfg.Workspace) {
			ids = append(ids, im.ID)
		}
	}
	return d.RemoveImageIDs(ctx, ids...)
}

// downProjects removes the compose projects named, and those whose working
// directory is inside one of dirs (a project may name itself, ADR 0025).
func (s *Supervisor) downProjects(ctx context.Context, d *docker.Docker, names, dirs []string) error {
	projects, err := d.Projects(ctx)
	if err != nil {
		return err
	}
	for _, p := range projects {
		for _, dir := range dirs {
			if paths.WithinAbs(dir, p.WorkingDir) && !slices.Contains(names, p.Name) {
				names = append(names, p.Name)
			}
		}
	}
	for _, name := range names {
		if err := d.DownProject(ctx, name); err != nil {
			return err
		}
	}
	return nil
}

// docker runs a cleanup of Docker, skipped with a warning when the machine
// has no Docker CLI or its daemon does not answer. The warning leaves once per
// supervisor, not at every cleanup.
func (s *Supervisor) docker(ctx context.Context, fn func(*docker.Docker) error) error {
	err := s.d.Docker.Probe(ctx)
	if err == nil {
		err = fn(s.d.Docker)
	}
	if errors.Is(err, docker.ErrUnavailable) {
		s.dockerWarned.Do(func() {
			s.d.Log.Warn("docker is not available: the cleanup of Docker is skipped", "workspace", s.cfg.Workspace, "err", err)
		})
		return nil
	}
	return err
}
