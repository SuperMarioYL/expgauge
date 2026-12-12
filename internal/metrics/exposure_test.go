package metrics

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
)

func TestExposureFromRunState(t *testing.T) {
	now := time.Now()
	rs := RunState{
		StartedAt:  now.Add(-2 * time.Hour),
		LastReview: now.Add(-30 * time.Minute),
		Mutations:  15,
		Tokens:     250_000,
	}
	exp := ExposureFromRunState(rs)
	// Wall-clock should be ~30 minutes (1800 seconds), within a few seconds.
	if exp.WallClockSec < 1790 || exp.WallClockSec > 1810 {
		t.Errorf("wall_clock_sec = %d, want ~1800", exp.WallClockSec)
	}
	if exp.Mutations != 15 {
		t.Errorf("mutations = %d, want 15", exp.Mutations)
	}
	if exp.Tokens != 250_000 {
		t.Errorf("tokens = %d, want 250000", exp.Tokens)
	}
}

func TestAccumulator_WallClock(t *testing.T) {
	acc, err := NewAccumulator(nil, "")
	if err != nil {
		t.Fatalf("NewAccumulator: %v", err)
	}
	if err := acc.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer acc.Stop()

	time.Sleep(2 * time.Second)
	exp := acc.Snapshot()
	if exp.WallClockSec < 1 {
		t.Errorf("wall_clock_sec = %d, want >= 1 after 2s sleep", exp.WallClockSec)
	}
}

func TestAccumulator_Review(t *testing.T) {
	acc, err := NewAccumulator(nil, "")
	if err != nil {
		t.Fatalf("NewAccumulator: %v", err)
	}
	if err := acc.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer acc.Stop()

	time.Sleep(2 * time.Second)
	exp := acc.Snapshot()
	firstWall := exp.WallClockSec
	if firstWall < 1 {
		t.Fatalf("first wall_clock_sec = %d, want >= 1", firstWall)
	}

	acc.Review()
	time.Sleep(1 * time.Second)
	exp = acc.Snapshot()
	if exp.WallClockSec >= firstWall {
		t.Errorf("after review, wall_clock_sec = %d, should be < %d", exp.WallClockSec, firstWall)
	}
}

func TestAccumulator_ToRunState(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "agent.log")
	if err := os.WriteFile(logPath, nil, 0644); err != nil {
		t.Fatal(err)
	}
	acc, err := NewAccumulator([]string{dir}, logPath)
	if err != nil {
		t.Fatalf("NewAccumulator: %v", err)
	}
	if err := acc.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer acc.Stop()

	rs := acc.ToRunState(12345, []string{dir})
	if rs.PID != 12345 {
		t.Errorf("pid = %d, want 12345", rs.PID)
	}
	if rs.LogPath != logPath {
		t.Errorf("log_path = %q, want %q", rs.LogPath, logPath)
	}
	if len(rs.WatchPaths) != 1 || rs.WatchPaths[0] != dir {
		t.Errorf("watch_paths = %v, want [%s]", rs.WatchPaths, dir)
	}
	if rs.StartedAt.IsZero() {
		t.Error("started_at should not be zero")
	}
	if rs.LastReview.IsZero() {
		t.Error("last_review should not be zero")
	}
}

