//go:build integration

// Owner security revocation is exercised the way an Account owner experiences
// it: HTTP requests against the composed service, disposable PostgreSQL and signed
// tokens from a synthetic Casdoor instance.
package identity_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/BuddyLabsCo/pin-glide-service/internal/identity"
	"github.com/BuddyLabsCo/pin-glide-service/test/integration/harness"
)

// revocationPath is the implemented owner security revocation operation.
const revocationPath = "/v2/devices/"

// deviceRevocationFixturePath is the accepted owner revocation contract,
// relative to this package.
const deviceRevocationFixturePath = "../../fixtures/contract/http/device_revocation_v2.json"

// deviceRevocationFixture is the accepted contract of owner revocation. Every
// failure status lists the codes the accepted contract defines for it.
type deviceRevocationFixture struct {
	OperationID string `json:"operationId"`
	Path        string `json:"path"`
	Method      string `json:"method"`
	Request     struct {
		Schema     string   `json:"schema"`
		Required   []string `json:"required"`
		Properties []string `json:"properties"`
	} `json:"request"`
	Success struct {
		Status string `json:"status"`
	} `json:"success"`
	Errors map[string][]string `json:"errors"`
}

// revokeDevice posts one owner revocation with a raw body and returns the
// status, payload and headers.
func (e *loginEnvironment) revokeDevice(ctx context.Context, senderID, bearer, body string) (int, []byte, http.Header, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost,
		e.service.BaseURL+revocationPath+senderID+"/revoke", strings.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	response, err := e.service.Client.Do(request)
	if err != nil {
		return 0, nil, nil, err
	}
	defer func() { _ = response.Body.Close() }()

	payload, err := io.ReadAll(response.Body)
	return response.StatusCode, payload, response.Header, err
}

// revokeOK requires one accepted owner revocation: an empty 204 that returns
// no credential and is never cacheable.
func revokeOK(t *testing.T, environment *loginEnvironment, senderID, bearer, body string) {
	t.Helper()

	status, payload, header, err := environment.revokeDevice(t.Context(), senderID, bearer, body)
	if err != nil {
		t.Fatal(err)
	}
	if status != http.StatusNoContent {
		t.Fatalf("revocation status = %d, want %d: %s", status, http.StatusNoContent, payload)
	}
	if len(payload) != 0 {
		t.Fatalf("revocation returned a body: %s", payload)
	}
	if cacheControl := header.Get("Cache-Control"); cacheControl != "no-store" {
		t.Errorf("revocation Cache-Control = %q, want no-store", cacheControl)
	}
}

// revokeFails requires one rejected owner revocation and checks the status and
// code the accepted contract defines for it.
func revokeFails(t *testing.T, environment *loginEnvironment, senderID, bearer, body string, wantStatus int, wantCode string) {
	t.Helper()

	status, payload, _, err := environment.revokeDevice(t.Context(), senderID, bearer, body)
	if err != nil {
		t.Fatal(err)
	}
	assertRevocationFailure(t, status, payload, wantStatus, wantCode)
}

func assertRevocationFailure(t *testing.T, status int, payload []byte, wantStatus int, wantCode string) {
	t.Helper()
	if accepted := readDeviceRevocationFixture(t).Errors[strconv.Itoa(wantStatus)]; !slices.Contains(accepted, wantCode) {
		t.Fatalf("the accepted contract defines no %s for status %d", wantCode, wantStatus)
	}
	if status != wantStatus {
		t.Fatalf("revocation status = %d, want %d: %s", status, wantStatus, payload)
	}
	decoded := decodeProblem(t, payload)
	if decoded.Code != wantCode {
		t.Fatalf("revocation code = %q, want %q: %s", decoded.Code, wantCode, payload)
	}
	if decoded.RequestID == "" {
		t.Errorf("revocation problem carries no requestId: %s", payload)
	}
}

