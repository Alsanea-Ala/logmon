package server

import (
	"context"
	"encoding/json"
	"net"
	"testing"
	"time"

	"github.com/Alsanea-Ala/logmon/internal/protocol"
)

// TestHandleReturnsPromptlyWhenContextCancelledDuringHandshake is finding 4:
// a connection still mid-handshake when shutdown starts used to never be
// closed, since closeConnections only closed registered connections.
func TestHandleReturnsPromptlyWhenContextCancelledDuringHandshake(t *testing.T) {
	token := "01234567890123456789012345678901"
	run := &runtime{
		config: Config{Agents: map[string]AllowedAgent{"prod-1": {TokenSHA256: TokenHash(token)}}},
		agents: make(map[string]agentStatus),
	}
	ctx, cancel := context.WithCancel(context.Background())
	run.ctx = ctx
	serverConn, clientConn := net.Pipe()
	done := make(chan struct{})
	go func() {
		run.handle(serverConn)
		close(done)
	}()

	cancel()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("handle did not return after ctx cancellation during handshake")
	}

	// The agent, unaware the server already closed its side, sends a valid
	// hello anyway; that must not block the client either.
	encoder := json.NewEncoder(clientConn)
	helloErr := make(chan error, 1)
	go func() {
		helloErr <- encoder.Encode(protocol.Hello{Version: protocol.Version, AgentID: "prod-1", Hostname: "api-01", Token: token, Apps: []string{"billing"}})
	}()
	select {
	case <-helloErr:
	case <-time.After(2 * time.Second):
		t.Fatal("client hello blocked after the server closed the connection")
	}
	clientConn.Close()
}

// TestServeWorkersReturnOnContextCancellation is finding 4's other half: once
// a connection is registered, cancelling ctx must still unblock the handler
// so Run's workers.Wait() does not hang at shutdown.
func TestServeWorkersReturnOnContextCancellation(t *testing.T) {
	token := "01234567890123456789012345678901"
	run := &runtime{
		config: Config{Agents: map[string]AllowedAgent{"prod-1": {TokenSHA256: TokenHash(token)}}},
		slots:  make(chan struct{}, 10),
		agents: make(map[string]agentStatus),
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	serveErr := make(chan error, 1)
	go func() { serveErr <- run.serve(ctx, listener) }()

	conn, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	encoder := json.NewEncoder(conn)
	scanner := protocol.Scanner(conn)
	if err := encoder.Encode(protocol.Hello{Version: protocol.Version, AgentID: "prod-1", Hostname: "api-01", Token: token, Apps: []string{"billing"}}); err != nil {
		t.Fatal(err)
	}
	var ack protocol.Ack
	if err := protocol.Decode(scanner, &ack); err != nil || !ack.OK {
		t.Fatalf("hello ack: %+v, %v", ack, err)
	}

	cancel()
	listener.Close()

	done := make(chan struct{})
	go func() {
		run.workers.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("workers.Wait() did not return after ctx cancellation")
	}
	<-serveErr
}
