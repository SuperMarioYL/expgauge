// Package config loads expgauge configuration from ~/.expgauge.yaml.
// It parses a minimal YAML subset covering the expgauge config schema:
// top-level sections, nested key/value pairs, and string lists.
package config

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Thresholds defines when cumulative exposure triggers a forced review.
type Thresholds struct {
	WallClockSec int64 `json:"wall_clock_sec"`
	Mutations    int   `json:"mutations"`
	Tokens       int64 `json:"tokens"`
}

// AgentConfig describes how to locate the coding-agent process.
type AgentConfig struct {
	PidFile     string `json:"pid_file"`
	LogPath     string `json:"log_path"`
	NamePattern string `json:"name_pattern"`
}

// Config is the parsed expgauge configuration.
type Config struct {
	WatchPaths []string    `json:"watch_paths"`
	Thresholds Thresholds  `json:"thresholds"`
	Agent      AgentConfig `json:"agent"`
}

// Default returns the built-in default configuration.
// Default thresholds: 2h wall-clock, 50 mutations, 1M tokens.
func Default() Config {
	return Config{
		WatchPaths: []string{},
		Thresholds: Thresholds{
			WallClockSec: 2 * 60 * 60, // 2 hours
			Mutations:    50,
			Tokens:       1_000_000,
		},
		Agent: AgentConfig{},
	}
}

// ConfigPath returns the default config file location: ~/.expgauge.yaml.
func ConfigPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find home dir: %w", err)
	}
	return filepath.Join(home, ".expgauge.yaml"), nil
}

// StateDir returns the directory for run state and timeline files.
func StateDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find home dir: %w", err)
	}
	return filepath.Join(home, ".expgauge"), nil
}

// Load reads the config from ~/.expgauge.yaml, falling back to defaults
// when the file is absent or partially specified.
func Load() (*Config, error) {
	return LoadFromPath("")
}

// LoadFromPath reads config from the given path. An empty path uses the
// default ~/.expgauge.yaml location. Missing file returns defaults.
func LoadFromPath(path string) (*Config, error) {
	cfg := Default()
	if path == "" {
		p, err := ConfigPath()
		if err != nil {
			return nil, err
		}
		path = p
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &cfg, nil
		}
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}
	if err := parseYAML(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	return &cfg, nil
}

// parseYAML parses a minimal YAML subset matching the expgauge config
// schema: top-level section headers (key:), nested key: value pairs,
// and string list items (- value). Comments (#) and blank lines are
// skipped. Quoted values are unquoted.
func parseYAML(data []byte, cfg *Config) error {
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var section string
	for line := 1; scanner.Scan(); line++ {
		raw := scanner.Text()
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := len(raw) - len(strings.TrimLeft(raw, " "))

		if indent == 0 {
			header := strings.TrimSpace(stripComment(trimmed))
			if strings.HasSuffix(header, ":") {
				section = strings.TrimSuffix(header, ":")
			}
			continue
		}

		if strings.HasPrefix(trimmed, "- ") || trimmed == "-" {
			item := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(trimmed), "-"))
			val := unquote(strings.TrimSpace(stripComment(item)))
			if section == "watch_paths" {
				cfg.WatchPaths = append(cfg.WatchPaths, val)
			}
			continue
		}

		parts := strings.SplitN(trimmed, ":", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		val := unquote(strings.TrimSpace(stripComment(strings.TrimSpace(parts[1]))))
		if err := applyKV(cfg, section, key, val); err != nil {
			return fmt.Errorf("line %d: %w", line, err)
		}
	}
	return scanner.Err()
}

// applyKV sets a single config field based on the current section and key.
// A recognized numeric threshold with an unparseable value is an error rather
// than a silent fallback: quietly restoring the default would pause later (or
// not at all) than the limit the user configured.
func applyKV(cfg *Config, section, key, val string) error {
	switch section {
	case "thresholds":
		switch key {
		case "wall_clock_sec":
			n, err := parseInt64(val)
			if err != nil {
				return fmt.Errorf("thresholds.wall_clock_sec: %w", err)
			}
			cfg.Thresholds.WallClockSec = n
		case "mutations":
			n, err := parseInt(val)
			if err != nil {
				return fmt.Errorf("thresholds.mutations: %w", err)
			}
			cfg.Thresholds.Mutations = n
		case "tokens":
			n, err := parseInt64(val)
			if err != nil {
				return fmt.Errorf("thresholds.tokens: %w", err)
			}
			cfg.Thresholds.Tokens = n
		}
	case "agent":
		switch key {
		case "pid_file":
			cfg.Agent.PidFile = val
		case "log_path":
			cfg.Agent.LogPath = val
		case "name_pattern":
			cfg.Agent.NamePattern = val
		}
	}
	return nil
}

// stripComment removes an unquoted trailing YAML comment. A '#' starts a
// comment only at the beginning of the text or after whitespace; quoted
// values must start their quote at the beginning of the value, so a '#' or an
// apostrophe inside an unquoted value is left alone.
func stripComment(s string) string {
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			if i == 0 {
				quote = c
			}
		case '#':
			if i == 0 || s[i-1] == ' ' || s[i-1] == '\t' {
				return strings.TrimRight(s[:i], " \t")
			}
		}
	}
	return s
}

func unquote(s string) string {
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') ||
			(s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

func parseInt64(s string) (int64, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid integer %q: %w", s, err)
	}
	return n, nil
}

func parseInt(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("invalid integer %q: %w", s, err)
	}
	return n, nil
}
