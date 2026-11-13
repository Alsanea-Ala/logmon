package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Alsanea-Ala/logmon/internal/protocol"
)

// TestReportStorageErrorHeadlessWritesToErrorLog is finding 4's headless half:
// with no TUI program running, a storage failure must be visible somewhere,
// and the alt screen rules out stdout/stderr unless there is no screen.
func TestReportStorageErrorHeadlessWritesToErrorLog(t *testing.T) {
	var buf bytes.Buffer
	original := errorLog
	errorLog = &buf
	defer func() { errorLog = original }()

	run := &runtime{}
	run.reportStorageError(errors.New("disk full"))

	if !strings.Contains(buf.String(), "disk full") {
		t.Fatalf("headless storage error was not logged, got %q", buf.String())
	}
}

// TestHandleReportsAStorageFailure is finding 4's wiring: handle() used to
// drop the connection on a failed append with no trace at all. Headless mode
// (run.program == nil) must surface it on errorLog.
func TestHandleReportsAStorageFailure(t *testing.T) {
	var buf bytes.Buffer
	original := errorLog
	errorLog = &buf
	defer func() { errorLog = original }()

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

	// Disable the path the first record will land on, the same way a
	// rollback failure would, so append fails deterministically.
	now := time.Now().UTC()
	path := filepath.Join(now.Format(time.DateOnly), "billing", "prod-1.jsonl")
	run.failed = map[string]error{path: errors.New("rollback failed")}

	serverConn, clientConn := net.Pipe()
	done := make(chan struct{})
	go func() {
		run.handle(serverConn)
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
	if err := encoder.Encode(protocol.Record{Source: "file", App: "billing", Category: "error", Line: "payment failed"}); err != nil {
		t.Fatal(err)
	}

	<-done
	if !strings.Contains(buf.String(), "disabled") {
		t.Fatalf("a failed append should be reported on errorLog, got %q", buf.String())
	}
}

// TestAppendRefusesOnADisabledPath is finding 12: a path already in
// run.failed (a prior rollback failure) must refuse the write outright rather
// than attempt another append that could partially succeed.
func TestAppendRefusesOnADisabledPath(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	record := protocol.StoredRecord{
		ReceivedAt: time.Now().UTC(), AgentID: "prod-1", Hostname: "api-01",
		Source: "file", App: "billing", Category: "error", Line: "payment failed",
	}
	path := filepath.Join(record.ReceivedAt.Format(time.DateOnly), record.App, record.AgentID+".jsonl")

	run := &runtime{root: root, failed: map[string]error{path: errors.New("rollback failed")}}
	err = run.append(record)
	if err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("append on a disabled path should refuse, got %v", err)
	}

	matches, globErr := filepath.Glob(filepath.Join(dir, "*", "billing", "prod-1.jsonl"))
	if globErr != nil {
		t.Fatal(globErr)
	}
	if len(matches) != 0 {
		t.Fatalf("append wrote to a disabled path: %v", matches)
	}
}
