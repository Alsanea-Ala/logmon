package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Alsanea-Ala/logmon/internal/protocol"
	tea "github.com/charmbracelet/bubbletea"
	"gopkg.in/yaml.v3"
)

const (
	handshakeTimeout = 5 * time.Second

	// flushInterval is how often queued records are handed to the TUI. Ten
	// frames a second is more than an operator reads and it is what decouples
	// ingest from rendering: the cost of a frame is now paid per flush instead
	// of per record.
	flushInterval = 100 * time.Millisecond

	// maxPendingRecords bounds the flush queue so a TUI that has stopped
	// draining it cannot grow memory without limit. A record can carry up to
	// protocol.MaxLineSize of text, so this is a memory bound, not a display
	// one.
	//
	// Overflow trims the oldest half rather than refusing the newest record:
	// the log panel holds the newest maxVisibleRecords and nothing older is
	// reachable from it anyway, so dropping the front keeps exactly what the
	// panel could show. Trimmed records are counted and reported, so the
	// ingest graph still shows the true rate.
	maxPendingRecords = 2 * maxVisibleRecords
)

// errorLog is where headless mode reports a storage failure. A package
// variable rather than a field threaded through every constructor, so a test
// can capture it by swapping it out for the duration of the test.
var errorLog io.Writer = os.Stderr

type AllowedAgent struct {
	TokenSHA256 string `yaml:"token_sha256"`
}

type Config struct {
	Listen         string                  `yaml:"listen"`
	DataDir        string                  `yaml:"data_dir"`
	MaxConnections int                     `yaml:"max_connections"`
	Agents         map[string]AllowedAgent `yaml:"agents"`
}

type agentStatus struct {
	ID        string
	Hostname  string
	Apps      []string
	Connected bool
	LastSeen  time.Time
	conn      net.Conn
}

type runtime struct {
	config  Config
	root    *os.Root
	program *tea.Program
	slots   chan struct{}
	mu      sync.RWMutex
	storeMu sync.Mutex
	agents  map[string]agentStatus
	failed  map[string]error
	workers sync.WaitGroup
	// pending holds stored records on their way to the TUI, and dropped
	// counts the ones trimmed to hold maxPendingRecords. A handler appends
	// under this mutex and returns; flushRecords drains it on a timer. A
	// handler that sent to the program itself waited for a render, which is
	// what limited every agent to the TUI's frame rate.
	pendingMu sync.Mutex
	pending   []protocol.StoredRecord
	dropped   int
	// ctx is set once, before serve spawns any handler, and read by handle
	// to close a connection on shutdown. It is nil in tests that construct a
	// runtime directly and call handle without going through serve.
	ctx context.Context
}

func DefaultConfig() Config {
	return Config{Listen: "127.0.0.1:9000", DataDir: "data", MaxConnections: 100}
}

func LoadConfig(path string) (Config, error) {
	cfg := DefaultConfig()
	if path == "" {
		return cfg, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return cfg, err
	}
	defer f.Close()
	decoder := yaml.NewDecoder(f)
	decoder.KnownFields(true)
	if err := decoder.Decode(&cfg); err != nil {
		return cfg, err
	}
	if !filepath.IsAbs(cfg.DataDir) {
		cfg.DataDir = filepath.Join(filepath.Dir(path), cfg.DataDir)
	}
	return cfg, nil
}

func (cfg Config) Validate() error {
	if cfg.Listen == "" {
		return fmt.Errorf("listen address is required")
	}
	if cfg.DataDir == "" {
		return fmt.Errorf("data directory is required")
	}
	if cfg.MaxConnections < 1 {
		return fmt.Errorf("max connections must be positive")
	}
	if len(cfg.Agents) == 0 {
		return fmt.Errorf("at least one allowed agent is required")
	}
	for id, agent := range cfg.Agents {
		if !protocol.ValidName(id) {
			return fmt.Errorf("invalid allowed agent id %q", id)
		}
		decoded, err := hex.DecodeString(agent.TokenSHA256)
		if err != nil || len(decoded) != sha256.Size {
			return fmt.Errorf("agent %q token_sha256 must be a SHA-256 hex digest", id)
		}
	}
	return nil
}

