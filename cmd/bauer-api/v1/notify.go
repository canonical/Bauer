package v1

import (
	"bauer/cmd/bauer-api/models/v1"
	"bauer/cmd/bauer-api/types"
	"bauer/internal/directory"
	"bauer/internal/mattermost"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/mail"
	"regexp"
	"strings"
)

// jiraTaskIDPattern matches a Jira issue key such as WD-12345.
var jiraTaskIDPattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]+-[0-9]+$`)

// NotifyBAUPost handles requests to tell a Jira assignee on Mattermost, through
// the BAU bot, that a BAU task has been assigned to them.
//
// The assignee's Mattermost handle is looked up in directory-api by email. The
// webhook URL is a secret and is read from the server configuration only.
func NotifyBAUPost(rc types.RouteConfig) func(w http.ResponseWriter, r *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		requestID := requestIDFrom(r)

		var body models.NotifyBAU
		if err := decodeJSONBody(w, r, requestID, &body); err != nil {
			return
		}
		taskID, email, err := validateNotifyTarget(body.JiraTaskID, body.AssigneeEmail)
		if err != nil {
			renderResponse(w, r, requestID, types.BadRequest(err))
			return
		}
		jiraURL, err := validateJiraURL(body.JiraURL)
		if err != nil {
			renderResponse(w, r, requestID, types.BadRequest(err))
			return
		}

		sendNotification(w, r, rc, requestID, taskID, email, func(name string) string {
			return bauMessage(name, taskID, jiraURL)
		})
	}
}

// NotifyBauerPost handles requests to tell a Jira assignee on Mattermost,
// through the BAU bot, that Bauer opened a GitHub issue for their task.
func NotifyBauerPost(rc types.RouteConfig) func(w http.ResponseWriter, r *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		requestID := requestIDFrom(r)

		var body models.NotifyBauer
		if err := decodeJSONBody(w, r, requestID, &body); err != nil {
			return
		}
		taskID, email, err := validateNotifyTarget(body.JiraTaskID, body.AssigneeEmail)
		if err != nil {
			renderResponse(w, r, requestID, types.BadRequest(err))
			return
		}
		issueURL, err := validateHTTPURL(body.BauerIssueURL, "bauer_issue_url")
		if err == nil && issueURL == "" {
			err = errors.New("bauer_issue_url is required")
		}
		if err != nil {
			renderResponse(w, r, requestID, types.BadRequest(err))
			return
		}

		sendNotification(w, r, rc, requestID, taskID, email, func(name string) string {
			return bauerMessage(name, taskID, issueURL)
		})
	}
}

// sendNotification resolves the assignee's Mattermost handle in directory-api
// and sends them the message built by message, which receives their name.
func sendNotification(w http.ResponseWriter, r *http.Request, rc types.RouteConfig, requestID, taskID, email string, message func(name string) string) {
	if rc.APIConfig.Directory == nil {
		slog.Error("directory-api is not configured; cannot notify", "requestID", requestID)
		renderResponse(w, r, requestID, types.ServiceUnavailable(errors.New("directory-api not configured")))
		return
	}
	if rc.APIConfig.Mattermost == nil {
		slog.Error("Mattermost webhook is not configured; cannot notify", "requestID", requestID)
		renderResponse(w, r, requestID, types.ServiceUnavailable(errors.New("Mattermost notifications not configured")))
		return
	}

	employee, err := rc.APIConfig.Directory.EmployeeByEmail(r.Context(), email)
	switch {
	case errors.Is(err, directory.ErrNotFound):
		slog.Warn("notification skipped: no employee for assignee", "requestID", requestID, "jira_task_id", taskID, "assignee_email", email)
		renderResponse(w, r, requestID, types.NotFound(errors.New("no employee found for the assignee email")))
		return
	case err != nil:
		slog.Error("directory-api lookup failed", "error", err.Error(), "requestID", requestID, "jira_task_id", taskID)
		renderResponse(w, r, requestID, types.BadGateway(errors.New("directory-api lookup failed")))
		return
	}
	if employee.Mattermost == "" {
		slog.Warn("notification skipped: no Mattermost handle on record", "requestID", requestID, "jira_task_id", taskID, "assignee_email", email)
		renderResponse(w, r, requestID, types.NotFound(errors.New("employee has no Mattermost handle in the directory")))
		return
	}

	name := employee.Name
	if name == "" {
		name = employee.Email
	}
	err = rc.APIConfig.Mattermost.SendDM(r.Context(), employee.Mattermost, message(name))
	switch {
	case errors.Is(err, mattermost.ErrInvalidHandle):
		slog.Warn("notification skipped: invalid Mattermost handle on record", "requestID", requestID, "jira_task_id", taskID, "assignee_email", email)
		renderResponse(w, r, requestID, types.NotFound(errors.New("employee has no valid Mattermost handle in the directory")))
		return
	case err != nil:
		slog.Error("Mattermost notification failed", "error", err.Error(), "requestID", requestID, "jira_task_id", taskID)
		renderResponse(w, r, requestID, types.BadGateway(errors.New("Mattermost notification failed")))
		return
	}

	slog.Info("notification sent", "requestID", requestID, "jira_task_id", taskID, "assignee_email", email)
	renderResponse(w, r, requestID, types.Success())
}

// validateNotifyTarget checks the fields every notification needs and returns
// them trimmed.
func validateNotifyTarget(rawTaskID, rawEmail string) (taskID, email string, err error) {
	taskID = strings.TrimSpace(rawTaskID)
	if !jiraTaskIDPattern.MatchString(taskID) {
		return "", "", errors.New("jira_task_id must be a Jira issue key such as WD-12345")
	}
	email = strings.TrimSpace(rawEmail)
	if addr, parseErr := mail.ParseAddress(email); parseErr != nil || addr.Address != email {
		return "", "", errors.New("assignee_email must be an email address")
	}
	return taskID, email, nil
}

func bauMessage(name, taskID, jiraURL string) string {
	task := taskID
	if jiraURL != "" {
		task = fmt.Sprintf("[%s](%s)", taskID, jiraURL)
	}
	return fmt.Sprintf(
		"Hi %s,\n"+
			"You have been assigned a BAU task %s.\n"+
			"Please check the task details and take necessary actions.",
		name, task,
	)
}

func bauerMessage(name, taskID, issueURL string) string {
	return fmt.Sprintf(
		"Hi %s,\n\n"+
			"Bauer has created a GitHub issue to apply the doc suggestions for %s:\n\n"+
			"%s\n\n"+
			"GitHub Copilot has been assigned and will open a pull request against this issue shortly.\n\n"+
			"Watch the issue above for the linked PR once it's ready for review.",
		name, taskID, issueURL,
	)
}

func requestIDFrom(r *http.Request) string {
	id, _ := r.Context().Value("requestID").(string)
	return id
}

func renderResponse(w http.ResponseWriter, r *http.Request, requestID string, resp *types.Response) {
	if err := resp.Render(w, r); err != nil {
		slog.Error("error writing response", "error", err.Error(), "requestID", requestID)
	}
}
