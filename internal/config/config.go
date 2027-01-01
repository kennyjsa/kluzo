package config

import (
	"fmt"
	"maps"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/platform/glob"
)

// Config is kluzo.yaml (docs/contracts/config.md).
type Config struct {
	Version        int                 `yaml:"version"`
	Project        ProjectInfo         `yaml:"project"`
	Tracker        Tracker             `yaml:"tracker"`
	Branches       Branches            `yaml:"branches"`
	Areas          map[string][]string `yaml:"areas"`
	ProtectedPaths []string            `yaml:"protected_paths"`
	// SecretPaths are files the harness hook refuses to let a file tool read.
	SecretPaths []string `yaml:"secret_paths"`
	// ControlPaths are globs of the control code (guard, gates, redaction,
	// credentials, session environment, the secret_paths hook); the milestone PR
	// lists the changes to them (ADR 0029).
	ControlPaths []string `yaml:"control_paths"`
	Worktree     Worktree `yaml:"worktree"`
	Caches       []string `yaml:"caches"` // ecosystems with a shared download cache (ADR 0025)
	// References are repository paths listed in the Focus of every task (F33).
	References []Reference `yaml:"references"`
	// Context is external material copied, frozen, into the workspace by
	// kluzo plan (F33 part 2).
	Context        []ContextItem       `yaml:"context"`
	Retention      Retention           `yaml:"retention"`
	Gates          []Gate              `yaml:"gates"`
	MilestoneGates []Gate              `yaml:"milestone_gates"`
	Scheduler      Scheduler           `yaml:"scheduler"`
	CodeMap        CodeMap             `yaml:"code_map"`
	Security       Security            `yaml:"security"`
	Budgets        Budgets             `yaml:"budgets"`
	Runtimes       map[Harness]Runtime `yaml:"runtimes"`
	Defaults       Defaults            `yaml:"defaults"`
	Notify         *Notify             `yaml:"notify"`
	Triage         Triage              `yaml:"triage"`
	Routing        Routing             `yaml:"routing"`
	Guard          Guard               `yaml:"guard"`

	src *source // lines of the keys, for the checks that need a commit
}

// Reference is recommended reading: a path or glob of the repository, with an
// optional note. The agent reads it on demand; nothing is pasted in the prompt.
type Reference struct {
	Path string `yaml:"path"`
	Note string `yaml:"note"`
}

// ContextItem is one piece of external context: a git repository at a fixed
// commit (Repo and Commit), or a folder of the project (Path). Name is the
// directory it gets in the workspace.
type ContextItem struct {
	Name   string `yaml:"name"`
	Repo   string `yaml:"repo"`
	Commit string `yaml:"commit"`
	Path   string `yaml:"path"`
	// Note says what the copy is for; it is listed in the Focus of the task.
	Note string `yaml:"note"`
}

// ProjectInfo names the project and the language of agent-written text.
type ProjectInfo struct {
	Name     string `yaml:"name"`
	Language string `yaml:"language"`
}

// Tracker is the issue tracker and SCM the milestone lives in.
type Tracker struct {
	Kind string `yaml:"kind"`
	Repo string `yaml:"repo"`
	// BaseURL is the root of a self-managed GitLab (https://gitlab.example.com);
	// empty means gitlab.com. Only valid when Kind is gitlab.
	BaseURL      string        `yaml:"base_url"`
	Auth         TrackerAuth   `yaml:"auth"`
	PollInterval time.Duration `yaml:"poll_interval"`
	Operators    []string      `yaml:"operators"`
}

// TrackerAuth says how Kluzo authenticates to the tracker.
type TrackerAuth struct {
	Kind       string `yaml:"kind"`
	AppIDEnv   string `yaml:"app_id_env"`
	KeyFileEnv string `yaml:"key_file_env"`
	// TokenEnv names the variable that holds the token when Kind is token.
	// Empty means the default of the tracker (see TokenEnvName).
	TokenEnv string `yaml:"token_env"`
}

