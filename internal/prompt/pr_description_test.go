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

	t.Run("structured report fills Done and the checklist's additional steps", func(t *testing.T) {
		report := "## Done\n- Changed **a.html** heading.\n\n## QA\n- Open /page and check the heading."
		got := AppendModelReport(base, "vendor/model", report, "", "")

		if !contains(got, "## Done\n\n- Changed **a.html** heading.\n\n_Applied by `vendor/model`._\n\n## QA\n\n") {
			t.Errorf("unexpected Done section:\n%s", got)
		}
		if !strings.HasSuffix(got, "- Open /page and check the heading.\n") {
			t.Errorf("model steps should end the QA section:\n%s", got)
		}
		if contains(got, "Model Report") {
			t.Error("the trailing Model Report section must be gone")
		}
	})

	t.Run("document summary comes first and sections keep their order", func(t *testing.T) {
		got := AppendModelReport(base, "m", "## Done\n- x\n## QA\n- y", "", "")
		src, done, qa := strings.Index(got, "## Source Document"), strings.Index(got, "## Done"), strings.Index(got, "## QA")
		if !(src >= 0 && src < done && done < qa) {
			t.Errorf("unexpected section order (source=%d done=%d qa=%d):\n%s", src, done, qa, got)
		}
	})

	t.Run("heading variants are accepted", func(t *testing.T) {
		got := AppendModelReport(base, "", "### done\n- x\n### QA\n- y", "", "")
		if !contains(got, "## Done\n\n- x\n\n## QA\n\n") || !contains(got, "- y") {
			t.Errorf("got:\n%s", got)
		}
	})

	t.Run("free text without headings is kept under Done with default QA", func(t *testing.T) {
		got := AppendModelReport(base, "", "Updated the hero heading.", "", "")
		if !contains(got, "## Done\n\nUpdated the hero heading.") {
			t.Errorf("free text lost:\n%s", got)
		}
		if !contains(got, defaultAdditionalSteps) {
			t.Errorf("expected default QA steps:\n%s", got)
		}
	})

	t.Run("unknown headings stay in Done", func(t *testing.T) {
		got := AppendModelReport(base, "", "## Done\n- x\n\n## Notes\n- keep me\n\n## QA\n- y", "", "")
		if !contains(got, "- keep me") || strings.Index(got, "- keep me") > strings.Index(got, "## QA") {
			t.Errorf("unknown section was dropped or misplaced:\n%s", got)
		}
	})

	t.Run("empty report is called out", func(t *testing.T) {
		got := AppendModelReport(base, "", "", "", "")
		if !contains(got, "did not provide a summary") || !contains(got, defaultAdditionalSteps) {
			t.Errorf("got:\n%s", got)
		}
	})

	t.Run("long sections are truncated", func(t *testing.T) {
		got := AppendModelReport(base, "m", "## Done\n"+strings.Repeat("x", maxModelReportChars*2)+"\n## QA\n"+strings.Repeat("y", maxModelReportChars*2), "", "")
		if len(got) > 2*maxModelReportChars+500 || strings.Count(got, "_Truncated._") != 2 {
			t.Errorf("sections not truncated (len=%d)", len(got))
		}
	})
}

const (
	testDemo = "https://canonical-com-3153.demos.haus"
	testPage = "/solutions/open-source-security"
)

func qaSection(got string) string { return got[strings.Index(got, "## QA"):] }

