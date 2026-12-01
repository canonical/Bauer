package openrouter

import (
	"os"

	"bauer/internal/env"
)

// TokenFromEnv returns the OpenRouter API key from the environment, or "".
//
// Lookup order:
//  1. APP_OPENROUTER_TOKEN_VALUE (secret-typed charm config option)
//  2. APP_OPENROUTER_TOKEN
//  3. OPENROUTER_TOKEN (local development, e.g. loaded from .env.local)
func TokenFromEnv() string {
	for _, v := range []string{
		env.GetGoEnv("OPENROUTER_TOKEN_VALUE"),
		env.GetGoEnv("OPENROUTER_TOKEN"),
		os.Getenv("OPENROUTER_TOKEN"),
	} {
		if v != "" {
			return v
		}
	}
	return ""
}

// ModelFromEnv returns the model configured via APP_OPENROUTER_MODEL, falling
// back to DefaultModel.
func ModelFromEnv() string {
	if m := env.GetGoEnv("OPENROUTER_MODEL"); m != "" {
		return m
	}
	return DefaultModel
}
