package server

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Alsanea-Ala/logmon/internal/protocol"
)

// deadlineTrackingConn counts calls to SetReadDeadline so a test can assert
// the per-record loop never arms one; the TCP keepalive, not a read
// deadline, is what is meant to detect a dead peer now.
type deadlineTrackingConn struct {
	net.Conn
	readDeadlineCalls int32
}

func (c *deadlineTrackingConn) SetReadDeadline(t time.Time) error {
	atomic.AddInt32(&c.readDeadlineCalls, 1)
	return c.Conn.SetReadDeadline(t)
}

// TestHandleNeverSetsAReadDeadline is finding 3: a quiet but healthy agent
// used to be dropped after 15 minutes of silence because the per-record loop
// armed a read deadline on every iteration.
func TestHandleNeverSetsAReadDeadline(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	token := "01234567890123456789012345678901"
	run := &runtime{
		config: Config{Agents: map[string]AllowedAgent{"prod-1": {TokenSHA256: TokenHash(token)}}},
		root:   root,
		agents: make(map[string]agentStatus),
	}
	serverConn, clientConn := net.Pipe()
	tracked := &deadlineTrackingConn{Conn: serverConn}
	done := make(chan struct{})
	go func() {
		run.handle(tracked)
		close(done)
	}()
	defer func() {
		clientConn.Close()
		<-done
	}()

	encoder := json.NewEncoder(clientConn)
	scanner := protocol.Scanner(clientConn)
	if err := encoder.Encode(protocol.Hello{Version: protocol.Version, AgentID: "prod-1", Hostname: "api-01", Token: token, Apps: []string{"billing"}}); err != nil {
		t.Fatal(err)
	}
	var ack protocol.Ack
	if err := protocol.Decode(scanner, &ack); err != nil || !ack.OK {
		t.Fatalf("hello ack: %+v, %v", ack, err)
	}
	if err := encoder.Encode(protocol.Record{Source: "file", App: "billing", Category: "error", Line: "ok"}); err != nil {
		t.Fatal(err)
	}
	if err := protocol.Decode(scanner, &ack); err != nil || !ack.OK {
		t.Fatalf("record ack: %+v, %v", ack, err)
	}

	if calls := atomic.LoadInt32(&tracked.readDeadlineCalls); calls != 0 {
		t.Fatalf("SetReadDeadline was called %d times; an idle agent would be dropped", calls)
	}
}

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

// TestValidateRecordRejectsControlCharacters is finding 5: a category
// carrying an escape sequence reached the operator terminal unsanitized.
func TestValidateRecordRejectsControlCharacters(t *testing.T) {
	tests := []struct {
		name     string
		category string
		wantErr  bool
	}{
		{"ANSI escape", "\x1b[31m", true},
		{"C1 control", "\u009b", true},
		{"DEL", "\x7f", true},
		{"embedded tab", "tab\there", true},
		{"invalid UTF-8", string([]byte{0xff, 0xfe}), true},
		{"plain word", "web", false},
		{"non-ASCII letters", "café", false},
		{"space-separated words", "a b", false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			record := protocol.Record{Source: "file", App: "billing", Category: test.category, Line: "x"}
			err := validateRecord(record, map[string]bool{"billing": true})
			if test.wantErr && err == nil {
				t.Fatalf("category %q: expected validation error", test.category)
			}
			if !test.wantErr && err != nil {
				t.Fatalf("category %q: unexpected error: %v", test.category, err)
			}
		})
	}
}

// TestAuthenticateRejectsControlCharactersInHostname keeps the stored
// hostname consistent with the category check: both ride into the TUI
// header unsanitized otherwise.
func TestAuthenticateRejectsControlCharactersInHostname(t *testing.T) {
	token := "01234567890123456789012345678901"
	run := &runtime{config: Config{Agents: map[string]AllowedAgent{"prod-1": {TokenSHA256: TokenHash(token)}}}}
	hello := protocol.Hello{Version: protocol.Version, AgentID: "prod-1", Hostname: "api\x1b]0;pwned\x07-01", Token: token, Apps: []string{"billing"}}
	if run.authenticate(hello) {
		t.Fatal("authenticate accepted a hostname containing control characters")
	}
}