func TestAppendModelReport_StandardQAChecklist(t *testing.T) {
	const base = "# Title"

	t.Run("the checklist opens QA, exactly as specified, with the demo link filled in", func(t *testing.T) {
		got := AppendModelReport(base, "m", "## Done\n- x\n## QA\n- Look for the new heading.", testDemo, testPage)

		want := "## QA\n\n" +
			"- Open the [DEMO](" + testDemo + "/)\n" +
			"- Alternatively, check out this feature branch\n" +
			"- Run the site using the command `dotrun`\n" +
			"- View the site locally in your web browser at: http://0.0.0.0:8002/\n" +
			"- Run through the following [QA steps](https://discourse.canonical.com/t/qa-steps/152)\n"
		if !strings.HasPrefix(qaSection(got), want) {
			t.Errorf("QA section should start with the checklist:\n%s\n--- want prefix ---\n%s", qaSection(got), want)
		}
		if contains(got, "__DEMO_URL__") || contains(got, "__ADDITIONAL_STEPS__") {
			t.Errorf("marker left behind:\n%s", got)
		}
	})

	t.Run("the model's steps follow the checklist, after the changed page", func(t *testing.T) {
		qa := qaSection(AppendModelReport(base, "m", "## QA\n- Look for the new heading.", testDemo, testPage))
		checklistAt := strings.Index(qa, "discourse.canonical.com/t/qa-steps/152")
		pageAt := strings.Index(qa, "- Check the changed page on the demo: "+testDemo+testPage)
		modelAt := strings.Index(qa, "- Look for the new heading.")
		if !(checklistAt > 0 && checklistAt < pageAt && pageAt < modelAt) {
			t.Errorf("unexpected order (checklist=%d page=%d model=%d):\n%s", checklistAt, pageAt, modelAt, qa)
		}
		if !contains(qa, "can take a few minutes") {
			t.Errorf("QA should warn that the demo may not be ready immediately:\n%s", qa)
		}
	})

	t.Run("the checklist is present even when the model wrote no QA", func(t *testing.T) {
		qa := qaSection(AppendModelReport(base, "m", "## Done\n- x", testDemo, testPage))
		for _, want := range []string{"Run the site using the command `dotrun`", "http://0.0.0.0:8002/", defaultAdditionalSteps} {
			if !contains(qa, want) {
				t.Errorf("missing %q:\n%s", want, qa)
			}
		}
	})

	t.Run("before the PR number is known the demo line is left out, the rest stays", func(t *testing.T) {
		got := AppendModelReport(base, "m", "## QA\n- Open {{demo}}/a/b and check.", "", "")
		qa := qaSection(got)
		if contains(qa, "[DEMO]") || contains(got, "demos.haus") || contains(got, "{{demo}}") || contains(got, "demo instance") {
			t.Errorf("no demo should be mentioned yet:\n%s", qa)
		}
		for _, want := range []string{"- Alternatively, check out this feature branch", "`dotrun`", "- Open /a/b and check."} {
			if !contains(qa, want) {
				t.Errorf("missing %q:\n%s", want, qa)
			}
		}
	})
}

func TestAppendModelReport_DemoPaths(t *testing.T) {
	const base = "# Title"

	t.Run("placeholders become the base URL plus the model's exact path", func(t *testing.T) {
		report := "## QA\n1. Open {{demo}}/solutions/open-source-security and check the hero.\n2. Open {{demo}}/solutions/other and check the footer."
		qa := qaSection(AppendModelReport(base, "m", report, testDemo, testPage))

		for _, want := range []string{
			"1. Open " + testDemo + "/solutions/open-source-security and check the hero.",
			"2. Open " + testDemo + "/solutions/other and check the footer.",
		} {
			if !contains(qa, want) {
				t.Errorf("missing %q in:\n%s", want, qa)
			}
		}
		if contains(qa, "{{demo}}") {
			t.Errorf("placeholder left behind:\n%s", qa)
		}
	})

	t.Run("the changed page is not listed twice when the model already linked it", func(t *testing.T) {
		qa := qaSection(AppendModelReport(base, "m", "## QA\n- Open {{demo}}"+testPage, testDemo, testPage))
		if n := strings.Count(qa, testDemo+testPage); n != 1 {
			t.Errorf("page listed %d times:\n%s", n, qa)
		}
	})

	t.Run("a document with no page path links to the home page", func(t *testing.T) {
		if qa := qaSection(AppendModelReport(base, "m", "## QA\n- y", testDemo, "")); !contains(qa, "demo: "+testDemo+"/") {
			t.Errorf("QA section:\n%s", qa)
		}
	})
}

func TestDemoBaseURL(t *testing.T) {
	tests := []struct {
		repo string
		pr   int
		want string
	}{
		{"canonical.com", 3153, "https://canonical-com-3153.demos.haus"},
		{"ubuntu.com", 20, "https://ubuntu-com-20.demos.haus"},
		{"Some_Repo.Name", 7, "https://some-repo-name-7.demos.haus"},
		{"canonical.com", 0, ""},
		{"canonical.com", -1, ""},
		{"", 5, ""},
		{"...", 5, ""},
	}
	for _, tt := range tests {
		if got := DemoBaseURL(tt.repo, tt.pr); got != tt.want {
			t.Errorf("DemoBaseURL(%q, %d) = %q, want %q", tt.repo, tt.pr, got, tt.want)
		}
	}
}

func TestPagePath(t *testing.T) {
	tests := []struct{ in, want string }{
		{"canonical.com/solutions/open-source-security", "/solutions/open-source-security"},
		{"https://canonical.com/solutions/x/?utm=1#top", "/solutions/x"},
		{"ubuntu.com/desktop/", "/desktop"},
		{"/desktop", "/desktop"},
		{"canonical.com", ""},
		{"https://canonical.com/", ""},
		{"", ""},
		{"  ", ""},
		{"canonical.com/a b", "/a%20b"},
	}
	for _, tt := range tests {
		if got := PagePath(tt.in); got != tt.want {
			t.Errorf("PagePath(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
