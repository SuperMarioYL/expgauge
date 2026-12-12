// Package metrics accumulates cumulative unsupervised exposure for a
// coding-agent run. It tracks three dimensions:
//   - Wall-clock time since the last human review checkpoint
//   - State-mutating filesystem events (write/create/remove) via fsnotify
//   - Token burn estimated by parsing the agent's log file
package metrics

import (
	"bufio"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

// Exposure is a point-in-time snapshot of cumulative unsupervised exposure.
type Exposure struct {
	WallClockSec int64     `json:"wall_clock_sec"`
	Mutations    int       `json:"mutations"`
	Tokens       int64     `json:"tokens"`
	StartedAt    time.Time `json:"started_at"`
	LastReview   time.Time `json:"last_review"`
	// Degraded is set when the watcher reported an error, so the mutation
	// count may miss events. A degraded run must not be presented as OK.
	Degraded   bool   `json:"degraded,omitempty"`
	WatchError string `json:"watch_error,omitempty"`
}

// Snapshot is a timestamped exposure reading, used for JSONL export.
type Snapshot struct {
	Timestamp    time.Time `json:"ts"`
	WallClockSec int64     `json:"wall_clock_sec"`
	Mutations    int       `json:"mutations"`
	Tokens       int64     `json:"tokens"`
}

// RunState is the persisted run state written to ~/.expgauge/run.json.
type RunState struct {
	PID        int       `json:"pid"`
	StartedAt  time.Time `json:"started_at"`
	LastReview time.Time `json:"last_review"`
	Mutations  int       `json:"mutations"`
	Tokens     int64     `json:"tokens"`
	Reviews    int       `json:"reviews"`
	WatchPaths []string  `json:"watch_paths"`
	LogPath    string    `json:"log_path"`
	Paused     bool      `json:"paused"`
	// Degraded records that the watcher lost events during this run, so a
	// zero mutation count is not mistaken for an idle agent.
	Degraded   bool   `json:"degraded,omitempty"`
	WatchError string `json:"watch_error,omitempty"`
}

// Accumulator tracks live exposure for a single agent run.
type Accumulator struct {
	mu         sync.Mutex
	startedAt  time.Time
	lastReview time.Time
	mutations  int
	tokens     int64
	reviews    int
	paused     bool
	logPath    string
	watcher    *fsnotify.Watcher
	stopCh     chan struct{}
	doneCh     chan struct{}
	logFile    *os.File
	logReader  *bufio.Reader

	// Log-tail bookkeeping. The token reader consumes complete lines only and
	// re-reads from the start when the log was truncated in place.
	logPending       string // unterminated fragment seen at EOF, retried next tick
	logConsumed      int64  // bytes ended by the last consumed newline
	logBoundaryKnown bool   // logConsumed points at a verified line boundary
	logSize          int64  // file size observed at the last tail read

	// scanCounted maps a path credited by the registration scan of a freshly
	// created directory to when it was credited. A Create event for the path is
	// a duplicate; a Write event within scanGrace is the write that was still
	// in flight when the watch was installed and belongs to the same creation
	// burst. Owned by the event loop; no extra lock is needed.
	scanCounted map[string]time.Time

	watchErr error // last fsnotify error; non-nil marks the run degraded
}

// scanGrace bounds how long a Write event for a scan-credited path is treated
// as part of the creation burst. A write that raced the registration scan is
// delivered within milliseconds; later edits count normally.
const scanGrace = time.Second

// NewAccumulator creates an accumulator that watches the given paths for
// file mutations and parses the given log file for token usage.
//
// A path that cannot be watched is an error, not a silent skip: an unwatched
// directory reports zero mutations while the agent keeps mutating it, which is
// worse than refusing to start.
func NewAccumulator(watchPaths []string, logPath string) (*Accumulator, error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, fmt.Errorf("create fsnotify watcher: %w", err)
	}
	for _, p := range watchPaths {
		if p == "" {
			continue
		}
		if err := w.Add(p); err != nil {
			w.Close()
			return nil, fmt.Errorf("watch path %s: %w", p, err)
		}
		// fsnotify watches one directory at a time. Register the existing
		// subtree too, otherwise a repo whose edits happen in packages below
		// the root would never move the mutation counter.
		if err := watchSubdirectories(w, p); err != nil {
			w.Close()
			return nil, fmt.Errorf("watch path %s: %w", p, err)
		}
	}
	return &Accumulator{
		watcher:     w,
		logPath:     logPath,
		stopCh:      make(chan struct{}),
		doneCh:      make(chan struct{}),
		scanCounted: make(map[string]time.Time),
	}, nil
}