// Default token variables by tracker kind (docs/contracts/config.md).
const (
	DefaultGitHubTokenEnv = "KLUZO_GH_TOKEN"
	DefaultGitLabTokenEnv = "KLUZO_GL_TOKEN"
)

// TokenEnvName returns the variable the token is read from: token_env, or the
// default of the tracker kind. Only meaningful when Kind is token.
func (a TrackerAuth) TokenEnvName(trackerKind string) string {
	switch {
	case a.TokenEnv != "":
		return a.TokenEnv
	case trackerKind == "gitlab":
		return DefaultGitLabTokenEnv
	default:
		return DefaultGitHubTokenEnv
	}
}

// Branches holds the branch naming scheme.
type Branches struct {
	Main            string `yaml:"main"`
	MilestonePrefix string `yaml:"milestone_prefix"`
	NodePattern     string `yaml:"node_pattern"`
}

// Gate is a check that decides whether a node (or milestone) may advance:
// either a command or the tracker's CI checks.
type Gate struct {
	Name           string        `yaml:"name"`
	Run            string        `yaml:"run"`
	Source         string        `yaml:"source"`
	RequiredChecks []string      `yaml:"required_checks"`
	Fast           bool          `yaml:"fast"`
	Timeout        time.Duration `yaml:"timeout"`
	EnvAllow       []string      `yaml:"env_allow"`
	// Report is a JUnit XML report the command writes, relative to the
	// worktree: its failures reach the prompt structured.
	Report string `yaml:"report"`
	// Format is what the command emits: junit (default), sarif (read from
	// report) or lines (`file:line: message`, read from report or the output).
	Format string `yaml:"format"`
	// FailOn is the lowest SARIF level that fails the gate (default error).
	FailOn string `yaml:"fail_on"`
}

// Scheduler configures node dispatch.
type Scheduler struct {
	MaxParallel int `yaml:"max_parallel"`
	// QueueWarn is how long a node may wait for an area before a warning is
	// journaled and notified; nil means DefaultQueueWarn, 0 off.
	QueueWarn *time.Duration `yaml:"queue_warn"`
}

// DefaultQueueWarn is scheduler.queue_warn when unset.
const DefaultQueueWarn = 30 * time.Minute

// QueueWarnLimit is scheduler.queue_warn, DefaultQueueWarn when unset. Zero
// means the warning is off.
func (c *Config) QueueWarnLimit() time.Duration {
	if c.Scheduler.QueueWarn != nil {
		return *c.Scheduler.QueueWarn
	}
	return DefaultQueueWarn
}

// CodeMap configures the code map used by the kluzo_code_* tools (v0.3, ADR 0021).
type CodeMap struct {
	Adapter string   `yaml:"adapter"` // none | cartog | lsp
	Exclude []string `yaml:"exclude"` // globs left out of the map
}

// Security holds the switches that relax the default isolation (ADR 0020).
type Security struct {
	AllowHostCredentials bool `yaml:"allow_host_credentials"`
}

// Budgets are the default spending limits.
type Budgets struct {
	Node      NodeBudget      `yaml:"node"`
	Milestone MilestoneBudget `yaml:"milestone"`
}

// NodeBudget limits one node.
type NodeBudget struct {
	Attempts int     `yaml:"attempts"`
	Minutes  int     `yaml:"minutes"`
	USD      float64 `yaml:"usd"`
	// IdleMinutes is how long a session may stay without any harness event
	// before it is journaled as stalled; nil means DefaultIdleMinutes, 0 off.
	IdleMinutes *int `yaml:"idle_minutes"`
}

// DefaultIdleMinutes is budgets.node.idle_minutes when unset.
const DefaultIdleMinutes = 10

