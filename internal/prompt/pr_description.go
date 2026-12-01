package prompt

import (
	_ "embed"
	"fmt"
	"strings"

	"bauer/internal/gdocs"
)

//go:embed templates/pr-description.md
var prDescriptionTemplate string

// BuildPRDescription renders a PR description that references the prompt templates
// and summarizes the extracted suggestions that were applied.
func BuildPRDescription(result *gdocs.ProcessingResult, usePageRefresh bool) string {
	if result == nil {
		return "# Apply BAU Suggestions\n\nNo extraction result was available."
	}

	instructionsTemplatePath := "internal/prompt/templates/copy-docs-instructions.md"
	mode := "copy-docs"
	if usePageRefresh {
		instructionsTemplatePath = "internal/prompt/templates/page-refresh-instructions.md"
		mode = "page-refresh"
	}

	suggestedURL := ""
	if result.Metadata != nil {
		suggestedURL = result.Metadata.SuggestedUrl
	}

	tabIDLine := ""
	if strings.TrimSpace(result.TabID) != "" {
		tabIDLine = fmt.Sprintf("- Tab ID: %s", result.TabID)
	}

	documentURL := buildGoogleDocURL(result.DocumentID, result.TabID)

	insertCount, deleteCount, replaceCount := summarizeSuggestionTypes(result.ActionableSuggestions)

	body := prDescriptionTemplate
	body = replaceVar(body, "DocumentTitle", result.DocumentTitle)
	body = replaceVar(body, "DocumentID", result.DocumentID)
	body = replaceVar(body, "DocumentURL", documentURL)
	body = replaceVar(body, "TabIDLine", tabIDLine)
	body = replaceVar(body, "SuggestedURL", suggestedURL)
	body = replaceVar(body, "Mode", mode)
	body = replaceVar(body, "InstructionsTemplatePath", instructionsTemplatePath)
	body = replaceVar(body, "PatternsTemplatePath", "internal/prompt/templates/vanilla-patterns.md")
	body = replaceVar(body, "LocationCount", fmt.Sprintf("%d", len(result.GroupedSuggestions)))
	body = replaceVar(body, "SuggestionCount", fmt.Sprintf("%d", len(result.ActionableSuggestions)))
	body = replaceVar(body, "InsertCount", fmt.Sprintf("%d", insertCount))
	body = replaceVar(body, "DeleteCount", fmt.Sprintf("%d", deleteCount))
	body = replaceVar(body, "ReplaceCount", fmt.Sprintf("%d", replaceCount))

	return body
}

// maxModelReportChars keeps the PR body well under GitHub's 65,536 character limit.
const maxModelReportChars = 20000

// AppendModelReport adds the model's own report of what it changed, and which
// suggestions it could not apply, to a PR description.
func AppendModelReport(body, model, report string) string {
	report = strings.TrimSpace(report)
	if report == "" {
		report = "_The model did not provide a report._"
	}
	if len(report) > maxModelReportChars {
		report = report[:maxModelReportChars] + "\n\n_Report truncated._"
	}

	var b strings.Builder
	b.WriteString(body)
	b.WriteString("\n\n## Model Report\n\n")
	if model != "" {
		fmt.Fprintf(&b, "Model: `%s`\n\n", model)
	}
	b.WriteString(report)
	b.WriteString("\n")
	return b.String()
}

func summarizeSuggestionTypes(suggestions []gdocs.ActionableSuggestion) (insertCount, deleteCount, replaceCount int) {
	for _, s := range suggestions {
		switch s.Change.Type {
		case "insert":
			insertCount++
		case "delete":
			deleteCount++
		case "replace":
			replaceCount++
		}
	}
	return insertCount, deleteCount, replaceCount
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
