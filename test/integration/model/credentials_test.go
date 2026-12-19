//go:build integration

// Package model_test exercises authorization and model-key issuance over HTTP
// against disposable PostgreSQL and a fake Bailian provider.
package model_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/BuddyLabsCo/pin-glide-service/internal/api"
	"github.com/BuddyLabsCo/pin-glide-service/internal/db"
	"github.com/BuddyLabsCo/pin-glide-service/internal/identity"
	"github.com/BuddyLabsCo/pin-glide-service/internal/model"
	"github.com/BuddyLabsCo/pin-glide-service/internal/observability"
	bailianfake "github.com/BuddyLabsCo/pin-glide-service/test/fakes/bailian"
	fakecasdoor "github.com/BuddyLabsCo/pin-glide-service/test/fakes/casdoor"
	wechatfake "github.com/BuddyLabsCo/pin-glide-service/test/fakes/wechat"
	"github.com/BuddyLabsCo/pin-glide-service/test/integration/harness"
)

const (
	// credentialsPath is the implemented model credential operation.
	credentialsPath = "/v2/model/credentials"
	// logoutPath ends one Sender's access without closing its registration.
	logoutPath = "/v2/auth/logout"
	// fixturePath is the accepted model credential contract, relative to this
	// package.
	fixturePath = "../../fixtures/contract/http/model_credentials_v2.json"
)

type modelFixture struct {
	Errors map[string][]string `json:"errors"`
}

// problem is the decoded whole-request failure payload.
type problem struct {
	Status    int    `json:"status"`
	Code      string `json:"code"`
	Detail    string `json:"detail"`
	RequestID string `json:"requestId"`
}

// senderBundle is the login payload this suite reads: the registration it may
// restore and the credentials its holder uses.
type senderBundle struct {
	SenderID    string `json:"senderId"`
	UserSession struct {
		Token string `json:"token"`
	} `json:"userSession"`
	Uploader struct {
		Token string `json:"token"`
	} `json:"uploader"`
	Refresh struct {
		Token string `json:"token"`
	} `json:"refresh"`
}

type environment struct {
	logs     *bytes.Buffer
	casdoor  *fakecasdoor.Fake
	service  *harness.Service
	baseURL  string
	provider *wechatfake.Fake
	mint     *bailianfake.Fake
	pool     *sql.DB
	issuance *model.Service
}

