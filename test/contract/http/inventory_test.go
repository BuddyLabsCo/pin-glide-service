// This file checks the operation inventory of the published HTTP description.
package http_test

import (
	"slices"
	"strings"
	"testing"
)

var httpInventory = []string{
	"GET /health",
	"GET /v2/messages/{messageId}",
	"GET /v2/receiver/pairings",
	"GET /v2/self/account",
	"GET /v2/self/receivers",
	"GET /v2/self/senders",
	"PATCH /v2/self/pairings/{id}",
	"DELETE /v2/self/pairings/{id}",
	"DELETE /v2/pairing-sessions/{id}",
	"POST /v2/auth/logout",
	"POST /v2/auth/refresh",
	"POST /v2/devices/{id}/revoke",
	"POST /v2/messages",
	"POST /v2/model/credentials",
	"POST /v2/pairing-sessions",
	"POST /v2/pairing-sessions/{id}/authorize",
	"POST /v2/pairing-sessions/{id}/complete",
	"POST /v2/pairing-sessions/{id}/receiver-token",
	"POST /v2/auth/login/complete",
	"POST /v2/auth/login/init",
	"POST /v2/auth/owner/init",
	"POST /v2/webhooks/casdoor",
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
