package http_test

import (
	"slices"
	"strings"
	"testing"
)

func TestPublishedHTTPDescriptionDefinesAnonymousLoginInitialization(t *testing.T) {
	fixture := readFixture[struct {
		operationContract
		Success struct {
			Status string
			Schema string
			Fields []string
		} `json:"success"`
		Errors []string
	}](t, "login_init_v2.json")
	description := published(t)
	operation := operationOf(t, description, fixture.operationContract)
	if security, ok := operation["security"].([]any); !ok || len(security) != 0 {
		t.Errorf("login initialization security = %v, want anonymous", operation["security"])
	}
	if _, ok := operation["requestBody"]; ok {
		t.Error("login initialization requires no request body")
	}

	responses := operation["responses"].(map[string]any)
	response, ok := responses[fixture.Success.Status].(map[string]any)
	if !ok {
		t.Fatalf("login initialization success status %s missing", fixture.Success.Status)
	}
	success := response["content"].(map[string]any)["application/json"].(map[string]any)
	name, schema := schemaOf(t, description, success["schema"])
	if name != fixture.Success.Schema || !slices.Equal(requiredFields(t, schema), fixture.Success.Fields) ||
		!slices.Equal(propertyFields(t, schema), fixture.Success.Fields) {
		t.Errorf("login challenge schema = %s %v, want %v", name, schema, fixture.Success.Fields)
	}
	publishedErrors := map[string]bool{}
	for status := range responses {
		if !strings.HasPrefix(status, "2") {
			publishedErrors[status] = true
		}
	}
	assertFailureStatuses(t, publishedErrors, fixture.Errors)
}