func modelDatabase(t *testing.T) (*sql.DB, string) {
	t.Helper()
	postgres := harness.StartPostgres(t)
	postgres.ApplySchema(t, "pin_glide")
	pool, err := db.Open(t.Context(), postgres.DSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	return pool, postgres.DSN
}

// start exercises the actual authentication policy configured by the service.
func start(t *testing.T) *environment {
	t.Helper()
	pool, databaseURL := modelDatabase(t)
	provider, mint := wechatfake.New(), bailianfake.New()
	casdoor := fakecasdoor.New(t)
	logs := new(bytes.Buffer)
	deps := api.Dependencies{
		IdentityProviders: []identity.Provider{provider}, Bailian: mint,
		Logger: observability.NewLogger(logs, "integration"),
	}
	casdoor.Configure(t, &deps)
	service := harness.StartServiceWithDependencies(t, databaseURL, deps)
	return &environment{logs: logs, casdoor: casdoor, service: service, baseURL: service.BaseURL, provider: provider, mint: mint, pool: pool}
}

const issuanceCredential = "synthetic-model-authorization"

type issuanceAuthorizer struct{}

func (issuanceAuthorizer) Authenticate(_ context.Context, credential string) error {
	if credential != issuanceCredential {
		return identity.ErrCredentialInvalid
	}
	return nil
}

func startIssuance(t *testing.T) *environment {
	t.Helper()
	pool, _ := modelDatabase(t)
	mint := bailianfake.New()
	return &environment{pool: pool, mint: mint, issuance: model.NewService(pool, mint, issuanceAuthorizer{})}
}

// configure enables one model configuration the way an operator does, whether
// the row exists already or not.
func (e *environment) configure(t *testing.T, workspaceID, modelID string) {
	t.Helper()

	e.exec(t, `INSERT INTO pin_glide.model_configurations (id, workspace_id, model)
		VALUES ('default', $1, $2)
		ON CONFLICT (id) DO UPDATE
		SET workspace_id = EXCLUDED.workspace_id, model = EXCLUDED.model,
			enabled = true, updated_at = now()`, workspaceID, modelID)
}

// disable keeps the configuration row and stops the service issuing from it.
func (e *environment) disable(t *testing.T) {
	t.Helper()

	e.exec(t, `UPDATE pin_glide.model_configurations
		SET enabled = false, updated_at = now() WHERE id = 'default'`)
}

// sender logs in one installation, restoring senderID when it is given, and
// returns the credentials its holder uses.
func (e *environment) sender(t *testing.T, _ string, openID, senderID string) senderBundle {
	t.Helper()
	var saved *string
	if senderID != "" {
		saved = &senderID
	}
	var issued senderBundle
	harness.SignIn(t, e.service, e.casdoor, identity.Identity{Provider: identity.ProviderWeChat, AppID: "wx-app", OpenID: openID}, saved, &issued)
	return issued
}

// credentials issues one model credential request, reporting a transport
// failure instead of failing the test, so a caller can also run it concurrently.
func (e *environment) credentials(credential string) (*http.Response, []byte, error) {
	return e.post(credentialsPath, "", credential)
}

// post issues one request against the composed service.
func (e *environment) post(path, body, credential string) (*http.Response, []byte, error) {
	return e.request(http.MethodPost, path, body, credential)
}

func (e *environment) request(method, path, body, credential string) (*http.Response, []byte, error) {
	request, err := http.NewRequestWithContext(context.Background(),
		method, e.baseURL+path, strings.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	if credential != "" {
		request.Header.Set("Authorization", "Bearer "+credential)
	}

	response, err := (&http.Client{Timeout: 15 * time.Second}).Do(request)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = response.Body.Close() }()

	payload, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s response: %w", path, err)
	}
	return response, payload, nil
}

// fails requires one failed request and checks its status, its code and that
// the accepted fixture lists that code for that status.
func (e *environment) fails(t *testing.T, credential string, wantStatus int, wantCode string, excludedSecrets ...string) problem {
	t.Helper()

	response, payload, err := e.credentials(credential)
	if err != nil {
		t.Fatalf("model credentials: %v", err)
	}
	for _, secret := range excludedSecrets {
		if strings.Contains(string(payload), secret) {
			t.Fatal("model error response disclosed a rejected key")
		}
	}
	if response.StatusCode != wantStatus {
		t.Fatalf("model credentials status = %d, want %d: %s", response.StatusCode, wantStatus, payload)
	}

	decoded := problem{}
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatalf("decode problem: %v: %s", err, payload)
	}
	if decoded.Code != wantCode {
		t.Errorf("problem code = %q, want %q: %s", decoded.Code, wantCode, payload)
	}
	if accepted := readFixture(t).Errors[strconv.Itoa(wantStatus)]; !slices.Contains(accepted, decoded.Code) {
		t.Errorf("accepted fixture lists %v for status %d, service reported %q", accepted, wantStatus, decoded.Code)
	}
	if decoded.Status != wantStatus {
		t.Errorf("problem status field = %d, want %d", decoded.Status, wantStatus)
	}
	return decoded
}

// exec runs one statement against the disposable database.
func (e *environment) exec(t *testing.T, statement string, args ...any) {
	t.Helper()

	if _, err := e.pool.ExecContext(context.Background(), statement, args...); err != nil {
		t.Fatalf("exec %q: %v", statement, err)
	}
}

// count returns one row count from the disposable database.
func (e *environment) count(t *testing.T, query string, args ...any) int64 {
	t.Helper()

	var value int64
	if err := e.pool.QueryRowContext(context.Background(), query, args...).Scan(&value); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
}

