package http_test

import "testing"

func TestPublishedCasdoorWebhookDescribesRequestSizeRejection(t *testing.T) {
	description := published(t)
	operation := operationOf(t, description, operationContract{
		Path: "/v2/webhooks/casdoor", Method: "post", OperationID: "PostCasdoorWebhook",
	})
	responses, _ := operation["responses"].(map[string]any)
	tooLarge, _ := responses["413"].(map[string]any)
	content, _ := tooLarge["content"].(map[string]any)
	problem, _ := content["application/problem+json"].(map[string]any)
	schema, _ := problem["schema"].(map[string]any)
	if schema["$ref"] != "#/components/schemas/Problem" {
		t.Fatalf("413 must use the shared Problem schema, got %v", tooLarge)
	}
}
