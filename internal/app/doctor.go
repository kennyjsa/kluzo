package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/kennyjsa/kluzo/internal/codemap/lsp"
	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/core"
	"github.com/kennyjsa/kluzo/internal/gitops"
	"github.com/kennyjsa/kluzo/internal/platform/hostcred"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/runtime/claudecode"
	"github.com/kennyjsa/kluzo/internal/tracker/github"
	"github.com/kennyjsa/kluzo/internal/tracker/gitlab"
)

// ErrDoctor means kluzo doctor is not green.
var ErrDoctor = errors.New("kluzo doctor is not green")

// Doctor checks that this machine may run the agents of the project
// (`kluzo doctor`, F29): the configuration (roles included), the CLIs at
// their minimum versions (and the pinned gopls when code_map.adapter is lsp), the token of the tracker and the credentials of the
// host (ADR 0020), and, as warnings, what Kluzo left on the machine: orphan
// checkouts, Docker resources marked by Kluzo without an active workspace and
// a disk use above retention.disk_warn (ADR 0025).
type Doctor struct {
	Host Host
	// Helpers reads the git credential helpers of a HOME
	// (gitops.HostCredentialHelpers when nil).
	Helpers func(ctx context.Context, home, xdgConfig string) ([]string, error)
	// Git checks the git CLI and returns its version (gitops when nil).
	Git func(ctx context.Context) (string, error)
	// Runtime checks the CLI of a harness (checkRuntime when nil).
	Runtime func(ctx context.Context, h config.Harness, rt config.Runtime, env []string) (RuntimeCheck, error)
	// CodeMap returns the version of the code map binary (lsp.Version when nil).
	CodeMap func(ctx context.Context, env []string) (string, error)
	// GitLab checks the token, the project and the labels of a GitLab
	// tracker (checkGitLab when nil).
	GitLab func(ctx context.Context, t config.Tracker, env []string) (gitlab.Check, error)
}

// RuntimeCheck is what the check of a harness CLI found: its version, and
// whether it is logged in without the credential variables of Kluzo (a
// credential of the host, Q67).
type RuntimeCheck struct {
	Version   string
	HostLogin bool
}

// DoctorInput selects the configuration directory.
type DoctorInput struct{ Dir string }

// DoctorOutput is what the doctor found. Invalid lists the problems of the
// configuration, with file, line and key (nothing else is checked then);
// Problems are the integrations that fail (CLIs, token); Refused are the
// credentials of the host that stop the sessions; Warnings do not stop
// anything; Passed says what was checked and is fine.
type DoctorOutput struct {
	Invalid  []string
	Problems []string
	Refused  []string
	Warnings []string
	// Unused are the credentials present in the environment that the
	// configured authentication does not use (ADR 0029): only names, never
	// values. They are warnings; kluzo doctor --strict turns them into errors.
	Unused []string
	Passed []string
}

// OK reports whether the doctor is green.
func (o DoctorOutput) OK() bool { return len(o.Invalid)+len(o.Problems)+len(o.Refused) == 0 }

