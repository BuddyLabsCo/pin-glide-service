package http_test

import (
	"slices"
	"testing"
)

func TestPublishedHTTPDescriptionDefinesReceiverModelCredentials(t *testing.T) {
	fixture := readFixture[struct {
		operationContract
		Configuration struct {
			Schema   string   `json:"schema"`
			Required []string `json:"required"`
		} `json:"configuration"`
		Errors map[string][]string `json:"errors"`
	}](t, "model_credentials_v2.json")
	description := published(t)
	operation := operationOf(t, description, fixture.operationContract)

	if _, present := operation["requestBody"]; present {
		t.Error("the model credential operation requires no request body")
	}
	security, _ := operation["security"].([]any)
	if len(security) != 1 {
		t.Fatalf("model credential security = %v, want exactly one requirement", operation["security"])
	}
	if requirement, _ := security[0].(map[string]any); len(requirement) != 1 || requirement["bearerAuth"] == nil {
		t.Errorf("model credential security = %v, want the bearer requirement alone", security[0])
	}

	responses := operation["responses"].(map[string]any)
	success, ok := responses[fixture.Success.Status].(map[string]any)
	if !ok {
		t.Fatalf("model credentials do not publish HTTP %s", fixture.Success.Status)
	}
	content := success["content"].(map[string]any)["application/json"].(map[string]any)
	_, body := schemaOf(t, description, content["schema"])
	properties := body["properties"].(map[string]any)
	for _, schema := range []struct {
		value    any
		name     string
		required []string
	}{
		{content["schema"], fixture.Success.Schema, fixture.Success.Required},
		{properties["credential"], fixture.Credential.Schema, fixture.Credential.Required},
		{properties["configuration"], fixture.Configuration.Schema, fixture.Configuration.Required},
	} {
		name, definition := schemaOf(t, description, schema.value)
		if name != schema.name || !slices.Equal(requiredFields(t, definition), schema.required) {
			t.Errorf("schema = %s with required fields %v, want %s with %v", name, requiredFields(t, definition), schema.name, schema.required)
		}
		fields := propertyFields(t, definition)
		if name == fixture.Success.Schema && len(fields) > 0 && fields[0] == "$schema" {
			fields = fields[1:]
		}
		if !slices.Equal(fields, schema.required) {
			t.Errorf("schema %s properties = %v, want %v", name, fields, schema.required)
		}
	}
	statuses := make(map[string]bool, len(responses)-1)
	for status := range responses {
		if status != fixture.Success.Status {
			statuses[status] = true
			assertProblemResponse(t, fixture.Path, fixture.Method, operation, status)
		}
	}
	assertFailureStatuses(t, statuses, fixtureStatuses(fixture.Errors))
}