// watchSubdirectories registers root and every directory below it with the
// watcher. .git and symlinked directories are skipped: the former is noise,
// and filepath.WalkDir does not follow the latter.
func watchSubdirectories(w *fsnotify.Watcher, root string) error {
	return walkWatchTree(w, root, nil)
}

// walkWatchTree adds root and every directory below it to the watcher. When
// visit is non-nil it is called for every entry except root itself.
func walkWatchTree(w *fsnotify.Watcher, root string, visit func(path, name string)) error {
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			if err := w.Add(path); err != nil {
				return fmt.Errorf("watch %s: %w", path, err)
			}
		}
		if path != root && visit != nil {
			visit(path, d.Name())
		}
		return nil
	})
}

// Start begins watching for file mutations and parsing the log file.
func (a *Accumulator) Start() error {
	a.mu.Lock()
	now := time.Now()
	a.startedAt = now
	a.lastReview = now
	a.mu.Unlock()

	if a.logPath != "" {
		f, err := os.Open(a.logPath)
		if err != nil {
			a.watcher.Close()
			return fmt.Errorf("open agent log %s: %w", a.logPath, err)
		}
		// Tail semantics: exposure measures the current run, so start at EOF and
		// ignore token lines written by previous sessions.
		off, err := f.Seek(0, io.SeekEnd)
		if err != nil {
			f.Close()
			a.watcher.Close()
			return fmt.Errorf("seek agent log %s: %w", a.logPath, err)
		}
		a.mu.Lock()
		a.logFile = f
		a.logReader = bufio.NewReader(f)
		// Remember the starting size so a truncation that happens before the
		// first tick is still visible as a size drop.
		a.logSize = off
		a.logConsumed = off
		a.mu.Unlock()
	}

	go a.watchLoop()
	return nil
}

// Resume seeds the exposure window from a persisted run so restarting watch
// continues the same unsupervised window instead of resetting it. A
// last_review in the future is rejected rather than producing a negative
// wall-clock.
func (a *Accumulator) Resume(lastReview time.Time, mutations int, tokens int64, reviews int) error {
	if lastReview.After(time.Now()) {
		return fmt.Errorf("persisted last_review %s is in the future", lastReview.Format(time.RFC3339))
	}
	a.mu.Lock()
	a.lastReview = lastReview
	a.mutations = mutations
	a.tokens = tokens
	a.reviews = reviews
	a.mu.Unlock()
	return nil
}

// watchLoop processes fsnotify events and reads the log file tail.
func (a *Accumulator) watchLoop() {
	defer close(a.doneCh)
	// A ticker (not time.After) so tailLog keeps running while filesystem
	// events stream in; time.After would reset on every event and starve
	// token parsing exactly when the agent is most active.
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-a.stopCh:
			return
		case event, ok := <-a.watcher.Events:
			if !ok {
				return
			}
			a.handleEvent(event)
		case err, ok := <-a.watcher.Errors:
			// fsnotify's Errors channel is unbuffered. If nobody receives, the
			// backend blocks and mutation counting freezes silently. Drain it
			// and remember the failure so the run is reported as degraded.
			if !ok {
				return
			}
			a.recordWatchError(err)
		case <-ticker.C:
			a.tailLog()
		}
	}
}

// recordWatchError marks the run as degraded and keeps the last error for
// run.json and the UI.
func (a *Accumulator) recordWatchError(err error) {
	a.mu.Lock()
	a.watchErr = err
	a.mu.Unlock()
}

// handleEvent classifies a filesystem event as state-mutating.
func (a *Accumulator) handleEvent(event fsnotify.Event) {
	if event.Op&(fsnotify.Create|fsnotify.Write|fsnotify.Remove|fsnotify.Rename) == 0 {
		return
	}
	// Ignore editor temp files and swap files.
	if isTempFile(filepath.Base(event.Name)) {
		return
	}
	if event.Op&(fsnotify.Create|fsnotify.Write) != 0 {
		if creditedAt, counted := a.scanCounted[event.Name]; counted {
			delete(a.scanCounted, event.Name)
			// The creation was already credited and the write raced the scan
			// of the new directory: both describe the same burst.
			if event.Op&fsnotify.Create != 0 || time.Since(creditedAt) < scanGrace {
				return
			}
		}
	}
	a.mu.Lock()
	a.mutations++
	a.mu.Unlock()

	if event.Op&(fsnotify.Remove|fsnotify.Rename) != 0 {
		// The path is gone; a later create must not be mistaken for the one a
		// registration scan already credited.
		delete(a.scanCounted, event.Name)
	}

	// A new directory (or one moved into the tree) must be watched before any
	// file created inside it can be counted. A directory the event created is
	// credited together with the entries already inside it, because their own
	// Create events never reach a watch installed after they were made.
	if event.Op&(fsnotify.Create|fsnotify.Rename) != 0 {
		if info, err := os.Stat(event.Name); err == nil && info.IsDir() {
			a.watchNewDirectory(event.Name, event.Op&fsnotify.Create != 0)
		}
	}
}

