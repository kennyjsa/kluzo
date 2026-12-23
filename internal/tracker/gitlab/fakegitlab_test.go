package gitlab

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	fakeToken   = "glpat-fake-token"
	fakeProject = 42
	fakePerPage = 2 // the fake pages smaller than asked, to exercise pagination
)

type fakeMilestone struct {
	ID          int    `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	State       string `json:"state"`
	WebURL      string `json:"web_url"`
}

type fakeIssue struct {
	IID       int      `json:"iid"`
	ProjectID int      `json:"project_id"`
	Title     string   `json:"title"`
	Desc      string   `json:"description"`
	State     string   `json:"state"`
	Labels    []string `json:"labels"`
	Milestone *struct {
		ID int `json:"id"`
	} `json:"milestone"`
	WebURL string `json:"web_url"`
}

type fakeNote struct {
	ID        int       `json:"id"`
	Body      string    `json:"body"`
	System    bool      `json:"system"`
	CreatedAt time.Time `json:"created_at"`
	Author    struct {
		Username string `json:"username"`
	} `json:"author"`
}

type fakeLink struct {
	IID       int    `json:"iid"`
	ProjectID int    `json:"project_id"`
	LinkType  string `json:"link_type"`
}

// fakeGitLab serves the read endpoints of the GitLab REST API.
type fakeGitLab struct {
	srv *httptest.Server

	mu         sync.Mutex
	milestones []fakeMilestone
	issues     []fakeIssue
	links      map[int][]fakeLink // by iid
	notes      map[int][]fakeNote // by iid
	noteSeq    int
	premium    bool     // without it the links endpoint answers 403
	limited    int      // answer this many requests with 429
	requests   []string // "path?query" of every request served
	retryAfter string
	resetAt    time.Time // sent as RateLimit-Reset when there is no retryAfter
	failWith   int       // answer every authorized request with this status and the echo text
	echo       string
	echoToken  bool // 404 bodies repeat the token, as a careless server might

	branches map[string]string // branch -> head sha
	mrs      []*fakeMR
	taken    string // a branch someone else creates just before our creation: it answers 400
	racing   bool   // the next MR creation finds one opened meanwhile and answers 409
	commits  int

	statuses  map[string][]fakeStatus   // by sha: the latest status of every job
	pipelines map[string][]fakePipeline // by sha, oldest first
}

func newFakeGitLab(t *testing.T) *fakeGitLab {
	t.Helper()
	f := &fakeGitLab{links: map[int][]fakeLink{}, notes: map[int][]fakeNote{}, premium: true, branches: map[string]string{"main": fakeSHA(0)}, statuses: map[string][]fakeStatus{}, pipelines: map[string][]fakePipeline{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeGitLab) addMilestone(title, state string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := 100 + len(f.milestones)
	f.milestones = append(f.milestones, fakeMilestone{ID: id, Title: title, Description: "about " + title, State: state, WebURL: "https://gitlab.test/milestones/" + strconv.Itoa(id)})
	return id
}

func (f *fakeGitLab) addIssue(milestone int, title, desc, state string, labels ...string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	iid := len(f.issues) + 1
	is := fakeIssue{IID: iid, ProjectID: fakeProject, Title: title, Desc: desc, State: state, Labels: labels, WebURL: "https://gitlab.test/issues/" + strconv.Itoa(iid)}
	if milestone != 0 {
		is.Milestone = &struct {
			ID int `json:"id"`
		}{milestone}
	}
	f.issues = append(f.issues, is)
	return iid
}

func (f *fakeGitLab) block(blocked int, link fakeLink) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.links[blocked] = append(f.links[blocked], link)
}

func (f *fakeGitLab) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.URL.RequestURI())
	if f.limited > 0 {
		f.limited--
		if f.retryAfter != "" {
			w.Header().Set("Retry-After", f.retryAfter)
		}
		if f.retryAfter == "" {
			w.Header().Set("RateLimit-Reset", strconv.FormatInt(f.resetAt.Unix(), 10))
		}
		http.Error(w, `{"message":"Retry later"}`, http.StatusTooManyRequests)
		return
	}
	if r.Header.Get("PRIVATE-TOKEN") != fakeToken {
		http.Error(w, `{"message":"401 Unauthorized"}`, http.StatusUnauthorized)
		return
	}
	if f.failWith != 0 {
		http.Error(w, `{"message":"`+f.echo+`"}`, f.failWith)
		return
	}
	const root = "/api/v4/projects/acme%2Fpayments" // the project path, escaped
	if !strings.HasPrefix(r.URL.EscapedPath(), root) {
		http.NotFound(w, r)
		return
	}
	path := strings.TrimPrefix(r.URL.EscapedPath(), root)
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case path == "/milestones":
		var out []fakeMilestone
		for _, m := range f.milestones {
			if title := r.URL.Query().Get("title"); title == "" || m.Title == title {
				out = append(out, m)
			}
		}
		page(w, r, out)
	case len(parts) == 2 && parts[0] == "milestones":
		for _, m := range f.milestones {
			if strconv.Itoa(m.ID) == parts[1] {
				reply(w, m)
				return
			}
		}
		notFound(w, f)
	case len(parts) == 3 && parts[0] == "milestones" && parts[2] == "issues":
		var out []fakeIssue
		found := false
		for _, m := range f.milestones {
			found = found || strconv.Itoa(m.ID) == parts[1]
		}
		if !found {
			notFound(w, f)
			return
		}
		for i := len(f.issues) - 1; i >= 0; i-- { // newest first, as GitLab does
			if is := f.issues[i]; is.Milestone != nil && strconv.Itoa(is.Milestone.ID) == parts[1] {
				out = append(out, is)
			}
		}
		page(w, r, out)
	case len(parts) == 2 && parts[0] == "issues" && r.Method == http.MethodPut:
		f.updateLabels(w, r, parts[1])
	case len(parts) == 2 && parts[0] == "issues":
		if is, ok := f.issue(parts[1]); ok {
			reply(w, is)
			return
		}
		notFound(w, f)
	case len(parts) == 3 && parts[0] == "issues" && parts[2] == "notes":
		f.serveNotes(w, r, parts[1])
	case len(parts) == 3 && parts[0] == "issues" && parts[2] == "links":
		if _, ok := f.issue(parts[1]); !ok {
			notFound(w, f)
		} else if !f.premium {
			http.Error(w, `{"message":"403 Forbidden"}`, http.StatusForbidden)
		} else {
			iid, _ := strconv.Atoi(parts[1])
			page(w, r, f.links[iid])
		}
	case len(parts) == 4 && parts[0] == "repository" && parts[1] == "commits" && parts[3] == "statuses":
		page(w, r, f.statuses[parts[2]])
	case path == "/pipelines":
		var out []fakePipeline
		for _, p := range slices.Backward(f.pipelines[r.URL.Query().Get("sha")]) { // newest first
			out = append(out, p)
		}
		if n, _ := strconv.Atoi(r.URL.Query().Get("per_page")); n > 0 && len(out) > n {
			out = out[:n]
		}
		reply(w, out)
	case strings.HasPrefix(path, "/repository/branches"):
		f.serveBranches(w, r, strings.TrimPrefix(path, "/repository/branches"))
	case path == "/merge_requests" || len(parts) == 2 && parts[0] == "merge_requests":
		f.serveMRs(w, r, parts)
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeGitLab) issue(iid string) (fakeIssue, bool) {
	for _, is := range f.issues {
		if strconv.Itoa(is.IID) == iid {
			return is, true
		}
	}
	return fakeIssue{}, false
}

func notFound(w http.ResponseWriter, f *fakeGitLab) {
	msg := `{"message":"404 Not found"}`
	if f.echoToken {
		msg = `{"message":"404 Not found for ` + fakeToken + `"}`
	}
	http.Error(w, msg, http.StatusNotFound)
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// page answers one page of items, with GitLab's X-Next-Page header.
func page[T any](w http.ResponseWriter, r *http.Request, items []T) {
	n, _ := strconv.Atoi(r.URL.Query().Get("page"))
	n = max(n, 1)
	lo, hi := min((n-1)*fakePerPage, len(items)), min(n*fakePerPage, len(items))
	if hi < len(items) {
		w.Header().Set("X-Next-Page", strconv.Itoa(n+1))
	}
	if items == nil {
		items = []T{}
	}
	reply(w, items[lo:hi])
}

func (f *fakeGitLab) addNote(iid int, body string, system bool) fakeNote {
	f.noteSeq++
	n := fakeNote{ID: 500 + f.noteSeq, Body: body, System: system, CreatedAt: epoch.Add(time.Duration(f.noteSeq) * time.Minute)}
	n.Author.Username = "kluzo-bot"
	f.notes[iid] = append(f.notes[iid], n)
	return n
}

// serveNotes lists the notes newest first, as GitLab does by default, unless
// the request sorts them.
func (f *fakeGitLab) serveNotes(w http.ResponseWriter, r *http.Request, iid string) {
	n, _ := strconv.Atoi(iid)
	if _, ok := f.issue(iid); !ok {
		notFound(w, f)
		return
	}
	if r.Method == http.MethodPost {
		var in struct {
			Body string `json:"body"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Body == "" {
			http.Error(w, `{"message":"400 Bad request"}`, http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusCreated)
		reply(w, f.addNote(n, in.Body, false))
		return
	}
	out := slices.Clone(f.notes[n])
	if r.URL.Query().Get("sort") != "asc" {
		slices.Reverse(out)
	}
	page(w, r, out)
}

// updateLabels applies add_labels and remove_labels, and leaves a system note
// as GitLab does for every label change.
func (f *fakeGitLab) updateLabels(w http.ResponseWriter, r *http.Request, iid string) {
	var in struct {
		Add    string `json:"add_labels"`
		Remove string `json:"remove_labels"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, `{"message":"400 Bad request"}`, http.StatusBadRequest)
		return
	}
	for i := range f.issues {
		if strconv.Itoa(f.issues[i].IID) != iid {
			continue
		}
		is := &f.issues[i]
		for _, l := range strings.Split(in.Remove, ",") {
			is.Labels = slices.DeleteFunc(is.Labels, func(x string) bool { return x == l })
		}
		for _, l := range strings.Split(in.Add, ",") {
			if l != "" && !slices.Contains(is.Labels, l) {
				is.Labels = append(is.Labels, l)
			}
		}
		f.addNote(is.IID, "changed labels", true)
		reply(w, is)
		return
	}
	notFound(w, f)
}