// DefaultGUIConfigPath is the config location used when --gui-config is not
// given. Exported so the flag default and the loader cannot drift apart.
func DefaultGUIConfigPath() string { return defaultGUIConfigPath() }

func Run(ctx context.Context, cfg Config, noTUI bool, guiConfigPath string) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.DataDir, 0o750); err != nil {
		return fmt.Errorf("create data directory: %w", err)
	}
	root, err := os.OpenRoot(cfg.DataDir)
	if err != nil {
		return fmt.Errorf("open data directory: %w", err)
	}
	defer root.Close()

	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	run := &runtime{
		config: cfg,
		root:   root,
		slots:  make(chan struct{}, cfg.MaxConnections),
		agents: make(map[string]agentStatus),
	}

	serverErrors := make(chan error, 1)

	if noTUI {
		// headless mode: just serve, no TUI
		go func() {
			err := run.serve(ctx, listener)
			if err != nil {
				// cancel() before the send below so ctx is already done by
				// the time the main goroutine reaches workers.Wait(): every
				// handler is watching ctx itself now, so nothing else closes
				// a connection stuck mid-handshake.
				cancel()
			}
			serverErrors <- err
		}()
		go func() {
			<-ctx.Done()
			listener.Close()
		}()

		serverErr := <-serverErrors
		run.workers.Wait()
		if serverErr != nil && !errors.Is(serverErr, net.ErrClosed) {
			return serverErr
		}
		return nil
	}

	// TUI mode
	model := newModel(cfg.DataDir)
	model.loadGUI(guiConfigPath)

	// Mouse reporting is requested only when the config asks for it. Asking for
	// it unconditionally is the difference between a terminal where dragging
	// selects text and one where it draws a rectangle instead.
	options := []tea.ProgramOption{tea.WithAltScreen(), tea.WithoutSignalHandler()}
	if model.mouseEnabled {
		// Cell motion rather than all motion: press and release are enough for
		// click and wheel, and reporting every cell the pointer crosses is
		// traffic for a terminal to swallow.
		options = append(options, tea.WithMouseCellMotion())
	}
	program := tea.NewProgram(model, options...)
	run.program = program
	// Records reach the TUI from here and nowhere else, so no handler ever
	// waits on a render. It returns when ctx is cancelled, and the
	// workers.Wait below is what joins it rather than leaking it.
	run.workers.Go(func() { run.flushRecords(ctx) })
	go func() {
		err := run.serve(ctx, listener)
		serverErrors <- err
		if err != nil {
			program.Quit()
		}
	}()
	go func() {
		<-ctx.Done()
		listener.Close()
		program.Quit()
	}()

	_, tuiErr := program.Run()
	cancel()
	listener.Close()
	serverErr := <-serverErrors
	run.workers.Wait()
	if tuiErr != nil {
		return fmt.Errorf("run TUI: %w", tuiErr)
	}
	if serverErr != nil && !errors.Is(serverErr, net.ErrClosed) {
		return serverErr
	}
	return nil
}

func (run *runtime) serve(ctx context.Context, listener net.Listener) error {
	run.ctx = ctx
	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("accept connection: %w", err)
		}
		select {
		case run.slots <- struct{}{}:
			run.workers.Go(func() {
				defer func() { <-run.slots }()
				run.handle(conn)
			})
		default:
			conn.Close()
		}
	}
}