// readDeviceRevocationFixture reads the accepted owner revocation contract.
func readDeviceRevocationFixture(t *testing.T) deviceRevocationFixture {
	t.Helper()

	contents, err := os.ReadFile(deviceRevocationFixturePath)
	if err != nil {
		t.Fatalf("read revocation fixture: %v", err)
	}
	fixture := deviceRevocationFixture{}
	if err := json.Unmarshal(contents, &fixture); err != nil {
		t.Fatalf("decode revocation fixture: %v", err)
	}
	return fixture
}

// Owner security revocation permanently closes one registration inside the
// Account that proves it, and leaves the shared Receiver's registration, its
// credential and every other Sender's association untouched. The closed ID can
// never be restored, while a login without it registers a new installation.
func TestOwnerRevocationClosesOnlyThatSenderRegistration(t *testing.T) {
	environment := startLogin(t)
	for _, openID := range []string{"revoked", "foreign"} {
		environment.provider.Accept("code-"+openID, identity.Identity{AppID: "wx-app", OpenID: "openid-" + openID})
	}
	revoked := environment.loginOK(t, `{"deviceName":"Test Sender","wechatCode":"code-revoked"}`)
	sharing := environment.loginOK(t, `{"deviceName":"Test Sender","wechatCode":"code-revoked"}`)
	foreign := environment.loginOK(t, `{"deviceName":"Test Sender","wechatCode":"code-foreign"}`)
	environment.seedPairing(t, "receiver-revoke", "pairing-revoked", revoked.SenderID)
	environment.seedPairing(t, "receiver-revoke", "pairing-sharing", sharing.SenderID)

	revokeOK(t, environment, revoked.SenderID, sharing.UserSession.Token,
		environment.ownerProof(t, sharing.UserSession.Token, revoked.SenderID, "openid-revoked"))

	// Every credential of the closed registration reports revocation rather
	// than an unknown value.
	t.Logf("registration state %q; credential rows %d, revoked %d",
		environment.registrationState(t, revoked.SenderID),
		environment.count(t, `SELECT count(*) FROM pin_glide.identity_credentials WHERE sender_id = $1`, revoked.SenderID),
		environment.count(t, `SELECT count(*) FROM pin_glide.identity_credentials WHERE sender_id = $1 AND revoked_at IS NOT NULL`, revoked.SenderID))
	for _, credential := range []struct {
		token string
		scope identity.Scope
	}{
		{token: revoked.UserSession.Token, scope: identity.ScopeUserSession},
		{token: revoked.Uploader.Token, scope: identity.ScopeUploader},
		{token: revoked.Refresh.Token, scope: identity.ScopeRefresh},
	} {
		if _, err := identity.NewService(environment.pool, nil).Authenticate(
			context.Background(), credential.token, credential.scope); !errors.Is(err, identity.ErrSenderRevoked) {
			t.Errorf("the revoked %s credential reports %v, want device_registration_revoked", credential.scope, err)
		}
	}
	if state := environment.associationState(t, "pairing-revoked"); state != "removed" {
		t.Errorf("the revoked Sender's association state = %q, want removed", state)
	}
	if state := environment.associationState(t, "pairing-sharing"); state != "pending" {
		t.Errorf("the other Sender's association state = %q, want the untouched pending one", state)
	}
	if created := environment.count(t, `SELECT count(*) FROM pin_glide.identity_receiver_credentials
		WHERE receiver_id = 'receiver-revoke'`); created != 0 {
		t.Errorf("revocation changed the shared Receiver's credentials: %d rows", created)
	}
	if registered := environment.count(t, `SELECT count(*) FROM pin_glide.identity_receiver_registrations
		WHERE id = 'receiver-revoke' AND state = 'pending'`); registered != 1 {
		t.Errorf("revocation changed the shared Receiver registration: %d rows", registered)
	}

	// The registration stays, permanently closed, and its ID is never
	// restorable by a fresh login of the Account that owns it.
	if closed := environment.count(t, `SELECT count(*) FROM pin_glide.identity_sender_registrations
		WHERE id = $1 AND state = 'revoked' AND revoked_at IS NOT NULL`, revoked.SenderID); closed != 1 {
		t.Errorf("the revoked registration is not stored as permanently closed: %d rows", closed)
	}
	environment.provider.Accept("code-revoke-again", identity.Identity{AppID: "wx-app", OpenID: "openid-revoked"})
	environment.loginFails(t, `{"deviceName":"Test Sender","wechatCode":"code-revoke-again","senderId":"`+revoked.SenderID+`"}`, http.StatusConflict)
	if recreated := environment.count(t, `SELECT count(*) FROM pin_glide.identity_sender_registrations
		WHERE account_id = $1`, revoked.AccountID); recreated != 2 {
		t.Errorf("a refused restore changed the Account's registrations: %d rows", recreated)
	}

	// The same Account can still register a new installation, which is the
	// supported way back from a revocation.
	registered := environment.loginOK(t, `{"deviceName":"Test Sender","wechatCode":"code-revoke-again"}`)
	if registered.SenderID == revoked.SenderID {
		t.Errorf("a new registration reused the closed Sender ID %q", revoked.SenderID)
	}
	authorizes(t, environment, sharing.UserSession.Token, identity.ScopeUserSession)

	// A live installation of the same Account learns that the registration it
	// names is already closed instead of closing it twice, while another
	// Account's view of the same ID stays invisible.
	revokeFails(t, environment, revoked.SenderID, registered.UserSession.Token,
		environment.ownerProof(t, registered.UserSession.Token, revoked.SenderID, "openid-revoked"), http.StatusConflict, "device_registration_revoked")
	revokeFails(t, environment, revoked.SenderID, foreign.UserSession.Token,
		environment.ownerProof(t, foreign.UserSession.Token, revoked.SenderID, "openid-foreign"), http.StatusNotFound, "resource_not_found")
}

