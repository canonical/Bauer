package prompt

import (
	_ "embed"
	"fmt"
	"strings"

	"bauer/internal/gdocs"
)

//go:embed templates/pr-description.md
var prDescriptionTemplate string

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

const defaultQASteps = "- Compare the diff against each suggestion in the copy doc.\n" +
	"- Build and run the site locally, then check the changed pages."

// AppendModelReport appends the Done and QA sections to a PR description, using
// the model's report. The model is asked to write "## Done" and "## QA"
// sections; anything outside them is kept under Done so nothing it says is lost,
// and generic QA steps are used if it wrote none.
func AppendModelReport(body, model, report string) string {
	done, qa := splitReport(report)
	if done == "" {
		done = "_The model did not provide a summary of its changes._"
	}
	if qa == "" {
		qa = defaultQASteps
	}
	if len(done) > maxModelReportChars {
		done = done[:maxModelReportChars] + "\n\n_Truncated._"
	}
	if len(qa) > maxModelReportChars {
		qa = qa[:maxModelReportChars] + "\n\n_Truncated._"
	}
	if model != "" {
		done += fmt.Sprintf("\n\n_Applied by `%s`._", model)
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
