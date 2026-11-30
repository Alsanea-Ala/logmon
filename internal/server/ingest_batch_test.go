package server

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Alsanea-Ala/logmon/internal/protocol"
	tea "github.com/charmbracelet/bubbletea"
)

// slowModel stands in for a TUI that cannot keep up. Bubble Tea's event loop
// reads one message at a time and renders after each one, so a model that
// sleeps in Update is exactly what a handler blocking on program.Send used to
// wait for.
type slowModel struct{ delay time.Duration }

func (slowModel) Init() tea.Cmd { return nil }

func (m slowModel) Update(tea.Msg) (tea.Model, tea.Cmd) {
	time.Sleep(m.delay)
	return m, nil
}

func (slowModel) View() string { return "" }

// TestHandlerDoesNotWaitForTheTUI is finding 2: handle sent a recordMsg and an
// agentMsg per stored record, and program.Send blocks until the event loop
// takes the message. Every agent's ingest rate was therefore capped by the
// render cost of one frame, shared across all of them.
func TestHandlerDoesNotWaitForTheTUI(t *testing.T) {
	const records = 200
	const renderCost = 50 * time.Millisecond

	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	// No TTY: nil input means Bubble Tea starts no input reader, and the
	// renderer writes its frames nowhere.
	program := tea.NewProgram(slowModel{delay: renderCost}, tea.WithInput(nil), tea.WithOutput(io.Discard))
	programDone := make(chan struct{})
	go func() {
		_, _ = program.Run()
		close(programDone)
	}()
	defer func() {
		program.Quit()
		<-programDone
	}()
	// One message of our own first, so the measurement below starts after the
	// event loop is already running and consuming.
	program.Send(struct{}{})

	token := "01234567890123456789012345678901"
	run := &runtime{
		config:  Config{Agents: map[string]AllowedAgent{"prod-1": {TokenSHA256: TokenHash(token)}}},
		root:    root,
		agents:  make(map[string]agentStatus),
		program: program,
	}
	serverConn, clientConn := net.Pipe()
	handlerDone := make(chan struct{})
	go func() {
		run.handle(serverConn)
		close(handlerDone)
	}()
	defer func() {
		clientConn.Close()
		<-handlerDone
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

	start := time.Now()
	for i := range records {
		if err := encoder.Encode(protocol.Record{Source: "file", App: "billing", Category: "error", Line: "line " + strings.Repeat("x", i%8)}); err != nil {
			t.Fatal(err)
		}
		if err := protocol.Decode(scanner, &ack); err != nil || !ack.OK {
			t.Fatalf("record %d ack: %+v, %v", i, ack, err)
		}
	}
	elapsed := time.Since(start)

	// A budget, not a benchmark: the old path needed two renders per record,
	// so 200 records could not finish in under 20s. Anything close to that is
	// the handler waiting on the TUI again.
	budget := records * renderCost / 10
	if elapsed > budget {
		t.Errorf("%d records took %v, want under %v: handle is gated on the TUI", records, elapsed, budget)
	}

	matches, err := filepath.Glob(filepath.Join(dir, "*", "billing", "prod-1.jsonl"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("stored file: %v, %v", matches, err)
	}
	data, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Count(string(data), "\n"); lines != records {
		t.Errorf("stored %d records, want %d", lines, records)
	}
}

// countingModel reports how many records reached the TUI, batches and trimmed
// records alike.
type countingModel struct{ seen *atomic.Int64 }

func (countingModel) Init() tea.Cmd { return nil }

func (m countingModel) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	if batch, ok := message.(recordBatchMsg); ok {
		m.seen.Add(int64(len(batch.records) + batch.dropped))
	}
	return m, nil
}

func (countingModel) View() string { return "" }

// TestFlushDeliversEveryQueuedRecord is the other half of the decoupling: the
// handlers no longer wait for the TUI, so something else has to get the
// records there. Several producers at once is the real shape, up to 50 agents
// appending to one queue while the flush loop drains it.
func TestFlushDeliversEveryQueuedRecord(t *testing.T) {
	const producers = 4
	const each = 150

	var seen atomic.Int64
	program := tea.NewProgram(countingModel{seen: &seen}, tea.WithInput(nil), tea.WithOutput(io.Discard))
	programDone := make(chan struct{})
	go func() {
		_, _ = program.Run()
		close(programDone)
	}()
	defer func() {
		program.Quit()
		<-programDone
	}()

	run := &runtime{program: program}
	ctx, cancel := context.WithCancel(context.Background())
	flushDone := make(chan struct{})
	go func() {
		run.flushRecords(ctx)
		close(flushDone)
	}()

	var producing sync.WaitGroup
	for p := range producers {
		producing.Go(func() {
			for i := range each {
				run.enqueue(storedRecord(p*each+i, "a1", "app", "error"))
			}
		})
	}
	producing.Wait()

	deadline := time.Now().Add(5 * time.Second)
	for seen.Load() < producers*each && time.Now().Before(deadline) {
		time.Sleep(flushInterval / 2)
	}
	cancel()
	<-flushDone
	if got := seen.Load(); got != producers*each {
		t.Errorf("the TUI saw %d records, want %d", got, producers*each)
	}
}

// TestRecordBatchMatchesRecordByRecord pins the refactor: one batch has to
// leave the model exactly where the same records applied one at a time would.
func TestRecordBatchMatchesRecordByRecord(t *testing.T) {
	dir := t.TempDir()
	records := []protocol.StoredRecord{
		storedRecord(0, "a1", "app", "error"),
		storedRecord(1, "a1", "app", "warn"),
		// Another agent: counted in the global graph, gated out of the log
		// panel, and a new file in the tree.
		storedRecord(2, "a2", "app", "error"),
		storedRecord(3, "a1", "app", "error"),
		// A new app for the selected agent, so buildFileTree has to run.
		storedRecord(4, "a1", "billing", "audit"),
	}

	single := batchTestModel(t, dir)
	for _, record := range records {
		single.Update(recordMsg(record))
	}
	batched := batchTestModel(t, dir)
	batched.Update(recordBatchMsg{records: records})

	if !reflect.DeepEqual(batched.records, single.records) {
		t.Errorf("records differ:\nbatch  %+v\nsingle %+v", batched.records, single.records)
	}
	if !reflect.DeepEqual(batched.categories, single.categories) {
		t.Errorf("categories = %v, want %v", batched.categories, single.categories)
	}
	if !reflect.DeepEqual(filePaths(batched.files), filePaths(single.files)) {
		t.Errorf("files = %v, want %v", filePaths(batched.files), filePaths(single.files))
	}
	if batched.lineIndex != single.lineIndex {
		t.Errorf("lineIndex = %d, want %d", batched.lineIndex, single.lineIndex)
	}
	if batched.graphPending != single.graphPending || batched.graphPending != len(records) {
		t.Errorf("graphPending = %d, want %d (every record)", batched.graphPending, len(records))
	}
	if batched.fileGraphPending != single.fileGraphPending {
		t.Errorf("fileGraphPending = %d, want %d", batched.fileGraphPending, single.fileGraphPending)
	}
	if batched.recordsGen != single.recordsGen {
		t.Errorf("recordsGen = %d, want %d", batched.recordsGen, single.recordsGen)
	}
	if len(batched.treeFlattened) != len(single.treeFlattened) {
		t.Errorf("file tree has %d rows, want %d", len(batched.treeFlattened), len(single.treeFlattened))
	}
	// The cache key has to have moved with the records, or the panel renders
	// the frame from before the batch.
	if batched.filterKey() != single.filterKey() {
		t.Errorf("filterKey = %q, want %q", batched.filterKey(), single.filterKey())
	}
}

// TestRecordsAdvanceLastSeenWithoutAgentMsg covers the message that was
// removed: LastSeen now comes out of the record, and nothing else has to be
// sent per record to keep the agents panel current.
func TestRecordsAdvanceLastSeenWithoutAgentMsg(t *testing.T) {
	m := batchTestModel(t, t.TempDir())
	m.agents["a1"] = agentStatus{ID: "a1", Hostname: "host-01", Connected: true}

	record := storedRecord(7, "a1", "app", "error")
	m.Update(recordBatchMsg{records: []protocol.StoredRecord{record}})
	if got := m.agents["a1"].LastSeen; !got.Equal(record.ReceivedAt) {
		t.Errorf("LastSeen = %v, want %v", got, record.ReceivedAt)
	}
	// An older record must not walk the timestamp backwards.
	m.Update(recordMsg(storedRecord(1, "a1", "app", "error")))
	if got := m.agents["a1"].LastSeen; !got.Equal(record.ReceivedAt) {
		t.Errorf("LastSeen moved back to %v, want %v", got, record.ReceivedAt)
	}
	// An unknown agent is not invented from a record: register's agentMsg is
	// what introduces one, with a hostname and an app list.
	m.Update(recordMsg(storedRecord(9, "a9", "app", "error")))
	if _, ok := m.agents["a9"]; ok {
		t.Error("a record created an agent entry that never registered")
	}
	if m.agents["a1"].Hostname != "host-01" || !m.agents["a1"].Connected {
		t.Errorf("record overwrote registered agent state: %+v", m.agents["a1"])
	}
}

// TestFullQueueCountsDropsInTheGraph covers the bound on the flush queue: a
// stalled TUI must not grow memory without limit, and the records trimmed to
// hold the bound still have to show up in the ingest rate.
func TestFullQueueCountsDropsInTheGraph(t *testing.T) {
	const sent = maxPendingRecords + maxPendingRecords/2
	// A program that is never run: enqueue only checks that one exists, and
	// nothing here sends to it.
	run := &runtime{program: tea.NewProgram(newModel(t.TempDir()))}
	for i := range sent {
		run.enqueue(storedRecord(i, "a1", "app", "error"))
	}
	records, dropped := run.takePending()
	if len(records) > maxPendingRecords {
		t.Errorf("queue holds %d records, want at most %d", len(records), maxPendingRecords)
	}
	if dropped == 0 {
		t.Fatal("queue overflowed without counting a drop")
	}
	if len(records)+dropped != sent {
		t.Errorf("%d kept + %d dropped = %d, want %d", len(records), dropped, len(records)+dropped, sent)
	}
	// The newest records are the ones kept: the log panel shows the tail.
	if last := records[len(records)-1]; !last.ReceivedAt.Equal(storedRecord(sent-1, "a1", "app", "error").ReceivedAt) {
		t.Errorf("newest kept record is %v, want the last one enqueued", last.ReceivedAt)
	}
	if left, _ := run.takePending(); left != nil {
		t.Errorf("takePending left %d records behind", len(left))
	}

	m := batchTestModel(t, t.TempDir())
	m.Update(recordBatchMsg{records: records, dropped: dropped})
	if m.graphPending != sent {
		t.Errorf("graphPending = %d, want %d: dropped records are missing from the rate", m.graphPending, sent)
	}
}

// TestFlushRecordsStopsWithContext: Run joins the flush loop through
// run.workers, so a loop that outlived its context would hang shutdown.
func TestFlushRecordsStopsWithContext(t *testing.T) {
	run := &runtime{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		run.flushRecords(ctx)
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("flushRecords did not return after its context was cancelled")
	}
}

// batchTestModel is a loaded model with one file selected, the shape ingest
// messages arrive into.
func batchTestModel(t *testing.T, dir string) *model {
	t.Helper()
	m := newModel(dir)
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	path := filepath.Join(dir, "2026-01-01", "app", "a1.jsonl")
	m.files = []logFile{{Date: "2026-01-01", App: "app", Agent: "a1", Path: path}}
	m.fileSet = map[string]struct{}{path: {}}
	m.buildFileTree()
	return m
}

// storedRecord is a distinct record per index: appendRecord dedups on the
// timestamp and the line together.
func storedRecord(i int, agent, app, category string) protocol.StoredRecord {
	record := benchRecord(i)
	record.AgentID = agent
	record.App = app
	record.Category = category
	record.Line = "line " + category
	return record
}

func filePaths(files []logFile) []string {
	paths := make([]string, 0, len(files))
	for _, file := range files {
		paths = append(paths, file.Path)
	}
	return paths
}

// benchModel is the shape the ingest benchmarks measure against: a loaded
// 200x60 model with one file selected and 990 records already in it, which is
// where the per-record work is at its most expensive.
func benchModel(tb testing.TB) (*model, string) {
	dir := tb.TempDir()
	m := newModel(dir)
	m.Update(tea.WindowSizeMsg{Width: 200, Height: 60})
	path := filepath.Join(dir, "2026-01-01", "app", "a1.jsonl")
	m.files = []logFile{{Date: "2026-01-01", App: "app", Agent: "a1", Path: path}}
	m.fileSet = map[string]struct{}{path: {}}
	m.buildFileTree()
	for i := range 990 {
		m.records = append(m.records, benchRecord(i))
	}
	m.recordsGen++
	m.categories = recordCategories(m.records)
	return m, path
}

// benchRecord is a distinct record per index: appendRecord dedups on the
// timestamp and line, so repeating one would measure the dedup path instead.
func benchRecord(i int) protocol.StoredRecord {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	return protocol.StoredRecord{
		ReceivedAt: base.Add(time.Duration(i) * time.Millisecond),
		AgentID:    "a1",
		Hostname:   "host-01",
		Source:     "file",
		App:        "app",
		Category:   "error",
		Line:       "payment failed for order 12345",
	}
}

// BenchmarkIngestPerRecordNotify measures the old ingest path: one recordMsg
// and one agentMsg per stored record, each followed by the View() Bubble Tea
// runs after every message. This is what every handler goroutine used to wait
// on, so its per-record cost was the server's ingest ceiling in TUI mode.
func BenchmarkIngestPerRecordNotify(b *testing.B) {
	m, _ := benchModel(b)
	status := agentStatus{ID: "a1", Hostname: "host-01", Connected: true}
	for i := 0; b.Loop(); i++ {
		m.records = m.records[:990]
		record := benchRecord(990 + i%1000)
		m.Update(recordMsg(record))
		_ = m.View()
		status.LastSeen = record.ReceivedAt
		m.Update(agentMsg(status))
		_ = m.View()
	}
}

// BenchmarkIngestRecordBatch measures the path the server uses now: a flush
// interval's worth of records in one message, one Update and one View for all
// of them. ns/record is the number to compare against
// BenchmarkIngestPerRecordNotify, and its reciprocal is the ingest ceiling the
// TUI imposes.
func BenchmarkIngestRecordBatch(b *testing.B) {
	const batchSize = 100
	m, _ := benchModel(b)
	batch := make([]protocol.StoredRecord, batchSize)
	for i := range batch {
		batch[i] = benchRecord(990 + i)
	}
	// 990 + 100 crosses maxVisibleRecords, so the loaded records are restored
	// rather than resliced: appendRecord evicts to hold the cap, and every
	// iteration has to start from the same thousand records as the last.
	preload := make([]protocol.StoredRecord, len(m.records))
	copy(preload, m.records)
	for b.Loop() {
		m.records = append(m.records[:0], preload...)
		m.recordsGen++
		m.Update(recordBatchMsg{records: batch})
		_ = m.View()
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*batchSize), "ns/record")
}
