// This file checks the operation inventory of the published HTTP description.
package http_test

import (
	"slices"
	"strings"
	"testing"
)

var httpInventory = []string{
	"GET /health",
	"GET /v1/messages/{messageId}",
	"GET /v1/self/account",
	"GET /v1/self/receivers",
	"GET /v1/self/senders",
	"PATCH /v1/self/pairings/{id}",
	"DELETE /v1/self/pairings/{id}",
	"DELETE /v1/pairing-sessions/{id}",
	"POST /v1/auth/logout",
	"POST /v1/auth/qq",
	"POST /v1/auth/refresh",
	"POST /v1/auth/wechat",
	"POST /v1/devices/{id}/revoke",
	"POST /v1/messages",
	"POST /v1/model/credentials",
	"POST /v1/pairing-sessions",
	"POST /v1/pairing-sessions/{id}/authorize",
	"POST /v1/pairing-sessions/{id}/complete",
	"POST /v1/pairing-sessions/{id}/receiver-token",
	"POST /v2/auth/login/init",
}

func TestPublishedHTTPDescriptionCarriesTheAdoptedInventory(t *testing.T) {
	description := published(t)
	paths, _ := description["paths"].(map[string]any)
	if len(paths) == 0 {
		t.Fatalf("published description has no operations: %v", description)
	}

	served := []string{}
	for path, value := range paths {
		operations, ok := value.(map[string]any)
		if !ok {
			t.Fatalf("path %s is not an operation item: %v", path, value)
		}
		for method := range operations {
			served = append(served, strings.ToUpper(method)+" "+path)
		}
	}

	want := slices.Clone(httpInventory)
	slices.Sort(served)
	slices.Sort(want)
	if !slices.Equal(served, want) {
		t.Errorf("the published description carries %v, want the adopted inventory %v", served, want)
	}
}
