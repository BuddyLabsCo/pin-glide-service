//go:build integration

package model_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/BuddyLabsCo/pin-glide-service/internal/identity"
	"github.com/BuddyLabsCo/pin-glide-service/internal/model"
	"github.com/BuddyLabsCo/pin-glide-service/test/integration/harness"
)

func TestModelCredentialsKeepOneSnapshotAcrossAConcurrentConfigurationChange(t *testing.T) {
	e := startIssuance(t)
	e.configure(t, "llm-first", "qwen3.7-flash")
	e.mint.Answer(model.Credential{
		APIKey: "st-first", ExpiresAt: time.Now().UTC().Add(10 * time.Minute).Truncate(time.Second),
	})

	arrived := e.mint.Hold()
	type outcome struct {
		issued model.Issued
		err    error
	}
	result := make(chan outcome, 1)
	go func() {
		issued, err := e.issuance.Credentials(t.Context(), issuanceCredential)
		result <- outcome{issued, err}
	}()
	t.Cleanup(e.mint.Release)
	select {
	case <-arrived:
	case <-time.After(10 * time.Second):
		t.Fatal("the provider was not called in time")
	}
	e.configure(t, "llm-second", "qwen3.7-flash-second")
	e.mint.Release()

	response := <-result
	if response.err != nil {
		t.Fatal(response.err)
	}
	if response.issued.Configuration != (model.Configuration{WorkspaceID: "llm-first", Model: "qwen3.7-flash"}) {
		t.Errorf("issuance mixed configuration snapshots: %+v", response.issued.Configuration)
	}
	if requests := e.mint.Requests(); len(requests) != 1 || requests[0].WorkspaceID != "llm-first" {
		t.Error("provider did not receive the original workspace")
	}
}

func TestModelCredentialsReportAnUnavailableConfiguration(t *testing.T) {
	e := startIssuance(t)
	if _, err := e.issuance.Credentials(t.Context(), issuanceCredential); !errors.Is(err, model.ErrConfigurationUnavailable) {
		t.Fatalf("absent configuration returned %v", err)
	}
	e.configure(t, "llm-workspace", "qwen3.7-flash")
	e.disable(t)
	if _, err := e.issuance.Credentials(t.Context(), issuanceCredential); !errors.Is(err, model.ErrConfigurationUnavailable) {
		t.Fatalf("disabled configuration returned %v", err)
	}
	if requests := e.mint.Requests(); len(requests) != 0 {
		t.Errorf("provider received %d calls without enabled configuration", len(requests))
	}
}

func TestModelCredentialsReportProviderFailuresAsProviderErrors(t *testing.T) {
	e := startIssuance(t)
	e.configure(t, "llm-workspace", "qwen3.7-flash")
	for _, failure := range []error{
		fmt.Errorf("%w: provider returned HTTP 500", model.ErrProvider),
		fmt.Errorf("%w: %w", model.ErrProvider, context.DeadlineExceeded),
		fmt.Errorf("%w: provider answer has no temporary key", model.ErrProvider),
	} {
		e.mint.Fail(failure)
		issued, err := e.issuance.Credentials(t.Context(), issuanceCredential)
		if !errors.Is(err, model.ErrProvider) || issued != (model.Issued{}) {
			t.Fatalf("provider failure returned partial issuance or the wrong error: %v", err)
		}
	}
}

// Sender credentials never reach the provider, and a closed registration keeps its specific error.
func TestModelCredentialsRejectSenderAuthority(t *testing.T) {
	environment := start(t)
	environment.configure(t, "llm-workspace", "qwen3.7-flash")
	environment.mint.Answer(model.Credential{
		APIKey:    "st-unused",
		ExpiresAt: time.Now().UTC().Add(time.Minute).Truncate(time.Second),
	})
	sender := environment.sender(t, "code-authority", "openid-authority", "")

	environment.fails(t, "", http.StatusUnauthorized, "credential_missing")
	environment.fails(t, sender.UserSession.Token, http.StatusUnauthorized, "credential_invalid")
	environment.fails(t, sender.Uploader.Token, http.StatusUnauthorized, "credential_invalid")
	environment.fails(t, sender.Refresh.Token, http.StatusUnauthorized, "credential_invalid")
	environment.fails(t, "credential-that-was-never-issued", http.StatusUnauthorized, "credential_invalid")

	// Access expiry is enforced metadata, not row deletion.
	environment.exec(t, `UPDATE pin_glide.identity_credentials
		SET expires_at = now() - interval '1 second'
		WHERE sender_id = $1 AND scope = 'user_session'`, sender.SenderID)
	environment.fails(t, sender.UserSession.Token, http.StatusUnauthorized, "credential_expired")

	// A fresh login replaces that Sender's family, so the replaced upload
	// credential mints nothing. Its row survives the replacement revoked, which
	// the service reports the way it reports any other unusable credential.
	replacement := environment.sender(t, "code-authority", "openid-authority", sender.SenderID)
	if replacement.UserSession.Token == sender.UserSession.Token {
		t.Fatal("fresh login reused the previous management credential")
	}
	environment.fails(t, sender.UserSession.Token, http.StatusUnauthorized, "credential_invalid")

	// Ordinary logout revokes the replacement's whole family too.
	response, payload, err := environment.post(logoutPath, "", replacement.UserSession.Token)
	if err != nil {
		t.Fatalf("logout: %v", err)
	}
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("logout status = %d, want %d: %s", response.StatusCode, http.StatusNoContent, payload)
	}
	environment.fails(t, replacement.UserSession.Token, http.StatusUnauthorized, "credential_invalid")

	// Only an owner's permanent security revocation reports the revoked
	// outcome: a closed registration authorizes nothing, whatever its rows
	// still record.
	latest := environment.sender(t, "code-authority", "openid-authority", sender.SenderID)
	subject := harness.FixtureSubject(string(identity.ProviderWeChat), "wx-app", "openid-authority")
	body := harness.OwnerProof(t, environment.service, environment.casdoor, latest.UserSession.Token, latest.SenderID, subject, nil)
	revocation, revoked, err := environment.post(
		"/v2/devices/"+latest.SenderID+"/revoke", body, latest.UserSession.Token)
	if err != nil {
		t.Fatalf("owner revocation: %v", err)
	}
	if revocation.StatusCode != http.StatusNoContent {
		t.Fatalf("owner revocation status = %d, want %d: %s", revocation.StatusCode, http.StatusNoContent, revoked)
	}
	environment.fails(t, latest.UserSession.Token, http.StatusConflict, "device_registration_revoked")

	if requests := environment.mint.Requests(); len(requests) != 0 {
		t.Errorf("the provider was called %d times for Sender credentials", len(requests))
	}
}
