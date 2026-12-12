// Command expgauge is a run-level exposure gauge for coding agents on
// local models. It tracks cumulative unsupervised exposure (wall-clock,
// state mutations, token burn) and forces a human review checkpoint at
// configurable thresholds.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/SuperMarioYL/expgauge/internal/config"
	"github.com/SuperMarioYL/expgauge/internal/export"
	"github.com/SuperMarioYL/expgauge/internal/metrics"
	"github.com/SuperMarioYL/expgauge/internal/threshold"
	"github.com/SuperMarioYL/expgauge/internal/ui"
	"github.com/SuperMarioYL/expgauge/internal/watcher"
)

const (
	stateFileName    = "run.json"
	timelineFileName = "timeline.jsonl"
	snapshotInterval = time.Minute
)

// version is the single source for `expgauge --version`; a test asserts it
// matches the VERSION file at the repo root. Both hold bare semver — git tags
// carry the v prefix.
var version = "0.4.0"

var (
	watchPID   int
	watchPaths []string
	watchLog   string
	exportOut  string
)

func main() {
	if err := newRootCmd().Execute(); err != nil {
		os.Exit(1)
	}
}

func newRootCmd() *cobra.Command {
	rootCmd := &cobra.Command{
		Use:     "expgauge",
		Short:   "Run-level exposure gauge for coding agents",
		Long:    "expgauge tracks cumulative unsupervised exposure of coding agents on local models — wall-clock time, state mutations, and token burn since the last human review — and forces a pause at configurable thresholds.",
		Version: version,
	}
	rootCmd.SetVersionTemplate("expgauge {{.Version}}\n")
	rootCmd.AddCommand(newWatchCmd(), newStatusCmd(), newReviewCmd(), newExportCmd())
	return rootCmd
}

func newWatchCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "watch",
		Short: "Start monitoring an agent and show live exposure",
		RunE:  runWatch,
	}
	cmd.Flags().IntVarP(&watchPID, "pid", "p", 0, "agent process PID (overrides config)")
	cmd.Flags().StringSliceVarP(&watchPaths, "paths", "w", nil, "directories to watch for mutations")
	cmd.Flags().StringVarP(&watchLog, "log", "l", "", "agent log file path for token parsing")
	return cmd
}

func newStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show the current run's cumulative exposure",
		RunE:  runStatus,
	}
}

func newReviewCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "review",
		Short: "Mark a review checkpoint (resets all exposure counters)",
		RunE:  runReview,
	}
}

func newExportCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Export the run's exposure timeline as JSONL",
		RunE:  runExport,
	}
	cmd.Flags().StringVarP(&exportOut, "output", "o", "", "output file (default: stdout)")
	return cmd
}

// runWatch starts the live monitoring loop and TUI badge.
func runWatch(cmd *cobra.Command, args []string) error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	if len(watchPaths) > 0 {
		cfg.WatchPaths = watchPaths
	}
	if watchLog != "" {
		cfg.Agent.LogPath = watchLog
	}

	// Locate the agent process. Discovery is best-effort: if no PID is found we
	// still track filesystem mutations and show the badge. An explicit --pid is
	// a promise to pause that process, so a dead one is an error instead of a
	// gauge that reports a pause it cannot deliver.
	pid := watchPID
	if pid != 0 {
		if pid < 0 {
			return fmt.Errorf("--pid %d: must be a positive process id", pid)
		}
		proc, perr := watcher.FindProcess("", "", pid)
		if perr != nil {
			return fmt.Errorf("--pid %d: %w", pid, perr)
		}
		pid = proc.PID
	} else if proc, perr := watcher.FindProcess(cfg.Agent.PidFile, cfg.Agent.NamePattern, 0); perr == nil {
		pid = proc.PID
	}

	if len(cfg.WatchPaths) == 0 {
		cwd, _ := os.Getwd()
		cfg.WatchPaths = []string{cwd}
	}

	acc, err := metrics.NewAccumulator(cfg.WatchPaths, cfg.Agent.LogPath)
	if err != nil {
		return fmt.Errorf("create accumulator: %w", err)
	}
	if err := acc.Start(); err != nil {
		return fmt.Errorf("start accumulator: %w", err)
	}
	defer acc.Stop()

	// A restart continues the persisted unsupervised window: `expgauge review`
	// is the only reset. Seed before the first save below so a stale run.json
	// cannot be mistaken for a fresh run.
	if err := resumeFromDisk(acc); err != nil {
		return fmt.Errorf("resume previous run: %w", err)
	}

	// A run owns its timeline: start a fresh one so `export` cannot mix a
	// previous run's snapshots (and their wall-clock) into this run's.
	tlPath, err := timelinePath()
	if err != nil {
		return err
	}
	if err := os.Remove(tlPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("reset timeline: %w", err)
	}

	// Persist initial state so status/review/export work during the run.
	rs := acc.ToRunState(pid, cfg.WatchPaths)
	_ = saveState(rs)

	// Background state + timeline saver.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go stateSaver(ctx, acc, pid, cfg.WatchPaths)

	eng := threshold.New(threshold.Thresholds{
		WallClockSec: cfg.Thresholds.WallClockSec,
		Mutations:    cfg.Thresholds.Mutations,
		Tokens:       cfg.Thresholds.Tokens,
	})

	onReview := func() {
		acc.ReviewAt(time.Now())
		_ = saveState(acc.ToRunState(pid, cfg.WatchPaths))
	}

	onPauseChange := func(paused bool) {
		if paused && pid <= 0 {
			// Without a PID there is no process to pause; reporting a pause we
			// never delivered would make `status` claim the agent is stopped
			// while it keeps running.
			return
		}
		acc.SetPaused(paused)
		_ = saveState(acc.ToRunState(pid, cfg.WatchPaths))
	}

	badge := ui.NewBadge(acc.Snapshot, eng, pid, onReview, onPauseChange)
	if err := ui.Run(badge); err != nil {
		return fmt.Errorf("run badge: %w", err)
	}

	// Final state save on exit.
	_ = saveState(acc.ToRunState(pid, cfg.WatchPaths))
	return nil
}

