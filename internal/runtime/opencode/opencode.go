// Package opencode runs agent sessions on the local service of OpenCode 2.x
// (F24). It talks to the service over HTTP and server-sent events, never to
// the CLI or the API of OpenCode 1.x. It builds the restricted session, a
// synthetic environment, normalizes the stream into the events of
// docs/contracts/events.md and classifies how the session ended, like the
// claude-code adapter. It decides nothing about what to do next.
package opencode

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/platform/clock"
	"github.com/kennyjsa/kluzo/internal/platform/sessionenv"
	"github.com/kennyjsa/kluzo/internal/platform/version"
	"github.com/kennyjsa/kluzo/internal/ports"
)

// Name is the harness name in kluzo.yaml.
const Name = "opencode"

// MajorVersion is the only major version of the service the adapter speaks:
// the 2.x rewrite. The 1.x API and plugins are not supported.
const MajorVersion = "2"

// DefaultMinVersion is the oldest 2.x service the adapter supports.
const DefaultMinVersion = "2.0.0"

// DefaultURL is where the local service listens by default.
const DefaultURL = "http://127.0.0.1:4096"

// ErrFreeModel is returned when a free model is asked for and
// runtimes.opencode.free_models is not allow: a free model may use the data
// for training, so it only runs where the project accepts that.
var ErrFreeModel = fmt.Errorf("free models are denied (set runtimes.opencode.free_models: allow): %w", ports.ErrPermanent)

// Config configures the adapter.
type Config struct {
	URL        string // base URL of the local service; default DefaultURL
	MinVersion string // default DefaultMinVersion
	HTTP       *http.Client
	// Home is the synthetic HOME of the workspace.
	Home string
	// LogDir receives the raw stream of each session, redacted.
	LogDir string
	// ParentEnv is the environment of Kluzo; only PATH, LANG, EnvAllow and
	// ProviderEnv are read.
	ParentEnv []string
	EnvAllow  []string // runtimes.opencode.env_allow
	// ProviderEnv names the variables with the provider and its credential
	// (runtimes.opencode.env); the sessions get them and Check needs them set.
	ProviderEnv []string
	// FreeModels is runtimes.opencode.free_models: deny (the default) or allow.
	FreeModels string
	// Secrets are further values to mask in logs and events.
	Secrets []string
	Clock   clock.Clock
}

// Runtime implements ports.Runtime on the OpenCode 2.x service.
type Runtime struct {
	cfg    Config
	client *client
}

var _ ports.Runtime = (*Runtime)(nil)

// New returns the adapter with the defaults filled in.
func New(cfg Config) *Runtime {
	if cfg.URL == "" {
		cfg.URL = DefaultURL
	}
	if cfg.MinVersion == "" {
		cfg.MinVersion = DefaultMinVersion
	}
	if cfg.Clock == nil {
		cfg.Clock = clock.System{}
	}
	if cfg.HTTP == nil {
		cfg.HTTP = &http.Client{}
	}
	return &Runtime{cfg: cfg, client: &client{base: strings.TrimRight(cfg.URL, "/"), http: cfg.HTTP}}
}

// Name implements ports.Runtime.
func (*Runtime) Name() string { return Name }

// credentials are the values of the provider variables, which the sessions
// get and the logs must not show.
func (rt *Runtime) credentials() map[string]string {
	out := map[string]string{}
	for _, kv := range rt.cfg.ParentEnv {
		if k, v, ok := strings.Cut(kv, "="); ok && slices.Contains(rt.cfg.ProviderEnv, k) && v != "" {
			out[k] = v
		}
	}
	return out
}

// env is the synthetic environment of a session: the provider variables go
// last, so no project variable can replace them.
func (rt *Runtime) env(spec ports.SessionSpec) []string {
	extra := sessionenv.Merge(spec.Env, rt.credentials())
	return sessionenv.Build(sessionenv.Spec{Parent: rt.cfg.ParentEnv, Home: rt.cfg.Home, Allow: rt.cfg.EnvAllow, Extra: extra})
}

