package main

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/SuperMarioYL/expgauge/internal/metrics"
)

var bareSemver = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

// TestVersionSurfacesAgree guards every shipped version surface against drift:
// the VERSION file and the CLI constant are bare semver, web/site.json's
// product version carries the v prefix git tags use, and both README locales
// show the bare version in their badge.
func TestVersionSurfacesAgree(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "VERSION"))
	if err != nil {
		t.Fatalf("read VERSION file: %v", err)
	}
	want := strings.TrimSpace(string(raw))
	if !bareSemver.MatchString(want) {
		t.Fatalf("VERSION = %q, want bare semver without a v prefix", want)
	}
	if version != want {
		t.Errorf("CLI version = %q, want %q (VERSION file)", version, want)
	}
	if got := newRootCmd().Version; got != version {
		t.Errorf("rootCmd.Version = %q, want %q", got, version)
	}

	siteRaw, err := os.ReadFile(filepath.Join("..", "..", "web", "site.json"))
	if err != nil {
		t.Fatalf("read web/site.json: %v", err)
	}
	var site struct {
		Meta struct {
			SourceVersion string `json:"source_version"`
		} `json:"meta"`
	}
	if err := json.Unmarshal(siteRaw, &site); err != nil {
		t.Fatalf("parse web/site.json: %v", err)
	}
	if got, wantSite := site.Meta.SourceVersion, "v"+want; got != wantSite {
		t.Errorf("web/site.json meta.source_version = %q, want %q", got, wantSite)
	}

	for _, name := range []string{"README.md", "README.en.md"} {
		readme, err := os.ReadFile(filepath.Join("..", "..", name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if !strings.Contains(string(readme), "version-"+want) {
			t.Errorf("%s badge does not carry version-%s", name, want)
		}
	}
}

func setupStateDir(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".expgauge")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeRunState(t *testing.T, dir string, rs metrics.RunState) {
	t.Helper()
	data, err := json.MarshalIndent(rs, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, stateFileName), data, 0644); err != nil {
		t.Fatal(err)
	}
}

func readRunState(t *testing.T, dir string) metrics.RunState {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, stateFileName))
	if err != nil {
		t.Fatal(err)
	}
	var rs metrics.RunState
	if err := json.Unmarshal(data, &rs); err != nil {
		t.Fatal(err)
	}
	return rs
}

func writeTimeline(t *testing.T, dir string, lines ...string) string {
	t.Helper()
	path := filepath.Join(dir, timelineFileName)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

var threeSnapshots = []string{
	`{"ts":"2026-01-01T00:00:00Z","wall_clock_sec":60,"mutations":1,"tokens":10}`,
	`{"ts":"2026-01-01T00:01:00Z","wall_clock_sec":120,"mutations":2,"tokens":20}`,
	`{"ts":"2026-01-01T00:02:00Z","wall_clock_sec":180,"mutations":3,"tokens":30}`,
}

func TestRunReviewResumesPausedAgent(t *testing.T) {
	dir := setupStateDir(t)
	old := time.Now().Add(-time.Hour)
	writeRunState(t, dir, metrics.RunState{
		PID:        os.Getpid(), // SIGCONT to the test process is harmless
		StartedAt:  old,
		LastReview: old,
		Mutations:  40,
		Tokens:     9000,
		Reviews:    1,
		Paused:     true,
	})

	if err := runReview(nil, nil); err != nil {
		t.Fatalf("runReview: %v", err)
	}
	got := readRunState(t, dir)
	if got.Paused {
		t.Error("paused = true after review, want false")
	}
	if got.Reviews != 2 {
		t.Errorf("reviews = %d, want 2", got.Reviews)
	}
	if got.Mutations != 0 || got.Tokens != 0 {
		t.Errorf("counters = %d/%d after review, want 0/0", got.Mutations, got.Tokens)
	}
	if !got.LastReview.After(old) {
		t.Error("last_review was not advanced")
	}
}

func TestRunReviewReportsResumeFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("signals are not used on windows")
	}
	dir := setupStateDir(t)
	writeRunState(t, dir, metrics.RunState{
		PID:        1 << 30, // far above any real pid, so the resume fails
		StartedAt:  time.Now().Add(-time.Hour),
		LastReview: time.Now().Add(-time.Hour),
		Mutations:  40,
		Reviews:    1,
		Paused:     true,
	})

	err := runReview(nil, nil)
	if err == nil {
		t.Fatal("runReview succeeded, want a resume error")
	}
	if !strings.Contains(err.Error(), "resume agent pid") {
		t.Errorf("error = %q, want it to name the failed resume", err)
	}
	got := readRunState(t, dir)
	if got.Paused {
		t.Error("paused = true after a failed review resume, want false")
	}
	if got.Reviews != 2 {
		t.Errorf("reviews = %d, want 2", got.Reviews)
	}
}

func TestRunReviewDoesNotResumeUnpausedRun(t *testing.T) {
	dir := setupStateDir(t)
	writeRunState(t, dir, metrics.RunState{
		PID:        1 << 30, // would fail if ForceResume were called
		StartedAt:  time.Now().Add(-time.Hour),
		LastReview: time.Now().Add(-time.Hour),
		Reviews:    3,
	})
	if err := runReview(nil, nil); err != nil {
		t.Fatalf("runReview on an unpaused run: %v", err)
	}
	if got := readRunState(t, dir); got.Reviews != 4 {
		t.Errorf("reviews = %d, want 4", got.Reviews)
	}
}

