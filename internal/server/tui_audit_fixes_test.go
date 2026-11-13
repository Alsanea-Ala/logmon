package server

import (
	"errors"
	"strings"
	"testing"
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