// watchNewDirectory registers a directory introduced by an event and its
// current subtree. When created is true the directory was just made, so every
// entry in the scan either pre-dates the new watch (its Create event was never
// delivered) or raced the scan (its event is queued): credit each entry once
// here and remember the path so a duplicate event is suppressed. A rename
// event that reports an existing directory does not credit its contents,
// because those pre-date the run.
func (a *Accumulator) watchNewDirectory(root string, created bool) {
	err := walkWatchTree(a.watcher, root, func(path, name string) {
		if !created || isTempFile(name) {
			return
		}
		a.mu.Lock()
		a.mutations++
		a.mu.Unlock()
		a.scanCounted[path] = time.Now()
	})
	if err != nil {
		a.recordWatchError(err)
	}
}

// isTempFile returns true for common editor temporary file patterns.
func isTempFile(name string) bool {
	if strings.HasPrefix(name, ".") && strings.HasSuffix(name, ".swp") {
		return true
	}
	if strings.HasSuffix(name, "~") {
		return true
	}
	if strings.HasSuffix(name, ".tmp") {
		return true
	}
	if strings.HasPrefix(name, "4913") { // vim creates this to test writability
		return true
	}
	if strings.HasPrefix(name, ".#") {
		return true
	}
	return false
}

// tailLog reads new lines from the agent log file and extracts token counts.
var tokenPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)total_tokens["\s:=]+(\d+)`),
	regexp.MustCompile(`(?i)tokens["\s:=]+(\d+)`),
	regexp.MustCompile(`(?i)usage.*?total.*?(\d+)`),
	regexp.MustCompile(`(?i)token.*?(\d{4,})`),
}

func (a *Accumulator) tailLog() {
	reader := a.logTailReader()
	if reader == nil {
		return
	}
	for {
		line, err := reader.ReadString('\n')
		// Only a newline-terminated record is a complete token line. A fragment
		// returned with io.EOF is held back so the next tick credits the whole
		// record once instead of the two halves separately (or not at all).
		if strings.HasSuffix(line, "\n") {
			a.creditTokenLine(line)
		} else if line != "" {
			a.mu.Lock()
			a.logPending += line
			a.mu.Unlock()
		}
		if err != nil {
			break
		}
	}
	a.recordLogSize()
}

// creditTokenLine adds a complete line's token usage and advances the
// consumed-byte marker to its terminating newline. A fragment held from an
// earlier tick is prepended so the whole record is credited exactly once.
func (a *Accumulator) creditTokenLine(line string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	line = a.logPending + line
	a.logPending = ""
	a.logConsumed += int64(len(line))
	a.logBoundaryKnown = true
	for _, re := range tokenPatterns {
		m := re.FindStringSubmatch(line)
		if len(m) >= 2 {
			if n, err := strconv.ParseInt(m[1], 10, 64); err == nil {
				a.tokens += n
				return
			}
		}
	}
}

// recordLogSize remembers the size observed at the end of a tail read so the
// next read can detect a size drop.
func (a *Accumulator) recordLogSize() {
	if a.logFile == nil {
		return
	}
	info, err := a.logFile.Stat()
	if err != nil {
		return
	}
	a.mu.Lock()
	a.logSize = info.Size()
	a.mu.Unlock()
}

// logTailReader returns the reader positioned to continue the token tail,
// re-attaching it first if the agent truncated the log in place or a
// logrotate-style rotation replaced it. Without this the descriptor Start
// opened sits past EOF after a rotation and token burn silently stops being
// counted for the rest of the run.
//
// Truncation is detected by the size drop since the last successful tail read,
// not by comparing the current size with the descriptor offset: a log that is
// truncated and rewritten past its old size before the next tick would
// otherwise look like an append and its head would never be counted.
func (a *Accumulator) logTailReader() *bufio.Reader {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.logReader == nil {
		return nil
	}
	onDisk, err := os.Stat(a.logPath)
	if err != nil {
		return a.logReader // log briefly absent; keep the current descriptor
	}
	held, err := a.logFile.Stat()
	if err != nil {
		return a.logReader
	}
	if !os.SameFile(onDisk, held) {
		// Replaced by a new file: follow the path to it.
		f, err := os.Open(a.logPath)
		if err != nil {
			return a.logReader
		}
		a.logFile.Close()
		a.logFile = f
		a.logReader = bufio.NewReader(f)
		a.resetLogTail()
		return a.logReader
	}
	if onDisk.Size() < a.logSize || a.logPrefixRewritten() {
		// Truncated in place (or rewritten beneath the bytes already read):
		// read the replacement content from the start.
		if _, err := a.logFile.Seek(0, io.SeekStart); err != nil {
			return a.logReader
		}
		a.logReader.Reset(a.logFile)
		a.resetLogTail()
	}
	return a.logReader
}

