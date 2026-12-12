package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/SuperMarioYL/expgauge/internal/metrics"
	"github.com/SuperMarioYL/expgauge/internal/threshold"
)

func TestDefault(t *testing.T) {
	cfg := Default()
	if cfg.Thresholds.WallClockSec != 7200 {
		t.Errorf("default wall_clock_sec = %d, want 7200", cfg.Thresholds.WallClockSec)
	}
	if cfg.Thresholds.Mutations != 50 {
		t.Errorf("default mutations = %d, want 50", cfg.Thresholds.Mutations)
	}
	if cfg.Thresholds.Tokens != 1_000_000 {
		t.Errorf("default tokens = %d, want 1000000", cfg.Thresholds.Tokens)
	}
}

func TestLoadFromPath_MissingFile(t *testing.T) {
	cfg, err := LoadFromPath("/nonexistent/expgauge.yaml")
	if err != nil {
		t.Fatalf("expected no error for missing file, got: %v", err)
	}
	if cfg.Thresholds.WallClockSec != 7200 {
		t.Errorf("should fall back to default, got %d", cfg.Thresholds.WallClockSec)
	}
}

func TestParseYAML(t *testing.T) {
	yaml := `# expgauge config
watch_paths:
  - /home/user/project
  - /home/user/project/sub

thresholds:
  wall_clock_sec: 3600
  mutations: 30
  tokens: 500000

agent:
  pid_file: /tmp/agent.pid
  log_path: /tmp/agent.log
  name_pattern: "qwen|deepseek"
`
	dir := t.TempDir()
	path := filepath.Join(dir, "expgauge.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFromPath(path)
	if err != nil {
		t.Fatalf("LoadFromPath: %v", err)
	}
	if len(cfg.WatchPaths) != 2 {
		t.Errorf("watch_paths = %v, want 2 entries", cfg.WatchPaths)
	}
	if cfg.WatchPaths[0] != "/home/user/project" {
		t.Errorf("watch_paths[0] = %q, want /home/user/project", cfg.WatchPaths[0])
	}
	if cfg.Thresholds.WallClockSec != 3600 {
		t.Errorf("wall_clock_sec = %d, want 3600", cfg.Thresholds.WallClockSec)
	}
	if cfg.Thresholds.Mutations != 30 {
		t.Errorf("mutations = %d, want 30", cfg.Thresholds.Mutations)
	}
	if cfg.Thresholds.Tokens != 500000 {
		t.Errorf("tokens = %d, want 500000", cfg.Thresholds.Tokens)
	}
	if cfg.Agent.PidFile != "/tmp/agent.pid" {
		t.Errorf("pid_file = %q, want /tmp/agent.pid", cfg.Agent.PidFile)
	}
	if cfg.Agent.LogPath != "/tmp/agent.log" {
		t.Errorf("log_path = %q, want /tmp/agent.log", cfg.Agent.LogPath)
	}
	if cfg.Agent.NamePattern != "qwen|deepseek" {
		t.Errorf("name_pattern = %q, want qwen|deepseek", cfg.Agent.NamePattern)
	}
}

func TestParseYAML_PartialConfig(t *testing.T) {
	yaml := `thresholds:
  mutations: 10
`
	dir := t.TempDir()
	path := filepath.Join(dir, "expgauge.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFromPath(path)
	if err != nil {
		t.Fatalf("LoadFromPath: %v", err)
	}
	if cfg.Thresholds.Mutations != 10 {
		t.Errorf("mutations = %d, want 10", cfg.Thresholds.Mutations)
	}
	// Other fields should keep defaults.
	if cfg.Thresholds.WallClockSec != 7200 {
		t.Errorf("wall_clock_sec should be default, got %d", cfg.Thresholds.WallClockSec)
	}
	if cfg.Thresholds.Tokens != 1_000_000 {
		t.Errorf("tokens should be default, got %d", cfg.Thresholds.Tokens)
	}
}

func TestParseYAML_CommentsAndBlanks(t *testing.T) {
	yaml := `# comment line

thresholds:
  # nested comment
  wall_clock_sec: 1800

agent:
  name_pattern: deepseek
`
	dir := t.TempDir()
	path := filepath.Join(dir, "expgauge.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFromPath(path)
	if err != nil {
		t.Fatalf("LoadFromPath: %v", err)
	}
	if cfg.Thresholds.WallClockSec != 1800 {
		t.Errorf("wall_clock_sec = %d, want 1800", cfg.Thresholds.WallClockSec)
	}
	if cfg.Agent.NamePattern != "deepseek" {
		t.Errorf("name_pattern = %q, want deepseek", cfg.Agent.NamePattern)
	}
}

// writeConfig writes body to a temp config file and loads it.
func writeConfig(t *testing.T, body string) (*Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "expgauge.yaml")
	if err := os.WriteFile(path, []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
	return LoadFromPath(path)
}

func TestParseYAML_InlineComments(t *testing.T) {
	cfg, err := writeConfig(t, `thresholds:  # safety limits
  wall_clock_sec: 3600   # 1 hour
  mutations: 10          # tighten for this project
  tokens: 500000         # half the default
agent:
  name_pattern: "qwen|deepseek"  # matches the local harness
`)
	if err != nil {
		t.Fatalf("LoadFromPath: %v", err)
	}
	if cfg.Thresholds.WallClockSec != 3600 {
		t.Errorf("wall_clock_sec = %d, want 3600", cfg.Thresholds.WallClockSec)
	}
	if cfg.Thresholds.Mutations != 10 {
		t.Errorf("mutations = %d, want 10", cfg.Thresholds.Mutations)
	}
	if cfg.Thresholds.Tokens != 500000 {
		t.Errorf("tokens = %d, want 500000", cfg.Thresholds.Tokens)
	}
	if cfg.Agent.NamePattern != "qwen|deepseek" {
		t.Errorf("name_pattern = %q, want qwen|deepseek", cfg.Agent.NamePattern)
	}

	res := threshold.New(threshold.Thresholds{
		WallClockSec: cfg.Thresholds.WallClockSec,
		Mutations:    cfg.Thresholds.Mutations,
		Tokens:       cfg.Thresholds.Tokens,
	}).Evaluate(metrics.Exposure{Mutations: cfg.Thresholds.Mutations})
	if res.Status != threshold.StatusExceeded {
		t.Errorf("status at %d mutations = %v, want EXCEEDED", cfg.Thresholds.Mutations, res.Status)
	}
}

func TestParseYAML_CommentCharactersInsideValues(t *testing.T) {
	cfg, err := writeConfig(t, `watch_paths:
  - /srv/project/#drafts
  - "/srv/project # archived"
agent:
  name_pattern: 'qwen # local'
`)
	if err != nil {
		t.Fatalf("LoadFromPath: %v", err)
	}
	wantPaths := []string{"/srv/project/#drafts", "/srv/project # archived"}
	if !reflect.DeepEqual(cfg.WatchPaths, wantPaths) {
		t.Errorf("watch_paths = %v, want %v", cfg.WatchPaths, wantPaths)
	}
	if cfg.Agent.NamePattern != "qwen # local" {
		t.Errorf("name_pattern = %q, want %q", cfg.Agent.NamePattern, "qwen # local")
	}
}

func TestParseYAML_ApostropheInUnquotedValue(t *testing.T) {
	cfg, err := writeConfig(t, "agent:\n  name_pattern: don't match # local harness\n")
	if err != nil {
		t.Fatalf("LoadFromPath: %v", err)
	}
	if cfg.Agent.NamePattern != "don't match" {
		t.Errorf("name_pattern = %q, want %q", cfg.Agent.NamePattern, "don't match")
	}
}

func TestParseYAML_CommentedSectionHeaderKeepsSection(t *testing.T) {
	cfg, err := writeConfig(t, `thresholds:  # limits
  wall_clock_sec: 3600
  mutations: 10
`)
	if err != nil {
		t.Fatalf("LoadFromPath: %v", err)
	}
	if cfg.Thresholds.WallClockSec != 3600 || cfg.Thresholds.Mutations != 10 {
		t.Errorf("thresholds = %d/%d, want 3600/10", cfg.Thresholds.WallClockSec, cfg.Thresholds.Mutations)
	}
}

func TestLoadFromPath_UnparseableRecognizedKeyIsAnError(t *testing.T) {
	_, err := writeConfig(t, "thresholds:\n  mutations: ten\n")
	if err == nil {
		t.Fatal("expected an error for mutations: ten, got nil")
	}
	if !strings.Contains(err.Error(), "thresholds.mutations") {
		t.Errorf("error %q should name the offending key", err)
	}

	_, err = writeConfig(t, "thresholds:\n  wall_clock_sec: 2h\n")
	if err == nil {
		t.Fatal("expected an error for wall_clock_sec: 2h, got nil")
	}
}

func TestParseYAML_CommentFreeTwinMatches(t *testing.T) {
	commented, err := writeConfig(t, `thresholds:
  wall_clock_sec: 3600   # 1 hour
  mutations: 10          # tighten
  tokens: 500000         # half
`)
	if err != nil {
		t.Fatalf("commented config: %v", err)
	}
	plain, err := writeConfig(t, `thresholds:
  wall_clock_sec: 3600
  mutations: 10
  tokens: 500000
`)
	if err != nil {
		t.Fatalf("plain config: %v", err)
	}
	if !reflect.DeepEqual(commented.Thresholds, plain.Thresholds) {
		t.Errorf("commented thresholds %+v != plain thresholds %+v", commented.Thresholds, plain.Thresholds)
	}
}

func TestLoadFromPath_ExampleConfig(t *testing.T) {
	cfg, err := LoadFromPath(filepath.Join("..", "..", "examples", "config.yaml"))
	if err != nil {
		t.Fatalf("load examples/config.yaml: %v", err)
	}
	if cfg.Thresholds.WallClockSec != 7200 || cfg.Thresholds.Mutations != 50 || cfg.Thresholds.Tokens != 1_000_000 {
		t.Errorf("example thresholds = %d/%d/%d, want 7200/50/1000000",
			cfg.Thresholds.WallClockSec, cfg.Thresholds.Mutations, cfg.Thresholds.Tokens)
	}
	if cfg.Agent.NamePattern != "qwen|deepseek|glm" {
		t.Errorf("example name_pattern = %q, want qwen|deepseek|glm", cfg.Agent.NamePattern)
	}
}