func TestIsTempFile(t *testing.T) {
	tests := []struct {
		name string
		want bool
	}{
		{".file.go.swp", true},
		{"file.go~", true},
		{"file.tmp", true},
		{"4913", true},
		{".#file.go", true},
		{"main.go", false},
		{"config.yaml", false},
		{"data.json", false},
	}
	for _, tt := range tests {
		if got := isTempFile(tt.name); got != tt.want {
			t.Errorf("isTempFile(%q) = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestReviewAt_ResetsExposureWindow(t *testing.T) {
	acc, err := NewAccumulator(nil, "")
	if err != nil {
		t.Fatalf("NewAccumulator: %v", err)
	}
	if err := acc.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer acc.Stop()

	// Seed mutations via a write event and tokens via a crafted log reader.
	acc.handleEvent(fsnotify.Event{Name: "/proj/main.go", Op: fsnotify.Write})
	acc.mu.Lock()
	acc.logReader = bufio.NewReader(strings.NewReader("total_tokens: 250000\n"))
	acc.mu.Unlock()
	acc.tailLog()

	exp := acc.Snapshot()
	if exp.Mutations != 1 {
		t.Fatalf("mutations = %d, want 1 (seed)", exp.Mutations)
	}
	if exp.Tokens != 250000 {
		t.Fatalf("tokens = %d, want 250000 (seed)", exp.Tokens)
	}

	acc.ReviewAt(time.Now().Add(time.Second))
	exp = acc.Snapshot()
	if exp.Mutations != 0 {
		t.Errorf("mutations after review = %d, want 0", exp.Mutations)
	}
	if exp.Tokens != 0 {
		t.Errorf("tokens after review = %d, want 0", exp.Tokens)
	}
	if exp.WallClockSec < 0 {
		t.Errorf("wall_clock after review = %d, want >= 0", exp.WallClockSec)
	}
	rs := acc.ToRunState(0, nil)
	if rs.Reviews != 1 {
		t.Errorf("reviews = %d, want 1", rs.Reviews)
	}
}

func TestAdoptDiskState_NewerReviewRestartsWindow(t *testing.T) {
	acc, err := NewAccumulator(nil, "")
	if err != nil {
		t.Fatalf("NewAccumulator: %v", err)
	}
	acc.handleEvent(fsnotify.Event{Name: "/proj/main.go", Op: fsnotify.Write})

	future := time.Now().Add(time.Minute)
	acc.AdoptDiskState(RunState{LastReview: future, Reviews: 3, Mutations: 99, Tokens: 999})

	exp := acc.Snapshot()
	if exp.Mutations != 0 {
		t.Errorf("mutations after adopt = %d, want 0 (window restarted)", exp.Mutations)
	}
	if exp.Tokens != 0 {
		t.Errorf("tokens after adopt = %d, want 0 (window restarted)", exp.Tokens)
	}
	rs := acc.ToRunState(0, nil)
	if rs.Reviews != 3 {
		t.Errorf("reviews after adopt = %d, want 3 (carried from disk)", rs.Reviews)
	}
	if !rs.LastReview.Equal(future) {
		t.Errorf("last_review after adopt = %v, want %v", rs.LastReview, future)
	}
}

func TestAdoptDiskState_StaleDiskStateIgnored(t *testing.T) {
	acc, err := NewAccumulator(nil, "")
	if err != nil {
		t.Fatalf("NewAccumulator: %v", err)
	}
	before := acc.Snapshot()
	acc.AdoptDiskState(RunState{LastReview: time.Now().Add(-time.Hour), Reviews: 0, Mutations: 5})
	after := acc.Snapshot()
	if after.Mutations != before.Mutations {
		t.Errorf("mutations changed from %d to %d on stale adopt, want unchanged", before.Mutations, after.Mutations)
	}
}

func TestStart_LogTailBeginsAtEOF(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "agent.log")
	if err := os.WriteFile(logPath, []byte("tokens: 1000000\n"), 0644); err != nil {
		t.Fatal(err)
	}

	acc, err := NewAccumulator(nil, logPath)
	if err != nil {
		t.Fatalf("NewAccumulator: %v", err)
	}
	if err := acc.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer acc.Stop()

	// Historical content written before Start must not count.
	acc.tailLog()
	if exp := acc.Snapshot(); exp.Tokens != 0 {
		t.Fatalf("tokens = %d after tailing pre-existing log, want 0", exp.Tokens)
	}

	// Lines appended after Start must count.
	f, err := os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("total_tokens: 7000\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	acc.tailLog()
	if exp := acc.Snapshot(); exp.Tokens != 7000 {
		t.Errorf("tokens = %d after appending a line, want 7000", exp.Tokens)
	}
}

// A watch path that cannot be attached must fail instead of silently
// reporting zero mutations for the rest of the run.
func TestNewAccumulator_UnwatchablePathFails(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	if _, err := NewAccumulator([]string{missing}, ""); err == nil {
		t.Fatal("NewAccumulator accepted an unwatchable path, want error")
	}
}

// A configured agent log that cannot be opened must fail instead of silently
// disabling token tracking.
func TestStart_MissingLogFails(t *testing.T) {
	acc, err := NewAccumulator(nil, filepath.Join(t.TempDir(), "agent.log"))
	if err != nil {
		t.Fatalf("NewAccumulator: %v", err)
	}
	// Start closes the watcher when it fails, so there is nothing to Stop.
	if err := acc.Start(); err == nil {
		t.Fatal("Start accepted a missing agent log, want error")
	}
}

func appendLogLine(t *testing.T, path, line string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(line); err != nil {
		t.Fatal(err)
	}
	f.Close()
}

// An agent that truncates its log mid-run must not end token counting.
func TestTailLog_SurvivesTruncation(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "agent.log")
	if err := os.WriteFile(logPath, []byte("total_tokens: 5000\n"), 0644); err != nil {
		t.Fatal(err)
	}
	acc, err := NewAccumulator(nil, logPath)
	if err != nil {
		t.Fatalf("NewAccumulator: %v", err)
	}
	if err := acc.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer acc.Stop()

	appendLogLine(t, logPath, "total_tokens: 7000\n")
	acc.tailLog()
	if got := acc.Snapshot().Tokens; got != 7000 {
		t.Fatalf("tokens before truncation = %d, want 7000", got)
	}

	if err := os.Truncate(logPath, 0); err != nil {
		t.Fatal(err)
	}
	appendLogLine(t, logPath, "total_tokens: 9000\n")
	acc.tailLog()
	if got := acc.Snapshot().Tokens; got != 16000 {
		t.Errorf("tokens after truncation = %d, want 16000", got)
	}
}

// A logrotate-style rotation that moves the path to a new file must not end
// token counting.
func TestTailLog_SurvivesReplacement(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "agent.log")
	if err := os.WriteFile(logPath, []byte("total_tokens: 4000\n"), 0644); err != nil {
		t.Fatal(err)
	}
	acc, err := NewAccumulator(nil, logPath)
	if err != nil {
		t.Fatalf("NewAccumulator: %v", err)
	}
	if err := acc.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer acc.Stop()

	appendLogLine(t, logPath, "total_tokens: 6000\n")
	acc.tailLog()
	if got := acc.Snapshot().Tokens; got != 6000 {
		t.Fatalf("tokens before rotation = %d, want 6000", got)
	}

	if err := os.Rename(logPath, logPath+".1"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logPath, []byte("total_tokens: 8000\n"), 0644); err != nil {
		t.Fatal(err)
	}
	acc.tailLog()
	if got := acc.Snapshot().Tokens; got != 14000 {
		t.Errorf("tokens after rotation = %d, want 14000", got)
	}
}

// waitForMutations polls until the accumulator reports want mutations. File
// notification delivery is asynchronous, so the assertions wait for the value
// instead of sleeping a fixed interval.
func waitForMutations(t *testing.T, acc *Accumulator, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if got := acc.Snapshot().Mutations; got == want {
			return
		} else if time.Now().After(deadline) {
			t.Fatalf("mutations = %d, want %d", got, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func createEmptyFile(t *testing.T, path string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// waitForWatch polls until the watcher has registered path. A directory that
// was just created is added to the watcher from the event loop, so a child
// created immediately after mkdir can otherwise race the registration.
func waitForWatch(t *testing.T, acc *Accumulator, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		for _, watched := range acc.watcher.WatchList() {
			if watched == path {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("path %s was never registered with the watcher", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// fsnotify watches one directory at a time; mutations inside a pre-existing
// subdirectory must still count.
func TestMutationsCountNestedTree(t *testing.T) {
	root := t.TempDir()
	pkg := filepath.Join(root, "pkg")
	if err := os.Mkdir(pkg, 0755); err != nil {
		t.Fatal(err)
	}
	seed := filepath.Join(pkg, "seed.go")
	if err := os.WriteFile(seed, []byte("package pkg\n"), 0644); err != nil {
		t.Fatal(err)
	}

	acc, err := NewAccumulator([]string{root}, "")
	if err != nil {
		t.Fatalf("NewAccumulator: %v", err)
	}
	if err := acc.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer acc.Stop()

	createEmptyFile(t, filepath.Join(pkg, "a.go"))
	waitForMutations(t, acc, 1)

	appendLogLine(t, seed, "// edited\n")
	waitForMutations(t, acc, 2)

	if err := os.Remove(filepath.Join(pkg, "a.go")); err != nil {
		t.Fatal(err)
	}
	waitForMutations(t, acc, 3)

	// A directory created after startup is watched before its children change.
	newpkg := filepath.Join(root, "newpkg")
	if err := os.Mkdir(newpkg, 0755); err != nil {
		t.Fatal(err)
	}
	waitForMutations(t, acc, 4)
	waitForWatch(t, acc, newpkg)

	b := filepath.Join(newpkg, "b.go")
	createEmptyFile(t, b)
	waitForMutations(t, acc, 5)

	appendLogLine(t, b, "package newpkg\n")
	waitForMutations(t, acc, 6)
}

// A directory and its first file created in the same instant must add two
// mutations. fsnotify only starts reporting entries once the new directory's
// watch is registered, so the file's own Create event can be lost; the
// registration scan must credit it instead. Each attempt writes the file
// immediately after mkdir, with no wait for the new watch.
func TestMutationsCountSimultaneousDirectoryAndFile(t *testing.T) {
	root := t.TempDir()
	acc, err := NewAccumulator([]string{root}, "")
	if err != nil {
		t.Fatalf("NewAccumulator: %v", err)
	}
	if err := acc.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer acc.Stop()

	for i := range 5 {
		dir := filepath.Join(root, fmt.Sprintf("newpkg%d", i))
		if err := os.Mkdir(dir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "b.go"), []byte("package b\n"), 0644); err != nil {
			t.Fatal(err)
		}

		want := (i + 1) * 2
		waitForMutations(t, acc, want)
		// Give any late duplicate event a chance to surface; the burst must
		// count each creation once.
		time.Sleep(100 * time.Millisecond)
		if got := acc.Snapshot().Mutations; got != want {
			t.Fatalf("attempt %d: mutations = %d, want exactly %d", i+1, got, want)
		}
	}
}

// Top-level counting keeps working exactly as before.
func TestMutationsCountTopLevel(t *testing.T) {
	root := t.TempDir()
	acc, err := NewAccumulator([]string{root}, "")
	if err != nil {
		t.Fatalf("NewAccumulator: %v", err)
	}
	if err := acc.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer acc.Stop()

	path := filepath.Join(root, "main.go")
	createEmptyFile(t, path)
	waitForMutations(t, acc, 1)

	appendLogLine(t, path, "package main\n")
	waitForMutations(t, acc, 2)

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	waitForMutations(t, acc, 3)
}

// fsnotify's Errors channel is unbuffered. An unreceived error blocks the
// backend, so the loop must drain it and keep counting events.
func TestWatchErrorsAreDrainedAndSurfaced(t *testing.T) {
	root := t.TempDir()
	acc, err := NewAccumulator([]string{root}, "")
	if err != nil {
		t.Fatalf("NewAccumulator: %v", err)
	}
	if err := acc.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer acc.Stop()

	wantErr := errors.New("fsnotify: queue overflow")
	delivered := make(chan struct{})
	go func() {
		acc.watcher.Errors <- wantErr
		close(delivered)
	}()
	select {
	case <-delivered:
	case <-time.After(2 * time.Second):
		t.Fatal("delivering a watcher error blocked")
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		exp := acc.Snapshot()
		if exp.Degraded && strings.Contains(exp.WatchError, "queue overflow") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("degraded = %v, watch_error = %q; want a surfaced overflow", exp.Degraded, exp.WatchError)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// The drained error must not stop later events from being counted.
	createEmptyFile(t, filepath.Join(root, "after-error.go"))
	waitForMutations(t, acc, 1)

	rs := acc.ToRunState(0, nil)
	if !rs.Degraded || !strings.Contains(rs.WatchError, "queue overflow") {
		t.Errorf("run state degraded = %v, watch_error = %q; want the overflow persisted", rs.Degraded, rs.WatchError)
	}

	stopped := make(chan struct{})
	go func() {
		acc.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop did not return after an error was drained")
	}
}

// A restart seeds the persisted window instead of zeroing it.
func TestResumeSeedsPersistedWindow(t *testing.T) {
	acc, err := NewAccumulator(nil, "")
	if err != nil {
		t.Fatalf("NewAccumulator: %v", err)
	}
	if err := acc.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer acc.Stop()

	lastReview := time.Now().Add(-10 * time.Minute)
	if err := acc.Resume(lastReview, 40, 1234, 2); err != nil {
		t.Fatalf("Resume: %v", err)
	}

	exp := acc.Snapshot()
	if exp.WallClockSec < 595 || exp.WallClockSec > 605 {
		t.Errorf("wall_clock_sec = %d, want ~600 measured from the persisted review", exp.WallClockSec)
	}
	if exp.Mutations != 40 || exp.Tokens != 1234 {
		t.Errorf("mutations/tokens = %d/%d, want 40/1234", exp.Mutations, exp.Tokens)
	}
	if !exp.LastReview.Equal(lastReview) {
		t.Errorf("last_review = %v, want %v", exp.LastReview, lastReview)
	}
	if rs := acc.ToRunState(0, nil); rs.Reviews != 2 {
		t.Errorf("reviews = %d, want 2", rs.Reviews)
	}
}

func TestResumeRejectsFutureReview(t *testing.T) {
	acc, err := NewAccumulator(nil, "")
	if err != nil {
		t.Fatalf("NewAccumulator: %v", err)
	}
	if err := acc.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer acc.Stop()

	if err := acc.Resume(time.Now().Add(time.Hour), 5, 6, 7); err == nil {
		t.Fatal("Resume accepted a future last_review, want an error")
	} else if !strings.Contains(err.Error(), "future") {
		t.Errorf("error = %q, want it to say the review is in the future", err)
	}
	if exp := acc.Snapshot(); exp.WallClockSec < 0 {
		t.Errorf("wall_clock_sec = %d after a rejected resume, want >= 0", exp.WallClockSec)
	}
}

// A token record split across polls must be counted once, whole.
func TestTailLog_WaitsForCompleteLine(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "agent.log")
	if err := os.WriteFile(logPath, nil, 0644); err != nil {
		t.Fatal(err)
	}
	acc, err := NewAccumulator(nil, logPath)
	if err != nil {
		t.Fatalf("NewAccumulator: %v", err)
	}
	if err := acc.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer acc.Stop()

	appendLogLine(t, logPath, "total_tokens: ")
	acc.tailLog()
	if got := acc.Snapshot().Tokens; got != 0 {
		t.Fatalf("tokens = %d after an unterminated fragment, want 0", got)
	}

	appendLogLine(t, logPath, "12345\n")
	acc.tailLog()
	if got := acc.Snapshot().Tokens; got != 12345 {
		t.Errorf("tokens = %d after completing the line, want 12345", got)
	}
}

func TestTailLog_CompletesSplitNumericRecord(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "agent.log")
	if err := os.WriteFile(logPath, nil, 0644); err != nil {
		t.Fatal(err)
	}
	acc, err := NewAccumulator(nil, logPath)
	if err != nil {
		t.Fatalf("NewAccumulator: %v", err)
	}
	if err := acc.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer acc.Stop()

	appendLogLine(t, logPath, "total_tokens: 12")
	acc.tailLog()
	if got := acc.Snapshot().Tokens; got != 0 {
		t.Fatalf("tokens = %d after a split numeric record, want 0", got)
	}

	appendLogLine(t, logPath, "345\n")
	acc.tailLog()
	if got := acc.Snapshot().Tokens; got != 12345 {
		t.Errorf("tokens = %d after the rest of the record, want 12345", got)
	}
}

// The same bytes delivered in one tick still count exactly once.
func TestTailLog_CompleteLineCountsOnce(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "agent.log")
	if err := os.WriteFile(logPath, nil, 0644); err != nil {
		t.Fatal(err)
	}
	acc, err := NewAccumulator(nil, logPath)
	if err != nil {
		t.Fatalf("NewAccumulator: %v", err)
	}
	if err := acc.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer acc.Stop()

	appendLogLine(t, logPath, "total_tokens: 12345\n")
	acc.tailLog()
	acc.tailLog()
	if got := acc.Snapshot().Tokens; got != 12345 {
		t.Errorf("tokens = %d after two tails of one complete line, want 12345", got)
	}
}

// A truncate-and-rewrite that regrows past the old offset before the next poll
// must still be read from the start.
func TestTailLog_TruncateRegrowPastOldOffset(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "agent.log")
	if err := os.WriteFile(logPath, []byte("total_tokens: 10\n"), 0644); err != nil {
		t.Fatal(err)
	}
	acc, err := NewAccumulator(nil, logPath)
	if err != nil {
		t.Fatalf("NewAccumulator: %v", err)
	}
	if err := acc.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer acc.Stop()

	appendLogLine(t, logPath, "total_tokens: 7000\n")
	acc.tailLog()
	if got := acc.Snapshot().Tokens; got != 7000 {
		t.Fatalf("tokens before truncation = %d, want 7000", got)
	}

	replacement := []byte("total_tokens: 9000\ntotal_tokens: 8000\n")
	if err := os.Truncate(logPath, 0); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logPath, replacement, 0644); err != nil {
		t.Fatal(err)
	}
	acc.tailLog()
	if got := acc.Snapshot().Tokens; got != 24000 {
		t.Errorf("tokens after truncate+regrow = %d, want 24000 (7000+9000+8000)", got)
	}
}

// A replacement shorter than the old offset keeps working through the size
// drop path.
func TestTailLog_TruncateShorterReplacement(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "agent.log")
	if err := os.WriteFile(logPath, []byte("total_tokens: 10\n"), 0644); err != nil {
		t.Fatal(err)
	}
	acc, err := NewAccumulator(nil, logPath)
	if err != nil {
		t.Fatalf("NewAccumulator: %v", err)
	}
	if err := acc.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer acc.Stop()

	appendLogLine(t, logPath, "total_tokens: 7000\n")
	acc.tailLog()
	if got := acc.Snapshot().Tokens; got != 7000 {
		t.Fatalf("tokens before truncation = %d, want 7000", got)
	}

	if err := os.Truncate(logPath, 0); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logPath, []byte("total_tokens: 9000\n"), 0644); err != nil {
		t.Fatal(err)
	}
	acc.tailLog()
	if got := acc.Snapshot().Tokens; got != 16000 {
		t.Errorf("tokens after shorter replacement = %d, want 16000 (7000+9000)", got)
	}
}