// resumeFromDisk seeds a freshly started accumulator from the run state left
// by an earlier watch. A missing state file (or one without a review time)
// keeps the start-at-zero behavior of a brand new run.
func resumeFromDisk(acc *metrics.Accumulator) error {
	rs, err := loadState()
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("load previous run state: %w", err)
	}
	if rs.LastReview.IsZero() {
		return nil
	}
	return acc.Resume(rs.LastReview, rs.Mutations, rs.Tokens, rs.Reviews)
}

// stateSaver periodically writes run state and appends timeline snapshots.
// Before each write it adopts a sibling command's persisted review (e.g.
// `expgauge review` run in another terminal) so the live gauge and the
// state file agree instead of the saver clobbering the review.
func stateSaver(ctx context.Context, acc *metrics.Accumulator, pid int, paths []string) {
	ticker := time.NewTicker(snapshotInterval)
	defer ticker.Stop()
	tlPath, _ := timelinePath()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if rs, err := loadState(); err == nil {
				acc.AdoptDiskState(*rs)
			}
			exp := acc.Snapshot()
			_ = saveState(acc.ToRunState(pid, paths))
			_ = export.AppendSnapshot(tlPath, metrics.Snapshot{
				Timestamp:    time.Now(),
				WallClockSec: exp.WallClockSec,
				Mutations:    exp.Mutations,
				Tokens:       exp.Tokens,
			})
		}
	}
}

// runStatus prints the current run's cumulative exposure plus how much of
// each configured threshold it consumes — the run-level autonomy summary.
func runStatus(cmd *cobra.Command, args []string) error {
	rs, err := loadState()
	if err != nil {
		return fmt.Errorf("no active run found (run 'expgauge watch' first): %w", err)
	}
	cfg, err := config.Load()
	if err != nil {
		// Falling back to defaults here would show threshold usage against
		// limits the user did not configure; report the broken config instead.
		return fmt.Errorf("load config: %w", err)
	}
	exp := metrics.ExposureFromRunState(*rs)
	res := threshold.New(threshold.Thresholds{
		WallClockSec: cfg.Thresholds.WallClockSec,
		Mutations:    cfg.Thresholds.Mutations,
		Tokens:       cfg.Thresholds.Tokens,
	}).Evaluate(exp)

	fmt.Printf("expgauge status\n")
	fmt.Printf("  pid:         %d\n", rs.PID)
	fmt.Printf("  started:     %s\n", rs.StartedAt.Format(time.RFC3339))
	fmt.Printf("  last review: %s\n", rs.LastReview.Format(time.RFC3339))
	fmt.Printf("  wall-clock:  %s  (%.0f%% of %s)\n",
		fmtDuration(exp.WallClockSec), res.WallClockPct*100, fmtDuration(cfg.Thresholds.WallClockSec))
	fmt.Printf("  mutations:   %d  (%.0f%% of %d)\n",
		exp.Mutations, res.MutationsPct*100, cfg.Thresholds.Mutations)
	fmt.Printf("  tokens:      %s  (%.0f%% of %s)\n",
		fmtTokens(exp.Tokens), res.TokensPct*100, fmtTokens(cfg.Thresholds.Tokens))
	fmt.Printf("  reviews:     %d\n", rs.Reviews)
	if rs.Degraded {
		msg := rs.WatchError
		if msg == "" {
			msg = "mutation events may have been lost"
		}
		fmt.Printf("  watch:       DEGRADED (%s)\n", msg)
	}
	if rs.Paused {
		fmt.Printf("  state:       PAUSED (awaiting review)\n")
	}
	return nil
}

