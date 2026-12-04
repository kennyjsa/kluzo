package ports_test

import (
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/kennyjsa/kluzo/internal/ports"
)

func TestParseContractLines(t *testing.T) {
	body := "text\r\nContrato: #12, #13\r\n  contract : see #4 and #5\nContract: soon\nnot Contract: #9\nContrato:"
	want := []ports.ContractLine{
		{Line: 2, Text: "Contrato: #12, #13", Refs: []string{"12", "13"}},
		{Line: 3, Text: "contract : see #4 and #5", Refs: []string{"4", "5"}},
		{Line: 4, Text: "Contract: soon"},
		{Line: 6, Text: "Contrato:"},
	}
	if diff := cmp.Diff(want, ports.ParseContractLines(body)); diff != "" {
		t.Errorf("ParseContractLines (-want +got):\n%s", diff)
	}
	if got := ports.RemoveContractLines("a\nContract: #1\nb"); got != "a\nb" {
		t.Errorf("RemoveContractLines = %q", got)
	}
}