// IdleLimit is the silence after which a session of the role is journaled as
// stalled: the role's budget.idle_minutes, else budgets.node.idle_minutes,
// else DefaultIdleMinutes. Zero means the watch is off.
func (c *Config) IdleLimit(role *Role) time.Duration {
	m := DefaultIdleMinutes
	if p := c.Budgets.Node.IdleMinutes; p != nil {
		m = *p
	}
	if role != nil && role.Budget.IdleMinutes != nil {
		m = *role.Budget.IdleMinutes
	}
	return time.Duration(m) * time.Minute
}

// MilestoneBudget limits a whole milestone.
type MilestoneBudget struct {
	USD     float64 `yaml:"usd"`
	AlertAt float64 `yaml:"alert_at"`
}

// Worktree prepares each worktree before the first session of a node.
type Worktree struct {
	Setup    string        `yaml:"setup"`     // command read from the milestone tip
	Include  []string      `yaml:"include"`   // ignored files copied from the main checkout
	EnvAllow []string      `yaml:"env_allow"` // variables of Kluzo passed to the setup, besides caches and COMPOSE_PROJECT_NAME
	Timeout  time.Duration `yaml:"timeout"`
}

// Retention limits what the workspace keeps (ADR 0025).
type Retention struct {
	Logs             string `yaml:"logs"`               // e.g. 90d
	DiskWarn         string `yaml:"disk_warn"`          // e.g. 20GB
	DockerBuildCache string `yaml:"docker_build_cache"` // e.g. 10GB, or off
}

// Runtime configures one harness CLI.
type Runtime struct {
	Bin        string   `yaml:"bin"`
	MinVersion string   `yaml:"min_version"`
	EnvAllow   []string `yaml:"env_allow"`
	// URL is where the local service of OpenCode 2.x listens (opencode only).
	URL string `yaml:"url"`
	// Env names the variables of Kluzo that hold the provider and its
	// credential (OPENROUTER_API_KEY); the sessions get them, and the doctor
	// checks they are set without printing the value (opencode only).
	Env []string `yaml:"env"`
	// FreeModels is deny (the default) or allow: free models may use the
	// data for training, so they run only where allow is set (opencode only).
	FreeModels string `yaml:"free_models"`
}

// Values of runtimes.opencode.free_models.
const (
	FreeModelsDeny  = "deny"
	FreeModelsAllow = "allow"
)

// Defaults are the harness and model used by roles that do not set their own.
type Defaults struct {
	Harness Harness `yaml:"harness"`
	Model   string  `yaml:"model"`
}

// Triage is the table that decides a failure before a person does. With no
// rules the table built into Kluzo applies (docs/contracts/config.md#triage).
type Triage struct {
	Rules []TriageRule `yaml:"rules"`
}

// TriageRule is a row of the table: the first rule whose match fits decides.
type TriageRule struct {
	Name   string                 `yaml:"name"`
	Match  TriageMatch            `yaml:"match"`
	Action contracts.TriageAction `yaml:"action"`
	Max    int                    `yaml:"max"` // times it may decide in a node; 0 for no limit
}

// TriageMatch selects the failures a rule decides; a field left out matches any.
type TriageMatch struct {
	Cause     string `yaml:"cause"`
	Stage     string `yaml:"stage"`
	Gate      string `yaml:"gate"`
	Signature string `yaml:"signature"`
	Repeat    int    `yaml:"repeat"`
}

// Routing modes (docs/contracts/config.md#routing).
const (
	RoutingOff     = "off"     // the router does not run
	RoutingSuggest = "suggest" // the router suggests a model per node; the node runs with the plan's
)

// Routing configures the router role.
type Routing struct {
	Mode string `yaml:"mode"` // off (the default) | suggest
}

// Suggests reports whether the router runs once per node.
func (r Routing) Suggests() bool { return r.Mode == RoutingSuggest }

