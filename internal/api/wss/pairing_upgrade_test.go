package wss

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BuddyLabsCo/pin-glide-service/internal/observability"
	"github.com/BuddyLabsCo/pin-glide-service/internal/pairing"
	"github.com/BuddyLabsCo/pin-glide-service/internal/protocol"
	"github.com/coder/websocket"
)

func TestPairingUpgradeRecordsFailedRechecks(t *testing.T) {
	for _, test := range []struct {
		name string
		want websocket.StatusCode
	}{
		{"canceled", websocket.StatusPolicyViolation},
		{"storage unavailable", websocket.StatusInternalError},
	} {
		t.Run(test.name, func(t *testing.T) {
			testPairingUpgradeClose(t, test.want)
		})
	}
}

func testPairingUpgradeClose(t *testing.T, want websocket.StatusCode) {
	t.Helper()
	session := pairing.Session{ID: "session", State: pairing.StateAwaitingConfirmation, ExpiresAt: time.Now().Add(time.Minute)}
	sessions := &cancelablePairingSession{session: session}
	socket := NewPairingSocket(sessions, NewHub(), nil)
	recorded := make(pairingCloseRecords, 2)
	socket.SetDiagnostics(recorded)
	finished := make(chan struct{})
	paused := make(chan struct{})
	release := make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(finished)
		r = r.WithContext(observability.WithRequestID(r.Context(), "upgrade-request"))
		writer := pausedUpgradeWriter{ResponseWriter: w, pause: func() {
			close(paused)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}}
		if err := socket.Serve(writer, r, session.ID, func() {}); err != nil {
			http.Error(w, "upgrade refused", http.StatusUnauthorized)
		}
	}))
	defer server.Close()

	go func() {
		select {
		case <-paused:
			if want == websocket.StatusInternalError {
				sessions.unavailable.Store(true)
			} else {
				sessions.canceled.Store(true)
				canceled, _ := sessions.SessionByID(ctx, session.ID)
				socket.SessionChanged(session.ID, canceled.View(time.Now()))
			}
			close(release)
		case <-ctx.Done():
		}
	}()

	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), &websocket.DialOptions{
		Subprotocols: []string{protocol.Subprotocol},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.CloseNow() }()
	if _, _, err := conn.Read(ctx); websocket.CloseStatus(err) != want {
		t.Fatalf("Pairing subscription got %v, want close %d before any state frame", err, want)
	}
	select {
	case <-finished:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if len(recorded) != 1 {
		t.Fatalf("accepted subscription wrote %d close records, want 1", len(recorded))
	}
	event := <-recorded
	if event.Subject != session.ID || event.RequestID != "upgrade-request" || event.Code == nil || *event.Code != int(want) {
		t.Errorf("unexpected close record: %+v", event)
	}
}

type pairingCloseRecords chan observability.DiagnosticEvent

func (pairingCloseRecords) RecordHTTP(observability.DiagnosticEvent) {}

func (r pairingCloseRecords) RecordWSS(event observability.DiagnosticEvent) { r <- event }

// A notification and a peer relay that occur after the recheck reads the
// Session must reach the client after its initial snapshot.
func TestPairingUpgradePublishesSnapshotBeforeRelayAndStateChange(t *testing.T) {
	now := time.Now()
	session := pairing.Session{ID: "session", AuthorizedSenderID: "sender", State: pairing.StateAwaitingConfirmation, ExpiresAt: now.Add(time.Minute)}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	paused, release := make(chan struct{}), make(chan struct{})
	var attempts atomic.Int32
	sessions := &cancelablePairingSession{session: session, checkSender: func() (string, error) {
		if attempts.Add(1) == 2 {
			close(paused)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		return "sender", nil
	}}
	hub := NewHub()
	socket := NewPairingSocket(sessions, hub, nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := socket.Serve(w, r, session.ID, func() {}); err != nil {
			http.Error(w, "upgrade refused", http.StatusUnauthorized)
		}
	}))
	defer server.Close()
	sent := make(chan bool, 1)
	go func() {
		select {
		case <-paused:
		case <-ctx.Done():
			return
		}
		relayed := make(chan bool, 1)
		notified := make(chan struct{})
		go func() {
			relayed <- hub.Relay(session.ID, pairing.SideReceiver, protocol.PairingRelayOut{
				Version: protocol.WSSVersion, Type: "pairing_relay", SessionID: session.ID, Side: "receiver", Payload: "cGVlcg==",
			})
		}()
		go func() {
			sessions.confirmed.Store(true)
			updated, _ := sessions.SessionByID(ctx, session.ID)
			socket.SessionChanged(session.ID, updated.View(now))
			close(notified)
		}()
		deliveries := make(chan bool, 1)
		go func() {
			delivered := <-relayed
			<-notified
			deliveries <- delivered
		}()
		// Let earlier deliveries finish if they can bypass the initial snapshot.
		select {
		case delivered := <-deliveries:
			close(release)
			sent <- delivered
		case <-time.After(50 * time.Millisecond):
			close(release)
			sent <- <-deliveries
		}
	}()

	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), &websocket.DialOptions{
		Subprotocols: []string{protocol.Subprotocol},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.CloseNow() }()
	read := func() (frame struct {
		Type    string
		Session protocol.PairingSessionView
		Payload string
	}) {
		_, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &frame); err != nil {
			t.Fatal(err)
		}
		return frame
	}
	initial := read()
	if initial.Type != "pairing_state" || initial.Session.ReceiverConfirmed {
		t.Fatalf("first frame did not contain the initial snapshot: %+v", initial)
	}
	var sawRelay, sawConfirmation bool
	for range 2 {
		frame := read()
		sawRelay = sawRelay || (frame.Type == "pairing_relay" && frame.Payload == "cGVlcg==")
		sawConfirmation = sawConfirmation || (frame.Type == "pairing_state" && frame.Session.ReceiverConfirmed)
	}
	if !<-sent || !sawRelay || !sawConfirmation {
		t.Fatal("peer relay or concurrent Receiver confirmation was lost")
	}
}

type pausedUpgradeWriter struct {
	http.ResponseWriter
	pause func()
}

func (w pausedUpgradeWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w pausedUpgradeWriter) WriteHeader(status int) {
	if status == http.StatusSwitchingProtocols {
		w.pause()
	}
	w.ResponseWriter.WriteHeader(status)
}

type cancelablePairingSession struct {
	session     pairing.Session
	canceled    atomic.Bool
	unavailable atomic.Bool
	confirmed   atomic.Bool
	checkSender func() (string, error)
}

func (s *cancelablePairingSession) SessionByID(context.Context, string) (pairing.Session, error) {
	if s.unavailable.Load() {
		return pairing.Session{}, pairing.ErrStorageUnavailable
	}
	session := s.session
	if s.confirmed.Load() {
		now := time.Now()
		session.ReceiverConfirmedAt = &now
	}
	if s.canceled.Load() {
		session.State = pairing.StateCanceled
	}
	return session, nil
}

func (s *cancelablePairingSession) Resolve(ctx context.Context, _ string, _ time.Time) (pairing.Resolved, error) {
	session, err := s.SessionByID(ctx, s.session.ID)
	return pairing.Resolved{Session: session, Side: pairing.SideReceiver}, err
}

func (s *cancelablePairingSession) SenderOf(context.Context, string) (string, error) {
	if s.checkSender != nil {
		return s.checkSender()
	}
	return "", pairing.ErrCredentialInvalid
}
