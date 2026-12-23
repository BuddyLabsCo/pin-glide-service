package http_test

import (
	"slices"
	"testing"
)

func TestPublishedHTTPDescriptionKeepsReceiverPairingsContract(t *testing.T) {
	fixture := readFixture[struct {
		operationContract
		Item struct {
			Schema   string   `json:"schema"`
			Required []string `json:"required"`
		} `json:"item"`
		Errors map[string][]string `json:"errors"`
	}](t, "receiver_pairings_v2.json")
	description := published(t)
	operation := operationOf(t, description, fixture.operationContract)
	success := successSchemaOf(t, description, operation, fixture.Success.Status)
	if success.name != fixture.Success.Schema ||
		!slices.Equal(requiredFields(t, success.schema), fixture.Success.Required) ||
		!slices.Equal(propertyFields(t, success.schema), fixture.Success.Required) {
		t.Fatalf("list schema = %s %v", success.name, success.schema)
	}
	items := success.schema["properties"].(map[string]any)["items"].(map[string]any)
	assertArrayType(t, "Receiver Pairings", items)
	name, item := schemaOf(t, description, items["items"])
	if name != fixture.Item.Schema ||
		!slices.Equal(requiredFields(t, item), fixture.Item.Required) ||
		!slices.Equal(propertyFields(t, item), fixture.Item.Required) {
		t.Fatalf("item schema = %s %v", name, item)
	}
	for field, value := range item["properties"].(map[string]any) {
		if value.(map[string]any)["type"] != "string" {
			t.Errorf("%s schema = %v, want a string", field, value)
		}
	}
	security, _ := operation["security"].([]any)
	if len(security) != 1 || security[0].(map[string]any)["bearerAuth"] == nil {
		t.Errorf("security = %v, want bearerAuth", security)
	}
	if _, ok := operation["requestBody"]; ok {
		t.Error("the list must accept no request body")
	}
	if parameters, _ := operation["parameters"].([]any); len(parameters) != 0 {
		t.Errorf("unexpected Receiver selectors: %v", parameters)
	}
	assertFailureStatuses(t, publishedFailureStatuses(t, operation), fixtureStatuses(fixture.Errors))
}
