package prompt

import (
	_ "embed"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"bauer/internal/gdocs"
)

//go:embed templates/pr-description.md
var prDescriptionTemplate string

// prQATemplate is the checklist that always opens the QA section. It contains
// two markers: __DEMO_URL__ (the PR's demo base URL) and a line consisting of
// __ADDITIONAL_STEPS__ (replaced by the steps specific to this change).
//
//go:embed templates/pr-qa.md
var prQATemplate string

const (
	demoURLMarker         = "__DEMO_URL__"
	additionalStepsMarker = "__ADDITIONAL_STEPS__"
)

// BuildPRDescription renders the document summary that opens a PR description.
func BuildPRDescription(result *gdocs.ProcessingResult, usePageRefresh bool) string {
	if result == nil {
		return "# Apply BAU Suggestions\n\nNo extraction result was available."
	}

	mode := "copy-docs"
	if usePageRefresh {
		mode = "page-refresh"
	}

	suggestedURL := ""
	if result.Metadata != nil {
		suggestedURL = result.Metadata.SuggestedUrl
	}

	body := prDescriptionTemplate
	body = replaceVar(body, "DocumentTitle", result.DocumentTitle)
	body = replaceVar(body, "DocumentURL", buildGoogleDocURL(result.DocumentID, result.TabID))
	body = replaceVar(body, "SuggestedURL", suggestedURL)
	body = replaceVar(body, "Mode", mode)

	return body
}

// AddJiraTicket lists the Jira ticket as the first item of the Source Document
// section, or appends it when the section is missing. It returns body unchanged
// when jiraURL is empty.
func AddJiraTicket(body, jiraURL string) string {
	jiraURL = strings.TrimSpace(jiraURL)
	if jiraURL == "" {
		return body
	}
	line := "- Jira ticket: " + jiraURL
	const heading = "## Source Document\n\n"
	if i := strings.Index(body, heading); i >= 0 {
		i += len(heading)
		return body[:i] + line + "\n" + body[i:]
	}
	return strings.TrimRight(body, "\n") + "\n\n" + line + "\n"
}

// maxModelReportChars keeps the PR body well under GitHub's 65,536 character limit.
const maxModelReportChars = 20000

// demoDomain serves a demo instance for every pull request.
const demoDomain = "demos.haus"

// DemoPlaceholder is what the model writes in QA steps in front of a site path,
// for example "{{demo}}/solutions/open-source-security". It is replaced with the
// PR's demo base URL, which is only known once the PR exists.
const DemoPlaceholder = "{{demo}}"

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// DemoBaseURL returns the base URL of the demo instance for a pull request.
// Demos follow the convention https://<repo>-<pr number>.demos.haus, where the
// repo name has its dots and other symbols turned into dashes: PR 3153 on
// canonical.com is https://canonical-com-3153.demos.haus. It returns "" if the
// repo name or PR number is unusable.
func DemoBaseURL(repoName string, prNumber int) string {
	slug := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(repoName), "-"), "-")
	if slug == "" || prNumber <= 0 {
		return ""
	}
	return "https://" + slug + "-" + strconv.Itoa(prNumber) + "." + demoDomain
}

// PagePath turns the suggested URL from the document metadata (for example
// "canonical.com/solutions/open-source-security" or a full https URL) into a
// site path such as "/solutions/open-source-security". The host, query and
// fragment are dropped; an empty or host-only value gives "".
func PagePath(suggestedURL string) string {
	u := strings.TrimSpace(suggestedURL)
	if u == "" {
		return ""
	}
	if i := strings.Index(u, "://"); i >= 0 {
		u = u[i+3:]
	}
	// A bare "/path" has no host; otherwise the host is everything before the first "/".
	if !strings.HasPrefix(u, "/") {
		i := strings.Index(u, "/")
		if i < 0 {
			return ""
		}
		u = u[i:]
	}
	if i := strings.IndexAny(u, "?#"); i >= 0 {
		u = u[:i]
	}
	u = strings.TrimRight(u, "/")
	if u == "" {
		return ""
	}
	return (&url.URL{Path: u}).EscapedPath()
}

