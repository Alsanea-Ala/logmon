package server

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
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

// TestLoadRecordsSeeksRatherThanParsingTheWholeFile is finding 17: a file
// much larger than maxVisibleRecords must still load only the tail window,
// in order, exactly maxVisibleRecords long.
func TestLoadRecordsSeeksRatherThanParsingTheWholeFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "logs.jsonl")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	const total = 2500
	encoder := json.NewEncoder(file)
	for i := 0; i < total; i++ {
		if err := encoder.Encode(protocol.StoredRecord{Line: strconv.Itoa(i)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	message := loadRecords(path, 9)().(loadMsg)
	if message.err != nil {
		t.Fatal(message.err)
	}
	if len(message.records) != maxVisibleRecords {
		t.Fatalf("got %d records, want %d", len(message.records), maxVisibleRecords)
	}
	for i, record := range message.records {
		want := strconv.Itoa(total - maxVisibleRecords + i)
		if record.Line != want {
			t.Fatalf("records[%d].Line = %q, want %q (order/window is wrong)", i, record.Line, want)
		}
	}
}

// TestLoadRecordsHandlesAFileSmallerThanOneChunk is finding 17's small-file
// path: a file under tailReadChunk bytes must still load every record, in
// order, with no error from reading past the start of the file.
func TestLoadRecordsHandlesAFileSmallerThanOneChunk(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "logs.jsonl")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	encoder := json.NewEncoder(file)
	for i := 0; i < 5; i++ {
		if err := encoder.Encode(protocol.StoredRecord{Line: strconv.Itoa(i)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	message := loadRecords(path, 1)().(loadMsg)
	if message.err != nil {
		t.Fatal(message.err)
	}
	if len(message.records) != 5 {
		t.Fatalf("got %d records, want 5: %+v", len(message.records), message.records)
	}
	for i, record := range message.records {
		if record.Line != strconv.Itoa(i) {
			t.Fatalf("records[%d].Line = %q, want %q", i, record.Line, strconv.Itoa(i))
		}
	}
}

// TestLoadRecordsNeverReachesAHugeEarlierLine is the test that actually
// distinguishes finding 17's seek from a whole-file parse: a single line far
// earlier in the file, bigger than protocol.MaxFrameSize, would fail a
// forward scan immediately. Seeking backward from the end for only the
// records the panel shows must never reach it.
func TestLoadRecordsNeverReachesAHugeEarlierLine(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "logs.jsonl")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(strings.Repeat("x", protocol.MaxFrameSize+1024) + "\n"); err != nil {
		t.Fatal(err)
	}
	encoder := json.NewEncoder(file)
	const tailRecords = 2500
	for i := 0; i < tailRecords; i++ {
		if err := encoder.Encode(protocol.StoredRecord{Line: strconv.Itoa(i)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	message := loadRecords(path, 3)().(loadMsg)
	if message.err != nil {
		t.Fatalf("a huge line far earlier in the file should never be reached: %v", message.err)
	}
	if len(message.records) != maxVisibleRecords {
		t.Fatalf("got %d records, want %d", len(message.records), maxVisibleRecords)
	}
	if last := message.records[len(message.records)-1].Line; last != strconv.Itoa(tailRecords-1) {
		t.Fatalf("last record is %q, want %q", last, strconv.Itoa(tailRecords-1))
	}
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
