package server

import (
	"errors"
	"strings"
	"testing"
)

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
