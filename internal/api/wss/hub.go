package wss

import (
	"errors"
	"hash/maphash"
	"sync"

	"github.com/BuddyLabsCo/pin-glide-service/internal/pairing"
	"github.com/BuddyLabsCo/pin-glide-service/internal/protocol"
)

var errHubClosed = errors.New("pairing hub closed")
var publicationSeed = maphash.MakeSeed()

// Hub is the in-memory registry of live pairing connections. One API process
// owns it, so routing and state fan-out stay local to that process and never
// become durable work.
type Hub struct {
	mutex       sync.Mutex
	connections map[string]map[pairing.Side]*Connection
	closed      bool
	publication [64]sync.Mutex
}

// NewHub returns an empty registry.
func NewHub() *Hub {
	return &Hub{connections: map[string]map[pairing.Side]*Connection{}}
}

// lockPublication serializes the initial snapshot with relays and state notifications for its session.
func (h *Hub) lockPublication(sessionID string) func() {
	lock := &h.publication[maphash.String(publicationSeed, sessionID)%uint64(len(h.publication))]
	lock.Lock()
	return lock.Unlock
}

// Subscribe queues the initial snapshot before making a connection available to peers.
func (h *Hub) Subscribe(connection *Connection, initialize func() error) error {
	var previous *Connection
	defer func() {
		if previous != nil && previous != connection {
			previous.Close(closeNothing)
		}
	}()
	unlock := h.lockPublication(connection.sessionID)
	defer unlock()
	if initialize != nil {
		if err := initialize(); err != nil {
			return err
		}
	}
	h.mutex.Lock()
	defer h.mutex.Unlock()
	if h.closed {
		return errHubClosed
	}
	peers := h.connections[connection.sessionID]
	if peers == nil {
		peers = map[pairing.Side]*Connection{}
		h.connections[connection.sessionID] = peers
	}
	previous = peers[connection.side]
	peers[connection.side] = connection
	return nil
}

// Unsubscribe removes one connection. A replaced connection's close runs
// after the replacement registered, so ownership is checked before removal.
func (h *Hub) Unsubscribe(connection *Connection) {
	h.mutex.Lock()
	defer h.mutex.Unlock()

	peers, known := h.connections[connection.sessionID]
	if !known || peers[connection.side] != connection {
		return
	}
	delete(peers, connection.side)
	if len(peers) == 0 {
		delete(h.connections, connection.sessionID)
	}
}

// Relay delivers one participant's handshake frame to the other participant.
// It reports whether a peer was present to receive it.
func (h *Hub) Relay(sessionID string, from pairing.Side, message protocol.PairingRelayOut) bool {
	unlock := h.lockPublication(sessionID)
	defer unlock()
	h.mutex.Lock()
	defer h.mutex.Unlock()

	peers := h.connections[sessionID]
	peer := peers[from.Other()]
	if peer == nil {
		return false
	}
	peer.Send(message)
	return true
}

// SendState publishes one session state snapshot to every participant
// currently subscribed to it. It is the transport half of the domain's change
// callback, so a reconnect and a state change both reach the same code.
func (h *Hub) SendState(sessionID string, message protocol.PairingState) {
	h.send(sessionID, message)
}

// SendTo publishes one message to one participant's connection. A side that is
// not currently subscribed receives nothing.
func (h *Hub) SendTo(sessionID string, side pairing.Side, message any) {
	h.mutex.Lock()
	connection := h.connections[sessionID][side]
	h.mutex.Unlock()

	if connection != nil {
		connection.Send(message)
	}
}

// CloseSession ends every live connection of one session with the meaning of
// intent once the frames already queued for it are written, so a participant
// still learns the state that made its channel unusable before it ends.
func (h *Hub) CloseSession(sessionID string, intent closeIntent) {
	h.mutex.Lock()
	connections := make([]*Connection, 0, len(h.connections[sessionID]))
	for _, connection := range h.connections[sessionID] {
		connections = append(connections, connection)
	}
	h.mutex.Unlock()

	for _, connection := range connections {
		connection.CloseAfterWrite(intent)
	}
}

// send delivers message to every connection of one session.
func (h *Hub) send(sessionID string, message any) {
	h.mutex.Lock()
	peers := make([]*Connection, 0, len(h.connections[sessionID]))
	for _, connection := range h.connections[sessionID] {
		peers = append(peers, connection)
	}
	h.mutex.Unlock()

	for _, connection := range peers {
		connection.Send(message)
	}
}

// Close ends every live pairing connection, so bounded shutdown does not wait
// for a reader that would otherwise block until its transport fails.
func (h *Hub) Close() {
	h.mutex.Lock()
	h.closed = true
	var connections []*Connection
	for _, peers := range h.connections {
		for _, connection := range peers {
			connections = append(connections, connection)
		}
	}
	h.mutex.Unlock()

	for _, connection := range connections {
		connection.Close(closeGoingAway)
	}
}
