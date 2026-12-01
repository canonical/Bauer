package prompt

import (
	"strings"
	"testing"

	"bauer/internal/gdocs"
)

func TestBuildPRDescription_DocumentSummary(t *testing.T) {
	result := &gdocs.ProcessingResult{
		DocumentTitle: "Copy of example.com/page",
		DocumentID:    "doc-123",
		TabID:         "t.1",
		Metadata:      &gdocs.MetadataTable{SuggestedUrl: "example.com/page"},
	}

	body := BuildPRDescription(result, false)

	expected := []string{
		"# Apply BAU Suggestions",
		"## Source Document",
		"Copy of example.com/page",
		"https://docs.google.com/document/d/doc-123/edit?tab=t.1",
		"Suggested URL: example.com/page",
		"Mode: copy-docs",
	}
	for _, e := range expected {
		if !contains(body, e) {
			t.Errorf("expected PR description to contain %q, got:\n%s", e, body)
		}
	}
	if contains(body, "{{") {
		t.Errorf("unreplaced template placeholder in:\n%s", body)
	}

	// The model applies the changes itself; mentioning @copilot would summon the
	// Copilot coding agent onto the PR.
	if contains(body, "@copilot") {
		t.Fatal("PR description must not mention @copilot")
	}
}

func TestBuildPRDescription_PageRefreshMode(t *testing.T) {
	body := BuildPRDescription(&gdocs.ProcessingResult{DocumentTitle: "Doc", DocumentID: "doc-abc"}, true)
	if !contains(body, "Mode: page-refresh") {
		t.Fatalf("expected page-refresh mode in PR description:\n%s", body)
	}
}

func TestBuildPRDescription_NilResult(t *testing.T) {
	if body := BuildPRDescription(nil, false); !contains(body, "No extraction result") {
		t.Errorf("got %q", body)
	}
}

func TestAddJiraTicket(t *testing.T) {
	const url = "https://warthogs.atlassian.net/browse/WD-1"

	got := AddJiraTicket("# T\n\n## Source Document\n\n- Title: Doc", url)
	if want := "# T\n\n## Source Document\n\n- Jira ticket: " + url + "\n- Title: Doc"; got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}

	if got := AddJiraTicket("# T\n", url); got != "# T\n\n- Jira ticket: "+url+"\n" {
		t.Errorf("without a Source Document section, got %q", got)
	}

	const body = "# T\n\n## Source Document\n\n- Title: Doc"
	if got := AddJiraTicket(body, "  "); got != body {
		t.Errorf("an empty URL must leave the body unchanged, got %q", got)
	}
}

func TestAppendModelReport(t *testing.T) {
	const base = "# Title\n\n## Source Document\n\n- Title: Doc"

	t.Run("structured report fills Done and QA", func(t *testing.T) {
		report := "## Done\n- Changed **a.html** heading.\n\n## QA\n- Open /page and check the heading."
		got := AppendModelReport(base, "vendor/model", report)

		want := base + "\n\n## Done\n\n- Changed **a.html** heading.\n\n_Applied by `vendor/model`._\n\n## QA\n\n- Open /page and check the heading.\n"
		if got != want {
			t.Errorf("got:\n%s\nwant:\n%s", got, want)
		}
		if contains(got, "Model Report") {
			t.Error("the trailing Model Report section must be gone")
		}
	})

	t.Run("document summary comes first and sections keep their order", func(t *testing.T) {
		got := AppendModelReport(base, "m", "## Done\n- x\n## QA\n- y")
		src, done, qa := strings.Index(got, "## Source Document"), strings.Index(got, "## Done"), strings.Index(got, "## QA")
		if !(src >= 0 && src < done && done < qa) {
			t.Errorf("unexpected section order (source=%d done=%d qa=%d):\n%s", src, done, qa, got)
		}
	})

	t.Run("heading variants are accepted", func(t *testing.T) {
		got := AppendModelReport(base, "", "### done\n- x\n### QA\n- y")
		if !contains(got, "## Done\n\n- x\n\n## QA\n\n- y") {
			t.Errorf("got:\n%s", got)
		}
	})

	t.Run("free text without headings is kept under Done with default QA", func(t *testing.T) {
		got := AppendModelReport(base, "", "Updated the hero heading.")
		if !contains(got, "## Done\n\nUpdated the hero heading.") {
			t.Errorf("free text lost:\n%s", got)
		}
		if !contains(got, "## QA\n\n"+defaultQASteps) {
			t.Errorf("expected default QA steps:\n%s", got)
		}
	})

	t.Run("unknown headings stay in Done", func(t *testing.T) {
		got := AppendModelReport(base, "", "## Done\n- x\n\n## Notes\n- keep me\n\n## QA\n- y")
		if !contains(got, "- keep me") || strings.Index(got, "- keep me") > strings.Index(got, "## QA") {
			t.Errorf("unknown section was dropped or misplaced:\n%s", got)
		}
	})

	t.Run("empty report is called out", func(t *testing.T) {
		got := AppendModelReport(base, "", "")
		if !contains(got, "did not provide a summary") || !contains(got, defaultQASteps) {
			t.Errorf("got:\n%s", got)
		}
	})

	t.Run("long sections are truncated", func(t *testing.T) {
		got := AppendModelReport(base, "m", "## Done\n"+strings.Repeat("x", maxModelReportChars*2)+"\n## QA\n"+strings.Repeat("y", maxModelReportChars*2))
		if len(got) > 2*maxModelReportChars+500 || strings.Count(got, "_Truncated._") != 2 {
			t.Errorf("sections not truncated (len=%d)", len(got))
		}
	})
}
