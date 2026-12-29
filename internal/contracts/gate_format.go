package contracts

// Output formats of a gate that wraps an external checker (kluzo.yaml, gates[].format).
const (
	GateFormatJUnit = "junit"
	GateFormatSARIF = "sarif"
	GateFormatLines = "lines"
)

// Severities of gates[].fail_on, the SARIF levels in ascending order.
const (
	SeverityNote    = "note"
	SeverityWarning = "warning"
	SeverityError   = "error"
)

// SeverityKnown reports whether s is a severity fail_on accepts.
func SeverityKnown(s string) bool {
	return s == SeverityNote || s == SeverityWarning || s == SeverityError
}
