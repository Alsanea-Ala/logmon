package server

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/Alsanea-Ala/logmon/internal/protocol"
)

// TestFilteredStaysLiveAfterTheRecordCap is finding 1: filterKey() used to
// key on len(m.records), which stops moving once appendRecord starts
// evicting the oldest record to hold the cap at maxVisibleRecords. From that
// point the cache never invalidates again and the log panel freezes on
// whatever it last computed at exactly 1,000 records.
func TestFilteredStaysLiveAfterTheRecordCap(t *testing.T) {
	dataDir := t.TempDir()
	m := newModel(dataDir)
	file := logFile{
		Date:  "2026-01-01",
		App:   "app",
		Agent: "a1",
		Path:  filepath.Join(dataDir, "2026-01-01", "app", "a1.jsonl"),
	}
	m.files = []logFile{file}
	m.buildFileTree()

	stamp := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 1005; i++ {
		updated, _ := m.Update(recordMsg(protocol.StoredRecord{
			ReceivedAt: stamp.Add(time.Duration(i) * time.Millisecond),
			AgentID:    "a1",
			App:        "app",
			Line:       fmt.Sprintf("line %d", i),
		}))
		m = updated.(*model)
	}

	wantLast := "line 1004"
	if last := m.records[len(m.records)-1].Line; last != wantLast {
		t.Fatalf("m.records ends with %q, want %q", last, wantLast)
	}

	filtered := m.filtered()
	if last := filtered[len(filtered)-1].Line; last != wantLast {
		t.Fatalf("filtered() ends with %q, want %q (panel is frozen at the cap)", last, wantLast)
	}

	if m.lineIndex != len(filtered)-1 {
		t.Fatalf("lineIndex = %d, want %d (the newest record)", m.lineIndex, len(filtered)-1)
	}
	if got := filtered[m.lineIndex].Line; got != wantLast {
		t.Fatalf("filtered()[lineIndex] = %q, want %q", got, wantLast)
	}
}

// TestEnsureFileSkipsScanForAKnownNonSelectedFile is finding 7: ensureFile
// scanned m.files linearly on every recordMsg, and files grows with no
// retention. A record for a file that is already known but not the one on
// screen must neither add a file nor move the selection.
func TestEnsureFileSkipsScanForAKnownNonSelectedFile(t *testing.T) {
	dataDir := t.TempDir()
	m := newModel(dataDir)
	selected := logFile{
		Date: "2026-01-01", App: "app", Agent: "a1",
		Path: filepath.Join(dataDir, "2026-01-01", "app", "a1.jsonl"),
	}
	known := logFile{
		Date: "2026-01-01", App: "app", Agent: "a2",
		Path: filepath.Join(dataDir, "2026-01-01", "app", "a2.jsonl"),
	}
	m.files = []logFile{selected, known}
	m.fileIndex = 0
	m.buildFileTree()

	index, added := m.ensureFile(known)
	if added {
		t.Fatalf("ensureFile reported added=true for a file already in m.files")
	}
	if index == m.fileIndex {
		t.Fatalf("ensureFile returned the selected index %d for the non-selected file", index)
	}
	if len(m.files) != 2 {
		t.Fatalf("len(m.files) = %d, want 2 (no duplicate added)", len(m.files))
	}
	if m.fileIndex != 0 {
		t.Fatalf("m.fileIndex changed to %d, want 0", m.fileIndex)
	}
}

// TestEnsureFileAddsAnUnknownFileOnce covers the plain new-file path still
// works after the fast paths were added, and that it is not added twice.
func TestEnsureFileAddsAnUnknownFileOnce(t *testing.T) {
	dataDir := t.TempDir()
	m := newModel(dataDir)
	selected := logFile{
		Date: "2026-01-01", App: "app", Agent: "a1",
		Path: filepath.Join(dataDir, "2026-01-01", "app", "a1.jsonl"),
	}
	m.files = []logFile{selected}
	m.fileIndex = 0
	m.buildFileTree()

	fresh := logFile{
		Date: "2026-01-01", App: "app", Agent: "a2",
		Path: filepath.Join(dataDir, "2026-01-01", "app", "a2.jsonl"),
	}

	_, added := m.ensureFile(fresh)
	if !added {
		t.Fatalf("ensureFile reported added=false for a brand new file")
	}
	if len(m.files) != 2 {
		t.Fatalf("len(m.files) = %d, want 2 after adding the new file", len(m.files))
	}

	_, added = m.ensureFile(fresh)
	if added {
		t.Fatalf("ensureFile added the same file twice")
	}
	if len(m.files) != 2 {
		t.Fatalf("len(m.files) = %d, want 2 after the repeat call", len(m.files))
	}
}

// TestScanMsgTreatsAPathDroppedByScanAsNew is finding 7's set-sync case:
// scanMsg replaces m.files wholesale, so a path known before the scan but
// absent afterward must be treated as new, not as a stale "known" hit.
func TestScanMsgTreatsAPathDroppedByScanAsNew(t *testing.T) {
	dataDir := t.TempDir()
	m := newModel(dataDir)
	gone := logFile{
		Date: "2026-01-01", App: "app", Agent: "a1",
		Path: filepath.Join(dataDir, "2026-01-01", "app", "a1.jsonl"),
	}
	kept := logFile{
		Date: "2026-01-01", App: "app", Agent: "a2",
		Path: filepath.Join(dataDir, "2026-01-01", "app", "a2.jsonl"),
	}
	m.files = []logFile{gone, kept}
	m.fileIndex = 1
	m.buildFileTree()

	// Warm fileSet with "gone" via the linear-scan fallback before it is
	// dropped by the scan below.
	if _, added := m.ensureFile(gone); added {
		t.Fatalf("ensureFile reported added=true for a file already in m.files")
	}

	m.Update(scanMsg{version: m.scanVersion, files: []logFile{kept}})
	if len(m.files) != 1 || m.files[0].Path != kept.Path {
		t.Fatalf("scanMsg did not replace m.files as expected: %+v", m.files)
	}

	index, added := m.ensureFile(gone)
	if !added {
		t.Fatalf("ensureFile reported added=false for a path the scan dropped")
	}
	if len(m.files) != 2 {
		t.Fatalf("len(m.files) = %d, want 2 after re-adding the dropped path", len(m.files))
	}
	_ = index
}
