package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Alsanea-Ala/logmon/internal/protocol"
)

func TestEmitChunksFitProtocolFrame(t *testing.T) {
	line := strings.Repeat("\x00", protocol.MaxLineSize*2+1)
	records := make(chan protocol.Record, 3)
	source := Source{Type: "file", App: "app", Category: "test"}
	if err := emit(context.Background(), records, source, line, "", nil); err != nil {
		t.Fatal(err)
	}

	var rebuilt strings.Builder
	for range 3 {
		record := <-records
		data, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		if len(data)+1 > protocol.MaxFrameSize {
			t.Fatalf("encoded frame is %d bytes", len(data)+1)
		}
		rebuilt.WriteString(record.Line)
	}
	if rebuilt.String() != line {
		t.Fatal("chunked line was not preserved")
	}
}

func TestParseCommandLine(t *testing.T) {
	t.Run("docker timestamp", func(t *testing.T) {
		line, stamp, cursor, _, err := parseCommandLine("docker", "2026-09-13T10:20:30.123Z payment failed")
		if err != nil || line != "payment failed" || cursor != "" || stamp == nil || stamp.Format(time.RFC3339Nano) != "2026-09-13T10:20:30.123Z" {
			t.Fatalf("unexpected parse result: %q, %v, %q, %v", line, stamp, cursor, err)
		}
	})

	t.Run("docker without timestamp", func(t *testing.T) {
		line, stamp, _, _, err := parseCommandLine("docker", "plain line")
		if err != nil || line != "plain line" || stamp != nil {
			t.Fatalf("unexpected parse result: %q, %v, %v", line, stamp, err)
		}
	})

	t.Run("journal metadata", func(t *testing.T) {
		line, stamp, cursor, _, err := parseCommandLine("journald", `{"MESSAGE":"started","__REALTIME_TIMESTAMP":"1000000","__CURSOR":"s=1"}`)
		if err != nil || line != "started" || cursor != "s=1" || stamp == nil || !stamp.Equal(time.Unix(1, 0).UTC()) {
			t.Fatalf("unexpected parse result: %q, %v, %q, %v", line, stamp, cursor, err)
		}
	})

	t.Run("journal binary message", func(t *testing.T) {
		line, _, _, _, err := parseCommandLine("journald", `{"MESSAGE":[104,105]}`)
		if err != nil || line != "hi" {
			t.Fatalf("unexpected parse result: %q, %v", line, err)
		}
	})

	t.Run("journal unparseable message falls back to raw text", func(t *testing.T) {
		line, _, _, _, err := parseCommandLine("journald", `{"MESSAGE":[1.5,2.5]}`)
		if err != nil || line != "[1.5,2.5]" {
			t.Fatalf("unexpected parse result: %q, %v", line, err)
		}
	})

	t.Run("malformed journal", func(t *testing.T) {
		if _, _, _, _, err := parseCommandLine("journald", `{`); err == nil {
			t.Fatal("expected malformed journal error")
		}
	})
}

func TestEmitPreservesEmptyAndUTF8Lines(t *testing.T) {
	source := Source{Type: "file", App: "app", Category: "test"}
	empty := make(chan protocol.Record, 1)
	if err := emit(context.Background(), empty, source, "", "", nil); err != nil || (<-empty).Line != "" {
		t.Fatalf("empty line was not preserved: %v", err)
	}

	line := strings.Repeat("a", protocol.MaxLineSize-1) + "\u00e9x"
	records := make(chan protocol.Record, 2)
	if err := emit(context.Background(), records, source, line, "", nil); err != nil {
		t.Fatal(err)
	}
	first, second := <-records, <-records
	if !utf8.ValidString(first.Line) || !utf8.ValidString(second.Line) || first.Line+second.Line != line {
		t.Fatal("UTF-8 line was split incorrectly")
	}
}

func TestAppsAreUniqueAndStable(t *testing.T) {
	got := apps([]Source{{App: "billing"}, {App: "auth"}, {App: "billing"}})
	if strings.Join(got, ",") != "billing,auth" {
		t.Fatalf("apps() = %v", got)
	}
}

// TestEmitSanitizesInvalidUTF8BeforeChunking covers finding 2: JSON encoding
// turns each invalid byte into a 3-byte U+FFFD, so a chunk cut from the raw
// bytes can decode back on the receiving end larger than MaxLineSize even
// though it was cut to fit.
func TestEmitSanitizesInvalidUTF8BeforeChunking(t *testing.T) {
	source := Source{Type: "file", App: "app", Category: "test"}
	line := strings.Repeat("a", protocol.MaxLineSize-2) + "\xff\xff\xff\xff"
	records := make(chan protocol.Record, 4)
	if err := emit(context.Background(), records, source, line, "", nil); err != nil {
		t.Fatal(err)
	}

	chunks := 0
	for len(records) > 0 {
		record := <-records
		chunks++
		data, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		var decoded protocol.Record
		if err := json.Unmarshal(data, &decoded); err != nil {
			t.Fatal(err)
		}
		if len(decoded.Line) > protocol.MaxLineSize {
			t.Fatalf("chunk %d decodes to %d bytes, over MaxLineSize", chunks, len(decoded.Line))
		}
	}
	if chunks == 0 {
		t.Fatal("expected at least one chunk")
	}
}

// TestJournalArgsIncludesAll covers finding 3: without --all, journalctl
// writes any field over 4096 bytes as JSON null.
func TestJournalArgsIncludesAll(t *testing.T) {
	args := journalArgs(Source{Unit: "app.service"}, &sourceState{})
	for _, a := range args {
		if a == "--all" {
			return
		}
	}
	t.Fatalf("journalArgs() = %v, missing --all", args)
}

// TestCollectCommandIgnoresJournaldStderr covers finding 5: journalctl's own
// warnings arrive on stderr and are not JSON. Merging them into the same
// stream as stdout makes parseCommandLine fail on the warning line and kills
// the source. "sh" stands in for journalctl here; no real journalctl runs.
func TestCollectCommandIgnoresJournaldStderr(t *testing.T) {
	source := Source{Type: "journald", App: "app", Category: "test", Unit: "app.service"}
	state := &sourceState{}
	records := make(chan protocol.Record, 1)
	script := `echo 'journalctl warning: something' 1>&2; echo '{"MESSAGE":"hi"}'`

	err := collectCommand(context.Background(), source, state, records, "sh", "-c", script)
	if err == nil || !strings.Contains(err.Error(), "stopped") {
		t.Fatalf("expected a normal command-exit error, got %v", err)
	}
	select {
	case record := <-records:
		if record.Line != "hi" {
			t.Fatalf("unexpected record line %q", record.Line)
		}
	default:
		t.Fatal("expected a record parsed from stdout before the command exited")
	}
}