// runReview marks a human review checkpoint, restarting the exposure window.
func runReview(cmd *cobra.Command, args []string) error {
	rs, err := loadState()
	if err != nil {
		return fmt.Errorf("no active run found (run 'expgauge watch' first): %w", err)
	}
	wasPaused, pid := rs.Paused, rs.PID
	rs.LastReview = time.Now()
	rs.Paused = false
	rs.Reviews++
	// The exposure window restarts at a review; drop the previous window's
	// counters so status does not pair a fresh timer with stale mutations/tokens.
	// A live watch adopts the newer review and accumulates from zero.
	rs.Mutations = 0
	rs.Tokens = 0
	if err := saveState(*rs); err != nil {
		return fmt.Errorf("save state: %w", err)
	}
	// A review of a paused run is also the resume action: without SIGCONT the
	// agent stays stopped after the command reports success.
	if wasPaused && pid > 0 {
		if err := threshold.ForceResume(pid); err != nil {
			return fmt.Errorf("review recorded, but resume agent pid %d: %w", pid, err)
		}
	}
	fmt.Println("review checkpoint recorded — exposure window reset")
	return nil
}

// runExport writes the run's exposure timeline as JSONL.
func runExport(cmd *cobra.Command, args []string) error {
	tlPath, err := timelinePath()
	if err != nil {
		return err
	}
	if _, err := os.Stat(tlPath); err != nil {
		return fmt.Errorf("no timeline found (run 'expgauge watch' first): %w", err)
	}
	if exportOut == "" {
		return export.ExportTimeline(tlPath, os.Stdout)
	}
	return exportTimelineToFile(tlPath, exportOut)
}

// exportTimelineToFile copies the timeline into path. It refuses to write over
// the timeline it is reading, and it replaces the destination only after the
// copy completed so a failed export cannot destroy earlier output.
func exportTimelineToFile(srcPath, dstPath string) error {
	srcAbs, err := filepath.Abs(srcPath)
	if err != nil {
		return fmt.Errorf("resolve timeline path: %w", err)
	}
	dstAbs, err := filepath.Abs(dstPath)
	if err != nil {
		return fmt.Errorf("resolve output path: %w", err)
	}
	if srcInfo, err := os.Stat(srcAbs); err == nil {
		if dstInfo, err := os.Stat(dstAbs); err == nil && os.SameFile(srcInfo, dstInfo) {
			return fmt.Errorf("refusing to export over the timeline being read: output %s and source %s are the same file", dstAbs, srcAbs)
		}
	}

	tmp, err := os.CreateTemp(filepath.Dir(dstPath), "."+filepath.Base(dstPath)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temporary output: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op once the rename succeeds

	if err := export.ExportTimeline(srcPath, tmp); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temporary output: %w", err)
	}
	if err := os.Chmod(tmpName, 0644); err != nil {
		return fmt.Errorf("set output permissions: %w", err)
	}
	if err := os.Rename(tmpName, dstPath); err != nil {
		return fmt.Errorf("replace %s: %w", dstPath, err)
	}
	return nil
}

// --- state file helpers ---

func statePath() (string, error) {
	dir, err := config.StateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, stateFileName), nil
}

func timelinePath() (string, error) {
	dir, err := config.StateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, timelineFileName), nil
}

func saveState(rs metrics.RunState) error {
	path, err := statePath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(rs, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0644)
}

func loadState() (*metrics.RunState, error) {
	path, err := statePath()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var rs metrics.RunState
	if err := json.Unmarshal(data, &rs); err != nil {
		return nil, err
	}
	return &rs, nil
}

// fmtDuration renders seconds as h m s.
func fmtDuration(sec int64) string {
	h := sec / 3600
	m := (sec % 3600) / 60
	s := sec % 60
	if h > 0 {
		return fmt.Sprintf("%dh%02dm%02ds", h, m, s)
	}
	if m > 0 {
		return fmt.Sprintf("%dm%02ds", m, s)
	}
	return fmt.Sprintf("%ds", s)
}

// fmtTokens renders token counts with K/M suffixes.
func fmtTokens(n int64) string {
	if n >= 1_000_000 {
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	}
	if n >= 1_000 {
		return fmt.Sprintf("%.1fK", float64(n)/1_000)
	}
	return fmt.Sprintf("%d", n)
}
