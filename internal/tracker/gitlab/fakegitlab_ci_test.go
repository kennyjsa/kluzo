package gitlab

import "strings"

type fakeStatus struct {
	Name      string `json:"name"`
	Status    string `json:"status"`
	TargetURL string `json:"target_url"`
}

type fakePipeline struct {
	ID     int    `json:"id"`
	Status string `json:"status"`
	WebURL string `json:"web_url"`
}

// setStatus records the latest status of a job of the commit, replacing the
// earlier one of the same name, as GitLab's default listing does.
func (f *fakeGitLab) setStatus(sha, name, status, url string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := fakeStatus{Name: name, Status: status, TargetURL: url}
	for i, old := range f.statuses[sha] {
		if old.Name == name {
			f.statuses[sha][i] = s
			return
		}
	}
	f.statuses[sha] = append(f.statuses[sha], s)
}

// addPipeline starts a pipeline on the commit; the newest one is the pipeline
// of the commit.
func (f *fakeGitLab) addPipeline(sha, status string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := len(f.pipelines[sha]) + 1
	f.pipelines[sha] = append(f.pipelines[sha], fakePipeline{ID: id, Status: status, WebURL: "https://gitlab.test/pipelines/" + sha[:7]})
}

// countRequests is how many requests the path prefix received.
func (f *fakeGitLab) countRequests(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if strings.HasPrefix(r, prefix) {
			n++
		}
	}
	return n
}
