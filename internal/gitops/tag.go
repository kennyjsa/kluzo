package gitops

import (
	"context"
	"fmt"
	"strings"

	"github.com/kennyjsa/kluzo/internal/ports"
)

// CheckTagName reports whether name is a valid name for a git tag.
func (g *Git) CheckTagName(ctx context.Context, name string) error {
	if _, err := g.run(ctx, "", "check-ref-format", "refs/tags/"+name); err != nil || strings.HasPrefix(name, "-") {
		return fmt.Errorf("%q is not a valid git tag name", name)
	}
	return nil
}

// RemoteTag returns the commit the tag points at on the remote (an annotated
// tag is peeled), or ok false when the remote has no such tag.
func (g *Git) RemoteTag(ctx context.Context, r Remote, tag string) (sha string, ok bool, err error) {
	ref := "refs/tags/" + tag
	ls, err := g.remoteRun(ctx, "", r, "ls-remote", "--end-of-options", r.URL, ref, ref+"^{}")
	if err != nil {
		return "", false, err
	}
	for _, line := range strings.Split(strings.TrimSpace(ls), "\n") {
		id, name, found := strings.Cut(line, "\t")
		switch {
		case !found:
		case name == ref+"^{}":
			return id, true, nil // the commit of an annotated tag
		case name == ref:
			sha, ok = id, true
		}
	}
	return sha, ok, nil
}

// PushTag creates the annotated tag at commit sha (fetched from the remote
// when the repository lacks it) and sends it. A tag the remote already has at
// sha counts as done; at another commit it is a permanent error and the tag
// is not overwritten. An empty message is the name of the tag.
func (g *Git) PushTag(ctx context.Context, repo string, r Remote, tag, message, sha string) error {
	there, ok, err := g.RemoteTag(ctx, r, tag)
	switch {
	case err != nil:
		return err
	case ok && there == sha:
		return nil
	case ok:
		return fmt.Errorf("tag %s is at %s on the remote, not at %s: %w", tag, there, sha, ports.ErrPermanent)
	}
	if _, found, err := g.resolve(ctx, repo, sha+"^{commit}"); err != nil {
		return err
	} else if !found {
		if err := g.fetchBranch(ctx, repo, r, sha, "tag-"+tag); err != nil {
			return err
		}
	}
	if message == "" {
		message = tag
	}
	ref := "refs/tags/" + tag
	if _, err := g.runRefs(ctx, repo, append(append([]string(nil), identity...), "tag", "-a", "-f", "-m", message, "--end-of-options", tag, sha)...); err != nil {
		return err
	}
	obj, err := g.run(ctx, repo, "rev-parse", "--verify", "--end-of-options", ref)
	if err != nil {
		return err
	}
	_, err = g.remoteRun(ctx, repo, r, "push", "--porcelain", "--no-verify", "--end-of-options", r.URL, strings.TrimSpace(obj)+":"+ref)
	return err
}