func (e *loginEnvironment) ownerProof(t *testing.T, credential, deviceID, openID string) string {
	t.Helper()
	subject := harness.FixtureSubject(string(identity.ProviderWeChat), "wx-app", openID)
	return harness.OwnerProof(t, e.service, e.casdoor, credential, deviceID, subject, nil)
}

// A revocation whose cleanup cannot commit reports the standard failure and
// leaves the registration open, so a client cannot mistake an uncommitted
// revocation for a closed registration, and the retry succeeds.
func TestOwnerRevocationRollsBackWhenCleanupCannotCommit(t *testing.T) {
	environment := startLogin(t)
	environment.provider.Accept("code-revoke-rollback", identity.Identity{AppID: "wx-app", OpenID: "openid-revoke-rollback"})
	owned := environment.loginOK(t, `{"deviceName":"Test Sender","wechatCode":"code-revoke-rollback"}`)
	environment.seedPairing(t, "receiver-revoke-rollback", "pairing-revoke-rollback", owned.SenderID)
	body := environment.ownerProof(t, owned.UserSession.Token, owned.SenderID, "openid-revoke-rollback")

	environment.exec(t, `CREATE FUNCTION pin_glide.identity_sender_registrations_test_reject_close() RETURNS trigger
		LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected registration close failure'; END $$`)
	environment.exec(t, `CREATE TRIGGER trg_identity_sender_registrations_test_reject_close
		BEFORE UPDATE ON pin_glide.identity_sender_registrations
		FOR EACH ROW EXECUTE FUNCTION pin_glide.identity_sender_registrations_test_reject_close()`)

	revokeFails(t, environment, owned.SenderID, owned.UserSession.Token,
		body, http.StatusServiceUnavailable, "service_unavailable")
	authorizes(t, environment, owned.UserSession.Token, identity.ScopeUserSession)
	if state := environment.associationState(t, "pairing-revoke-rollback"); state != "pending" {
		t.Errorf("a failed revocation changed the association state to %q", state)
	}
	// Nothing of the failed attempt survived, so the same credentials and proof
	// close the registration on the retry instead of reporting it as closed.
	environment.exec(t, `DROP TRIGGER trg_identity_sender_registrations_test_reject_close ON pin_glide.identity_sender_registrations`)
	environment.exec(t, `DROP FUNCTION pin_glide.identity_sender_registrations_test_reject_close()`)
	revokeOK(t, environment, owned.SenderID, owned.UserSession.Token, body)
	environment.provider.Accept("code-revoke-rollback-restore", identity.Identity{AppID: "wx-app", OpenID: "openid-revoke-rollback"})
	environment.loginFails(t, `{"deviceName":"Test Sender","wechatCode":"code-revoke-rollback-restore","senderId":"`+owned.SenderID+`"}`,
		http.StatusConflict)
}

