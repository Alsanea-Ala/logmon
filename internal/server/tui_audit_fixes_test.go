package server

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Alsanea-Ala/logmon/internal/protocol"
)

// TestSafeTextBlanksC1ControlCharacters covers the range r < 0x20 || r == 0x7f
// missed: U+0080-U+009F. U+009B is a CSI introducer on xterm, so leaving it
// untouched would let log text inject an escape sequence.
func TestSafeTextBlanksC1ControlCharacters(t *testing.T) {
	got := safeText("a\u009bb\u0085c")
	want := "a b c"
	if got != want {
		t.Fatalf("safeText(%q) = %q, want %q", "a\u009bb\u0085c", got, want)
	}
}

// TestRecordMsgDoesNotStaleAScanInFlight is finding 8: recordMsg used to bump
// scanVersion, so any scan already in flight came back stale and was dropped
// by the scanMsg case with nothing to retry it.
func TestRecordMsgDoesNotStaleAScanInFlight(t *testing.T) {
	m := newModel(t.TempDir())
	cmd := m.scan()
	if cmd == nil {
		t.Fatal("scan() returned no command")
	}
	version := m.scanVersion

	m.Update(recordMsg(protocol.StoredRecord{AgentID: "prod-1", App: "billing", Line: "x"}))

	result := cmd()
	m.Update(result)
	if len(m.files) != 0 {
		// scanFiles against an empty temp dir finds nothing; the point here
		// is only that the scanMsg was accepted rather than dropped as stale.
		t.Fatalf("unexpected files from scan: %+v", m.files)
	}
	if m.scanVersion != version {
		t.Fatalf("scanVersion changed from %d to %d on a recordMsg", version, m.scanVersion)
	}
}

// TestCollapsedTreeNodeStaysCollapsedAcrossRecords is finding 7: buildFileTree
// always creates nodes with Expanded: true, and recordMsg rebuilt the tree on
// every record, which reopened any folder the operator had just collapsed.
func TestCollapsedTreeNodeStaysCollapsedAcrossRecords(t *testing.T) {
	dataDir := t.TempDir()
	m := newModel(dataDir)
	existing := logFile{
		Date: "2026-01-01", App: "billing", Agent: "prod-1",
		Path: filepath.Join(dataDir, "2026-01-01", "billing", "prod-1.jsonl"),
	}
	m.files = []logFile{existing}
	m.buildFileTree()

	// treeFlattened is [root, dateNode, appNode, fileNode] fully expanded.
	// Collapse the date node (index 1).
	if len(m.treeFlattened) != 4 || m.treeFlattened[1].Depth != 1 {
		t.Fatalf("expected [root, date, app, file]: %+v", m.treeFlattened)
	}
	m.treeFlattened[1].Expanded = false
	m.flattenTree()
	if len(m.treeFlattened) != 2 {
		t.Fatalf("collapsing the date node should hide its children: %+v", m.treeFlattened)
	}

	// A record for the existing file: no new file, tree should not rebuild.
	m.Update(recordMsg(protocol.StoredRecord{
		ReceivedAt: mustParseDate("2026-01-01"), AgentID: "prod-1", App: "billing", Line: "x",
	}))
	if len(m.treeFlattened) != 2 || m.treeFlattened[1].Expanded {
		t.Fatalf("existing-file record reopened the collapsed node: %+v", m.treeFlattened)
	}

	// A record for a new file in the same date: the tree rebuilds, but the
	// date node's collapsed state must survive the rebuild.
	m.Update(recordMsg(protocol.StoredRecord{
		ReceivedAt: mustParseDate("2026-01-01"), AgentID: "prod-2", App: "billing", Line: "y",
	}))
	if len(m.treeFlattened) != 2 || m.treeFlattened[1].Expanded {
		t.Fatalf("new-file record under a collapsed node reopened it: %+v", m.treeFlattened)
	}
}

func mustParseDate(s string) time.Time {
	parsed, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}
	return parsed
}

// TestUpdateStorageErrMsgShowsTheErrorInTheLogPanel is finding 4's TUI half:
// a storageErrMsg sets m.err, the same field a load or scan failure sets, so
// it is drawn on the existing error row in the log panel.
func TestUpdateStorageErrMsgShowsTheErrorInTheLogPanel(t *testing.T) {
	m := newModel(t.TempDir())
	m.width, m.height = 100, 30
	boom := errors.New("disk full")

	m.Update(storageErrMsg{err: boom})
	if m.err != boom {
		t.Fatalf("storageErrMsg did not set m.err: %v", m.err)
	}
	if view := m.View(); !strings.Contains(view, "disk full") {
		t.Fatalf("storage error not shown in the log panel:\n%s", view)
	}
}
