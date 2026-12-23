package gitlab

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
	premium    bool               // without it the links endpoint answers 403
	limited    int                // answer this many requests with 429
	requests   []string           // "path?query" of every request served
	retryAfter string
	resetAt    time.Time // sent as RateLimit-Reset when there is no retryAfter
	echoToken  bool      // 404 bodies repeat the token, as a careless server might
}

func newFakeGitLab(t *testing.T) *fakeGitLab {
	t.Helper()
	f := &fakeGitLab{links: map[int][]fakeLink{}, premium: true}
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
	case len(parts) == 2 && parts[0] == "issues":
		if is, ok := f.issue(parts[1]); ok {
			reply(w, is)
			return
		}
		notFound(w, f)
	case len(parts) == 3 && parts[0] == "issues" && parts[2] == "links":
		if _, ok := f.issue(parts[1]); !ok {
			notFound(w, f)
		} else if !f.premium {
			http.Error(w, `{"message":"403 Forbidden"}`, http.StatusForbidden)
		} else {
			iid, _ := strconv.Atoi(parts[1])
			page(w, r, f.links[iid])
		}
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
