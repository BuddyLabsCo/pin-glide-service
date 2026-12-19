package wss

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BuddyLabsCo/pin-glide-service/internal/pairing"
	"github.com/BuddyLabsCo/pin-glide-service/internal/protocol"
	"github.com/coder/websocket"
)

func TestPairingUpgradeClosesWhenSessionIsCanceledDuringHandshake(t *testing.T) {
	session := pairing.Session{ID: "session", State: pairing.StateAwaitingConfirmation, ExpiresAt: time.Now().Add(time.Minute)}
	sessions := &cancelablePairingSession{session: session}
	socket := NewPairingSocket(sessions, NewHub(), nil)
	paused := make(chan struct{})
	release := make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			sessions.canceled.Store(true)
			canceled, _ := sessions.SessionByID(ctx, session.ID)
			socket.SessionChanged(session.ID, canceled.View(time.Now()))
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
	if _, _, err := conn.Read(ctx); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Fatalf("canceled Pairing subscription got %v, want policy close before any state frame", err)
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
	session  pairing.Session
	canceled atomic.Bool
}

func (s *cancelablePairingSession) SessionByID(context.Context, string) (pairing.Session, error) {
	session := s.session
	if s.canceled.Load() {
		session.State = pairing.StateCanceled
	}
	return session, nil
}

func (s *cancelablePairingSession) Resolve(ctx context.Context, _ string, _ time.Time) (pairing.Resolved, error) {
	session, err := s.SessionByID(ctx, s.session.ID)
	return pairing.Resolved{Session: session, Side: pairing.SideReceiver}, err
}

func (*cancelablePairingSession) SenderOf(context.Context, string) (string, error) {
	return "", pairing.ErrCredentialInvalid
}