func (run *runtime) handle(conn net.Conn) {
	defer conn.Close()
	// closeConnections used to close only registered connections at
	// shutdown, which left a connection still mid-handshake never closed.
	// Watching ctx for the whole lifetime of the handler, handshake
	// included, closes it at shutdown regardless of registration state.
	ctx := run.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if tcp, ok := conn.(*net.TCPConn); ok {
		// Keepalive tuning is best effort. A failure here degrades to the
		// OS default rather than breaking the connection. Keepalive, not a
		// read deadline, is what detects a dead peer: a quiet but healthy
		// agent can go long past any idle window we would otherwise impose.
		_ = tcp.SetKeepAlive(true)
		_ = tcp.SetKeepAlivePeriod(time.Minute)
	}
	encoder := json.NewEncoder(conn)
	scanner := protocol.Scanner(conn)
	// If arming a deadline fails, the connection is already unusable and the
	// decode below fails on its own rather than blocking forever.
	_ = conn.SetDeadline(time.Now().Add(handshakeTimeout))

	var hello protocol.Hello
	if err := protocol.Decode(scanner, &hello); err != nil || !run.authenticate(hello) {
		// A failed rejection ACK is not actionable: this handler is already
		// returning an error, and the agent's own timeout covers the read.
		_ = encoder.Encode(protocol.Ack{OK: false, Error: "authentication failed"})
		return
	}
	if err := encoder.Encode(protocol.Ack{OK: true}); err != nil {
		return
	}
	_ = conn.SetDeadline(time.Time{})
	run.register(hello, conn)
	defer run.disconnect(hello.AgentID, conn)

	declaredApps := make(map[string]bool, len(hello.Apps))
	for _, app := range hello.Apps {
		declaredApps[app] = true
	}
	for {
		var record protocol.Record
		if err := protocol.Decode(scanner, &record); err != nil {
			return
		}
		if err := validateRecord(record, declaredApps); err != nil {
			// Same as the rejection ACK above: the handler is already
			// returning, and nothing downstream reads the ACK.
			_ = encoder.Encode(protocol.Ack{OK: false, Error: err.Error()})
			return
		}
		stored := protocol.StoredRecord{
			ReceivedAt: time.Now().UTC(),
			SourceTime: record.SourceTime,
			AgentID:    hello.AgentID,
			Hostname:   hello.Hostname,
			Source:     record.Source,
			App:        record.App,
			Category:   record.Category,
			Line:       record.Line,
			Level:      record.Level,
		}
		if err := run.append(stored); err != nil {
			run.reportStorageError(err)
			return
		}
		_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if err := encoder.Encode(protocol.Ack{OK: true}); err != nil {
			return
		}
		_ = conn.SetWriteDeadline(time.Time{})
		// Queue, never send: the TUI's LastSeen and its graph both come out
		// of the record itself, on the flush loop's goroutine.
		run.enqueue(stored)
	}
}

func (run *runtime) authenticate(hello protocol.Hello) bool {
	if hello.Version != protocol.Version || !protocol.ValidName(hello.AgentID) || hello.Hostname == "" || len(hello.Hostname) > 255 {
		return false
	}
	if !utf8.ValidString(hello.Hostname) || containsControl(hello.Hostname) {
		return false
	}
	for _, app := range hello.Apps {
		if !protocol.ValidName(app) {
			return false
		}
	}
	allowed, ok := run.config.Agents[hello.AgentID]
	if !ok {
		return false
	}
	expected, err := hex.DecodeString(allowed.TokenSHA256)
	if err != nil {
		return false
	}
	actual := sha256.Sum256([]byte(hello.Token))
	return subtle.ConstantTimeCompare(expected, actual[:]) == 1
}

func validateRecord(record protocol.Record, apps map[string]bool) error {
	if !apps[record.App] || !protocol.ValidName(record.App) {
		return fmt.Errorf("invalid app")
	}
	if record.Category == "" || len(record.Category) > 128 {
		return fmt.Errorf("invalid category")
	}
	if !utf8.ValidString(record.Category) || containsControl(record.Category) {
		return fmt.Errorf("invalid category")
	}
	if len(record.Line) > protocol.MaxLineSize {
		return fmt.Errorf("log line is too large")
	}
	if len(record.Level) > protocol.MaxLevelSize {
		return fmt.Errorf("log level is too large")
	}
	switch record.Source {
	case "file", "journald", "docker":
	default:
		return fmt.Errorf("invalid source")
	}
	return nil
}

