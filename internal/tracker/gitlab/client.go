package gitlab

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/kennyjsa/kluzo/internal/platform/clock"
	"github.com/kennyjsa/kluzo/internal/platform/redact"
	"github.com/kennyjsa/kluzo/internal/ports"
)

const (
	pageSize           = 100
	defaultBaseURL     = "https://gitlab.com"
	defaultMaxWait     = 15 * time.Minute
	defaultHTTPTimeout = 30 * time.Second
	defaultCITimeout   = 30 * time.Minute
	defaultCIInterval  = 30 * time.Second
)

// Options configure New. Only Project and Token are required.
type Options struct {
	// Project is the path ("group/name") or the numeric id of the project.
	Project string
	// Token is a personal, project or group access token.
	Token string

	// BaseURL is the instance root (self-managed GitLab, or a test server).
	// Empty means https://gitlab.com.
	BaseURL string
	// HTTPClient carries the requests (a test server's client). Empty means a
	// client with a timeout.
	HTTPClient *http.Client
	// Clock and Sleep are used to wait out rate limits; the defaults are the
	// system clock and a timer.
	Clock clock.Clock
	Sleep func(ctx context.Context, d time.Duration) error
	// MaxRateLimitWait is the longest pause the adapter accepts for a rate
	// limit before returning the refusal. Zero means 15 minutes.
	MaxRateLimitWait time.Duration
	Logger           *slog.Logger
	// CITimeout is the longest WaitChecks waits for the checks of a commit to
	// settle. Zero means 30 minutes.
	CITimeout time.Duration
	// CIPollInterval is the pause between two reads of the checks. Zero means
	// 30 seconds.
	CIPollInterval time.Duration
}

// Adapter reads one GitLab project.
type Adapter struct {
	http     *http.Client
	root     string // https://host/api/v4/projects/<escaped project>
	token    string
	redactor *redact.Redactor

	clock      clock.Clock
	sleep      func(ctx context.Context, d time.Duration) error
	ciTimeout  time.Duration
	ciInterval time.Duration
}

// New builds the adapter. It makes no request.
func New(opts Options) (*Adapter, error) {
	if opts.Project == "" {
		return nil, errors.New("gitlab project must be a path (group/name) or a numeric id")
	}
	if opts.Token == "" {
		return nil, errors.New("gitlab auth: token is empty")
	}
	base := opts.BaseURL
	if base == "" {
		base = defaultBaseURL
	}
	u, err := url.Parse(strings.TrimRight(base, "/"))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("gitlab base url %q is not a valid url", base)
	}
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: defaultHTTPTimeout}
	}
	inner := client.Transport
	if inner == nil {
		inner = http.DefaultTransport
	}
	limiter := &rateLimiter{base: inner, clock: opts.Clock, sleep: opts.Sleep, maxWait: opts.MaxRateLimitWait, log: opts.Logger}
	if limiter.clock == nil {
		limiter.clock = clock.System{}
	}
	if limiter.sleep == nil {
		limiter.sleep = clock.Sleep
	}
	if limiter.maxWait == 0 {
		limiter.maxWait = defaultMaxWait
	}
	if limiter.log == nil {
		limiter.log = slog.Default()
	}
	return &Adapter{
		http:     &http.Client{Transport: limiter, Timeout: client.Timeout},
		root:     u.String() + "/api/v4/projects/" + url.PathEscape(opts.Project),
		token:    opts.Token,
		redactor: redact.New(opts.Token),

		clock: limiter.clock, sleep: limiter.sleep,
		ciTimeout:  cmp.Or(opts.CITimeout, defaultCITimeout),
		ciInterval: cmp.Or(opts.CIPollInterval, defaultCIInterval),
	}, nil
}

// apiError is a response that was not a success.
type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string { return fmt.Sprintf("status %d: %s", e.Status, e.Message) }

// get decodes the JSON answer of GET path (relative to the project) into out
// and returns the next page number, 0 at the last page.
func (a *Adapter) get(ctx context.Context, path string, query url.Values, out any) (next int, err error) {
	target := path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	return a.do(ctx, http.MethodGet, target, nil, out)
}

// send makes a POST or PUT of the JSON form of in to path and decodes the
// answer into out.
func (a *Adapter) send(ctx context.Context, method, path string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	_, err = a.do(ctx, method, path, body, out)
	return err
}

func (a *Adapter) do(ctx context.Context, method, path string, payload []byte, out any) (next int, err error) {
	var reader io.Reader
	if payload != nil {
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.root+path, reader)
	if err != nil {
		return 0, err
	}
	req.Header.Set("PRIVATE-TOKEN", a.token)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, err
	}
	if resp.StatusCode/100 != 2 {
		return 0, &apiError{Status: resp.StatusCode, Message: strings.TrimSpace(string(body))}
	}
	if err := json.Unmarshal(body, out); err != nil {
		return 0, fmt.Errorf("decode %s: %w", path, err)
	}
	next, _ = strconv.Atoi(resp.Header.Get("X-Next-Page"))
	return next, nil
}

// list reads every page of a list endpoint.
func list[T any](ctx context.Context, a *Adapter, path string, query url.Values) ([]T, error) {
	var all []T
	q := url.Values{"per_page": {strconv.Itoa(pageSize)}}
	for k, v := range query {
		q[k] = v
	}
	for page := 1; page != 0; {
		q.Set("page", strconv.Itoa(page))
		var batch []T
		next, err := a.get(ctx, path, q, &batch)
		if err != nil {
			return nil, err
		}
		all, page = append(all, batch...), next
	}
	return all, nil
}

// fail classifies an error into the port errors and masks the token in its
// message. A rate limit or a server error stays unclassified, which the outbox
// treats as retryable.
func (a *Adapter) fail(op string, err error) error {
	if err == nil {
		return nil
	}
	var class error
	var api *apiError
	if errors.As(err, &api) {
		switch api.Status {
		case http.StatusNotFound:
			class = ports.ErrNotFound
		case http.StatusUnauthorized, http.StatusForbidden:
			class = ports.ErrPermanent
		case http.StatusBadRequest, http.StatusUnprocessableEntity:
			class = ports.ErrInvalid
		}
	}
	if class == nil {
		return a.redactor.Error(fmt.Errorf("gitlab %s: %w", op, err))
	}
	return a.redactor.Error(fmt.Errorf("gitlab %s: %w: %w", op, class, err))
}

func isStatus(err error, status int) bool {
	var api *apiError
	return errors.As(err, &api) && api.Status == status
}
