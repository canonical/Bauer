package prompt

import (
	"strings"
	"testing"

	"bauer/internal/gdocs"
)

func TestBuildPRDescription_IncludesTemplateReferences(t *testing.T) {
	result := &gdocs.ProcessingResult{
		DocumentTitle: "Copy of example.com/page",
		DocumentID:    "doc-123",
		Metadata: &gdocs.MetadataTable{
			SuggestedUrl: "example.com/page",
		},
		GroupedSuggestions: []gdocs.LocationGroupedSuggestions{
			{},
			{},
		},
		ActionableSuggestions: []gdocs.ActionableSuggestion{
			{Change: gdocs.SuggestionChange{Type: "insert"}},
			{Change: gdocs.SuggestionChange{Type: "delete"}},
			{Change: gdocs.SuggestionChange{Type: "replace"}},
		},
	}

	body := BuildPRDescription(result, false)

	expected := []string{
		"Apply BAU Suggestions",
		"internal/prompt/templates/copy-docs-instructions.md",
		"internal/prompt/templates/vanilla-patterns.md",
		"Grouped locations: 2",
		"Atomic actionable suggestions: 3",
	}

	for _, e := range expected {
		if !contains(body, e) {
			t.Fatalf("expected PR description to contain %q", e)
		}
	}

	// The model applies the changes itself; mentioning @copilot would summon the
	// Copilot coding agent onto the PR.
	if contains(body, "@copilot") {
		t.Fatal("PR description must not mention @copilot")
	}
}

func TestAppendModelReport(t *testing.T) {
	body := AppendModelReport("# Title", "vendor/model", "  Changed **a.html**.  ")
	for _, e := range []string{"# Title", "## Model Report", "Model: `vendor/model`", "Changed **a.html**."} {
		if !contains(body, e) {
			t.Errorf("expected %q in %q", e, body)
		}
	}

	if got := AppendModelReport("# Title", "", ""); !contains(got, "did not provide a report") {
		t.Errorf("empty report should be called out, got %q", got)
	}

	long := AppendModelReport("# Title", "m", strings.Repeat("x", maxModelReportChars*2))
	if len(long) > maxModelReportChars+200 || !contains(long, "Report truncated") {
		t.Errorf("long report was not truncated (len=%d)", len(long))
	}
}

func TestBuildPRDescription_PageRefreshTemplateReference(t *testing.T) {
	result := &gdocs.ProcessingResult{
		DocumentTitle: "Doc",
		DocumentID:    "doc-abc",
	}

	body := BuildPRDescription(result, true)
	if !contains(body, "internal/prompt/templates/page-refresh-instructions.md") {
		t.Fatalf("expected page refresh template reference in PR description")
	}
}
