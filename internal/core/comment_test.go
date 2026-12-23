package core

import (
	"strings"
	"testing"

	"github.com/kennyjsa/kluzo/internal/contracts"
)

// AC1: the comment of a question carries the question, why, options, the
// quoted code and how to answer.
func TestQuestionComment(t *testing.T) {
	got := QuestionComment(contracts.QuestionAsked{QuestionID: "qs_1", Blocking: true, Question: "Can they see it?", Why: "Not in the criteria.",
		Options: []string{"No", "Yes"}, Snippet: &contracts.Snippet{File: "acl.go", Start: 12, End: 13, Text: "a := 1\n```\nb"}})
	for _, want := range []string{"qs_1", "blocked", "Can they see it?", "**Why:** Not in the criteria.", "1. No\n2. Yes", "`acl.go` lines 12-13", "````\na := 1\n```\nb\n````", "/kluzo answer qs_1"} {
		if !strings.Contains(got, want) {
			t.Errorf("comment lacks %q:\n%s", want, got)
		}
	}
	bare := QuestionComment(contracts.QuestionAsked{QuestionID: "qs_2", Question: "q", Why: "w"})
	if strings.Contains(bare, "Options") || strings.Contains(bare, "Code:") || strings.Contains(bare, "blocked") {
		t.Errorf("a bare question has no options, code or block:\n%s", bare)
	}
}