func (r Routing) validate(rep report) {
	if r.Mode != "" && r.Mode != RoutingOff && r.Mode != RoutingSuggest {
		rep.add("routing.mode", fmt.Sprintf("unknown mode %q (want %s or %s)", r.Mode, RoutingOff, RoutingSuggest))
	}
}

// Values of guard.tests (ADR 0031).
const (
	GuardTestsOn  = "on"
	GuardTestsOff = "off"
)

// Guard switches the checks after a round that a project may turn off.
type Guard struct {
	Tests string `yaml:"tests"` // on (the default) | off: the guard of removed and disabled tests
}

// TestsOff reports whether the guard of removed and disabled tests is off.
func (g Guard) TestsOff() bool { return g.Tests == GuardTestsOff }

func (g Guard) validate(r report) {
	if g.Tests != "" && g.Tests != GuardTestsOn && g.Tests != GuardTestsOff {
		r.add("guard.tests", fmt.Sprintf("%q is not %s or %s", g.Tests, GuardTestsOn, GuardTestsOff))
	}
}

// Notify configures notifications (v0.3).
type Notify struct {
	Kind   string `yaml:"kind"`
	URLEnv string `yaml:"url_env"`
}

var (
	versionPattern = regexp.MustCompile(`^\d+\.\d+\.\d+$`)
	envName        = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	repoSegment    = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

func (c *Config) validate(r report) {
	if c.Version != 1 {
		r.add("version", fmt.Sprintf("unsupported version %d (want 1)", c.Version))
	}
	if c.Project.Name == "" {
		r.add("project.name", "required")
	}
	c.validateTracker(r)
	if c.Scheduler.MaxParallel < 0 {
		r.add("scheduler.max_parallel", "must not be negative")
	}
	if c.Scheduler.QueueWarn != nil && *c.Scheduler.QueueWarn < 0 {
		r.add("scheduler.queue_warn", "must not be negative")
	}
	for name, globs := range c.Areas {
		if len(globs) == 0 {
			r.add(join("areas", name), "area needs at least one glob")
		}
	}
	c.validateCodeMap(r)
	validateReferences(r, "references", c.References)
	validateContext(r, c.Context)
	secrets := c.credentialEnv()
	validateGates(r, "gates", c.Gates, secrets)
	validateGates(r, "milestone_gates", c.MilestoneGates, secrets)
	c.validateBudgets(r)
	c.Triage.validate(r)
	c.Routing.validate(r)
	c.Guard.validate(r)
	c.validateWorkspaceResources(r)
	for h, rt := range c.Runtimes {
		p := join("runtimes", string(h))
		if !h.known() {
			r.add(p, "unknown harness (want claude-code or opencode)")
		}
		if rt.MinVersion != "" && !versionPattern.MatchString(rt.MinVersion) {
			r.add(join(p, "min_version"), fmt.Sprintf("%q is not a version like 2.1.186", rt.MinVersion))
		}
		validateEnvAllow(r, join(p, "env_allow"), rt.EnvAllow, secrets)
		for i, name := range rt.Env {
			if !envName.MatchString(name) {
				r.add(idx(join(p, "env"), i), fmt.Sprintf("%q is not an environment variable name", name))
			}
		}
		if f := rt.FreeModels; f != "" && f != FreeModelsDeny && f != FreeModelsAllow {
			r.add(join(p, "free_models"), fmt.Sprintf("%q is not deny or allow", f))
		}
	}
	if d := c.Defaults; d.Harness != "" && d.Model != "" {
		if msg := checkPair(d.Harness, d.Model); msg != "" {
			r.add("defaults.model", msg)
		}
	} else if d.Harness != "" && !d.Harness.known() {
		r.add("defaults.harness", fmt.Sprintf("unknown harness %q (want claude-code or opencode)", d.Harness))
	}
	if n := c.Notify; n != nil && n.Kind != "log" && n.Kind != "ntfy" {
		r.add("notify.kind", fmt.Sprintf("unknown kind %q (want log or ntfy)", n.Kind))
	}
}

// validate checks the rules of the table: a unique name, a known action and
// numbers that are not negative. A rule that returns to the implementer is
// about the red gates, the only failure that has an output to return with.
func (t Triage) validate(r report) {
	seen := map[string]bool{}
	for i, rule := range t.Rules {
		p := idx("triage.rules", i)
		switch {
		case rule.Name == "":
			r.add(join(p, "name"), "required")
		case seen[rule.Name]:
			r.add(join(p, "name"), fmt.Sprintf("duplicate rule %q", rule.Name))
		}
		seen[rule.Name] = true
		if !slices.Contains(contracts.TriageActions(), string(rule.Action)) {
			r.add(join(p, "action"), fmt.Sprintf("unknown action %q (want %s)", rule.Action, strings.Join(contracts.TriageActions(), ", ")))
		}
		if rule.Action == contracts.TriageReturnImplementer && rule.Match.Cause != contracts.CauseGateFailed {
			r.add(join(p, "action"), "return_to_implementer needs match.cause: "+contracts.CauseGateFailed)
		}
		if rule.Max < 0 {
			r.add(join(p, "max"), "must not be negative")
		}
		if rule.Match.Repeat < 0 {
			r.add(join(p, "match.repeat"), "must not be negative")
		}
	}
}

func (c *Config) validateCodeMap(r report) {
	if a := c.CodeMap.Adapter; !slices.Contains([]string{"", "none", "cartog", "lsp"}, a) {
		r.add("code_map.adapter", fmt.Sprintf("unknown adapter %q (want none, cartog or lsp)", a))
	}
	for i, g := range c.CodeMap.Exclude {
		if err := glob.Valid(g); err != nil {
			r.add(idx("code_map.exclude", i), fmt.Sprintf("invalid glob %q: %v", g, err))
		}
	}
}

func (c *Config) validateTracker(r report) {
	t := c.Tracker
	switch t.Kind {
	case "github", "gitlab":
	case "":
		r.add("tracker.kind", "required")
	default:
		r.add("tracker.kind", fmt.Sprintf("unknown kind %q (want github or gitlab)", t.Kind))
	}
	if t.Repo == "" {
		r.add("tracker.repo", "required")
	} else if !validRepo(t.Kind, t.Repo) {
		want := "owner/name"
		if t.Kind == "gitlab" {
			want = "group/project"
		}
		r.add("tracker.repo", fmt.Sprintf("%q must look like %s", t.Repo, want))
	}
	if k := t.Auth.Kind; k != "" && k != "github_app" && k != "token" {
		r.add("tracker.auth.kind", fmt.Sprintf("unknown kind %q (want github_app or token)", k))
	} else if k == "github_app" && t.Kind == "gitlab" {
		r.add("tracker.auth.kind", "github_app is only valid when tracker.kind is github; GitLab uses token")
	}
	switch u, err := url.Parse(t.BaseURL); {
	case t.BaseURL == "":
	case t.Kind != "gitlab":
		r.add("tracker.base_url", "only valid when tracker.kind is gitlab")
	case err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.RawQuery != "" || u.Fragment != "":
		r.add("tracker.base_url", fmt.Sprintf("%q must be an http(s) URL like https://gitlab.example.com", t.BaseURL))
	}
	if env := t.Auth.TokenEnv; env != "" {
		switch {
		case t.Auth.Kind != "token":
			r.add("tracker.auth.token_env", "only valid when tracker.auth.kind is token")
		case !envName.MatchString(env):
			r.add("tracker.auth.token_env", fmt.Sprintf("%q is not an environment variable name", env))
		}
	}
	if t.PollInterval < 0 {
		r.add("tracker.poll_interval", "must not be negative")
	}
}

// validRepo accepts owner/name for GitHub and group[/subgroup]/project for GitLab.
func validRepo(kind, repo string) bool {
	parts := strings.Split(repo, "/")
	if kind != "gitlab" && len(parts) != 2 {
		return false
	}
	if len(parts) < 2 {
		return false
	}
	for _, p := range parts {
		if !repoSegment.MatchString(p) {
			return false
		}
	}
	return true
}

var (
	retentionDays = regexp.MustCompile(`^[0-9]+d$`)
	retentionSize = regexp.MustCompile(`^[0-9]+(MB|GB|TB)$`)
)

// validateWorkspaceResources checks secret_paths, control_paths, worktree, caches and retention.
func (c *Config) validateWorkspaceResources(r report) {
	for i, g := range c.SecretPaths {
		if glob.Valid(g) != nil {
			r.add(idx("secret_paths", i), fmt.Sprintf("%q is not a valid glob", g))
		}
	}
	for i, g := range c.ControlPaths {
		if glob.Valid(g) != nil {
			r.add(idx("control_paths", i), fmt.Sprintf("%q is not a valid glob", g))
		}
	}
	if c.Worktree.Timeout < 0 {
		r.add("worktree.timeout", "must not be negative")
	}
	validateEnvAllow(r, "worktree.env_allow", c.Worktree.EnvAllow, c.credentialEnv())
	for i, f := range c.Worktree.Include {
		if f == "" || path.IsAbs(f) || path.Clean(f) != f || strings.HasPrefix(f, "../") {
			r.add(idx("worktree.include", i), fmt.Sprintf("%q must be a clean path relative to the repository", f))
		}
	}
	for i, e := range c.Caches {
		if !slices.Contains(contracts.CacheEcosystems(), e) {
			r.add(idx("caches", i), fmt.Sprintf("unknown ecosystem %q (known: %s)", e, strings.Join(contracts.CacheEcosystems(), ", ")))
		}
	}
	ret := c.Retention
	if ret.Logs != "" && !retentionDays.MatchString(ret.Logs) {
		r.add("retention.logs", fmt.Sprintf("%q is not a duration in days like 90d", ret.Logs))
	}
	if ret.DiskWarn != "" && !retentionSize.MatchString(ret.DiskWarn) {
		r.add("retention.disk_warn", fmt.Sprintf("%q is not a size like 20GB", ret.DiskWarn))
	}
	if b := ret.DockerBuildCache; b != "" && b != "off" && !retentionSize.MatchString(b) {
		r.add("retention.docker_build_cache", fmt.Sprintf("%q is not a size like 10GB, or off", b))
	}
}

func (c *Config) validateBudgets(r report) {
	n, m := c.Budgets.Node, c.Budgets.Milestone
	if n.Attempts < 0 || n.Minutes < 0 || n.USD < 0 || (n.IdleMinutes != nil && *n.IdleMinutes < 0) {
		r.add("budgets.node", "limits must not be negative")
	}
	if m.USD < 0 || m.AlertAt < 0 {
		r.add("budgets.milestone", "limits must not be negative")
	}
}

// validateGates checks a gate list: unique names, and exactly one of a command
// (`run`) or the tracker's checks (`source: tracker`).
func validateGates(r report, path string, gates []Gate, secrets []string) {
	seen := map[string]bool{}
	for i, g := range gates {
		p := idx(path, i)
		switch {
		case g.Name == "":
			r.add(join(p, "name"), "required")
		case seen[g.Name]:
			r.add(join(p, "name"), fmt.Sprintf("duplicate gate %q", g.Name))
		}
		seen[g.Name] = true
		hasRun := g.Run != ""
		switch {
		case hasRun && g.Source != "":
			r.add(p, "set either run or source, not both")
		case !hasRun && g.Source == "":
			r.add(p, "needs run (a command) or source: tracker")
		case g.Source != "" && g.Source != "tracker":
			r.add(join(p, "source"), fmt.Sprintf("unknown source %q (want tracker)", g.Source))
		case g.Source == "tracker" && len(g.RequiredChecks) == 0:
			r.add(join(p, "required_checks"), "required when source is tracker")
		case hasRun && len(g.RequiredChecks) > 0:
			r.add(join(p, "required_checks"), "only valid with source: tracker")
		}
		if g.Timeout < 0 {
			r.add(join(p, "timeout"), "must not be negative")
		}
		switch {
		case g.Report != "" && !hasRun:
			r.add(join(p, "report"), "only valid with run")
		case g.Report != "" && !filepath.IsLocal(g.Report):
			r.add(join(p, "report"), fmt.Sprintf("%q must be a path inside the worktree", g.Report))
		}
		validateFormat(r, p, g)
		validateEnvAllow(r, join(p, "env_allow"), g.EnvAllow, secrets)
	}
}

// validateFormat checks the output format of a gate and its severity threshold.
func validateFormat(r report, p string, g Gate) {
	switch g.Format {
	case "", contracts.GateFormatJUnit, contracts.GateFormatLines, contracts.GateFormatSARIF:
	default:
		r.add(join(p, "format"), fmt.Sprintf("unknown format %q (want junit, sarif or lines)", g.Format))
	}
	switch {
	case g.Format != "" && g.Run == "":
		r.add(join(p, "format"), "only valid with run")
	case g.Format == contracts.GateFormatSARIF && g.Report == "":
		r.add(join(p, "report"), "required when format is sarif")
	}
	switch {
	case g.FailOn != "" && g.Format != contracts.GateFormatSARIF:
		r.add(join(p, "fail_on"), "only valid with format: sarif")
	case g.FailOn != "" && !contracts.SeverityKnown(g.FailOn):
		r.add(join(p, "fail_on"), fmt.Sprintf("unknown severity %q (want note, warning or error)", g.FailOn))
	}
}

// reservedEnv are variables Kluzo sets itself or keeps from agents and
// gates: an env_allow that names one would replace the synthetic HOME or hand
// out a credential (ADR 0024, item 3; security.md).
var reservedEnv = []string{"HOME", "PATH", "SSH_AUTH_SOCK", "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY", "DISABLE_AUTOUPDATER"}

// reservedEnvPrefixes are the families of reserved variables: git's own and Kluzo's.
var reservedEnvPrefixes = []string{"GIT_", "KLUZO_"}

// credentialEnv are the variables that hold Kluzo's own credentials.
func (c *Config) credentialEnv() []string {
	a := c.Tracker.Auth
	var out []string
	names := []string{a.TokenEnvName(c.Tracker.Kind), a.AppIDEnv, a.KeyFileEnv}
	if c.Notify != nil {
		names = append(names, c.Notify.URLEnv)
	}
	for _, n := range names {
		if n != "" {
			out = append(out, n)
		}
	}
	return out
}

// validateEnvAllow checks an env_allow list: environment variable names, each
// once, none reserved; secrets are the variables of Kluzo's own credentials.
func validateEnvAllow(r report, path string, names, secrets []string) {
	seen := map[string]bool{}
	for i, n := range names {
		reserved := slices.Contains(reservedEnv, n) || slices.Contains(secrets, n) ||
			slices.ContainsFunc(reservedEnvPrefixes, func(p string) bool { return strings.HasPrefix(n, p) })
		switch {
		case !envName.MatchString(n):
			r.add(idx(path, i), fmt.Sprintf("%q is not an environment variable name", n))
		case reserved:
			r.add(idx(path, i), fmt.Sprintf("%q is reserved to Kluzo: it would replace the session environment or pass a credential", n))
		case seen[n]:
			r.add(idx(path, i), fmt.Sprintf("duplicate variable %q", n))
		}
		seen[n] = true
	}
}

// validateReferences checks the shape of a references list: a path or glob
// relative to the repository, never absolute and never leaving it with "..".
// A note written as a one-line block scalar (note: |) ends in a line break,
// which is trimmed in place; a break inside the note is an error.
func validateReferences(r report, key string, refs []Reference) {
	for i := range refs {
		ref := &refs[i]
		ref.Note = strings.TrimRight(ref.Note, "\r\n")
		if strings.ContainsAny(ref.Note, "\r\n") {
			r.add(join(idx(key, i), "note"), "must be a single line")
		}
		p := join(idx(key, i), "path")
		if validatePath(r, p, ref.Path) && glob.Valid(ref.Path) != nil {
			r.add(p, fmt.Sprintf("%q is not a valid glob", ref.Path))
		}
	}
}

// validatePath reports a path that is empty, absolute or leaving the
// repository with "..", and says whether it is fine.
func validatePath(r report, key, path string) bool {
	switch {
	case strings.TrimSpace(path) == "":
		r.add(key, "required")
	case strings.HasPrefix(path, "/") || strings.HasPrefix(path, `\`) || filepath.IsAbs(path):
		r.add(key, fmt.Sprintf("%q must be relative to the repository, not absolute", path))
	case slices.Contains(strings.Split(filepath.ToSlash(path), "/"), ".."):
		r.add(key, fmt.Sprintf("%q must not leave the repository with ..", path))
	default:
		return true
	}
	return false
}

// validateContext checks the shape of the context list: a unique name, and
// either a repository with a full commit id or a folder of the project.
func validateContext(r report, items []ContextItem) {
	seen := map[string]bool{}
	for i, it := range items {
		k := func(f string) string { return join(idx("context", i), f) }
		switch {
		case !repoSegment.MatchString(it.Name) || it.Name == "." || it.Name == "..":
			r.add(k("name"), fmt.Sprintf("%q must be a directory name of letters, digits, . _ -", it.Name))
		case seen[it.Name]:
			r.add(k("name"), fmt.Sprintf("duplicate name %q", it.Name))
		}
		seen[it.Name] = true
		switch {
		case (it.Repo == "") == (it.Path == ""):
			r.add(idx("context", i), "needs either repo and commit, or path")
		case it.Repo != "":
			if strings.HasPrefix(it.Repo, "-") {
				r.add(k("repo"), "must not start with -")
			}
			if !contracts.IsFullCommitID(it.Commit) {
				r.add(k("commit"), fmt.Sprintf("%q is not a full commit id (40 or 64 lowercase hex digits): a branch or tag would not stay frozen", it.Commit))
			}
		default:
			if it.Commit != "" {
				r.add(k("commit"), "only a repo has a commit")
			}
			validatePath(r, k("path"), it.Path)
		}
	}
}

// checkReferences reports each reference that matches no file of files (the
// paths of a commit, slash-separated). A directory reference ("docs/") matches
// what is under it.
func checkReferences(r report, key string, refs []Reference, files []string) {
	for i, ref := range refs {
		if !referenceMatches(ref.Path, files) {
			r.add(join(idx(key, i), "path"), fmt.Sprintf("%q matches nothing in the base commit", ref.Path))
		}
	}
}

func referenceMatches(pattern string, files []string) bool {
	dir := strings.TrimSuffix(pattern, "/")
	return slices.ContainsFunc(files, func(f string) bool {
		return glob.Match(pattern, f) || glob.Match(dir, f) || glob.Match(dir+"/**", f)
	})
}

// CheckReferences checks that every reference of kluzo.yaml and of the roles
// matches a file of the base commit, given as the paths of its tree. The
// errors name the file, the line and the key.
func (p *Project) CheckReferences(files []string) Errors {
	var errs Errors
	if p.Config.src != nil {
		checkReferences(p.Config.src.report(&errs), "references", p.Config.References, files)
	}
	for _, name := range slices.Sorted(maps.Keys(p.Roles)) {
		if ro := p.Roles[name]; ro.src != nil {
			checkReferences(ro.src.report(&errs), "references", ro.References, files)
		}
	}
	return errs.sorted()
}
