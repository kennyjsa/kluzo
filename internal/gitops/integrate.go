package gitops

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/kennyjsa/kluzo/internal/platform/exec"
	"github.com/kennyjsa/kluzo/internal/platform/text"
	"github.com/kennyjsa/kluzo/internal/ports"
)

// Remote is the repository Kluzo fetches from and pushes to, with the
// credentials of the bot: never the agent's, never the host's (security.md).
type Remote struct {
	URL   string // https URL of the repository; a local path in tests
	Token string // the bot's token for https; empty for none
}

// scratch is the git dir of Kluzo's own that a command with the token runs
// in (ADR 0028, D4): the configuration of the shared repository is never read,
// so a url.*.insteadOf or a credential key in its .git/config cannot divert
// the push or leak the token. It lives outside every worktree and reads and
// writes the objects of the repository through GIT_OBJECT_DIRECTORY. Without
// a repository (gitDir empty) the command runs in an empty directory under no
// repository at all.
type scratch struct {
	root, gitDir, objects string
}

// newScratch makes the scratch dir for repo ("" for none). The caller must
// call close.
func (g *Git) newScratch(ctx context.Context, repo string) (*scratch, error) {
	root, err := os.MkdirTemp("", "kluzo-remote-")
	if err != nil {
		return nil, err
	}
	sc := &scratch{root: root}
	if repo == "" {
		return sc, nil
	}
	common, err := g.commonDir(ctx, repo)
	if err == nil {
		sc.gitDir, sc.objects = filepath.Join(root, "git"), filepath.Join(common, "objects")
		_, err = g.run(ctx, root, "init", "--quiet", "--bare", sc.gitDir)
	}
	if err != nil {
		sc.close()
		return nil, err
	}
	return sc, nil
}

func (sc *scratch) close() { _ = os.RemoveAll(sc.root) }

// remoteIn runs git against the remote in the scratch dir. The token goes in
// an HTTP header set through the environment (GIT_CONFIG_*), never on the
// command line, and the credential helpers are switched off.
func (g *Git) remoteIn(ctx context.Context, sc *scratch, r Remote, args ...string) (string, error) {
	env := append([]string(nil), g.env...)
	if r.Token != "" {
		basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + r.Token))
		env = append(env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Basic "+basic)
	}
	if sc.gitDir != "" {
		env = append(env, "GIT_DIR="+sc.gitDir, "GIT_OBJECT_DIRECTORY="+sc.objects)
	} else {
		env = append(env, "GIT_CEILING_DIRECTORIES="+filepath.Dir(sc.root)) // no lookup up from the empty dir
	}
	full := append(append(append([]string(nil), hardening...), "-c", "credential.helper=", "-c", "protocol.allow=never",
		"-c", "protocol.https.allow=always", "-c", "protocol.file.allow=always"), args...)
	o, err := exec.Run(ctx, exec.Spec{Bin: g.bin, Args: full, Dir: sc.root, Env: env})
	if err != nil || o.Status.Code != 0 {
		return o.Stdout, &Error{Args: args, Code: o.Status.Code, Stderr: o.Stderr, Err: err}
	}
	return o.Stdout, nil
}

// remoteRun runs one command against the remote in a scratch dir of repo, or
// outside any repository when repo is "".
func (g *Git) remoteRun(ctx context.Context, repo string, r Remote, args ...string) (string, error) {
	sc, err := g.newScratch(ctx, repo)
	if err != nil {
		return "", err
	}
	defer sc.close()
	return g.remoteIn(ctx, sc, r, args...)
}

// Push sends the refspecs to the remote. A refspec with "+" forces (the node
// branches, which Kluzo rewrites); the milestone branch is only fast-forwarded.
// The scratch dir has no refs, so the source of each refspec is sent as the
// commit it names in repo.
func (g *Git) Push(ctx context.Context, repo string, r Remote, refspecs ...string) error {
	sent := make([]string, len(refspecs))
	for i, spec := range refspecs {
		rest, plus := strings.CutPrefix(spec, "+")
		src, dst, found := strings.Cut(rest, ":")
		sent[i] = spec
		if !found || src == "" {
			continue // a deletion
		}
		sha, ok, err := g.resolve(ctx, repo, src+"^{commit}")
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("push %s: %w", spec, ports.ErrNotFound)
		}
		sent[i] = sha + ":" + dst
		if plus {
			sent[i] = "+" + sent[i]
		}
	}
	_, err := g.remoteRun(ctx, repo, r, append([]string{"push", "--porcelain", "--no-verify", "--end-of-options", r.URL}, sent...)...)
	return err
}

