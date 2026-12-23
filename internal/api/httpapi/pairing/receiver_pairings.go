package pairing

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
)

// ReceiverPairing is one active association in the Receiver's snapshot.
type ReceiverPairing struct {
	PairingID string `json:"pairingId" doc:"Pairing ID shared by the Sender and Receiver"`
	SenderID  string `json:"senderId" doc:"Sender that owns the Pairing"`
}

// ReceiverPairingList is the Receiver's complete snapshot of active Pairings.
type ReceiverPairingList struct {
	Items []ReceiverPairing `json:"items" nullable:"false" doc:"Active Pairings for this Receiver, or an empty array when it has none"`
}

type receiverPairingsOutput struct {
	Body ReceiverPairingList
}

func registerReceiverPairings(api huma.API, handlers Handlers) {
	huma.Register(api, huma.Operation{
		OperationID: "GetReceiverPairings",
		Tags:        []string{TagPairing},
		Method:      http.MethodGet,
		Path:        "/v2/receiver/pairings",
		Summary:     "List the Receiver's active Pairings",
		Description: "Returns a complete snapshot for the Receiver identified by its current bearer credential R, even when it is offline. " +
			"Pending replacements leave the current Pairing visible until they commit. Presenting R consumes any outstanding issuance grant for that credential. " +
			"Only a successful response establishes which Pairings are absent. Responses use Cache-Control: no-store. " +
			"An absent credential returns 401 credential_missing. An unusable or wrongly scoped credential returns 401 credential_invalid. Storage failures return 503 service_unavailable.",
		Errors:   []int{http.StatusUnauthorized, http.StatusServiceUnavailable},
		Security: []map[string][]string{{"bearerAuth": {}}},
	}, func(ctx context.Context, _ *struct{}) (*receiverPairingsOutput, error) {
		pairings, err := handlers.Sessions.ReceiverPairings(ctx, bearerCredential(ctx), time.Now().UTC())
		if err != nil {
			return nil, err
		}
		output := &receiverPairingsOutput{}
		output.Body.Items = make([]ReceiverPairing, 0, len(pairings))
		for _, pairing := range pairings {
			output.Body.Items = append(output.Body.Items, ReceiverPairing{PairingID: pairing.PairingID, SenderID: pairing.SenderID})
		}
		return output, nil
	})
}
