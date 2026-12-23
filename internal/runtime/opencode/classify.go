package opencode

import (
	"encoding/json"
	"fmt"

	"github.com/kennyjsa/kluzo/internal/ports"
)

// outcome is everything known when the stream has ended.
type outcome struct {
	accepted  json.RawMessage // the kluzo_result the MCP server accepted, if any
	abort     *abort          // why Kluzo stopped the session, if it did
	cancelled bool            // the caller asked to stop
	timedOut  bool
	end       *ended // the session.end message of the stream
	t         *tracker
}

// classify decides how the session ended, with the same precedence as the
// claude-code adapter (ADR 0024, item 7): a kluzo_result accepted by the
// server wins over any later error; only a failure of the safety checks of the
// session (CauseGuard) beats it.
func classify(o outcome) ports.Result {
	session := o.t.sessionUsage()
	res := ports.Result{
		Turns: o.t.turns, Unknown: o.t.unknown, Version: o.t.version,
		CostUSD: session.CostUSD, Session: session, Cumulative: o.t.prior.Plus(session),
	}
	fail := func(cause ports.Cause, detail string) ports.Result {
		res.State, res.Cause, res.Detail = ports.StateFailed, cause, o.t.redact(detail)
		return res
	}
	switch {
	case o.abort != nil && o.abort.cause == ports.CauseGuard:
		return fail(o.abort.cause, o.abort.detail)
	case o.accepted != nil:
		res.State, res.Raw = ports.StateFinished, o.accepted
		return res
	case o.cancelled:
		res.State = ports.StateCancelled
		return res
	case o.timedOut:
		res.State = ports.StateTimeout
		return res
	case o.abort != nil:
		return fail(o.abort.cause, o.abort.detail)
	case o.end == nil:
		return fail(ports.CauseRuntime, "the stream of the OpenCode service closed without a session.end")
	}
	e := o.end
	detail := fmt.Sprintf("%s (API status %d): %s", e.Status, e.ErrorStatus, e.Text)
	switch {
	case e.Status == "max_turns":
		return fail(ports.CauseMaxTurns, detail)
	case e.Status == "budget":
		return fail(ports.CauseBudget, detail)
	case e.Status == "refusal":
		return fail(ports.CauseRefusal, detail)
	case e.ErrorStatus == 401 || e.ErrorStatus == 403:
		return fail(ports.CauseAuth, detail)
	case e.ErrorStatus == 429 || e.ErrorStatus == 529:
		return fail(ports.CauseRateLimit, detail)
	case e.Status == "completed":
		return fail(ports.CauseNoResult, "the session ended without an accepted kluzo_result")
	}
	return fail(ports.CauseRuntime, detail)
}
