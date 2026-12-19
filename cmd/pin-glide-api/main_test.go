package main

import (
	"strings"
	"testing"
)

// A production api without the Bailian parent key can serve nothing but
// provider failures, so the process refuses to start and the operator learns
// at deployment time instead of on the first extraction.
func TestRunRequiresBailianCredentialsInProduction(t *testing.T) {
	t.Setenv("PIN_GLIDE_ENV", "production")
	t.Setenv("PIN_GLIDE_DATABASE_URL", "postgres://example@db.internal:5432/pin_glide")
	t.Setenv("PIN_GLIDE_BAILIAN_API_KEY", "")

	err := run(false, false)
	if err == nil || !strings.Contains(err.Error(), "PIN_GLIDE_BAILIAN_API_KEY") {
		t.Fatalf("run() = %v, want a missing Bailian credentials error", err)
	}
}
