package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/BuddyLabsCo/pin-glide-service/internal/api/httpapi"
	"github.com/BuddyLabsCo/pin-glide-service/internal/protocol"
)

func TestReceiverPairingsAdmissionRejectionPreventsCaching(t *testing.T) {
	handler, admission := httpapi.New(http.NewServeMux(), httpapi.Dependencies{})
	admission.Close()

	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/v2/receiver/pairings", nil)
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503: %s", response.Code, response.Body)
	}
	var problem httpapi.Problem
	if err := json.Unmarshal(response.Body.Bytes(), &problem); err != nil {
		t.Fatalf("decode shutdown response: %v", err)
	}
	if problem.Code != protocol.ServiceUnavailable {
		t.Errorf("problem code = %q, want %q", problem.Code, protocol.ServiceUnavailable)
	}
	if got := response.Result().Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
}

// Shutdown must stop new work, let admitted work finish, and stay bounded when
// admitted work never finishes.
func TestAdmissionStopsNewWorkAndWaitsForAdmittedWork(t *testing.T) {
	admission := httpapi.NewAdmission()

	release, ok := admission.Begin()
	if !ok {
		t.Fatal("open gate rejected work")
	}

	admission.Close()
	if _, ok := admission.Begin(); ok {
		t.Fatal("closed gate admitted new work")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := admission.Wait(ctx); err == nil {
		t.Fatal("Wait ignored work still in flight")
	}

	release()
	if err := admission.Wait(context.Background()); err != nil {
		t.Fatalf("Wait after release: %v", err)
	}
}
