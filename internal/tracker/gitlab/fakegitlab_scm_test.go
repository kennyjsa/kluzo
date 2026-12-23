package gitlab

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// fakeMR is a merge request as the fake keeps it.
type fakeMR struct {
	IID            int    `json:"iid"`
	Title          string `json:"title"`
	Description    string `json:"description"`
	SourceBranch   string `json:"source_branch"`
	TargetBranch   string `json:"target_branch"`
	SHA            string `json:"sha"`
	State          string `json:"state"`
	MergeCommitSHA string `json:"merge_commit_sha"`
	SquashSHA      string `json:"squash_commit_sha"`
	WebURL         string `json:"web_url"`
}

func fakeSHA(n int) string { return fmt.Sprintf("%040x", n) }

// commit moves the branch to a new commit, creating it if needed.
func (f *fakeGitLab) commit(branch string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.commitLocked(branch)
}

func (f *fakeGitLab) commitLocked(branch string) string {
	f.commits++
	sha := fakeSHA(f.commits)
	f.branches[branch] = sha
	return sha
}

// merge merges the MR by position (iid) as the human does.
func (f *fakeGitLab) merge(iid int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	mr := f.mrs[iid-1]
	mr.State = "merged"
	mr.MergeCommitSHA = f.commitLocked(mr.TargetBranch)
}

// addMR puts an MR in the fake directly, as another actor would.
func (f *fakeGitLab) addMR(head, base, state, desc string) *fakeMR {
	mr := &fakeMR{
		IID: len(f.mrs) + 1, Title: "someone's", Description: desc, SourceBranch: head, TargetBranch: base,
		SHA: f.branches[head], State: state, WebURL: "https://gitlab.test/merge_requests/" + strconv.Itoa(len(f.mrs)+1),
	}
	f.mrs = append(f.mrs, mr)
	return mr
}

func (f *fakeGitLab) serveBranches(w http.ResponseWriter, r *http.Request, rest string) {
	if r.Method == http.MethodPost && rest == "" {
		var in struct{ Branch, Ref string }
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Branch == "" || in.Ref == "" {
			http.Error(w, `{"message":"400 Bad request"}`, http.StatusBadRequest)
			return
		}
		if f.taken == in.Branch {
			f.branches[in.Branch] = fakeSHA(77)
		}
		if _, ok := f.branches[in.Branch]; ok {
			http.Error(w, `{"message":"Branch already exists"}`, http.StatusBadRequest)
			return
		}
		f.branches[in.Branch] = in.Ref
		w.WriteHeader(http.StatusCreated)
		reply(w, branchJSON(in.Ref))
		return
	}
	name, err := url.PathUnescape(strings.TrimPrefix(rest, "/"))
	if err != nil || rest == "" {
		http.NotFound(w, r)
		return
	}
	sha, ok := f.branches[name]
	if !ok {
		notFound(w, f)
		return
	}
	reply(w, branchJSON(sha))
}

func branchJSON(sha string) map[string]any {
	return map[string]any{"commit": map[string]string{"id": sha}}
}

func (f *fakeGitLab) serveMRs(w http.ResponseWriter, r *http.Request, parts []string) {
	q := r.URL.Query()
	switch {
	case len(parts) == 1 && r.Method == http.MethodGet:
		var out []*fakeMR
		for i := len(f.mrs) - 1; i >= 0; i-- { // newest first, as GitLab does
			mr := f.mrs[i]
			if (q.Get("source_branch") == "" || mr.SourceBranch == q.Get("source_branch")) &&
				(q.Get("target_branch") == "" || mr.TargetBranch == q.Get("target_branch")) &&
				(q.Get("state") == "all" || mr.State == "opened") {
				out = append(out, mr)
			}
		}
		page(w, r, out)
	case len(parts) == 1 && r.Method == http.MethodPost:
		f.createMR(w, r)
	default:
		iid, _ := strconv.Atoi(parts[1])
		if iid < 1 || iid > len(f.mrs) {
			notFound(w, f)
			return
		}
		mr := f.mrs[iid-1]
		if r.Method == http.MethodPut {
			var in struct {
				Description string `json:"description"`
			}
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				http.Error(w, `{"message":"400 Bad request"}`, http.StatusBadRequest)
				return
			}
			mr.Description = in.Description
		}
		reply(w, mr)
	}
}

func (f *fakeGitLab) createMR(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Source      string `json:"source_branch"`
		Target      string `json:"target_branch"`
		Title       string `json:"title"`
		Description string `json:"description"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Source == "" || in.Target == "" || in.Title == "" {
		http.Error(w, `{"message":"400 Bad request"}`, http.StatusBadRequest)
		return
	}
	head, okHead := f.branches[in.Source]
	base, okBase := f.branches[in.Target]
	switch {
	case !okHead || !okBase:
		http.Error(w, `{"message":"400 Bad request: branch does not exist"}`, http.StatusBadRequest)
	case head == base:
		http.Error(w, `{"message":"No commits between branches"}`, http.StatusUnprocessableEntity)
	case f.racing:
		f.racing = false
		f.addMR(in.Source, in.Target, "opened", "opened by someone else")
		http.Error(w, `{"message":["Another open merge request already exists for this source branch"]}`, http.StatusConflict)
	default:
		for _, mr := range f.mrs {
			if mr.State == "opened" && mr.SourceBranch == in.Source && mr.TargetBranch == in.Target {
				http.Error(w, `{"message":["Another open merge request already exists for this source branch"]}`, http.StatusConflict)
				return
			}
		}
		mr := f.addMR(in.Source, in.Target, "opened", in.Description)
		mr.Title = in.Title
		w.WriteHeader(http.StatusCreated)
		reply(w, mr)
	}
}
