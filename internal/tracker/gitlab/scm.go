package gitlab

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/kennyjsa/kluzo/internal/ports"
)

var _ ports.SCM = (*Adapter)(nil)

type glBranch struct {
	Commit struct {
		ID string `json:"id"`
	} `json:"commit"`
}

type glMR struct {
	IID            int    `json:"iid"`
	Title          string `json:"title"`
	Description    string `json:"description"`
	SourceBranch   string `json:"source_branch"`
	TargetBranch   string `json:"target_branch"`
	SHA            string `json:"sha"`
	State          string `json:"state"` // "opened" | "closed" | "merged" | "locked"
	MergeCommitSHA string `json:"merge_commit_sha"`
	SquashSHA      string `json:"squash_commit_sha"`
	WebURL         string `json:"web_url"`
}

func branchPath(name string) string { return "/repository/branches/" + url.PathEscape(name) }

// EnsureBranch implements ports.SCM. An existing branch is never moved.
func (a *Adapter) EnsureBranch(ctx context.Context, name, fromRef string) (string, error) {
	if sha, err := a.BranchHead(ctx, name); err == nil {
		return sha, nil
	} else if !errors.Is(err, ports.ErrNotFound) {
		return "", err
	}
	sha := fromRef
	if !ports.IsFullSHA(fromRef) {
		var err error
		if sha, err = a.BranchHead(ctx, fromRef); err != nil {
			return "", err
		}
	}
	var created glBranch
	err := a.send(ctx, http.MethodPost, "/repository/branches", map[string]string{"branch": name, "ref": sha}, &created)
	switch {
	case err == nil:
		return sha, nil
	case isStatus(err, http.StatusBadRequest):
		// Someone created it between our check and our create: take theirs.
		if head, headErr := a.BranchHead(ctx, name); headErr == nil {
			return head, nil
		}
	}
	return "", a.fail("create branch "+name, err)
}

// BranchHead implements ports.SCM.
func (a *Adapter) BranchHead(ctx context.Context, name string) (string, error) {
	var b glBranch
	if _, err := a.get(ctx, branchPath(name), nil, &b); err != nil {
		return "", a.fail("get branch "+name, err)
	}
	return b.Commit.ID, nil
}

// OpenPR implements ports.SCM with a merge request. It is looked up by source
// and target before being created, so a repeat (even after the MR was merged)
// returns the same one: an open MR, or a closed one carrying the marker of idemKey.
func (a *Adapter) OpenPR(ctx context.Context, in ports.NewPR, idemKey string) (ports.PR, error) {
	if err := ports.CheckKey(idemKey); err != nil {
		return ports.PR{}, a.fail("open PR", err)
	}
	existing, err := a.findMR(ctx, in, idemKey)
	if err != nil {
		return ports.PR{}, a.fail("look for the MR of "+in.Head, err)
	}
	if existing != nil {
		return toPR(*existing), nil
	}
	form := map[string]string{
		"source_branch": in.Head, "target_branch": in.Base, "title": in.Title, "description": ports.WithMarker(in.Body, idemKey),
	}
	var mr glMR
	err = a.send(ctx, http.MethodPost, "/merge_requests", form, &mr)
	if isStatus(err, http.StatusConflict) {
		// An MR for these branches was opened meanwhile: it is the one.
		if found, findErr := a.findMR(ctx, in, idemKey); findErr == nil && found != nil {
			return toPR(*found), nil
		}
	}
	if err != nil {
		return ports.PR{}, a.fail(fmt.Sprintf("open MR %s -> %s", in.Head, in.Base), err)
	}
	return toPR(mr), nil
}

// findMR returns the MR OpenPR should reuse, or nil.
func (a *Adapter) findMR(ctx context.Context, in ports.NewPR, key string) (*glMR, error) {
	mrs, err := list[glMR](ctx, a, "/merge_requests", url.Values{
		"source_branch": {in.Head}, "target_branch": {in.Base}, "state": {"all"}, "order_by": {"created_at"}, "sort": {"desc"},
	})
	if err != nil {
		return nil, err
	}
	return pickMR(mrs, key), nil
}

// pickMR prefers an open MR; otherwise the newest closed one this key opened
// (the list is newest first). A closed MR of someone else, or of an earlier
// use of the branch name, is not this one: a new MR is opened.
func pickMR(mrs []glMR, key string) *glMR {
	for i, m := range mrs {
		if m.State == "opened" {
			return &mrs[i]
		}
	}
	for i, m := range mrs {
		if _, k := ports.SplitMarker(m.Description); k == key {
			return &mrs[i]
		}
	}
	return nil
}

// UpdatePR implements ports.SCM, keeping the hidden marker of the MR.
func (a *Adapter) UpdatePR(ctx context.Context, ref, body string) error {
	n, err := ports.RefNumber("PR", ref)
	if err != nil {
		return err
	}
	current, err := a.getMR(ctx, n, ref)
	if err != nil {
		return err
	}
	if _, key := ports.SplitMarker(current.Description); key != "" {
		body = ports.WithMarker(body, key)
	}
	var out glMR
	return a.fail("update MR "+ref, a.send(ctx, http.MethodPut, "/merge_requests/"+strconv.Itoa(n), map[string]string{"description": body}, &out))
}

// PR implements ports.SCM.
func (a *Adapter) PR(ctx context.Context, ref string) (ports.PR, error) {
	n, err := ports.RefNumber("PR", ref)
	if err != nil {
		return ports.PR{}, err
	}
	mr, err := a.getMR(ctx, n, ref)
	if err != nil {
		return ports.PR{}, err
	}
	return toPR(mr), nil
}

func (a *Adapter) getMR(ctx context.Context, iid int, ref string) (glMR, error) {
	var mr glMR
	if _, err := a.get(ctx, "/merge_requests/"+strconv.Itoa(iid), nil, &mr); err != nil {
		return glMR{}, a.fail("get MR "+ref, err)
	}
	return mr, nil
}

func toPR(m glMR) ports.PR {
	body, _ := ports.SplitMarker(m.Description)
	state := "closed"
	if m.State == "opened" {
		state = "open"
	}
	pr := ports.PR{
		Ref: strconv.Itoa(m.IID), Title: m.Title, Body: body, Head: m.SourceBranch, Base: m.TargetBranch,
		HeadSHA: m.SHA, State: state, Merged: m.State == "merged", URL: m.WebURL,
	}
	if pr.Merged {
		// A fast-forward or squash merge has no merge commit, only the squash one.
		pr.MergeSHA = m.MergeCommitSHA
		if pr.MergeSHA == "" {
			pr.MergeSHA = m.SquashSHA
		}
	}
	return pr
}
