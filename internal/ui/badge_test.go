package ui

import (
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/SuperMarioYL/expgauge/internal/metrics"
	"github.com/SuperMarioYL/expgauge/internal/threshold"
)

func testEngine() *threshold.Engine {
	return threshold.New(threshold.Thresholds{WallClockSec: 1, Mutations: 5, Tokens: 100})
}

func tick(m BadgeModel) BadgeModel {
	updated, _ := m.Update(tickMsg(time.Now()))
	return updated.(BadgeModel)
}

func pressKey(m BadgeModel, key string) BadgeModel {
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)})
	return updated.(BadgeModel)
}

// Without a PID there is nothing to signal: the badge must say the agent was
// not paused and must not announce a pause.
func TestBadgeWithoutPIDDoesNotClaimPause(t *testing.T) {
	exp := &metrics.Exposure{LastReview: time.Now(), WallClockSec: 10}
	var pauses []bool
	m := NewBadge(func() metrics.Exposure { return *exp }, testEngine(), 0, nil, func(p bool) {
		pauses = append(pauses, p)
	})

	m = tick(m)
	if !m.reviewPrompt {
		t.Fatal("reviewPrompt = false after a crossed threshold, want true")
	}
	if len(pauses) != 0 {
		t.Errorf("onPauseChange called %v with no PID, want no pause announcement", pauses)
	}
	view := m.View()
	if !strings.Contains(view, "not paused") {
		t.Errorf("prompt = %q, want it to say the agent was not paused", view)
	}
}

// A failed signal must be surfaced instead of being recorded as a pause.
func TestBadgeReportsFailedPause(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("signals are not used on windows")
	}
	exp := &metrics.Exposure{LastReview: time.Now(), WallClockSec: 10}
	var pauses []bool
	m := NewBadge(func() metrics.Exposure { return *exp }, testEngine(), 1<<30, nil, func(p bool) {
		pauses = append(pauses, p)
	})

	m = tick(m)
	if m.pauseErr == nil {
		t.Fatal("pauseErr = nil after a signal to a dead PID, want the failure")
	}
	if len(pauses) != 0 {
		t.Errorf("onPauseChange called %v after a failed pause, want none", pauses)
	}
	view := m.View()
	if !strings.Contains(view, "pausing agent pid") {
		t.Errorf("prompt = %q, want it to report the failed pause", view)
	}
}

// A delivered pause is announced, and approving resumes and clears it.
func TestBadgeAnnouncesDeliveredPauseAndApprovalResumes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("signals are not used on windows")
	}
	agent := exec.Command("sleep", "30")
	if err := agent.Start(); err != nil {
		t.Skipf("start helper process: %v", err)
	}
	defer func() {
		agent.Process.Kill()
		agent.Wait()
	}()

	exp := &metrics.Exposure{LastReview: time.Now(), WallClockSec: 10}
	var pauses []bool
	reviews := 0
	m := NewBadge(func() metrics.Exposure { return *exp }, testEngine(), agent.Process.Pid, func() {
		reviews++
	}, func(p bool) {
		pauses = append(pauses, p)
	})

	m = tick(m)
	if m.pauseErr != nil {
		t.Fatalf("pauseErr = %v after a signal to a live PID", m.pauseErr)
	}
	if len(pauses) != 1 || !pauses[0] {
		t.Fatalf("onPauseChange calls = %v, want [true] after a delivered pause", pauses)
	}

	m = pressKey(m, "y")
	if m.reviewPrompt {
		t.Error("reviewPrompt = true after approval, want false")
	}
	if reviews != 1 {
		t.Errorf("reviews = %d after approval, want 1", reviews)
	}
	if len(pauses) != 2 || pauses[1] {
		t.Errorf("onPauseChange calls = %v, want a final false", pauses)
	}
}

// A review recorded by the CLI (adopted through the state saver) clears the
// prompt without a keypress.
func TestBadgeClearsPromptOnAdoptedReview(t *testing.T) {
	exp := &metrics.Exposure{LastReview: time.Now().Add(-10 * time.Minute), WallClockSec: 600}
	var pauses []bool
	m := NewBadge(func() metrics.Exposure { return *exp }, testEngine(), 0, nil, func(p bool) {
		pauses = append(pauses, p)
	})

	m = tick(m)
	if !m.reviewPrompt {
		t.Fatal("reviewPrompt = false after a crossed threshold, want true")
	}

	// The saver adopts the CLI review: a newer last_review with reset counters.
	exp.LastReview = time.Now()
	exp.WallClockSec = 0
	exp.Mutations = 0
	exp.Tokens = 0

	m = tick(m)
	if m.reviewPrompt {
		t.Error("reviewPrompt = true after an adopted review, want false")
	}
	if strings.Contains(m.View(), "THRESHOLD EXCEEDED") {
		t.Errorf("view = %q, want the stale review prompt cleared", m.View())
	}
	if len(pauses) != 1 || pauses[0] {
		t.Errorf("onPauseChange calls = %v, want one false from the adopted review", pauses)
	}
}

// Lost watcher events must never render as OK.
func TestBadgeShowsDegradedWatcher(t *testing.T) {
	exp := &metrics.Exposure{
		LastReview: time.Now(),
		Degraded:   true,
		WatchError: "fsnotify: queue overflow",
	}
	m := NewBadge(func() metrics.Exposure { return *exp }, testEngine(), 0, nil, nil)
	m = tick(m)
	view := m.View()
	if !strings.Contains(view, "DEGRADED") {
		t.Errorf("view = %q, want a degraded indicator", view)
	}
	if !strings.Contains(view, "queue overflow") {
		t.Errorf("view = %q, want the watcher error", view)
	}
	if strings.Contains(view, "OK") {
		t.Errorf("view = %q, want no OK status for a degraded run", view)
	}
}

func TestBadgeShowsDegradedInReviewPrompt(t *testing.T) {
	exp := &metrics.Exposure{
		LastReview:   time.Now(),
		WallClockSec: 10,
		Degraded:     true,
		WatchError:   "fsnotify: queue overflow",
	}
	m := NewBadge(func() metrics.Exposure { return *exp }, testEngine(), 0, nil, nil)
	m = tick(m)
	view := m.View()
	if !strings.Contains(view, "THRESHOLD EXCEEDED") || !strings.Contains(view, "queue overflow") {
		t.Errorf("prompt = %q, want both the threshold and the watcher error", view)
	}
}