// Execute loads the configuration and checks the machine.
func (d Doctor) Execute(ctx context.Context, in DoctorInput) (DoctorOutput, error) {
	var out DoctorOutput
	p, err := config.Load(in.Dir)
	var invalid config.Errors
	if errors.As(err, &invalid) {
		for _, e := range invalid {
			out.Invalid = append(out.Invalid, e.Error())
		}
		return out, nil
	}
	if err != nil {
		return out, err
	}
	out.Passed = append(out.Passed, fmt.Sprintf("configuration: %d roles valid", len(p.Roles)))
	h := d.Host.fill()
	check := func(what string, version string, err error) {
		if err != nil {
			out.Problems = append(out.Problems, what+": "+err.Error())
			return
		}
		out.Passed = append(out.Passed, what+" "+version)
	}

	git := d.Git
	if git == nil {
		git = gitops.New(gitops.Config{ParentEnv: h.Env}).Version
	}
	v, err := git(ctx)
	check("git", v, err)

	runtime := d.Runtime
	if runtime == nil {
		runtime = checkRuntime
	}
	var logins []string
	for _, harness := range harnesses(p) {
		rc, err := runtime(ctx, harness, p.Config.Runtimes[harness], h.Env)
		check(string(harness), rc.Version, err)
		if rc.HostLogin {
			logins = append(logins, hostLoginFinding(harness))
		}
	}

	if p.Config.CodeMap.Adapter == "lsp" {
		codeMap := d.CodeMap
		if codeMap == nil {
			codeMap = lsp.Version
		}
		v, err := codeMap(ctx, h.Env)
		if err == nil && v != lsp.PinnedVersion {
			err = fmt.Errorf("version %s, want the pinned %s (go install golang.org/x/tools/gopls@v%s)", v, lsp.PinnedVersion, lsp.PinnedVersion)
		}
		check(lsp.Bin+" (code_map.adapter lsp)", v, err)
	}

	if p.Config.Runtimes[config.OpenCode].FreeModels == config.FreeModelsAllow {
		out.Warnings = append(out.Warnings, "runtimes.opencode.free_models is allow: free models may use the prompts and the code for training; use it only in a public repository")
	}

	if p.Config.Tracker.Kind == "gitlab" {
		d.gitlab(ctx, &out, p.Config.Tracker, h.Env)
	} else if integ, err := h.Connect(ctx, p, h.Env); err == nil {
		var who string
		who, err = integ.Tracker.Whoami(ctx)
		check("tracker token: acts as", who, err)
		out.permissions(integ.Permissions)
	} else {
		check("tracker token", "", err)
	}

	helpers := d.Helpers
	if helpers == nil {
		helpers = gitops.New(gitops.Config{ParentEnv: h.Env}).HostCredentialHelpers
	}
	found, err := hostcred.Check(ctx, h.Env, helpers)
	if err != nil {
		return out, err
	}
	found = append(found, logins...)
	for _, f := range found {
		if p.Config.Security.AllowHostCredentials {
			out.Warnings = append(out.Warnings, f+" (allowed by security.allow_host_credentials)")
		} else {
			out.Refused = append(out.Refused, f)
		}
	}
	if len(found) == 0 {
		out.Passed = append(out.Passed, "host credentials: none visible")
	}
	out.Unused = unusedCredentials(p, h.Env)
	s, err := surveyProject(ctx, h, p, in.Dir)
	if err != nil {
		return out, err
	}
	out.Warnings = append(out.Warnings, s.warnings()...)
	if !s.above() {
		out.Passed = append(out.Passed, "disk: "+HumanSize(s.Disk)+" in the workspaces and caches of the project")
	}
	return out, nil
}

// gitlab checks the token of a GitLab tracker: who it acts as, its scopes, the
// project and the orch/* labels. Only the login is ever printed, never the token.
func (d Doctor) gitlab(ctx context.Context, out *DoctorOutput, t config.Tracker, env []string) {
	check := d.GitLab
	if check == nil {
		check = checkGitLab
	}
	c, err := check(ctx, t, env)
	if err != nil {
		out.Problems = append(out.Problems, "tracker token: "+err.Error())
		return
	}
	out.Passed = append(out.Passed, "tracker token: acts as "+c.User, "tracker project: "+c.Project)
	required := strings.Join(gitlab.RequiredScopes, ", ")
	switch {
	case !c.ScopesVerified:
		out.Warnings = append(out.Warnings, "tracker scopes: this instance does not tell the scopes of the token; it needs "+required)
	case len(c.MissingScopes) > 0:
		out.Problems = append(out.Problems, "tracker scopes: the token lacks "+strings.Join(c.MissingScopes, ", "))
	default:
		out.Passed = append(out.Passed, "tracker scopes: "+required)
	}
	if len(c.MissingLabels) > 0 {
		out.Warnings = append(out.Warnings, "tracker labels: the project lacks "+strings.Join(c.MissingLabels, ", ")+"; GitLab creates them when Kluzo first applies them")
	} else {
		out.Passed = append(out.Passed, "tracker labels: every orch/* label exists")
	}
}

// checkGitLab reads the token from the environment and asks the instance.
func checkGitLab(ctx context.Context, t config.Tracker, env []string) (gitlab.Check, error) {
	name := t.Auth.TokenEnvName(t.Kind)
	a, err := gitlab.New(gitlab.Options{Project: t.Repo, BaseURL: t.BaseURL, Token: getenv(env, name)})
	if err != nil {
		return gitlab.Check{}, fmt.Errorf("%s: %w", name, err)
	}
	var labels []string
	for _, s := range core.NodeStates {
		if l := s.Label(); !slices.Contains(labels, l) {
			labels = append(labels, l)
		}
	}
	return a.Check(ctx, labels)
}

