package app

import (
	"context"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kennyjsa/kluzo/internal/codemap/lsp"
	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/platform/clock"
	"github.com/kennyjsa/kluzo/internal/ports"
	"github.com/kennyjsa/kluzo/internal/ports/fakes"
	"github.com/kennyjsa/kluzo/internal/tracker/github"
	"github.com/kennyjsa/kluzo/internal/tracker/gitlab"
)

// doctorConfig writes a valid .kluzo/ and returns its directory and kluzo.yaml.
func doctorConfig(t *testing.T) (dir, cfg string, raw []byte) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), ".kluzo")
	if _, err := config.Init(dir, "github"); err != nil {
		t.Fatal(err)
	}
	cfg = filepath.Join(dir, "kluzo.yaml")
	raw, _ = os.ReadFile(cfg)
	raw = []byte(strings.NewReplacer("__PROJECT_NAME__", "demo", "OWNER/REPO", "acme/demo").Replace(string(raw)))
	if err := os.WriteFile(cfg, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, cfg, raw
}

// greenDoctor is a doctor whose CLIs, tracker and docker are fine.
func greenDoctor(t *testing.T, env []string, helpers func(context.Context, string, string) ([]string, error)) Doctor {
	d, _ := fakeDocker(t, "", "")
	return Doctor{
		Host: Host{Env: env, Docker: d, Connect: func(context.Context, *config.Project, []string) (Integrations, error) {
			return Integrations{Tracker: fakes.NewTracker(clock.System{})}, nil
		}},
		Helpers: helpers,
		Git:     func(context.Context) (string, error) { return "2.43.0", nil },
		Runtime: func(context.Context, config.Harness, config.Runtime, []string) (RuntimeCheck, error) {
			return RuntimeCheck{Version: "2.1.319"}, nil
		},
	}
}

