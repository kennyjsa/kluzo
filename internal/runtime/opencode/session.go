package opencode

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/platform/redact"
	"github.com/kennyjsa/kluzo/internal/platform/sessionlog"
	"github.com/kennyjsa/kluzo/internal/ports"
)

// eventBuffer is how many events wait for a slow reader before the stream
// stops being consumed (see ports.Session).
const eventBuffer = 4096

// requestTimeout bounds each call to the service that is not the stream.
const requestTimeout = 30 * time.Second

type session struct {
	ref     string
	id      string
	spec    ports.SessionSpec
	client  *client
	started time.Time
	now     func() time.Time
	log     *os.File
	rd      *redact.Redactor
	t       *tracker
	body    io.Closer // the event stream

	events chan ports.Event
	done   chan struct{}

	mu        sync.Mutex // guards the fields below
	cancelled bool
	timedOut  bool
	abort     *abort
	result    ports.Result
}

var _ ports.Session = (*session)(nil)

// launch opens the session in the service, subscribes to its events, sends the
// task and starts the goroutine that reads the stream.
func (rt *Runtime) launch(ctx context.Context, spec ports.SessionSpec, ref string, ts toolSet, req createRequest) (*session, error) {
	logf, err := sessionlog.Open(rt.cfg.LogDir, spec.SessionID)
	if err != nil {
		return nil, err
	}
	// The stream outlives ctx, which only matters to stop the session when its owner goes away.
	fail := func(err error) (*session, error) {
		_ = logf.Close()
		return nil, err
	}
	callCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	if err := rt.client.open(callCtx, req); err != nil {
		return fail(fmt.Errorf("open the session: %w", err))
	}
	body, err := rt.client.events(context.WithoutCancel(ctx), req.ID)
	if err != nil {
		return fail(fmt.Errorf("subscribe to the session: %w", err))
	}
	secrets := append(append([]string{}, rt.cfg.Secrets...), spec.MCPToken)
	for _, v := range rt.credentials() {
		secrets = append(secrets, v)
	}
	rd := redact.New(secrets...)
	s := &session{
		ref: ref, id: req.ID, spec: spec, client: rt.client, now: rt.cfg.Clock.Now, started: rt.cfg.Clock.Now(),
		log: logf, rd: rd, body: body,
		t:      newTracker(spec, rt.Name(), ts.expectedInit(), rd.String, rt.cfg.Clock.Now),
		events: make(chan ports.Event, eventBuffer), done: make(chan struct{}),
	}
	go s.pump(body)
	if spec.Timeout > 0 {
		timer := time.AfterFunc(spec.Timeout, func() {
			s.mu.Lock()
			s.timedOut = true
			s.mu.Unlock()
			s.stop()
		})
		go func() { <-s.done; timer.Stop() }()
	}
	go func() {
		select {
		case <-ctx.Done():
			_ = s.Cancel()
		case <-s.done:
		}
	}()
	if err := s.Send(callCtx, spec.Prompt); err != nil {
		_ = s.Cancel()
		return nil, fmt.Errorf("send the task: %w", err)
	}
	return s, nil
}

// stop aborts the session in the service and closes the stream, which ends
// the pump.
func (s *session) stop() {
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	_ = s.client.abort(ctx, s.id)
	_ = s.body.Close()
}

// pump reads the stream until the service ends the session or closes it,
// normalizes it, then classifies the end of the session.
func (s *session) pump(body io.Reader) {
	defer close(s.done)
	defer close(s.events)
	r := bufio.NewReaderSize(body, 1<<20)
	for s.t.end == nil {
		raw, err := r.ReadString('\n')
		if data, ok := strings.CutPrefix(strings.TrimSpace(raw), "data:"); ok {
			s.line([]byte(strings.TrimSpace(data)))
		}
		if err != nil {
			break
		}
	}
	_ = s.body.Close()
	_ = s.log.Close()

	s.mu.Lock()
	o := outcome{abort: s.abort, cancelled: s.cancelled, timedOut: s.timedOut, end: s.t.end, t: s.t}
	s.mu.Unlock()
	if s.spec.Accepted != nil {
		if raw, ok := s.spec.Accepted(); ok {
			o.accepted = raw
		}
	}
	for _, ev := range s.t.flush() { // the last turn of a stream that had no end message
		s.emit(ev)
	}
	res := classify(o)
	fin := contracts.SessionFinished{
		State: res.State, Cause: string(res.Cause), DurationMS: s.now().Sub(s.started).Milliseconds(), CostUSDMicros: res.CostUSD,
		Tokens: contracts.Tokens{Input: res.Session.InputTokens, Output: res.Session.OutputTokens, CacheRead: res.Session.CacheReadTokens, CacheCreation: res.Session.CacheCreationTokens},
		Turns:  res.Session.Turns,
	}
	if res.State == ports.StateFinished {
		fin.Result = res.Raw
	}
	s.emit(ports.NewEvent(contracts.EventSessionFinished, fin))
	s.mu.Lock()
	s.result = res
	s.mu.Unlock()
}

// line logs a raw message (redacted) and processes it.
func (s *session) line(raw []byte) {
	_, _ = s.log.WriteString(s.rd.String(string(raw)) + "\n")
	evs, ab := s.t.handle(raw)
	for _, ev := range evs {
		s.emit(ev)
	}
	if ab == nil {
		return
	}
	s.mu.Lock()
	first := s.abort == nil
	if first {
		s.abort = ab
	}
	s.mu.Unlock()
	if first {
		go s.stop()
	}
}

// emit delivers an event, never dropping one: a reader that stops reading
// stops the session, as documented on ports.Session.
func (s *session) emit(ev ports.Event) { s.events <- ev }

// HarnessRef implements ports.Session.
func (s *session) HarnessRef() string { return s.ref }

// Events implements ports.Session.
func (s *session) Events() <-chan ports.Event { return s.events }

// Wait implements ports.Session.
func (s *session) Wait() (ports.Result, error) {
	<-s.done
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.result, nil
}

// errEnded is returned by Send once the session cannot take messages.
var errEnded = errors.New("the session has ended")

// Send implements ports.Session.
func (s *session) Send(ctx context.Context, msg string) error {
	select {
	case <-s.done:
		return errEnded
	default:
	}
	if err := s.client.message(ctx, s.id, msg); err != nil {
		return fmt.Errorf("write to the session: %w", err)
	}
	return nil
}

// Cancel implements ports.Session.
func (s *session) Cancel() error {
	select {
	case <-s.done:
		return nil
	default:
	}
	s.mu.Lock()
	s.cancelled = true
	s.mu.Unlock()
	s.stop()
	return nil
}
