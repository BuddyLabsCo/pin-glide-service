package http_test

import "testing"

func TestPublishedHTTPDescriptionDocumentsOnlyModelCredentialRefusals(t *testing.T) {
	fixture := readFixture[struct {
		operationContract
		Errors map[string][]string `json:"errors"`
	}](t, "model_credential_refusal_v1.json")
	operation := operationOf(t, published(t), fixture.operationContract)

	if body, present := operation["requestBody"]; present {
		t.Errorf("the model credential operation takes no request body, but publishes %v", body)
	}
	security, _ := operation["security"].([]any)
	if len(security) != 1 {
		t.Fatalf("model credential security = %v, want exactly one requirement", operation["security"])
	}
	if requirement, _ := security[0].(map[string]any); len(requirement) != 1 || requirement["bearerAuth"] == nil {
		t.Errorf("model credential security = %v, want the bearer requirement alone", security[0])
	}

	responses := operation["responses"].(map[string]any)
	statuses := make(map[string]bool, len(responses))
	for status, response := range responses {
		statuses[status] = true
		content := response.(map[string]any)["content"].(map[string]any)
		if _, ok := content["application/problem+json"]; !ok {
			t.Errorf("status %s does not use the problem document", status)
		}
	}
	assertFailureStatuses(t, statuses, fixtureStatuses(fixture.Errors))
}