// A Sender revocation permanently closes only the presented registration: once
// the owner revokes one, the Sender's own credentials can no longer revoke a
// fresh family or another registration, because the closed registration
// authorizes nothing.
func TestRevokedSenderCannotActOnItsOwnRegistration(t *testing.T) {
	environment := startLogin(t)
	environment.provider.Accept("code-revoke-quiet", identity.Identity{AppID: "wx-app", OpenID: "openid-revoke-quiet"})
	owned := environment.loginOK(t, `{"deviceName":"Test Sender","wechatCode":"code-revoke-quiet"}`)
	body := environment.ownerProof(t, owned.UserSession.Token, owned.SenderID, "openid-revoke-quiet")
	revokeOK(t, environment, owned.SenderID, owned.UserSession.Token, body)

	// The closed registration cannot act again: every credential it held is
	// revoked with it.
	revokeFails(t, environment, owned.SenderID, owned.UserSession.Token,
		body, http.StatusConflict, "device_registration_revoked")
	// Registration closure wins over revocation, expiry and scope on every
	// shared HTTP authentication path, including refresh-backed logout.
	for _, expired := range []bool{false, true} {
		if expired {
			environment.exec(t, `UPDATE pin_glide.identity_credentials
				SET expires_at = now() - interval '1 second' WHERE sender_id = $1`, owned.SenderID)
		}
		for _, token := range []string{owned.UserSession.Token, owned.Uploader.Token, owned.Refresh.Token} {
			for _, operation := range []struct {
				method string
				path   string
				body   string
				bearer string
			}{
				{http.MethodGet, "/v2/self/receivers", "", token},
				{http.MethodGet, "/v2/self/senders", "", token},
				{http.MethodPost, "/v2/messages", `{"messageId":"revoked-message","items":[]}`, token},
				{http.MethodGet, "/v2/messages/revoked-message", "", token},
				{http.MethodPost, "/v2/model/credentials", "", token},
				{http.MethodPost, refreshPath, refreshBody(token, "revoked-operation", 0), ""},
				{http.MethodPost, logoutPath, "", token},
				{http.MethodPost, logoutPath, logoutRefreshBody(token), ""},
				{http.MethodPost, logoutPath, switchAccountBody, token},
			} {
				t.Run(operation.method+" "+operation.path, func(t *testing.T) {
					assertRegistrationRevoked(t, environment, operation.method, operation.path, operation.body, operation.bearer)
				})
			}
		}
	}
	if issued := environment.count(t, `SELECT count(*) FROM pin_glide.identity_credentials WHERE sender_id = $1`, owned.SenderID); issued != 3 {
		t.Errorf("rejected requests changed the credential count to %d, want 3", issued)
	}
	if recorded := environment.count(t, `SELECT count(*) FROM pin_glide.identity_refresh_operations WHERE sender_id = $1`, owned.SenderID); recorded != 0 {
		t.Errorf("rejected requests recorded %d refresh operations, want 0", recorded)
	}
}

func assertRegistrationRevoked(t *testing.T, environment *loginEnvironment, method, path, body, bearer string) {
	t.Helper()

	request, err := http.NewRequest(method, environment.service.BaseURL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	response, err := environment.service.Client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var rejected struct {
		Status int    `json:"status"`
		Code   string `json:"code"`
		Type   string `json:"type"`
	}
	if err := json.NewDecoder(response.Body).Decode(&rejected); err != nil {
		t.Fatalf("decode problem: %v", err)
	}
	if response.StatusCode != http.StatusConflict || rejected.Status != http.StatusConflict ||
		rejected.Code != "device_registration_revoked" || rejected.Type != "/problems/device_registration_revoked" {
		t.Errorf("HTTP %d, problem %+v; want 409 device_registration_revoked", response.StatusCode, rejected)
	}
}
