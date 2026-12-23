package http_test

import (
	"regexp"
	"slices"
	"testing"
)

// The published profile contract fixes the allowlist and nullable fields.
func TestPublishedOwnAccountContract(t *testing.T) {
	fixture := readFixture[struct {
		operationContract
		Nullable map[string]string   `json:"nullable"`
		Errors   map[string][]string `json:"errors"`
	}](t, "self_account_v2.json")
	description := published(t)
	operation := operationOf(t, description, fixture.operationContract)
	success := successSchemaOf(t, description, operation, fixture.Success.Status)
	if success.name != fixture.Success.Schema || !slices.Equal(requiredFields(t, success.schema), fixture.Success.Required) || !slices.Equal(propertyFields(t, success.schema), fixture.Success.Required) {
		t.Fatalf("Account success schema = %s %v", success.name, success.schema)
	}
	for field, kind := range fixture.Nullable {
		property := success.schema["properties"].(map[string]any)[field].(map[string]any)
		kinds, _ := property["type"].([]any)
		if !slices.Contains(kinds, any("null")) || !slices.Contains(kinds, any(kind)) {
			t.Errorf("%s must allow %s or null: %v", field, kind, property)
		}
	}
	if parameters, _ := operation["parameters"].([]any); len(parameters) != 0 {
		t.Fatal("Account lookup accepts caller-selected parameters")
	}
	if _, ok := operation["requestBody"]; ok {
		t.Fatal("Account lookup accepts a body")
	}
	security := operation["security"].([]any)
	if len(security) != 1 {
		t.Fatalf("Account security = %v", security)
	}
	if _, ok := security[0].(map[string]any)["bearerAuth"]; !ok {
		t.Fatal("Account lookup does not require Bearer authentication")
	}
	assertOwnAccountErrors(t, operation, fixture.Errors)
}

func assertOwnAccountErrors(t *testing.T, operation map[string]any, accepted map[string][]string) {
	t.Helper()
	assertFailureStatuses(t, publishedFailureStatuses(t, operation), fixtureStatuses(accepted))
	descriptionText, _ := operation["description"].(string)
	statusLine := regexp.MustCompile(`(?m)^- \*\*([0-9]{3})\*\* (.+)$`)
	errorCode := regexp.MustCompile("`([a-z_]+)`")
	publishedCodes := make(map[string][]string)
	for _, line := range statusLine.FindAllStringSubmatch(descriptionText, -1) {
		for _, match := range errorCode.FindAllStringSubmatch(line[2], -1) {
			publishedCodes[line[1]] = append(publishedCodes[line[1]], match[1])
		}
	}
	if len(publishedCodes) != len(accepted) {
		t.Errorf("published Account error mappings = %v, want %v", publishedCodes, accepted)
	}
	for status, want := range accepted {
		got := publishedCodes[status]
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("published Account error codes for %s = %v, want %v", status, got, want)
		}
	}
}