// ErrDiverged means the local and the remote branch both have commits the
// other lacks: a person must reconcile them.
var ErrDiverged = errors.New("the local and the remote branch diverged")

// SyncBranch reconciles the local branch with the remote one and returns the
// local tip: a branch only on the remote is created locally, a local branch
// behind the remote is fast-forwarded, one ahead is kept (the next push sends
// it). A branch on neither side is ErrNotFound; diverged branches ErrDiverged.
func (g *Git) SyncBranch(ctx context.Context, repo string, r Remote, branch string) (string, error) {
	ref := "refs/heads/" + branch
	ls, err := g.remoteRun(ctx, "", r, "ls-remote", "--end-of-options", r.URL, ref)
	if err != nil {
		return "", err
	}
	local, hasLocal, err := g.resolve(ctx, repo, ref+"^{commit}")
	if err != nil {
		return "", err
	}
	remote, _, _ := strings.Cut(strings.TrimSpace(ls), "\t")
	if remote == "" {
		if !hasLocal {
			return "", fmt.Errorf("branch %s: %w", branch, ports.ErrNotFound)
		}
		return local, nil
	}
	if remote == local {
		return local, nil
	}
	if err := g.fetchBranch(ctx, repo, r, "refs/heads/"+branch, branch); err != nil {
		return "", err
	}
	switch {
	case !hasLocal:
		_, err = g.runRefs(ctx, repo, "update-ref", "--end-of-options", ref, remote, strings.Repeat("0", len(remote)))
		return remote, err
	case g.ancestor(ctx, repo, remote, local):
		return local, nil // ahead: the next push sends it
	case g.ancestor(ctx, repo, local, remote):
		_, err = g.runRefs(ctx, repo, "update-ref", "--end-of-options", ref, remote, local)
		return remote, err
	}
	return "", fmt.Errorf("branch %s (local %s, remote %s): %w: %w", branch, local, remote, ErrDiverged, ports.ErrPermanent)
}

// fetchBranch fetches src (a ref of the remote, or a full commit id) in a
// scratch dir and copies it to refs/kluzo/fetched/<name> of the repository,
// which moves no branch and
// touches no worktree. The objects land in the repository directly; the ref is
// written under the mutex of the operations that write refs.
func (g *Git) fetchBranch(ctx context.Context, repo string, r Remote, src, name string) error {
	sc, err := g.newScratch(ctx, repo)
	if err != nil {
		return err
	}
	defer sc.close()
	ref := "refs/kluzo/fetched/" + name
	if _, err := g.remoteIn(ctx, sc, r, "fetch", "--no-tags", "--no-write-fetch-head", "--end-of-options", r.URL, "+"+src+":"+ref); err != nil {
		return err
	}
	sha, err := g.run(ctx, sc.root, gitDir(sc.gitDir, "rev-parse", "--verify", "--end-of-options", ref)...)
	if err != nil {
		return err
	}
	_, err = g.runRefs(ctx, repo, "update-ref", "--end-of-options", ref, strings.TrimSpace(sha))
	return err
}

// RemoteBranches returns which of the branches exist on the remote, in the
// order given.
func (g *Git) RemoteBranches(ctx context.Context, r Remote, branches ...string) ([]string, error) {
	if len(branches) == 0 {
		return nil, nil
	}
	refs := make([]string, len(branches))
	for i, b := range branches {
		refs[i] = "refs/heads/" + b
	}
	ls, err := g.remoteRun(ctx, "", r, append([]string{"ls-remote", "--end-of-options", r.URL}, refs...)...)
	if err != nil {
		return nil, err
	}
	found := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(ls), "\n") {
		if _, ref, ok := strings.Cut(line, "\t"); ok {
			found[ref] = true
		}
	}
	var out []string
	for i, b := range branches {
		if found[refs[i]] {
			out = append(out, b)
		}
	}
	return out, nil
}

// DeleteRemoteBranches deletes the branches from the remote and returns the
// ones it deleted; a branch already absent counts as deleted, and is not
// returned.
func (g *Git) DeleteRemoteBranches(ctx context.Context, repo string, r Remote, branches ...string) ([]string, error) {
	there, err := g.RemoteBranches(ctx, r, branches...)
	if err != nil || len(there) == 0 {
		return nil, err
	}
	refspecs := make([]string, len(there))
	for i, b := range there {
		refspecs[i] = ":refs/heads/" + b
	}
	return there, g.Push(ctx, repo, r, refspecs...)
}

