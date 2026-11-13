package server

import (
	"errors"
	"strings"
	"testing"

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
