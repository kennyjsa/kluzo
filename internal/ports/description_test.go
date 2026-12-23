package ports_test

import (
	"errors"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/kennyjsa/kluzo/internal/contracts"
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

func TestDependsRefs(t *testing.T) {
	body := "Does it.\nDepende de: #12, #13\n  depende de : #14\nContrato: #15\nSee #16"
	want := []string{"12", "13", "14"}
	if diff := cmp.Diff(want, ports.DependsRefs(body)); diff != "" {
		t.Errorf("DependsRefs (-want +got):\n%s", diff)
	}
}

func TestDependenciesOf(t *testing.T) {
	body := "Depende de: #2, #3, #7\nContrato: #3, #4, #7"
	got := ports.DependenciesOf("7", []string{"1", "2"}, body)
	want := []ports.Dependency{
		{FromRef: "1", ToRef: "7", Kind: contracts.EdgeBlocks, Source: ports.SourceNative},
		{FromRef: "2", ToRef: "7", Kind: contracts.EdgeBlocks, Source: ports.SourceNative},
		{FromRef: "3", ToRef: "7", Kind: contracts.EdgeBlocks, Source: ports.SourceDescription},
		{FromRef: "3", ToRef: "7", Kind: contracts.EdgeContract, Source: ports.SourceDescription},
		{FromRef: "4", ToRef: "7", Kind: contracts.EdgeContract, Source: ports.SourceDescription},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("DependenciesOf (-want +got):\n%s", diff)
	}
}

func TestRefNumber(t *testing.T) {
	if n, err := ports.RefNumber("issue", "12"); err != nil || n != 12 {
		t.Errorf("RefNumber(12) = %d, %v", n, err)
	}
	for _, ref := range []string{"", "0", "-1", "v0.2"} {
		if _, err := ports.RefNumber("issue", ref); !errors.Is(err, ports.ErrInvalid) {
			t.Errorf("RefNumber(%q): err = %v, want ErrInvalid", ref, err)
		}
	}
}