// Check implements ports.Runtime: it asks the service for its version, which
// must be 2.x and at least the minimum, and confirms every declared provider
// variable is set. It never reads a value into its answer.
func (rt *Runtime) Check(ctx context.Context) (ports.RuntimeInfo, error) {
	var info ports.RuntimeInfo
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	v, err := rt.client.version(ctx)
	if err != nil {
		return info, fmt.Errorf("%w: the OpenCode service at %s does not answer (start it with `opencode serve`): %w", ports.ErrRuntimeMissing, rt.cfg.URL, err)
	}
	info.Version = version.Find(v)
	var problems []error
	switch {
	case info.Version == "":
		problems = append(problems, fmt.Errorf("%w: cannot read a version from %q", ports.ErrRuntimeVersion, v))
	case strings.Split(info.Version, ".")[0] != MajorVersion:
		problems = append(problems, fmt.Errorf("%w: OpenCode %s is running, kluzo speaks only %s.x", ports.ErrRuntimeVersion, info.Version, MajorVersion))
	case version.Compare(info.Version, rt.cfg.MinVersion) < 0:
		problems = append(problems, fmt.Errorf("%w: OpenCode %s is running, kluzo needs %s or newer", ports.ErrRuntimeVersion, info.Version, rt.cfg.MinVersion))
	}
	have := rt.credentials()
	var missing []string
	for _, name := range rt.cfg.ProviderEnv {
		if have[name] == "" {
			missing = append(missing, name)
		}
	}
	switch {
	case len(rt.cfg.ProviderEnv) == 0:
		problems = append(problems, fmt.Errorf("%w: declare the provider variables in runtimes.opencode.env", ports.ErrRuntimeAuth))
	case len(missing) > 0:
		problems = append(problems, fmt.Errorf("%w: set %s in the environment of Kluzo", ports.ErrRuntimeAuth, strings.Join(missing, ", ")))
	default:
		info.Authenticated, info.AuthSource = true, "env:"+strings.Join(rt.cfg.ProviderEnv, ",")
	}
	return info, errors.Join(problems...)
}

// refPrefix starts every harness ref this adapter hands out.
const refPrefix = "opencode/"

// Start implements ports.Runtime.
func (rt *Runtime) Start(ctx context.Context, spec ports.SessionSpec) (ports.Session, error) {
	return rt.begin(ctx, spec, "", false)
}

// Resume implements ports.Runtime. harnessRef is "opencode/<id>/<fingerprint>".
func (rt *Runtime) Resume(ctx context.Context, harnessRef string, spec ports.SessionSpec) (ports.Session, error) {
	parts := strings.Split(strings.TrimPrefix(harnessRef, refPrefix), "/")
	if !strings.HasPrefix(harnessRef, refPrefix) || len(parts) != 2 {
		return nil, fmt.Errorf("resume %q: not an opencode session ref: %w", harnessRef, ports.ErrInvalid)
	}
	return rt.begin(ctx, spec, harnessRef, true)
}

func (rt *Runtime) begin(ctx context.Context, spec ports.SessionSpec, ref string, resume bool) (ports.Session, error) {
	if spec.HookEndpoint == "" || spec.Hooked == nil {
		return nil, ports.ErrNoGuard
	}
	if config.FreeModel(spec.Role.Model) && rt.cfg.FreeModels != config.FreeModelsAllow {
		return nil, fmt.Errorf("model %s: %w", spec.Role.Model, ErrFreeModel)
	}
	ts, err := mapTools(spec.Role.Tools, spec.Verify, spec.MCPTools)
	if err != nil {
		return nil, err
	}
	id := harnessID(spec.SessionID, spec.Counter)
	req := rt.createRequest(spec, ts)
	fp := fingerprint(spec, req)
	if resume {
		var want string
		id, want, _ = strings.Cut(strings.TrimPrefix(ref, refPrefix), "/")
		if fp != want {
			return nil, fmt.Errorf("resume %s: %w", id, ports.ErrResumeMismatch)
		}
	}
	req.ID, req.Resume = id, resume
	return rt.launch(ctx, spec, refPrefix+id+"/"+fp, ts, req)
}

// harnessID names the service session of one Kluzo session and counter.
func harnessID(sessionID string, counter int) string {
	return fmt.Sprintf("%s-%d", sessionID, counter)
}

// fingerprint identifies what a resume must keep: the segments, the working
// directory and the request without its id and limits.
func fingerprint(spec ports.SessionSpec, req createRequest) string {
	req.ID, req.Resume, req.MaxTurns, req.MaxBudgetUSD = "", false, 0, 0
	h := sha256.New()
	for _, part := range []string{spec.Segments.Protocol, spec.Segments.Role, spec.Segments.Rules, spec.Workdir, req.fingerprintText()} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}
