# Bauer

Bauer is a Go application that extracts document content, suggestions (proposed edits), and comments from Google Docs using the Google Docs API and Google Drive API.

> This README documents Bauer's **current** behavior (the `bauer` CLI and `bauer-api` server). The documents under [`docs/`](./docs/) describe **target designs** for future work — see [Documentation](#documentation).

## Local development

### Prerequisites

1. Install [`go`](https://golang.org/dl/)
2. Install [`task`](https://taskfile.dev/docs/installation)

### Steps
1. Build the project

```
task build
```
2. Run the project

```
./bauer --doc-id <doc-id> \
  --github-repo <github-repo>
```
`--doc-id` accepts either a bare document ID or a full Google Docs URL (e.g. `https://docs.google.com/document/d/<doc-id>`); the document ID and tab are extracted automatically.

Additionally, you can run it with `--parse-only` to only parse the document, without calling a model or opening a pull request.


## Configuration

The service account credentials are read from environment variables (the same `APP_*` variables used by the API — see [Credentials via environment variables](#credentials-via-environment-variables)):

| Environment variable | Service account field |
| -------------------- | --------------------- |
| `APP_PROJECT_ID`     | `project_id`          |
| `APP_PRIVATE_KEY`    | `private_key`         |
| `APP_CLIENT_EMAIL`   | `client_email`        |
| `APP_CLIENT_ID`      | `client_id`           |

1. Get credentials from Google Cloud service or Bitwarden (internally) (see [Generating Google Cloud credentials](https://developers.google.com/workspace/guides/create-credentials)).
2. Export the `APP_*` variables in your shell or place them in a `.env` / `.env.local` file at the repository root (`task` loads these automatically).
3. Share the copy document with the service account.

## Usage

1.  Build Bauer locally using the Local development steps above (`task build`)
2. If running without `--parse-only`, ensure GitHub CLI auth and an OpenRouter token are available (see [OpenRouter](#openrouter))
3. Get document ID from Google Document & share the document with the service account
4. Run Bauer

### GitHub CLI authentication

Run these once before using parse-and-PR mode:

```bash
gh auth login
gh auth status
```

If you prefer token auth in non-interactive environments:

```bash
export GH_TOKEN=<your_token>
gh auth status
```

```bash
task run-cli -- --doc-id <your-document-id> --parse-only
```

5. Parameters

| Flag               | Type   | Default              | Description                                                                     | Requires GitHub Auth |
| ------------------ | ------ | -------------------- | ------------------------------------------------------------------------------- | -------------------- |
| `--doc-id`         | string | (required)           | Google Doc ID or full Google Docs URL (e.g. `https://docs.google.com/document/d/<doc-id>/edit?tab=t.0`) | No               |
| `--github-repo`    | string | (required if not parse-only) | GitHub repository (owner/repo or HTTPS URL)                              | Yes*             |
| `--local-repo-path` | string | `/tmp/ubuntu.com`    | Local path for cloned repository                                               | No               |
| `--output-dir`     | string | `bauer-output`       | Output directory for Bauer results                                             | No               |
| `--branch-prefix`  | string | `bauer`              | Branch naming prefix                                                            | No               |
| `--parse-only`     | bool   | `false`              | Parse document and output machine-readable JSON only                           | No               |

Current execution modes:

1. Parse-only mode (`--parse-only`)
- Creates `bauer-output/bauer-parse-result.json`
- Does not push branches
- Does not create issues

2. Parse-and-PR mode (without `--parse-only`)
- Creates `bauer-output/bauer-parse-result.json`
- Clones the target repository and creates a branch
- Sends the instructions and suggestions to an OpenRouter model, which edits the checkout directly through a small set of sandboxed file tools (list, find, search, read, replace, create)
- Commits the changes, pushes the branch and opens a pull request whose description has the document summary followed by **Done** and **QA** sections
- The QA section always opens with the standard checklist in [`internal/prompt/templates/pr-qa.md`](internal/prompt/templates/pr-qa.md) (demo link, `dotrun`, local URL, QA guide), followed by the model's change-specific steps. Edit that file to change the checklist
- Once the PR number is known, rewrites the PR body so the checklist links the PR's demo site, `https://<repo>-<PR number>.demos.haus` (for example `https://canonical-com-3153.demos.haus` for PR 3153 on `canonical.com`), and each change-specific step links the exact page to check, such as `.../solutions/open-source-security`. The page from the document's suggested URL is always included. If updating the PR fails, the PR stays open and a warning is returned
- Opens no pull request (status `partial`) if the model finishes without changing any file

*GitHub auth and an OpenRouter token are only required when using parse-and-PR mode.

### OpenRouter

The model that applies the suggestions is called through [OpenRouter](https://openrouter.ai). It must support tool calling. The default is a low-cost DeepSeek model because the prompt already spells out every step; set `openrouter-model` / `APP_OPENROUTER_MODEL` to use a different one (for example `anthropic/claude-sonnet-5.5` for harder pages).

| Environment variable                         | Purpose                                                                                       |
| -------------------------------------------- | --------------------------------------------------------------------------------------------- |
| `APP_OPENROUTER_TOKEN_VALUE`                 | API key, set from the charm secret option `openrouter-token` (for local development, set it in `.env.local`) |
| `APP_OPENROUTER_MODEL`                       | Model ID, from the charm option `openrouter-model` (default `deepseek/deepseek-v4.1-flash-1017`)    |

The model can only read and edit files inside the cloned repository (it has no shell, and cannot touch `.git` or `.github`), and each run is limited to 20 minutes. Always review the pull request: the changes are AI-generated. A typical run with the default model costs well under a cent, and the cost is printed by the CLI and logged by the API.


### directory-api

Assigning pull requests needs [directory-api](https://github.com/canonical/directory-api) to map an email address to a GitHub username (the employee's `github` field). It is optional.

| Environment variable                                   | Purpose                                                                                  |
| ------------------------------------------------------ | ---------------------------------------------------------------------------------------- |
| `APP_DIRECTORY_API_URL` / `DIRECTORY_API_URL`          | Base URL (the `/graphql/` path is added if missing), from the charm option `directory-api-url` |
| `APP_DIRECTORY_API_TOKEN_VALUE`                        | Token, set from the charm secret option `directory-api-token`                             |
| `APP_DIRECTORY_API_TOKEN` / `DIRECTORY_API_TOKEN`      | Token for local development (`.env.local` is loaded by `task`)                            |

The `directory-api-token` secret must hold the token under the key `value` (for example `juju add-secret directory-api-token value=<token>`), because the charm exposes each key as `APP_DIRECTORY_API_TOKEN_<KEY>`.

directory-api is only reachable from inside the Canonical network, so the Bauer host must be able to reach it.

### Mattermost (BAU bot)

The notify endpoints DM a ticket's assignee through the BAU bot, a Mattermost incoming webhook. The assignee's Mattermost handle is read from [directory-api](#directory-api) (the employee's `mattermost` field), so the notify endpoints need **both** directory-api and the webhook configured; they return `503` otherwise.

| Environment variable                   | Purpose                                                                                       |
| -------------------------------------- | --------------------------------------------------------------------------------------------- |
| `APP_BAU_BOT_WEBHOOK_URL_VALUE`        | Webhook URL, set from the charm secret option `bau-bot-webhook-url`                           |
| `BAU_BOT_WEBHOOK_URL`                  | Webhook URL for local development (`.env.local` is loaded by `task`)                          |

The webhook URL embeds a secret key, so it is never logged or returned in responses. The `bau-bot-webhook-url` secret must hold the URL under the key `value` (for example `juju add-secret bau-bot-webhook-url value=<webhook-url>`).

On PS7 the egress proxy must allow Bauer's subnets to reach `chat.canonical.com` (and `api.directory.canonical.com` for directory-api); both are rules in `ps7.conf` of `canonical-is-internal-proxy-configs`.

## API usage

The API server exposes a small HTTP surface for triggering the PR-creation workflow, notifying ticket assignees on Mattermost, and checking health.

Secrets are **never** accepted in request bodies. The Google service account credentials, the OpenRouter token and the Mattermost webhook URL are read from environment variables (see below), and the GitHub token is resolved from the server environment (`GITHUB_TOKEN` / `GH_TOKEN` / `gh auth token`). `POST /api/v1` and the notify endpoints require `Authorization: Bearer <api-token>`.

### Credentials via environment variables
Copy the `.env` file into `.env.local` and populate the Google API keys:

```bash
APP_PROJECT_ID=your-project
APP_PRIVATE_KEY="-----BEGIN PRIVATE KEY-----\n...\n-----END PRIVATE KEY-----\n"
APP_CLIENT_EMAIL=svc@your-project.iam.gserviceaccount.com
APP_CLIENT_ID=1234567890
APP_OPENROUTER_TOKEN_VALUE=your-openrouter-key
```

### Run the API server

From the repository root:

```bash
task build
task run
```

`task run` reads the credentials from your environment (exported shell variables and/or the `.env` / `.env.local` files).
```bash
./bauer-api
```

The server listens on the port set by the `APP_PORT` environment variable (injected by the `go-framework` charm), defaulting to `:8080` when it is not set.

### Idempotency

A job is identified by the target repository plus the Google Doc and tab. Equivalent spellings map to the same job: a bare doc ID or a full Docs URL, any capitalization of the repository, and ignored URL parameters such as `usp=sharing`.

- **Duplicate while running:** a second request for the same job returns `409` and does not start another run. Parse-only requests are never blocked.
- **PR already open:** if an open pull request for the job exists, the request returns `200` with `"status":"skipped"` and that PR's URL. This is checked before the repository is cloned or the model is called, so repeat triggers are free. If the request carries an `assignee_email`, the assignment is retried on the existing PR (adding an already-assigned user is a no-op), so a PR that was left unassigned can be fixed by sending the request again. If the check itself fails, the request fails rather than risk a duplicate PR.
- **Merged or closed PRs do not block a re-run.** If the document gets new suggestions after the earlier PR was merged, triggering again opens a new PR.
- **Branch name:** each job pushes to a fixed branch, `<branch_prefix>/doc-suggestions-<12-char job key>`, so a retry after a partial failure reuses it. A leftover branch is replaced with `--force-with-lease`, which refuses if someone else pushed to it in the meantime. Use the same `branch_prefix` on every call for a job, because the existing-PR check looks the branch up by name.
- **Limit:** the running-job guard is in memory, so with several API units it only de-duplicates requests that reach the same unit.

### Endpoints

#### GET /api/v1

Simple liveness check.

Example:

```bash
curl http://localhost:8080/api/v1
```

#### POST /api/v1

Trigger the PR-creation workflow for a Google Doc: extract suggestions, have an OpenRouter model apply them directly to a checkout of the target repository, and open a pull request with the result.

The call is synchronous and can take several minutes while the model works (it is capped at 20 minutes), so make sure any proxy in front of the API allows long requests.

Request body:

```json
{
  "doc_id": "<google-doc-id>",
  "github_repo": "owner/repo",
  "branch_prefix": "bauer",
  "page_refresh": false,
  "assignee_email": "person@canonical.com",
  "jira_url": "https://warthogs.atlassian.net/browse/WD-123"
}
```

Notes:

- `doc_id` and `github_repo` are required.
- `branch_prefix` defaults to `bauer` if omitted.
- `assignee_email` (optional) is the person to assign the pull request to, normally the Jira ticket's assignee. Bauer looks up their GitHub username in [directory-api](#directory-api) and assigns the pull request after creating it. This is best-effort: if the email is unknown, has no GitHub username, the user cannot be assigned on the repository, or directory-api is unconfigured or unreachable, the pull request is still opened and a `warnings` entry explains why.
- `jira_url` (optional) must be an `http(s)` URL (`400` otherwise). It is listed as `Jira ticket` under **Source Document** in the pull request description.
- Unknown fields are rejected with `400`, so deploy Bauer before adding `assignee_email` / `jira_url` to the Jira automation. In Jira use `"assignee_email": "{{issue.assignee.emailAddress}}"` and `"jira_url": "{{issue.url}}"`; both may be empty.

Responses:

- `201 Created` with `{"code":201,"status":"success","pull_request_url":"...","branch":"..."}` when the pull request was opened.
- `200 OK` with `"status":"skipped"`, the existing `pull_request_url` and a `warning` when an **open pull request already exists** for this repository and document. Nothing is cloned and the model is not called.
- `200 OK` with `"status":"partial"` or `"success"`, no `pull_request_url` and a `warnings` list when there was nothing to open a pull request for (the document had no suggestions, or the model changed no files).
- `409 Conflict` with `"status":"in_progress"` when an identical job is already running. Retry later, or wait for the first request to finish.
- `400 Bad Request` for invalid JSON or missing `doc_id` / `github_repo`.
- `500 Internal Server Error` if GitHub auth or the OpenRouter token is not configured, or the workflow fails (including the model failing to finish). Nothing is pushed in that case.

Example:

```bash
curl -X POST http://localhost:8080/api/v1 \
        -H 'Content-Type: application/json' \
        -d '{"doc_id":"<google-doc-id>","github_repo":"owner/repo"}'
```

#### POST /api/v1/notify-bau

Tell a Jira ticket's assignee on Mattermost, through the BAU bot, that a BAU task has been assigned to them. Needs [directory-api](#directory-api) and the [Mattermost webhook](#mattermost-bau-bot) configured. Requires `Authorization: Bearer <api-token>`.

Request body:

```json
{
  "jira_task_id": "WD-12345",
  "assignee_email": "person@canonical.com",
  "jira_url": "https://warthogs.atlassian.net/browse/WD-12345"
}
```

- `jira_task_id` (required) is a Jira issue key such as `WD-12345`.
- `assignee_email` (required) is the ticket's assignee. In a Jira automation use `{{issue.assignee.emailAddress}}`. Bauer maps it to a Mattermost handle through directory-api.
- `jira_url` (optional) must be an `http(s)` URL. It links the task in the message (use `{{issue.url}}`); without it the message shows the plain task ID.
- Unknown fields are rejected with `400`.

The assignee receives a direct message from the BAU bot:

```
Hi <name>,
You have been assigned a BAU task [WD-12345](https://warthogs.atlassian.net/browse/WD-12345).
Please check the task details and take necessary actions.
```

#### POST /api/v1/notify-bauer

Tell a Jira ticket's assignee on Mattermost that Bauer created a GitHub issue to apply the doc suggestions for their ticket. Same requirements as `notify-bau`.

Request body:

```json
{
  "jira_task_id": "WD-12345",
  "assignee_email": "person@canonical.com",
  "bauer_issue_url": "https://github.com/canonical/some-repo/issues/123"
}
```

`bauer_issue_url` (required, `http(s)`) is only echoed in the message, it is not fetched. The other fields are as for `notify-bau`.

```
Hi <name>,

Bauer has created a GitHub issue to apply the doc suggestions for WD-12345:

https://github.com/canonical/some-repo/issues/123

GitHub Copilot has been assigned and will open a pull request against this issue shortly.

Watch the issue above for the linked PR once it's ready for review.
```

Responses (both notify endpoints):

- `200 OK` with `{"code":200}` when the message was sent.
- `400 Bad Request` for invalid JSON, unknown fields, or an invalid `jira_task_id`, `assignee_email` or URL.
- `401 Unauthorized` for a missing or wrong token.
- `404 Not Found` when directory-api has no employee for `assignee_email`, or the employee has no (valid) Mattermost handle. No message is sent.
- `502 Bad Gateway` when directory-api or Mattermost fails or rejects the request (details are in the server log, never in the response).
- `503 Service Unavailable` when directory-api or the webhook is not configured.

Example:

```bash
curl -X POST http://localhost:8080/api/v1/notify-bauer \
        -H "Authorization: Bearer $APP_API_TOKEN_VALUE" \
        -H 'Content-Type: application/json' \
        -d '{"jira_task_id":"WD-12345","assignee_email":"person@canonical.com","bauer_issue_url":"https://github.com/canonical/some-repo/issues/123"}'
```

##### Migrating from cs.canonical.com

These endpoints replace `POST /api/notify-bau` and `POST /api/notify-bauer` on cs.canonical.com. When repointing the Jira automations and other callers:

- Use the Bauer host and the `/api/v1/notify-*` paths.
- Authenticate with `Authorization: Bearer <api-token>` instead of `Authorization: token <CS_AUTH_TOKEN>`.
- Send `assignee_email` (and `jira_url` for `notify-bau`); Bauer no longer looks the assignee up in Jira.
- Responses are JSON (`{"code":200}`) instead of the plain text `OK`.
- The greeting always uses the employee's name from directory-api.


## Documentation

This README is the source of truth for how Bauer works today. The architecture documents describe **planned, not-yet-implemented** work:

- [`docs/ARCHITECTURE_v2.md`](./docs/ARCHITECTURE_v2.md) — target shared-core architecture (CLI + API + Jira webhook).
- [`docs/ARCHITECTURE_v2_1.md`](./docs/ARCHITECTURE_v2_1.md) — target design-aware source intake, starting with Figma.
- [`docs/specs/`](./docs/specs/) — the reconciliation plan (001) and Figma integration spec (002).

<!-- ## Future improvements

### Short term

- Automatically open PR with changes applied to the document using Google Docs API
- Improve prompt templates for better results (this requires a lot of trial and error)

for code improvements, you can also refer to our [todo](./todo.txt) list

### Long term

On the long term, BAUer should evolve into a full-fledged API service, with the following features:

- Automatic Jira ticket hooks to trigger workflows
- Unified service account with domain wide delegation
- Calling LLMs - with varying implementation complexity - via: 
        - calling LLM APIs directly
        - spinning up ephemeral Copilot CLI instances
        - self-hosted LLMs (can use open source models such as Llama, openAI OSS, deepseek, etc)
- Automatic PR creations and reviewer assignments


## Installation (WIP)

### [Snap](https://snapcraft.io/bauer)

```
sudo snap install bauer
```

### Homebrew

First time installation

```
brew install britneywwc/bauer/bauer
```

Upgrade to a newer version or later

```
brew update
brew upgrade bauer
``` -->