// HasBranch reports whether the local branch exists.
func (g *Git) HasBranch(ctx context.Context, repo, branch string) (bool, error) {
	_, ok, err := g.resolve(ctx, repo, "refs/heads/"+branch+"^{commit}")
	return ok, err
}

// Contains reports whether the commit tip contains commit c.
func (g *Git) Contains(ctx context.Context, repo, tip, c string) bool {
	return g.ancestor(ctx, repo, c, tip)
}

// ancestor reports whether a is an ancestor of b (or equal to it).
func (g *Git) ancestor(ctx context.Context, repo, a, b string) bool {
	_, err := g.run(ctx, repo, "merge-base", "--is-ancestor", "--end-of-options", a, b)
	return err == nil
}

// conflictKeep is how much of the conflict markers a rebase conflict keeps.
const conflictKeep = 12_000

// Conflict is a rebase that stopped: the unmerged files and their markers.
type Conflict struct {
	Files   []string
	Markers string
}

// Rebase rebases the node branch checked out in the worktree on onto and
// returns its new head. A conflict is aborted and returned as a Conflict,
// with an empty head. It runs with the git dir of the worktree as the main
// repository registered it, like Commit, and only while no session runs.
func (g *Git) Rebase(ctx context.Context, repo, worktree, onto string) (string, *Conflict, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	dir, err := g.worktreeGitDir(ctx, repo, worktree)
	if err != nil {
		return "", nil, err
	}
	cmd := func(args ...string) (string, error) {
		at := []string{"--git-dir=" + dir, "--work-tree=" + worktree}
		return g.run(ctx, worktree, append(append(append([]string(nil), identity...), at...), args...)...)
	}
	if _, rerr := cmd("rebase", "--no-autostash", "--no-autosquash", "--no-update-refs", "--end-of-options", onto); rerr != nil {
		unmerged, err := cmd("diff", "--name-only", "--diff-filter=U", "-z")
		if err != nil {
			return "", nil, errors.Join(rerr, err)
		}
		files := strings.Split(strings.TrimSuffix(unmerged, "\x00"), "\x00")
		if unmerged == "" {
			files = nil
		}
		markers, _ := cmd("diff", "--no-ext-diff", "--no-textconv", "--no-color") // best effort: the files are the cause
		// A rebase refused before it started (a dirty worktree) has nothing to abort.
		if _, err := cmd("rebase", "--abort"); err != nil && len(files) > 0 {
			return "", nil, errors.Join(rerr, err)
		}
		if len(files) == 0 {
			// Not a conflict (a dirty worktree, say): running it again does
			// not help.
			return "", nil, fmt.Errorf("rebase on %s: %w: %w", onto, rerr, ports.ErrPermanent)
		}
		return "", &Conflict{Files: files, Markers: text.Clip(markers, conflictKeep, "…(truncated)")}, nil
	}
	head, err := cmd("rev-parse", "--verify", "HEAD^{commit}")
	return strings.TrimSpace(head), nil, err
}

// MergeSpec is a node merged into the milestone branch (ADR 0009).
type MergeSpec struct {
	Repo    string
	Branch  string // the milestone branch
	Tip     string // its commit the node was rebased on; the merge moves it only from there
	Head    string // the node commit
	Message string // "Merge #<issue>: <title>" and the Kluzo trailers
}

