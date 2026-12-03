package openrouter

import "bauer/internal/env"

// TokenFromEnv returns the OpenRouter API key from APP_OPENROUTER_TOKEN_VALUE
// (the secret-typed charm config option), or "".
func TokenFromEnv() string {
	return env.GetGoEnv("OPENROUTER_TOKEN_VALUE")
}

// ModelFromEnv returns the model configured via APP_OPENROUTER_MODEL, falling
// back to DefaultModel.
func ModelFromEnv() string {
	if m := env.GetGoEnv("OPENROUTER_MODEL"); m != "" {
		return m
	}
	return DefaultModel
}