func TestRunExportRefusesToOverwriteTimeline(t *testing.T) {
	dir := setupStateDir(t)
	tl := writeTimeline(t, dir, threeSnapshots...)
	before, err := os.ReadFile(tl)
	if err != nil {
		t.Fatal(err)
	}

	exportOut = tl
	defer func() { exportOut = "" }()
	err = runExport(nil, nil)
	if err == nil {
		t.Fatal("export over the timeline succeeded, want an error")
	}
	if !strings.Contains(err.Error(), "refusing to export over the timeline") {
		t.Errorf("error = %q, want it to name the collision", err)
	}
	after, err := os.ReadFile(tl)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Errorf("timeline changed after refused export:\nbefore %q\nafter  %q", before, after)
	}
}

func TestRunExportWritesByteIdenticalCopy(t *testing.T) {
	dir := setupStateDir(t)
	tl := writeTimeline(t, dir, threeSnapshots...)
	want, err := os.ReadFile(tl)
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "copy.jsonl")
	if err := os.WriteFile(dst, []byte("old contents\n"), 0644); err != nil {
		t.Fatal(err)
	}

	exportOut = dst
	defer func() { exportOut = "" }()
	if err := runExport(nil, nil); err != nil {
		t.Fatalf("runExport: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Errorf("copy = %q, want %q", got, want)
	}
}

func TestRunExportToStdout(t *testing.T) {
	dir := setupStateDir(t)
	tl := writeTimeline(t, dir, threeSnapshots...)
	want, err := os.ReadFile(tl)
	if err != nil {
		t.Fatal(err)
	}

	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	defer func() { os.Stdout = oldStdout }()
	exportOut = ""
	defer func() { exportOut = "" }()

	if err := runExport(nil, nil); err != nil {
		w.Close()
		t.Fatalf("runExport: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Errorf("stdout export = %q, want %q", got, want)
	}
}

func TestRunExportFailureKeepsDestination(t *testing.T) {
	dir := setupStateDir(t)
	writeTimeline(t, dir, threeSnapshots[0], "not-json")

	dst := filepath.Join(t.TempDir(), "copy.jsonl")
	if err := os.WriteFile(dst, []byte("keep me\n"), 0644); err != nil {
		t.Fatal(err)
	}

	exportOut = dst
	defer func() { exportOut = "" }()
	if err := runExport(nil, nil); err == nil {
		t.Fatal("export of a malformed timeline succeeded, want an error")
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "keep me\n" {
		t.Errorf("destination = %q after failed export, want it untouched", got)
	}
	leftovers, err := filepath.Glob(filepath.Join(filepath.Dir(dst), ".copy.jsonl.tmp-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Errorf("temporary files left behind: %v", leftovers)
	}
}

func TestRunStatusReportsBadConfig(t *testing.T) {
	dir := setupStateDir(t)
	writeRunState(t, dir, metrics.RunState{
		StartedAt:  time.Now().Add(-time.Minute),
		LastReview: time.Now().Add(-time.Minute),
	})
	home := os.Getenv("HOME")
	cfgPath := filepath.Join(home, ".expgauge.yaml")
	if err := os.WriteFile(cfgPath, []byte("thresholds:\n  mutations: ten\n"), 0644); err != nil {
		t.Fatal(err)
	}

	err := runStatus(nil, nil)
	if err == nil {
		t.Fatal("status used defaults for an invalid config, want an error")
	}
	if !strings.Contains(err.Error(), "thresholds.mutations") {
		t.Errorf("error = %q, want it to name the invalid key", err)
	}
}

func processState(t *testing.T, pid int) string {
	t.Helper()
	out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func waitForStopped(t *testing.T, pid int, wantStopped bool) bool {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		state := processState(t, pid)
		if state == "" {
			return false
		}
		stopped := strings.HasPrefix(state, "T")
		if stopped == wantStopped {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

func TestRunReviewResumesStoppedAgent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("signals are not used on windows")
	}
	dir := setupStateDir(t)
	agent := exec.Command("sleep", "30")
	if err := agent.Start(); err != nil {
		t.Skipf("start helper process: %v", err)
	}
	defer func() {
		agent.Process.Kill()
		agent.Wait()
	}()
	pid := agent.Process.Pid
	// SIGSTOP cannot be ignored, unlike SIGTSTP (which some non-interactive
	// shells ignore for their children). SIGCONT resumes either state.
	if err := agent.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Skipf("stop helper process: %v", err)
	}
	if !waitForStopped(t, pid, true) {
		t.Skip("helper process did not enter the stopped state")
	}

	writeRunState(t, dir, metrics.RunState{
		PID:        pid,
		StartedAt:  time.Now().Add(-time.Hour),
		LastReview: time.Now().Add(-time.Hour),
		Paused:     true,
		Reviews:    1,
	})
	if err := runReview(nil, nil); err != nil {
		t.Fatalf("runReview: %v", err)
	}
	if !waitForStopped(t, pid, false) {
		t.Errorf("agent %d is still stopped after review (state %q)", pid, processState(t, pid))
	}
	if got := readRunState(t, dir); got.Paused {
		t.Error("paused = true after review, want false")
	}
}