// Merge records the merge commit of the node on the milestone branch, as
// git merge --no-ff would, without a checkout: the tree comes from
// merge-tree and the branch moves from Tip by compare-and-swap. A node
// already in the branch returns its merge commit, so a run again does not
// merge twice. It refuses a milestone branch checked out in a worktree, whose
// files the move would leave behind.
func (g *Git) Merge(ctx context.Context, s MergeSpec) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	ref := "refs/heads/" + s.Branch
	cur, ok, err := g.resolve(ctx, s.Repo, ref+"^{commit}")
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("branch %s: %w", s.Branch, ports.ErrNotFound)
	}
	if g.ancestor(ctx, s.Repo, s.Head, cur) {
		out, err := g.run(ctx, s.Repo, "rev-list", "--ancestry-path", "--merges", "--reverse", "--end-of-options", s.Head+".."+cur)
		if err != nil {
			return "", err
		}
		if first, _, _ := strings.Cut(out, "\n"); first != "" {
			return first, nil
		}
		return cur, nil
	}
	if cur != s.Tip {
		return "", fmt.Errorf("branch %s is at %s, not at %s the node was rebased on: %w", s.Branch, cur, s.Tip, ports.ErrPermanent)
	}
	if err := g.notCheckedOut(ctx, s.Repo, s.Branch); err != nil {
		return "", err
	}
	tree, err := g.run(ctx, s.Repo, "merge-tree", "--write-tree", "--no-messages", "--end-of-options", s.Tip, s.Head)
	if err != nil {
		return "", fmt.Errorf("merge %s into %s: %w: %w", s.Head, s.Branch, err, ports.ErrPermanent)
	}
	tree, _, _ = strings.Cut(tree, "\n")
	sha, err := g.run(ctx, s.Repo, append(append([]string(nil), identity...), "commit-tree", "-p", s.Tip, "-p", s.Head, "-m", s.Message, "--end-of-options", tree)...)
	if err != nil {
		return "", err
	}
	sha = strings.TrimSpace(sha)
	if _, err := g.run(ctx, s.Repo, "update-ref", "-m", "kluzo: merge "+s.Head, "--end-of-options", ref, sha, s.Tip); err != nil {
		return "", err
	}
	return sha, nil
}

// notCheckedOut refuses a branch checked out in a worktree: Kluzo moves it
// without a checkout, which would leave that worktree behind its branch.
func (g *Git) notCheckedOut(ctx context.Context, repo, branch string) error {
	wts, err := g.worktrees(ctx, repo)
	if err != nil {
		return err
	}
	for path, b := range wts {
		if b == "refs/heads/"+branch {
			return fmt.Errorf("%s is checked out in %s; check out another branch there: %w", branch, path, ports.ErrPermanent)
		}
	}
	return nil
}

// CommitFile commits content at path on the branch, without a checkout, and
// returns the new tip. A branch whose tip already has that content is left
// as it is, so running it again commits nothing.
func (g *Git) CommitFile(ctx context.Context, repo, branch, path string, content []byte, message string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	ref := "refs/heads/" + branch
	tip, ok, err := g.resolve(ctx, repo, ref+"^{commit}")
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("branch %s: %w", branch, ports.ErrNotFound)
	}
	if cur, err := g.ReadAt(ctx, repo, tip, path); err == nil && string(cur) == string(content) {
		return tip, nil
	}
	if err := g.notCheckedOut(ctx, repo, branch); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp("", "kluzo-commit-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	file := filepath.Join(tmp, "content")
	if err := os.WriteFile(file, content, 0o600); err != nil {
		return "", err
	}
	blob, err := g.run(ctx, repo, "hash-object", "-w", "--no-filters", "--end-of-options", file)
	if err != nil {
		return "", err
	}
	// A private index: the index of the main checkout is not touched.
	ig := &Git{bin: g.bin, env: append(append([]string(nil), g.env...), "GIT_INDEX_FILE="+filepath.Join(tmp, "index"))}
	if _, err := ig.run(ctx, repo, "read-tree", "--end-of-options", tip); err != nil {
		return "", err
	}
	if _, err := ig.run(ctx, repo, "update-index", "--add", "--cacheinfo", "100644,"+strings.TrimSpace(blob)+","+path); err != nil {
		return "", err
	}
	tree, err := ig.run(ctx, repo, "write-tree")
	if err != nil {
		return "", err
	}
	sha, err := g.run(ctx, repo, append(append([]string(nil), identity...), "commit-tree", "-p", tip, "-m", message, "--end-of-options", strings.TrimSpace(tree))...)
	if err != nil {
		return "", err
	}
	sha = strings.TrimSpace(sha)
	if _, err := g.run(ctx, repo, "update-ref", "-m", "kluzo: "+message, "--end-of-options", ref, sha, tip); err != nil {
		return "", err
	}
	return sha, nil
}

// Head returns the commit a local branch points at.
func (g *Git) Head(ctx context.Context, repo, branch string) (string, error) {
	sha, ok, err := g.resolve(ctx, repo, "refs/heads/"+branch+"^{commit}")
	if err == nil && !ok {
		err = fmt.Errorf("branch %s: %w", branch, ports.ErrNotFound)
	}
	return sha, err
}

// ResetBranch moves the local branch from cur back to to, by
// compare-and-swap: a merge the remote refused is undone, so the next sync
// does not find the branches diverged.
func (g *Git) ResetBranch(ctx context.Context, repo, branch, to, cur string) error {
	return g.moveBranch(ctx, repo, branch, to, cur, "kluzo: undo a merge the remote refused")
}

