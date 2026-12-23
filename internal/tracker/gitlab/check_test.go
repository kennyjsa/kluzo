package gitlab

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// checkServer answers the endpoints of Check; scopes nil means the instance
// has no personal_access_tokens/self.
func checkServer(t *testing.T, scopes []string, labels ...string) *Adapter {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != fakeToken {
			http.Error(w, `{"message":"401 Unauthorized"}`, http.StatusUnauthorized)
			return
		}
		switch r.URL.EscapedPath() {
		case "/api/v4/user":
			reply(w, map[string]string{"username": "kluzo-bot"})
		case "/api/v4/personal_access_tokens/self":
			if scopes == nil {
				http.NotFound(w, r)
				return
			}
			reply(w, map[string]any{"scopes": scopes})
		case "/api/v4/projects/acme%2Fpayments":
			reply(w, map[string]string{"path_with_namespace": "acme/payments"})
		case "/api/v4/projects/acme%2Fpayments/labels":
			out := []map[string]string{}
			for _, l := range labels {
				out = append(out, map[string]string{"name": l})
			}
			reply(w, out)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	a, err := New(Options{Project: "acme/payments", Token: fakeToken, BaseURL: srv.URL, HTTPClient: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestCheck(t *testing.T) {
	want := []string{"orch/ready", "orch/done"}
	tests := []struct {
		name         string
		scopes       []string
		labels       []string
		wantVerified bool
		wantScopes   []string
		wantLabels   []string
	}{
		{"all there", []string{"api", "write_repository"}, want, true, nil, nil},
		{"read_api only", []string{"read_api"}, []string{"orch/ready"}, true, []string{"api", "write_repository"}, []string{"orch/done"}},
		{"scopes unknown", nil, want, false, nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, err := checkServer(t, tt.scopes, tt.labels...).Check(t.Context(), want)
			if err != nil {
				t.Fatal(err)
			}
			if c.User != "kluzo-bot" || c.Project != "acme/payments" || c.ScopesVerified != tt.wantVerified ||
				!slices.Equal(c.MissingScopes, tt.wantScopes) || !slices.Equal(c.MissingLabels, tt.wantLabels) {
				t.Errorf("Check = %+v", c)
			}
		})
	}
}

func TestCheckBadTokenDoesNotLeakIt(t *testing.T) {
	a := checkServer(t, nil)
	a.token = "glpat-wrong"
	_, err := a.Check(t.Context(), nil)
	if err == nil || strings.Contains(err.Error(), "glpat-wrong") {
		t.Fatalf("err = %v; want a refusal without the token", err)
	}
}
