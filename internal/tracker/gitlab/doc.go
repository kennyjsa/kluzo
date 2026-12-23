// Package gitlab reads milestones, issues, labels and dependencies, and manages
// branches and merge requests (ports.SCM), and reads the pipelines (ports.CI), through the
// GitLab REST API (docs/architecture/integrations.md). It mirrors what it is
// told to mirror and decides nothing. Errors pass through platform/redact, so
// the token never reaches one.
//
// A milestone ref is the milestone id and an issue ref is the issue iid, both
// within the one project the adapter is given.
package gitlab
