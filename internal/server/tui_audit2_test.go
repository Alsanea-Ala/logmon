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