func TestDoctorHostCredentials(t *testing.T) {
	dir, cfg, raw := doctorConfig(t)
	home := t.TempDir()
	env := []string{"HOME=" + home}
	none := func(context.Context, string, string) ([]string, error) { return nil, nil }
	keychain := func(context.Context, string, string) ([]string, error) { return []string{"osxkeychain"}, nil }

	out, err := greenDoctor(t, env, none).Execute(context.Background(), DoctorInput{Dir: dir})
	if err != nil || !out.OK() || len(out.Warnings) != 0 {
		t.Errorf("clean host: %+v %v", out, err)
	}
	out, err = greenDoctor(t, env, keychain).Execute(context.Background(), DoctorInput{Dir: dir})
	if err != nil || out.OK() || len(out.Refused) != 1 || !strings.Contains(out.Refused[0], "osxkeychain") {
		t.Errorf("helper: %+v %v", out, err)
	}
	if err := os.WriteFile(cfg, []byte(strings.Replace(string(raw), "allow_host_credentials: false", "allow_host_credentials: true", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err = greenDoctor(t, env, keychain).Execute(context.Background(), DoctorInput{Dir: dir})
	if err != nil || !out.OK() || len(out.Warnings) != 1 {
		t.Errorf("allowed: %+v %v", out, err)
	}
	// A claude logged in without the credential variables is a credential of
	// the host: allowed here, so a warning (Q67).
	login := greenDoctor(t, env, none)
	login.Runtime = func(context.Context, config.Harness, config.Runtime, []string) (RuntimeCheck, error) {
		return RuntimeCheck{Version: "2.1.319", HostLogin: true}, nil
	}
	out, err = login.Execute(context.Background(), DoctorInput{Dir: dir})
	if err != nil || !out.OK() || len(out.Warnings) != 1 || !strings.Contains(out.Warnings[0], "logged in without CLAUDE_CODE_OAUTH_TOKEN") {
		t.Errorf("login allowed: %+v %v", out, err)
	}
	if err := os.WriteFile(cfg, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err = login.Execute(context.Background(), DoctorInput{Dir: dir})
	if err != nil || out.OK() || len(out.Refused) != 1 || !strings.Contains(out.Refused[0], "a login of the host") {
		t.Errorf("login refused: %+v %v", out, err)
	}
	if _, err := greenDoctor(t, []string{}, none).Execute(context.Background(), DoctorInput{Dir: dir}); err == nil {
		t.Error("no HOME is not an error")
	}
	if err := os.WriteFile(cfg, []byte("version: 1\nnope: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := greenDoctor(t, env, none).Execute(context.Background(), DoctorInput{Dir: dir}); err != nil || len(out.Invalid) == 0 || out.OK() {
		t.Errorf("invalid configuration: %+v %v", out, err)
	}
}

// The CLIs and the token: an old git, a harness that fails its check and a
// tracker that refuses the token are problems of integration, each named.
func TestDoctorIntegrations(t *testing.T) {
	dir, _, _ := doctorConfig(t)
	env := []string{"HOME=" + t.TempDir()}
	none := func(context.Context, string, string) ([]string, error) { return nil, nil }
	d := greenDoctor(t, env, none)
	out, err := d.Execute(context.Background(), DoctorInput{Dir: dir})
	if err != nil || !out.OK() {
		t.Fatalf("green: %+v %v", out, err)
	}
	for _, want := range []string{"git 2.43.0", "claude-code 2.1.319", "tracker token: acts as", "configuration:", "host credentials: none visible"} {
		if !strings.Contains(strings.Join(out.Passed, "\n"), want) {
			t.Errorf("passed %q misses %q", out.Passed, want)
		}
	}
	d.Git = func(context.Context) (string, error) {
		return "2.30.1", errors.New("git 2.30.1 is installed, kluzo needs 2.38 or newer")
	}
	d.Runtime = func(context.Context, config.Harness, config.Runtime, []string) (RuntimeCheck, error) {
		return RuntimeCheck{}, errors.New("claude: not found")
	}
	d.Host.Connect = func(context.Context, *config.Project, []string) (Integrations, error) {
		return Integrations{}, errors.New("KLUZO_GH_TOKEN is not set")
	}
	out, err = d.Execute(context.Background(), DoctorInput{Dir: dir})
	if err != nil || out.OK() || len(out.Problems) != 3 {
		t.Fatalf("problems: %+v %v", out, err)
	}
	for i, want := range []string{"git: git 2.30.1", "claude-code: claude: not found", "tracker token: KLUZO_GH_TOKEN"} {
		if !strings.HasPrefix(out.Problems[i], want) {
			t.Errorf("problem %d = %q, want %q", i, out.Problems[i], want)
		}
	}
}

// The permissions of the bot: the missing ones of an App are problems, a
// personal token gets the list as a warning (F29).
func TestDoctorPermissions(t *testing.T) {
	dir, _, _ := doctorConfig(t)
	none := func(context.Context, string, string) ([]string, error) { return nil, nil }
	run := func(pc github.PermissionCheck) DoctorOutput {
		d := greenDoctor(t, []string{"HOME=" + t.TempDir()}, none)
		d.Host.Connect = func(context.Context, *config.Project, []string) (Integrations, error) {
			return Integrations{Tracker: fakes.NewTracker(clock.System{}), Permissions: func() github.PermissionCheck { return pc }}, nil
		}
		out, err := d.Execute(context.Background(), DoctorInput{Dir: dir})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	out := run(github.PermissionCheck{})
	if !out.OK() || len(out.Warnings) != 1 || !strings.Contains(out.Warnings[0], "pull_requests: write") {
		t.Errorf("token: %+v", out)
	}
	out = run(github.PermissionCheck{Verified: true, Missing: []github.Permission{{Name: "pull_requests", Level: "write"}}})
	if out.OK() || len(out.Problems) != 1 || !strings.Contains(out.Problems[0], "lacks pull_requests: write") {
		t.Errorf("app missing: %+v", out)
	}
	out = run(github.PermissionCheck{Verified: true})
	if !out.OK() || !strings.Contains(strings.Join(out.Passed, "\n"), "tracker permissions: metadata: read") {
		t.Errorf("app complete: %+v", out)
	}
}

// Without a model credential the real check of Claude Code fails, and so
// does the one of OpenCode when its service does not answer.
func TestCheckRuntime(t *testing.T) {
	if _, err := checkRuntime(context.Background(), config.OpenCode, config.Runtime{URL: "http://127.0.0.1:1"}, nil); !errors.Is(err, ports.ErrRuntimeMissing) {
		t.Errorf("opencode: %v", err)
	}
	missing := filepath.Join(t.TempDir(), "claude")
	if _, err := checkRuntime(context.Background(), config.ClaudeCode, config.Runtime{Bin: missing}, []string{"PATH=/usr/bin"}); err == nil {
		t.Error("a missing claude passed")
	}
	if c := modelCredential([]string{"ANTHROPIC_API_KEY=k", "CLAUDE_CODE_OAUTH_TOKEN=o"}); c.Name != "CLAUDE_CODE_OAUTH_TOKEN" || c.Value != "o" {
		t.Errorf("credential = %+v", c)
	}
}

// Before each session, a claude logged in without the credential variables
// joins the credentials of the host (Q67).
func TestSessionHostCredentials(t *testing.T) {
	env := []string{"HOME=" + t.TempDir()}
	none := func(context.Context, string, string) ([]string, error) { return nil, nil }
	login := func(v bool, err error) func(context.Context) (bool, error) {
		return func(context.Context) (bool, error) { return v, err }
	}
	if got, err := sessionHostCredentials(context.Background(), env, none, login(false, nil)); err != nil || len(got) != 0 {
		t.Errorf("clean: %v %v", got, err)
	}
	if got, err := sessionHostCredentials(context.Background(), env, none, login(true, nil)); err != nil || len(got) != 1 || !strings.Contains(got[0], "claude-code is logged in") {
		t.Errorf("login: %v %v", got, err)
	}
	if _, err := sessionHostCredentials(context.Background(), env, none, login(false, errors.New("boom"))); err == nil {
		t.Error("a failed login check passed")
	}
	if _, err := sessionHostCredentials(context.Background(), nil, none, login(false, nil)); err == nil {
		t.Error("no HOME passed")
	}
}

// The doctor judges the shape of references, not their existence: it has no
// base commit.
func TestDoctorChecksTheShapeOfReferences(t *testing.T) {
	dir, cfg, raw := doctorConfig(t)
	none := func(context.Context, string, string) ([]string, error) { return nil, nil }
	env := []string{"HOME=" + t.TempDir()}
	doctor := func(refs string) DoctorOutput {
		if err := os.WriteFile(cfg, append(append([]byte(nil), raw...), refs...), 0o644); err != nil {
			t.Fatal(err)
		}
		out, err := greenDoctor(t, env, none).Execute(context.Background(), DoctorInput{Dir: dir})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if out := doctor("\nreferences:\n  - { path: \"does/not/exist.md\" }\n"); !out.OK() {
		t.Errorf("a path that may not exist: %+v", out)
	}
	out := doctor("\nreferences:\n  - { path: \"/etc/passwd\" }\n  - { path: \"../up.md\" }\n")
	if out.OK() || len(out.Invalid) != 2 || !strings.Contains(out.Invalid[0], "kluzo.yaml:") || !strings.Contains(out.Invalid[0], "references[0].path") || !strings.Contains(out.Invalid[1], "references[1].path") {
		t.Errorf("invalid = %v", out.Invalid)
	}
}

func TestDoctorCodeMapVersion(t *testing.T) {
	dir, cfg, raw := doctorConfig(t)
	none := func(context.Context, string, string) ([]string, error) { return nil, nil }
	env := []string{"HOME=" + t.TempDir()}
	d := greenDoctor(t, env, none)
	d.CodeMap = func(context.Context, []string) (string, error) {
		t.Error("the code map is checked while it is off")
		return "", nil
	}
	if out, err := d.Execute(context.Background(), DoctorInput{Dir: dir}); err != nil || !out.OK() {
		t.Errorf("adapter off: %+v %v", out, err)
	}
	on := string(raw) + "\ncode_map:\n  adapter: lsp\n"
	if err := os.WriteFile(cfg, []byte(on), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		version string
		err     error
		problem string
	}{
		"pinned":  {version: lsp.PinnedVersion},
		"other":   {version: "0.1.0", problem: "want the pinned " + lsp.PinnedVersion},
		"missing": {err: errors.New("gopls is not installed"), problem: "not installed"},
	} {
		d.CodeMap = func(context.Context, []string) (string, error) { return c.version, c.err }
		out, err := d.Execute(context.Background(), DoctorInput{Dir: dir})
		if err != nil || out.OK() != (c.problem == "") || (c.problem != "" && !strings.Contains(strings.Join(out.Problems, "\n"), c.problem)) {
			t.Errorf("%s: %+v %v", name, out, err)
		}
	}
}

// free_models: allow is a warning, and a role that falls back to another
// harness has that harness checked too (AC3, AC4).
func TestDoctorOpenCode(t *testing.T) {
	dir, cfg, raw := doctorConfig(t)
	none := func(context.Context, string, string) ([]string, error) { return nil, nil }
	var checked []config.Harness
	d := greenDoctor(t, []string{"HOME=" + t.TempDir()}, none)
	d.Runtime = func(_ context.Context, h config.Harness, _ config.Runtime, _ []string) (RuntimeCheck, error) {
		checked = append(checked, h)
		return RuntimeCheck{Version: "2.0.4"}, nil
	}
	out, err := d.Execute(context.Background(), DoctorInput{Dir: dir})
	if err != nil || !out.OK() || len(out.Warnings) != 0 || len(checked) != 1 || checked[0] != config.ClaudeCode {
		t.Fatalf("deny: %+v %v %v", out, err, checked)
	}
	allow := strings.Replace(string(raw), "free_models: deny", "free_models: allow", 1)
	role, err := os.ReadFile(filepath.Join(dir, "roles", "implementer.md"))
	if err != nil {
		t.Fatal(err)
	}
	withFallback := strings.Replace(string(role), "\n---\n", "\nharness: opencode\nmodel: openrouter/qwen/qwen3-coder:free\nfallback: { harness: claude-code, model: sonnet }\n---\n", 1)
	if err := os.WriteFile(cfg, []byte(allow), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "roles", "implementer.md"), []byte(withFallback), 0o644); err != nil {
		t.Fatal(err)
	}
	checked = nil
	out, err = d.Execute(context.Background(), DoctorInput{Dir: dir})
	if err != nil || !out.OK() || len(out.Warnings) != 1 || !strings.Contains(out.Warnings[0], "free_models is allow") {
		t.Errorf("allow: %+v %v", out, err)
	}
	if len(checked) != 2 || checked[0] != config.ClaudeCode || checked[1] != config.OpenCode {
		t.Errorf("harnesses checked = %v", checked)
	}
}

var updateDoctorGolden = flag.Bool("update-doctor-golden", false, "rewrite testdata/doctor-gitlab.golden.txt")

// render prints the sections of a doctor output, one line each.
func (o DoctorOutput) render() string {
	var b strings.Builder
	for _, s := range []struct {
		name  string
		lines []string
	}{{"invalid", o.Invalid}, {"problems", o.Problems}, {"refused", o.Refused}, {"warnings", o.Warnings}, {"passed", o.Passed}} {
		for _, l := range s.lines {
			b.WriteString(s.name + ": " + l + "\n")
		}
	}
	return b.String()
}

// The doctor of a GitLab project checks the token, its scopes, the project and
// the orch/* labels, and never prints the token (golden).
func TestDoctorGitLabGolden(t *testing.T) {
	dir, cfg, raw := doctorConfig(t)
	gl := strings.NewReplacer("kind: github   ", "kind: gitlab   ", "acme/demo", "acme/team/demo",
		"    kind: github_app                # github_app | token\n    app_id_env: KLUZO_GH_APP_ID\n    key_file_env: KLUZO_GH_APP_KEY\n", "    kind: token\n",
		"  poll_interval", "  base_url: https://gitlab.example.com\n  poll_interval").Replace(string(raw))
	if err := os.WriteFile(cfg, []byte(gl), 0o644); err != nil {
		t.Fatal(err)
	}
	const token = "glpat-secret-value"
	env := []string{"HOME=" + t.TempDir(), "KLUZO_GL_TOKEN=" + token}
	none := func(context.Context, string, string) ([]string, error) { return nil, nil }
	var seen config.Tracker
	run := func(c gitlab.Check, err error) DoctorOutput {
		d := greenDoctor(t, env, none)
		d.Host.Connect = func(context.Context, *config.Project, []string) (Integrations, error) {
			t.Error("a GitLab project must not go through Connect")
			return Integrations{}, nil
		}
		d.GitLab = func(_ context.Context, tr config.Tracker, _ []string) (gitlab.Check, error) {
			seen = tr
			return c, err
		}
		out, derr := d.Execute(context.Background(), DoctorInput{Dir: dir})
		if derr != nil {
			t.Fatal(derr)
		}
		return out
	}
	green := run(gitlab.Check{User: "kluzo-bot", Project: "acme/team/demo", ScopesVerified: true}, nil)
	if !green.OK() || seen.Kind != "gitlab" || seen.BaseURL != "https://gitlab.example.com" {
		t.Fatalf("green: %+v, tracker %+v", green, seen)
	}
	weak := run(gitlab.Check{User: "kluzo-bot", Project: "acme/team/demo", ScopesVerified: true,
		MissingScopes: []string{"write_repository"}, MissingLabels: []string{"orch/ready", "orch/done"}}, nil)
	unknown := run(gitlab.Check{User: "kluzo-bot", Project: "acme/team/demo"}, nil)
	refused := run(gitlab.Check{}, errors.New("KLUZO_GL_TOKEN: gitlab auth: token is empty"))
	if weak.OK() || !unknown.OK() || refused.OK() {
		t.Fatalf("weak %v, unknown %v, refused %v", weak.OK(), unknown.OK(), refused.OK())
	}
	var got strings.Builder
	for _, c := range []struct {
		name string
		out  DoctorOutput
	}{{"green", green}, {"weak", weak}, {"scopes unknown", unknown}, {"refused", refused}} {
		got.WriteString("== " + c.name + "\n" + c.out.render())
	}
	if strings.Contains(got.String(), token) {
		t.Fatal("the token is in the output of the doctor")
	}
	golden := filepath.Join("testdata", "doctor-gitlab.golden.txt")
	if *updateDoctorGolden {
		if err := os.WriteFile(golden, []byte(got.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got.String() != string(want) {
		t.Errorf("doctor output differs from %s (run with -update-doctor-golden):\n%s", golden, got.String())
	}
}

func TestDoctorUnusedCredentials(t *testing.T) {
	dir, cfg, raw := doctorConfig(t)
	none := func(context.Context, string, string) ([]string, error) { return nil, nil }
	const secret = "s3cr3t-value"
	token := strings.Replace(string(raw), "kind: github_app ", "kind: token ", 1)
	if token == string(raw) {
		t.Fatal("the template no longer has kind: github_app")
	}
	cases := []struct {
		name string
		yaml string
		env  []string
		want []string
	}{
		{"app, only its own variables", string(raw), []string{"KLUZO_GH_APP_ID=1", "KLUZO_GH_APP_KEY=/k.pem"}, nil},
		{"app, token present", string(raw), []string{"KLUZO_GH_APP_ID=1", "KLUZO_GH_TOKEN=" + secret}, []string{"KLUZO_GH_TOKEN"}},
		{"token, own variable", token, []string{"KLUZO_GH_TOKEN=" + secret}, nil},
		{"token, app present", token, []string{"KLUZO_GH_TOKEN=" + secret, "KLUZO_GH_APP_ID=1", "KLUZO_GH_APP_KEY=/k.pem"}, []string{"KLUZO_GH_APP_ID", "KLUZO_GH_APP_KEY"}},
		{"model, oauth wins over api key", string(raw), []string{"CLAUDE_CODE_OAUTH_TOKEN=" + secret, "ANTHROPIC_API_KEY=" + secret}, []string{"ANTHROPIC_API_KEY"}},
		{"model, api key alone", string(raw), []string{"ANTHROPIC_API_KEY=" + secret}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := os.WriteFile(cfg, []byte(c.yaml), 0o644); err != nil {
				t.Fatal(err)
			}
			out, err := greenDoctor(t, append([]string{"HOME=" + t.TempDir()}, c.env...), none).Execute(context.Background(), DoctorInput{Dir: dir})
			if err != nil || !out.OK() {
				t.Fatalf("unused credentials must not fail the doctor: %v %+v", err, out)
			}
			if strings.Contains(strings.Join(out.Unused, "\n"), secret) {
				t.Fatalf("a value leaked: %v", out.Unused)
			}
			var names []string
			for _, u := range out.Unused {
				names = append(names, strings.Fields(u)[0])
			}
			if strings.Join(names, ",") != strings.Join(c.want, ",") {
				t.Fatalf("unused = %v, want %v", names, c.want)
			}
		})
	}
}