// containsControl reports whether s contains any control rune (C0, DEL, or
// C1), the class an operator terminal would act on rather than display, such
// as an escape sequence that could set the clipboard via OSC 52.
func containsControl(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func (run *runtime) append(record protocol.StoredRecord) error {
	// ponytail: one storage lock fits the <50-agent MVP; use per-file writers if profiling shows contention.
	run.storeMu.Lock()
	defer run.storeMu.Unlock()

	directory := filepath.Join(record.ReceivedAt.Format(time.DateOnly), record.App)
	path := filepath.Join(directory, record.AgentID+".jsonl")
	if err := run.failed[path]; err != nil {
		return fmt.Errorf("storage file disabled after rollback failure: %w", err)
	}
	if err := run.root.MkdirAll(directory, 0o750); err != nil {
		return err
	}
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	// ponytail: open per record; cache file handles if profiling shows filesystem overhead.
	file, err := run.root.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640)
	if err != nil {
		return err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return err
	}
	written, writeErr := file.Write(data)
	if writeErr == nil && written != len(data) {
		writeErr = io.ErrShortWrite
	}
	var rollbackErr error
	if writeErr != nil {
		rollbackErr = file.Truncate(info.Size())
		if rollbackErr != nil {
			if run.failed == nil {
				run.failed = make(map[string]error)
			}
			run.failed[path] = rollbackErr
		}
	}
	closeErr := file.Close()
	return errors.Join(writeErr, rollbackErr, closeErr)
}

func (run *runtime) register(hello protocol.Hello, conn net.Conn) {
	now := time.Now().UTC()
	status := agentStatus{ID: hello.AgentID, Hostname: hello.Hostname, Apps: hello.Apps, Connected: true, LastSeen: now, conn: conn}
	run.mu.Lock()
	old := run.agents[hello.AgentID]
	run.agents[hello.AgentID] = status
	run.mu.Unlock()
	if old.conn != nil && old.conn != conn {
		old.conn.Close()
	}
	run.notify(agentMsg(status))
}

// enqueue queues a stored record for the TUI. It takes a mutex and appends,
// which is all a handler should ever pay to show a line on screen. Headless
// mode has nothing to show it to, so nothing is kept.
func (run *runtime) enqueue(record protocol.StoredRecord) {
	if run.program == nil {
		return
	}
	run.pendingMu.Lock()
	defer run.pendingMu.Unlock()
	if len(run.pending) >= maxPendingRecords {
		// Trim the oldest half, see maxPendingRecords. Copying in place
		// rather than reslicing keeps the backing array bounded too; it is
		// safe because takePending hands its slice away and leaves nil
		// behind, so this never touches a slice the TUI is holding.
		trim := len(run.pending) - maxPendingRecords/2
		run.pending = append(run.pending[:0], run.pending[trim:]...)
		run.dropped += trim
	}
	run.pending = append(run.pending, record)
}

// takePending hands the queue over and resets it. The caller owns the slice
// returned: pending is left nil rather than truncated, so a handler appending
// a moment later cannot write into an array the TUI is reading.
func (run *runtime) takePending() ([]protocol.StoredRecord, int) {
	run.pendingMu.Lock()
	defer run.pendingMu.Unlock()
	records, dropped := run.pending, run.dropped
	run.pending, run.dropped = nil, 0
	return records, dropped
}

// flushRecords delivers queued records to the TUI as one message at most every
// flushInterval, and only when there is something to deliver. An idle server
// sends nothing, so the model is not woken to re-render the same frame.
//
// It returns on ctx cancel without a final flush: the TUI is gone by then, and
// program.Send after the program has stopped is a no-op anyway.
func (run *runtime) flushRecords(ctx context.Context) {
	ticker := time.NewTicker(flushInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			records, dropped := run.takePending()
			if len(records) == 0 && dropped == 0 {
				continue
			}
			run.notify(recordBatchMsg{records: records, dropped: dropped})
		}
	}
}

func (run *runtime) disconnect(id string, conn net.Conn) {
	run.mu.Lock()
	status := run.agents[id]
	if status.conn != conn {
		run.mu.Unlock()
		return
	}
	status.Connected = false
	status.conn = nil
	status.LastSeen = time.Now().UTC()
	run.agents[id] = status
	run.mu.Unlock()
	run.notify(agentMsg(status))
}

// reportStorageError surfaces a failed append. With a TUI running this goes
// through the message loop like any other error; printing to stderr instead
// would corrupt the alt screen. Headless has no screen to corrupt and no other
// way to see it, so it goes to errorLog.
func (run *runtime) reportStorageError(err error) {
	if run.program == nil {
		fmt.Fprintf(errorLog, "storage error: %v\n", err)
		return
	}
	run.notify(storageErrMsg{err: err})
}

func (run *runtime) notify(message tea.Msg) {
	if run.program != nil {
		run.program.Send(message)
	}
}

func TokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