// moveBranch moves the local branch from cur to to, by compare-and-swap.
func (g *Git) moveBranch(ctx context.Context, repo, branch, to, cur, why string) error {
	_, err := g.runRefs(ctx, repo, "update-ref", "-m", why, "--end-of-options", "refs/heads/"+branch, to, cur)
	return err
}

// MainMerge is the merge of the main branch of the remote into the milestone
// branch, made as a commit but not yet on the branch (ADR 0003): Commit is
// empty when main has nothing the milestone lacks, and Conflict lists the
// files of a merge that cannot be made.
type MainMerge struct {
	Main     string // the tip of main on the remote
	Tip      string // the tip of the milestone branch the merge is made on
	Commit   string // the merge commit, "sync main <sha7>"
	Conflict []string
}

// SyncMessage is the message of the merge commit of main into the milestone.
func SyncMessage(main string) string { return "sync main " + main[:min(len(main), 7)] }

// MergeMain fetches the main branch of the remote, with the token and under
// the mutex of the refs, and merges it into the milestone tip as a merge
// commit, without a checkout and without moving the branch: the gates run on
// the commit first, then AdvanceBranch moves the branch. A conflict touches
// nothing.
func (g *Git) MergeMain(ctx context.Context, repo string, r Remote, main, branch string) (MainMerge, error) {
	if err := g.fetchBranch(ctx, repo, r, "refs/heads/"+main, main); err != nil {
		return MainMerge{}, err
	}
	m := MainMerge{}
	var err error
	var ok bool
	if m.Main, ok, err = g.resolve(ctx, repo, "refs/kluzo/fetched/"+main+"^{commit}"); err != nil || !ok {
		return m, errors.Join(err, fmt.Errorf("branch %s on the remote: %w", main, ports.ErrNotFound))
	}
	if m.Tip, err = g.Head(ctx, repo, branch); err != nil {
		return m, err
	}
	if g.ancestor(ctx, repo, m.Main, m.Tip) {
		return m, nil
	}
	out, err := g.run(ctx, repo, "merge-tree", "--write-tree", "--name-only", "--no-messages", "--end-of-options", m.Tip, m.Main)
	if ge := (*Error)(nil); errors.As(err, &ge) && ge.Err == nil && ge.Code == 1 {
		// Exit 1: the tree line, then the unmerged files, then a blank line.
		_, files, _ := strings.Cut(out, "\n")
		files, _, _ = strings.Cut(files, "\n\n")
		m.Conflict = strings.Fields(files)
		return m, nil
	}
	if err != nil {
		return m, err
	}
	tree, _, _ := strings.Cut(out, "\n")
	sha, err := g.run(ctx, repo, append(append([]string(nil), identity...), "commit-tree", "-p", m.Tip, "-p", m.Main, "-m", SyncMessage(m.Main), "--end-of-options", tree)...)
	m.Commit = strings.TrimSpace(sha)
	return m, err
}

// AdvanceBranch moves the milestone branch from the tip a MainMerge was made
// on to its merge commit, by compare-and-swap. It refuses a branch checked
// out in a worktree, like Merge.
func (g *Git) AdvanceBranch(ctx context.Context, repo string, m MainMerge, branch string) error {
	if err := g.notCheckedOut(ctx, repo, branch); err != nil {
		return err
	}
	return g.moveBranch(ctx, repo, branch, m.Commit, m.Tip, "kluzo: "+SyncMessage(m.Main))
}

// MergeMessage is the message of a node's merge commit (ADR 0009).
func MergeMessage(issue, title, node, workspace string, attempt int) string {
	return fmt.Sprintf("Merge #%s: %s\n\nKluzo-Node: %s\nKluzo-Workspace: %s\nKluzo-Attempt: %s\n", issue, title, node, workspace, strconv.Itoa(attempt))
}

// RemoveCheckout removes a checkout of the repository at path, registered or
// left behind, and its directory.
func (g *Git) RemoveCheckout(ctx context.Context, repo, path string) error {
	if _, err := g.run(ctx, repo, "worktree", "prune"); err != nil {
		return err
	}
	wts, err := g.worktrees(ctx, repo)
	if err != nil {
		return err
	}
	if _, found := wts[canonical(path)]; found {
		if _, err := g.run(ctx, repo, "worktree", "remove", "--force", "--force", "--end-of-options", path); err != nil {
			return err
		}
	}
	return os.RemoveAll(path)
}