const (
	defaultAdditionalSteps = "- Compare the diff against each suggestion in the copy doc."
	demoNote               = "_The demo instance is created automatically once the PR is open and can take a few minutes to appear._"
)

// AppendModelReport appends the Done and QA sections to a PR description, using
// the model's report. The model is asked to write "## Done" and "## QA"
// sections; anything outside them is kept under Done so nothing it says is lost.
//
// The QA section always opens with the standard checklist from pr-qa.md. The
// model's QA steps are the checklist's additional steps; if it wrote none, a
// generic step is used.
//
// demoBase is the PR's demo base URL (see DemoBaseURL), or "" before the PR
// exists. It fills the checklist's demo link and replaces DemoPlaceholder in the
// model's steps, and page (see PagePath) is appended to it as a step for the
// changed page unless the model already listed that exact URL. With no demoBase
// the demo link line is left out and the placeholder is removed, leaving the
// bare path.
func AppendModelReport(body, model, report, demoBase, page string) string {
	done, extra := splitReport(report)
	if done == "" {
		done = "_The model did not provide a summary of its changes._"
	}
	if extra == "" {
		extra = defaultAdditionalSteps
	}
	extra = strings.ReplaceAll(extra, DemoPlaceholder, demoBase)
	if demoBase != "" {
		if page == "" {
			page = "/"
		}
		if pageURL := demoBase + page; !strings.Contains(extra, pageURL) {
			extra = "- Check the changed page on the demo: " + pageURL + "\n" + extra
		}
	}
	if len(done) > maxModelReportChars {
		done = done[:maxModelReportChars] + "\n\n_Truncated._"
	}
	if len(extra) > maxModelReportChars {
		extra = extra[:maxModelReportChars] + "\n\n_Truncated._"
	}
	if model != "" {
		done += fmt.Sprintf("\n\n_Applied by `%s`._", model)
	}

	qa := buildQA(demoBase, extra)
	if demoBase != "" {
		qa += "\n\n" + demoNote
	}

	var b strings.Builder
	b.WriteString(strings.TrimRight(body, "\n"))
	b.WriteString("\n\n## Done\n\n")
	b.WriteString(done)
	b.WriteString("\n\n## QA\n\n")
	b.WriteString(qa)
	b.WriteString("\n")
	return b.String()
}

// buildQA renders the standard QA checklist with the change-specific steps in
// place of the additional-steps marker. Lines that need a demo URL are dropped
// when there is none yet.
func buildQA(demoBase, additionalSteps string) string {
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(prQATemplate), "\n") {
		switch {
		case strings.TrimSpace(line) == additionalStepsMarker:
			lines = append(lines, additionalSteps)
		case strings.Contains(line, demoURLMarker):
			if demoBase != "" {
				lines = append(lines, strings.ReplaceAll(line, demoURLMarker, demoBase))
			}
		default:
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

// splitReport separates a model report into its Done and QA sections. Text
// before the first heading and under any other heading is treated as Done.
func splitReport(report string) (done, qa string) {
	var doneLines, qaLines []string
	current := &doneLines
	for _, line := range strings.Split(strings.TrimSpace(report), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") {
			switch strings.ToLower(strings.TrimSpace(strings.TrimLeft(trimmed, "#"))) {
			case "done":
				current = &doneLines
				continue
			case "qa":
				current = &qaLines
				continue
			}
		}
		*current = append(*current, line)
	}
	return strings.TrimSpace(strings.Join(doneLines, "\n")), strings.TrimSpace(strings.Join(qaLines, "\n"))
}

func buildGoogleDocURL(documentID, tabID string) string {
	documentID = strings.TrimSpace(documentID)
	if documentID == "" {
		return ""
	}

	if strings.HasPrefix(documentID, "https://docs.google.com/document/d/") {
		return documentID
	}

	if strings.TrimSpace(tabID) != "" {
		return fmt.Sprintf("https://docs.google.com/document/d/%s/edit?tab=%s", documentID, tabID)
	}

	return fmt.Sprintf("https://docs.google.com/document/d/%s/edit", documentID)
}
