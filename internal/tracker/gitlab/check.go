package gitlab

import (
	"context"
	"net/http"
	"net/url"
	"slices"
)

// RequiredScopes are the scopes of the token Kluzo needs: api to read and
// write issues, labels and merge requests, and write_repository to push.
var RequiredScopes = []string{"api", "write_repository"}

type glLabel struct {
	Name string `json:"name"`
}

// Check is what kluzo doctor found about the token and the project.
type Check struct {
	// User is the login the token acts as.
	User string
	// Project is the path of the project, as GitLab spells it.
	Project string
	// ScopesVerified is false when the instance does not tell the scopes of
	// the token (it answers 404 to the token itself); then MissingScopes is
	// empty and nothing was proved.
	ScopesVerified bool
	MissingScopes  []string
	// MissingLabels are the wanted labels the project does not have yet.
	MissingLabels []string
}

// Check reads the user of the token, its scopes, the project and the labels
// among want. It never returns the token; errors are masked by fail.
func (a *Adapter) Check(ctx context.Context, want []string) (Check, error) {
	var c Check
	var user struct {
		Username string `json:"username"`
	}
	if _, err := a.doURL(ctx, http.MethodGet, a.api+"/user", nil, &user); err != nil {
		return c, a.fail("read the user of the token", err)
	}
	c.User = user.Username

	var self struct {
		Scopes []string `json:"scopes"`
	}
	switch _, err := a.doURL(ctx, http.MethodGet, a.api+"/personal_access_tokens/self", nil, &self); {
	case err == nil:
		c.ScopesVerified = true
		for _, s := range RequiredScopes {
			if !slices.Contains(self.Scopes, s) {
				c.MissingScopes = append(c.MissingScopes, s)
			}
		}
	case !isStatus(err, http.StatusNotFound):
		return c, a.fail("read the scopes of the token", err)
	}

	var project struct {
		Path string `json:"path_with_namespace"`
	}
	if _, err := a.get(ctx, "", nil, &project); err != nil {
		return c, a.fail("read the project", err)
	}
	c.Project = project.Path

	labels, err := list[glLabel](ctx, a, "/labels", url.Values{"search": {"orch/"}})
	if err != nil {
		return c, a.fail("list the labels", err)
	}
	for _, w := range want {
		if !slices.ContainsFunc(labels, func(l glLabel) bool { return l.Name == w }) {
			c.MissingLabels = append(c.MissingLabels, w)
		}
	}
	return c, nil
}
