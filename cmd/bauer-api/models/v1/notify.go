package models

// NotifyBAU is the request body for telling a Jira assignee on Mattermost
// that a BAU task has been assigned to them.
type NotifyBAU struct {
	// JiraTaskID is the Jira key of the task, for example "WD-12345".
	JiraTaskID string `json:"jira_task_id"`

	// AssigneeEmail is the email of the task's assignee, normally the Jira
	// automation's {{issue.assignee.emailAddress}}. It is mapped to a
	// Mattermost handle through directory-api.
	AssigneeEmail string `json:"assignee_email"`

	// JiraURL links the task in the message. Optional; must be an http(s)
	// URL when set. Without it the message shows the plain task ID.
	JiraURL string `json:"jira_url"`
}

// NotifyBauer is the request body for telling a Jira assignee on Mattermost
// that Bauer opened a GitHub issue for their task.
type NotifyBauer struct {
	// JiraTaskID is the Jira key of the task, for example "WD-12345".
	JiraTaskID string `json:"jira_task_id"`

	// AssigneeEmail is the email of the task's assignee. It is mapped to a
	// Mattermost handle through directory-api.
	AssigneeEmail string `json:"assignee_email"`

	// BauerIssueURL is the GitHub issue Bauer created. It is only echoed in
	// the message, never fetched. Must be an http(s) URL.
	BauerIssueURL string `json:"bauer_issue_url"`
}