// permissions checks the permissions of the bot (F29): the missing ones of a
// GitHub App are problems; those of a personal token cannot be read, so they
// are listed as a warning.
func (o *DoctorOutput) permissions(read func() github.PermissionCheck) {
	if read == nil {
		return
	}
	pc := read()
	list := func(ps []github.Permission) string {
		names := make([]string, len(ps))
		for i, p := range ps {
			names[i] = p.String()
		}
		return strings.Join(names, ", ")
	}
	switch {
	case !pc.Verified:
		o.Warnings = append(o.Warnings, "tracker permissions: a personal token cannot be checked; it needs "+list(github.RequiredPermissions))
	case len(pc.Missing) > 0:
		o.Problems = append(o.Problems, "tracker permissions: the GitHub App installation lacks "+list(pc.Missing))
	default:
		o.Passed = append(o.Passed, "tracker permissions: "+list(github.RequiredPermissions))
	}
}

// harnesses are the harnesses the roles of the project use, sorted.
func harnesses(p *config.Project) []config.Harness {
	var out []config.Harness
	for _, r := range p.Roles {
		h := cmp.Or(r.Harness, p.Config.Defaults.Harness)
		for _, h := range []config.Harness{h, r.Fallback.Harness} {
			if h != "" && !slices.Contains(out, h) {
				out = append(out, h)
			}
		}
	}
	slices.Sort(out)
	return out
}

// modelCredential is the credential of the model the sessions get, from the
// environment of Kluzo (ADR 0024).
func modelCredential(env []string) claudecode.Credential {
	for _, name := range []string{"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY"} {
		if v := getenv(env, name); v != "" {
			return claudecode.Credential{Name: name, Value: v}
		}
	}
	return claudecode.Credential{}
}

// checkRuntime runs the Check of the adapter of a harness and tests its
// login without the credential variables, with a throwaway synthetic HOME.
func checkRuntime(ctx context.Context, h config.Harness, rt config.Runtime, env []string) (RuntimeCheck, error) {
	home, err := os.MkdirTemp("", "kluzo-doctor-")
	if err != nil {
		return RuntimeCheck{}, err
	}
	defer func() { _ = os.RemoveAll(home) }()
	if h == config.OpenCode {
		info, err := newOpenCode(rt, env, home, home, nil).Check(ctx)
		return RuntimeCheck{Version: info.Version}, err
	}
	cc := claudecode.New(claudecode.Config{Bin: rt.Bin, MinVersion: rt.MinVersion, Home: home, ConfigDir: home, LogDir: home,
		ParentEnv: env, EnvAllow: rt.EnvAllow, Credential: modelCredential(env)})
	info, err := cc.Check(ctx)
	if errors.Is(err, ports.ErrRuntimeMissing) {
		return RuntimeCheck{}, err
	}
	login, lerr := cc.HostLogin(ctx)
	return RuntimeCheck{Version: info.Version, HostLogin: login}, errors.Join(err, lerr)
}

// unusedCredentials lists the credentials of the environment that the
// configured authentication does not use, by name: the variables of the other
// GitHub mode (the token with a GitHub App, the App with a token), the key
// file of the App, and the model credentials no harness would read (ADR 0029).
func unusedCredentials(p *config.Project, env []string) []string {
	var out []string
	add := func(name, why string) {
		if name != "" && getenv(env, name) != "" {
			out = append(out, fmt.Sprintf("%s is set but %s", name, why))
		}
	}
	t := p.Config.Tracker
	if t.Kind == "github" {
		if t.Auth.Kind == "github_app" {
			add(t.Auth.TokenEnvName(t.Kind), "tracker.auth.kind is github_app, which does not use a token")
		} else {
			why := "tracker.auth.kind is token, which does not use a GitHub App"
			add(cmp.Or(t.Auth.AppIDEnv, "KLUZO_GH_APP_ID"), why)
			add(cmp.Or(t.Auth.KeyFileEnv, "KLUZO_GH_APP_KEY"), why)
		}
	}
	if !slices.Contains(harnesses(p), config.ClaudeCode) {
		why := "no role uses the claude-code harness"
		add("CLAUDE_CODE_OAUTH_TOKEN", why)
		add("ANTHROPIC_API_KEY", why)
	} else if used := modelCredential(env); used.Name == "CLAUDE_CODE_OAUTH_TOKEN" {
		add("ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN takes precedence")
	}
	return out
}