// logPrefixRewritten reports whether the byte that ended the last consumed
// line is no longer a newline. A truncate-and-rewrite that regrew past the old
// size leaves the old offset pointing into the middle of the replacement, so
// the size check alone cannot see it.
func (a *Accumulator) logPrefixRewritten() bool {
	if !a.logBoundaryKnown || a.logConsumed <= 0 {
		return false
	}
	var last [1]byte
	if _, err := a.logFile.ReadAt(last[:], a.logConsumed-1); err != nil {
		return false
	}
	return last[0] != '\n'
}

// resetLogTail clears the reader's accumulated tail position after a rewind
// or file replacement.
func (a *Accumulator) resetLogTail() {
	a.logPending = ""
	a.logConsumed = 0
	a.logBoundaryKnown = false
	a.logSize = 0
}

// Stop halts the accumulator and releases resources.
func (a *Accumulator) Stop() {
	select {
	case <-a.stopCh:
		return
	default:
		close(a.stopCh)
	}
	<-a.doneCh
	a.watcher.Close()
	if a.logFile != nil {
		a.logFile.Close()
	}
}

// Snapshot returns the current cumulative exposure.
func (a *Accumulator) Snapshot() Exposure {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	exp := Exposure{
		WallClockSec: int64(now.Sub(a.lastReview).Seconds()),
		Mutations:    a.mutations,
		Tokens:       a.tokens,
		StartedAt:    a.startedAt,
		LastReview:   a.lastReview,
		Degraded:     a.watchErr != nil,
	}
	if a.watchErr != nil {
		exp.WatchError = a.watchErr.Error()
	}
	return exp
}

// Review marks a human review checkpoint. Exposure is measured as the
// unsupervised window since the last review, so all three dimensions
// restart: the wall-clock timer resets and accumulated mutations/tokens
// are cleared.
func (a *Accumulator) Review() {
	a.ReviewAt(time.Now())
}

// ReviewAt marks a review checkpoint at the given time, resetting the
// exposure window and counting the review.
func (a *Accumulator) ReviewAt(t time.Time) {
	a.mu.Lock()
	a.lastReview = t
	a.mutations = 0
	a.tokens = 0
	a.reviews++
	a.mu.Unlock()
}

// AdoptDiskState merges a run state persisted by a sibling command
// (e.g. `expgauge review` running while `watch` holds the live gauge):
// a newer last_review restarts the exposure window, and a higher review
// count is carried over so the saver does not clobber it.
func (a *Accumulator) AdoptDiskState(rs RunState) {
	a.mu.Lock()
	if rs.LastReview.After(a.lastReview) {
		a.lastReview = rs.LastReview
		a.mutations = 0
		a.tokens = 0
	}
	if rs.Reviews > a.reviews {
		a.reviews = rs.Reviews
	}
	if !rs.Paused {
		a.paused = false
	}
	a.mu.Unlock()
}

// SetPaused records whether a threshold pause is currently active.
func (a *Accumulator) SetPaused(paused bool) {
	a.mu.Lock()
	a.paused = paused
	a.mu.Unlock()
}

// ToRunState converts the accumulator's current state to a RunState.
func (a *Accumulator) ToRunState(pid int, watchPaths []string) RunState {
	a.mu.Lock()
	defer a.mu.Unlock()
	rs := RunState{
		PID:        pid,
		StartedAt:  a.startedAt,
		LastReview: a.lastReview,
		Mutations:  a.mutations,
		Tokens:     a.tokens,
		Reviews:    a.reviews,
		WatchPaths: watchPaths,
		LogPath:    a.logPath,
		Paused:     a.paused,
		Degraded:   a.watchErr != nil,
	}
	if a.watchErr != nil {
		rs.WatchError = a.watchErr.Error()
	}
	return rs
}

// ExposureFromRunState computes live exposure from a persisted run state.
// Wall-clock is measured from last_review to now.
func ExposureFromRunState(rs RunState) Exposure {
	now := time.Now()
	return Exposure{
		WallClockSec: int64(now.Sub(rs.LastReview).Seconds()),
		Mutations:    rs.Mutations,
		Tokens:       rs.Tokens,
		StartedAt:    rs.StartedAt,
		LastReview:   rs.LastReview,
	}
}
