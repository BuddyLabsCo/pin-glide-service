package http_test

import (
	"slices"
	"testing"
)

type recoveryOperation struct {
	operationContract
	RequestProperties []string `json:"requestProperties"`
	RequestRequired   []string `json:"requestRequired"`
}

type recoveryFixture struct {
	Init struct {
		recoveryOperation
		Operations []string `json:"operations"`
	} `json:"init"`
	Authorize struct {
		recoveryOperation
		ResponseSchema string   `json:"responseSchema"`
		Statuses       []string `json:"statuses"`
	} `json:"authorize"`
}

func TestPublishedHTTPDescriptionIncludesSessionBoundRecovery(t *testing.T) {
	fixture := readFixture[recoveryFixture](t, "receiver_recovery_v2.json")
	description := published(t)
	for _, expected := range []recoveryOperation{fixture.Init.recoveryOperation, fixture.Authorize.recoveryOperation} {
		t.Run(expected.OperationID, func(t *testing.T) {
			operation := operationOf(t, description, expected.operationContract)
			requestBody := operation["requestBody"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)
			_, request := schemaOf(t, description, requestBody["schema"])
			if properties := propertyFields(t, request); !slices.Equal(properties, expected.RequestProperties) {
				t.Errorf("request fields = %v, want %v", properties, expected.RequestProperties)
			}
			if required := requiredFields(t, request); !slices.Equal(required, expected.RequestRequired) {
				t.Errorf("required fields = %v, want %v", required, expected.RequestRequired)
			}
		})
	}

	init := operationOf(t, description, fixture.Init.operationContract)
	body := init["requestBody"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)
	_, schema := schemaOf(t, description, body["schema"])
	operations := schema["properties"].(map[string]any)["operation"].(map[string]any)["enum"].([]any)
	if len(operations) != len(fixture.Init.Operations) {
		t.Fatalf("owner operations = %v, want %v", operations, fixture.Init.Operations)
	}
	for i, expected := range fixture.Init.Operations {
		if operations[i] != expected {
			t.Errorf("owner operation %d = %q, want %q", i, operations[i], expected)
		}
	}

	authorize := operationOf(t, description, fixture.Authorize.operationContract)
	responses := authorize["responses"].(map[string]any)
	for _, status := range fixture.Authorize.Statuses {
		if _, ok := responses[status]; !ok {
			t.Errorf("Pairing authorization has no %s response", status)
		}
	}
	if len(responses) != len(fixture.Authorize.Statuses) {
		t.Errorf("Pairing authorization has %d responses, want %v", len(responses), fixture.Authorize.Statuses)
	}
	success := responses["200"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)
	if name, _ := schemaOf(t, description, success["schema"]); name != fixture.Authorize.ResponseSchema {
		t.Errorf("approval response schema = %q, want %q", name, fixture.Authorize.ResponseSchema)
	}
}
