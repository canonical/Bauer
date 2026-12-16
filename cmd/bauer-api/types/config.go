package types

import (
	"bauer/internal/config"
	"bauer/internal/directory"
	"bauer/internal/env"
	"bauer/internal/gdocs"
	"bauer/internal/mattermost"
	"bauer/internal/openrouter"
	"flag"
)

type APIConfig struct {
	// CredentialsJSON holds the raw service account JSON assembled from the
	// environment. It is used directly, avoiding any on-disk staging.
	CredentialsJSON []byte

	// OutputDir is the directory where generated prompt files will be saved.
	// Default is "bauer-output" if not specified.
	BaseOutputDir string

	// TargetRepo is the path (relative or absolute) to the target repository
	// where tasks should be executed. If not specified, uses the current directory.
	TargetRepo string `json:"target_repo"`

	// APIToken is the shared bearer token callers must present to reach the
	// workflow endpoint. Sourced from the charm config option "api-token".
	APIToken string

	// OpenRouterToken is the API key used to have a model apply suggestions.
	// Sourced from the charm secret option "openrouter-token".
	OpenRouterToken string

	// OpenRouterModel is the OpenRouter model ID that applies suggestions.
	// Sourced from the charm config option "openrouter-model".
	OpenRouterModel string

	// Directory looks up employees (to map a Jira assignee to a GitHub user).
	// Nil when directory-api is not configured; assignment is then skipped.
	// Sourced from the charm options "directory-api-url" and "directory-api-token".
	Directory *directory.Client

	// Mattermost sends direct messages through the BAU bot webhook. Nil when
	// the webhook is not configured; the notify endpoints then return 503.
	// Sourced from the charm secret option "bau-bot-webhook-url".
	Mattermost *mattermost.Client
}

func LoadConfig() (*APIConfig, error) {
	baseOutputDir := flag.String("base-output-dir", "bauer-output", "Base path of directory for generated prompt files (default: bauer-output)")
	configFile := flag.String("config", "", "Path to JSON config file")
	targetRepo := flag.String("target-repo", "", "Path to target repository where tasks should be executed (default: current directory)")

	flag.Parse()

	// Credentials are always assembled from individual environment variables.
	credentialsJSON, err := gdocs.CredentialsFromEnv()
	if err != nil {
		return nil, err
	}

	// Secret-typed charm config options are exposed with a "_VALUE" suffix.
	apiToken := env.GetGoEnv("API_TOKEN_VALUE")
	openRouterToken := openrouter.TokenFromEnv()
	openRouterModel := openrouter.ModelFromEnv()
	directoryClient := directory.ClientFromEnv()
	mattermostClient := mattermost.ClientFromEnv()

	if *configFile != "" {
		cfg, err := config.LoadFromJSONFile(*configFile)
		if err != nil {
			return nil, err
		}
		return &APIConfig{
			CredentialsJSON: credentialsJSON,
			BaseOutputDir:   cfg.OutputDir,
			TargetRepo:      cfg.TargetRepo,
			APIToken:        apiToken,
			OpenRouterToken: openRouterToken,
			OpenRouterModel: openRouterModel,
			Directory:       directoryClient,
			Mattermost:      mattermostClient,
		}, nil
	}

	cfg := &APIConfig{
		CredentialsJSON: credentialsJSON,
		BaseOutputDir:   *baseOutputDir,
		TargetRepo:      *targetRepo,
		APIToken:        apiToken,
		OpenRouterToken: openRouterToken,
		OpenRouterModel: openRouterModel,
		Directory:       directoryClient,
		Mattermost:      mattermostClient,
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	return cfg, nil
}

func (c *APIConfig) Validate() error {
	return gdocs.ValidateCredentials(c.CredentialsJSON)
}