// countStoredValues returns how many rows of the whole Pin Glide schema hold
// value in a textual column. The service must persist no raw provider
// credential, so the check also covers a table this suite does not name.
func (e *environment) countStoredValues(t *testing.T, value string) int64 {
	t.Helper()

	rows, err := e.pool.QueryContext(context.Background(), `
		SELECT table_name, column_name
		FROM information_schema.columns
		WHERE table_schema = 'pin_glide'
		  AND data_type IN ('text', 'character varying', 'character')
		ORDER BY table_name, column_name`)
	if err != nil {
		t.Fatalf("list textual columns: %v", err)
	}

	var columns []string
	for rows.Next() {
		var table, column string
		if err := rows.Scan(&table, &column); err != nil {
			_ = rows.Close()
			t.Fatalf("scan textual column: %v", err)
		}
		columns = append(columns, table+"\x00"+column)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		t.Fatalf("list textual columns: %v", err)
	}
	_ = rows.Close()

	var total int64
	for _, name := range columns {
		table, column, _ := strings.Cut(name, "\x00")
		total += e.count(t, fmt.Sprintf(
			`SELECT count(*) FROM pin_glide.%q WHERE %q::text = $1`, table, column), value)
	}
	return total
}

// readFixture decodes the accepted model credential contract.
func readFixture(t *testing.T) modelFixture {
	t.Helper()

	contents, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("read model credential fixture: %v", err)
	}
	fixture := modelFixture{}
	if err := json.Unmarshal(contents, &fixture); err != nil {
		t.Fatalf("decode model credential fixture: %v", err)
	}
	return fixture
}

func TestModelCredentialsReturnTheProviderKeyWithItsConfigurationSnapshot(t *testing.T) {
	e := startIssuance(t)
	e.configure(t, "llm-workspace", "qwen3.7-flash")
	expiry := time.Now().UTC().Add(20 * time.Minute).Truncate(time.Second)
	e.mint.Answer(model.Credential{APIKey: "st-issued-key", ExpiresAt: expiry})

	issued, err := e.issuance.Credentials(t.Context(), issuanceCredential)
	if err != nil {
		t.Fatal(err)
	}
	if issued.Credential.APIKey != "st-issued-key" || !issued.Credential.ExpiresAt.Equal(expiry) {
		t.Fatal("issuance did not return the provider's key and actual expiry")
	}
	if issued.Configuration != (model.Configuration{WorkspaceID: "llm-workspace", Model: "qwen3.7-flash"}) {
		t.Errorf("unexpected configuration snapshot: %+v", issued.Configuration)
	}
	if requests := e.mint.Requests(); len(requests) != 1 || requests[0].WorkspaceID != issued.Configuration.WorkspaceID {
		t.Error("provider did not receive the enabled workspace")
	}
	if stored := e.countStoredValues(t, issued.Credential.APIKey); stored != 0 {
		t.Errorf("%d database rows contain the raw provider credential", stored)
	}
}

// The enabled row is the only source of the Workspace ID that becomes both the
// published base URL and the parent-key request, so the shipped schema itself
// refuses a stored value that is not one Workspace label.
func TestModelConfigurationRefusesAWorkspaceValueThatIsNotOneLabel(t *testing.T) {
	environment := start(t)

	_, err := environment.pool.ExecContext(context.Background(),
		`INSERT INTO pin_glide.model_configurations (id, workspace_id, model)
		VALUES ('default', 'evil.example/', 'qwen3.7-flash')`)
	if err == nil || !strings.Contains(err.Error(), "chk_model_configurations_workspace_id_is_a_host_label") {
		t.Fatalf("inserting a URL-shaped workspace ID = %v, want the host-label constraint", err)
	}

	// The same statement with one label is accepted, so the refusal above is
	// the constraint rather than a schema the test cannot reach.
	environment.configure(t, "llm-workspace", "qwen3.7-flash")
}
