package claudecode

import (
	"slices"
	"strings"

	"github.com/kennyjsa/kluzo/internal/config"
	"github.com/kennyjsa/kluzo/internal/contracts"
	"github.com/kennyjsa/kluzo/internal/ports"
)

// msgUsage is the usage the stream attached to one assistant message.
type msgUsage struct {
	model                                string
	input, output, cacheRead, cacheWrite int64
}

// price is USD per million tokens.
type price struct{ input, output, cacheRead, cacheWrite float64 }

// prices estimate what the harness would have reported, by model family. They
// are used only when the session ends without a result message, so the cost
// already paid still reaches the journal; the result message wins when it exists.
var prices = map[string]price{
	"haiku":  {1, 5, 0.10, 1.25},
	"sonnet": {3, 15, 0.30, 3.75},
	"opus":   {15, 75, 1.50, 18.75},
}

// priceOf picks the family named in the model id; an unknown model is priced
// as the most expensive family, so the estimate never hides a cost.
func priceOf(model string) price {
	for family, p := range prices {
		if strings.Contains(model, family) {
			return p
		}
	}
	return prices["opus"]
}

// pendingTurn is the assistant message whose turn has not ended: its usage
// and the tools it called, whose responses arrive in the next lines.
type pendingTurn struct {
	n     int
	usage msgUsage
	tools []contracts.TurnTool
}

// toolSlot is the tool of a turn that a tool_use id stands for.
type toolSlot struct {
	turn *pendingTurn
	i    int
}

// flush ends the pending turn: one turn event, none when there is no turn.
func (t *tracker) flush() []ports.Event {
	p := t.turn
	if p == nil {
		return nil
	}
	t.turn = nil
	tools := p.tools
	if tools == nil {
		tools = []contracts.TurnTool{}
	}
	return []ports.Event{ports.NewEvent(contracts.EventTurn, contracts.Turn{
		N: p.n, InputTokens: p.usage.input, CacheReadTokens: p.usage.cacheRead, CacheCreationTokens: p.usage.cacheWrite,
		OutputTokens: p.usage.output, Tools: tools,
	})}
}

// estimate is the usage of the session as the assistant messages of the stream
// report it, with the cost priced by model.
func (t *tracker) estimate() ports.Usage {
	u := ports.Usage{Turns: int64(t.turns), Models: []contracts.ModelUsage{}}
	per := map[string]*contracts.ModelUsage{}
	for _, m := range t.usage {
		p := priceOf(m.model)
		micros := config.USDMicros((float64(m.input)*p.input + float64(m.output)*p.output + float64(m.cacheRead)*p.cacheRead + float64(m.cacheWrite)*p.cacheWrite) / 1e6)
		u.InputTokens += m.input
		u.OutputTokens += m.output
		u.CacheReadTokens += m.cacheRead
		u.CacheCreationTokens += m.cacheWrite
		u.CostUSD += micros
		mu := per[m.model]
		if mu == nil {
			mu = &contracts.ModelUsage{Model: m.model}
			per[m.model] = mu
		}
		mu.InputTokens += m.input
		mu.OutputTokens += m.output
		mu.CacheReadTokens += m.cacheRead
		mu.CacheCreationTokens += m.cacheWrite
		mu.CostUSDMicros += micros
	}
	for _, mu := range per {
		u.Models = append(u.Models, *mu)
	}
	slices.SortFunc(u.Models, func(a, b contracts.ModelUsage) int { return strings.Compare(a.Model, b.Model) })
	return u
}
