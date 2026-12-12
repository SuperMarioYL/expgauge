package export

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SuperMarioYL/expgauge/internal/metrics"
)

func TestWriteJSONL(t *testing.T) {
	snapshots := []metrics.Snapshot{
		{Timestamp: time.Now(), WallClockSec: 60, Mutations: 1, Tokens: 100},
		{Timestamp: time.Now(), WallClockSec: 120, Mutations: 3, Tokens: 300},
	}
	var buf bytes.Buffer
	if err := WriteJSONL(&buf, snapshots); err != nil {
		t.Fatalf("WriteJSONL: %v", err)
	}
	lines := bytes.Split(bytes.TrimSpace(buf.Bytes()), []byte("\n"))
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines, got %d", len(lines))
	}
	var first metrics.Snapshot
	if err := json.Unmarshal(lines[0], &first); err != nil {
		t.Fatalf("unmarshal line 0: %v", err)
	}
	if first.WallClockSec != 60 {
		t.Errorf("line 0 wall_clock_sec = %d, want 60", first.WallClockSec)
	}
	if first.Mutations != 1 {
		t.Errorf("line 0 mutations = %d, want 1", first.Mutations)
	}
}

func TestWriteJSONL_Empty(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteJSONL(&buf, nil); err != nil {
		t.Fatalf("WriteJSONL(nil): %v", err)
	}
	if buf.Len() != 0 {
		t.Errorf("empty input should produce empty output, got %d bytes", buf.Len())
	}
}

func TestWriteFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "timeline.jsonl")
	snapshots := []metrics.Snapshot{
		{Timestamp: time.Now(), WallClockSec: 30, Mutations: 2, Tokens: 50},
	}
	if err := WriteFile(path, snapshots); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read file: %v", err)
	}
	if len(data) == 0 {
		t.Error("file should not be empty")
	}
}

func TestAppendSnapshot(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "timeline.jsonl")
	snap1 := metrics.Snapshot{Timestamp: time.Now(), WallClockSec: 60, Mutations: 1, Tokens: 100}
	snap2 := metrics.Snapshot{Timestamp: time.Now(), WallClockSec: 120, Mutations: 3, Tokens: 300}

	if err := AppendSnapshot(path, snap1); err != nil {
		t.Fatalf("AppendSnapshot 1: %v", err)
	}
	if err := AppendSnapshot(path, snap2); err != nil {
		t.Fatalf("AppendSnapshot 2: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read file: %v", err)
	}
	lines := bytes.Split(bytes.TrimSpace(data), []byte("\n"))
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines, got %d", len(lines))
	}
}

func TestExportTimeline(t *testing.T) {
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "timeline.jsonl")
	snapshots := []metrics.Snapshot{
		{Timestamp: time.Now(), WallClockSec: 60, Mutations: 1, Tokens: 100},
		{Timestamp: time.Now(), WallClockSec: 120, Mutations: 3, Tokens: 300},
	}
	if err := WriteFile(srcPath, snapshots); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	var buf bytes.Buffer
	if err := ExportTimeline(srcPath, &buf); err != nil {
		t.Fatalf("ExportTimeline: %v", err)
	}
	lines := bytes.Split(bytes.TrimSpace(buf.Bytes()), []byte("\n"))
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines, got %d", len(lines))
	}
}

func TestExportTimeline_MissingFile(t *testing.T) {
	var buf bytes.Buffer
	err := ExportTimeline("/nonexistent/timeline.jsonl", &buf)
	if err == nil {
		t.Error("expected error for missing file")
	}
}

func TestExportTimelineToFile_RefusesToOverwriteSource(t *testing.T) {
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "timeline.jsonl")
	snapshots := []metrics.Snapshot{
		{Timestamp: time.Now(), WallClockSec: 60, Mutations: 1, Tokens: 100},
		{Timestamp: time.Now(), WallClockSec: 120, Mutations: 3, Tokens: 300},
	}
	if err := WriteFile(srcPath, snapshots); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	before, err := os.ReadFile(srcPath)
	if err != nil {
		t.Fatal(err)
	}

	err = ExportTimelineToFile(srcPath, srcPath)
	if err == nil {
		t.Fatal("export over the source timeline succeeded, want an error")
	}
	if !strings.Contains(err.Error(), "refusing to export over the timeline") {
		t.Errorf("error = %q, want it to name the collision", err)
	}
	after, err := os.ReadFile(srcPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Errorf("timeline changed after refused export:\nbefore %q\nafter  %q", before, after)
	}
}

func TestExportTimelineToFile_WritesByteIdenticalCopy(t *testing.T) {
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "timeline.jsonl")
	snapshots := []metrics.Snapshot{
		{Timestamp: time.Now(), WallClockSec: 60, Mutations: 1, Tokens: 100},
		{Timestamp: time.Now(), WallClockSec: 120, Mutations: 3, Tokens: 300},
	}
	if err := WriteFile(srcPath, snapshots); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	want, err := os.ReadFile(srcPath)
	if err != nil {
		t.Fatal(err)
	}
	dstPath := filepath.Join(t.TempDir(), "copy.jsonl")
	if err := os.WriteFile(dstPath, []byte("old contents\n"), 0644); err != nil {
		t.Fatal(err)
	}

	if err := ExportTimelineToFile(srcPath, dstPath); err != nil {
		t.Fatalf("ExportTimelineToFile: %v", err)
	}
	got, err := os.ReadFile(dstPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Errorf("copy = %q, want %q", got, want)
	}
	leftovers, err := filepath.Glob(filepath.Join(filepath.Dir(dstPath), ".copy.jsonl.tmp-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Errorf("temporary files left behind: %v", leftovers)
	}
}

func TestExportTimelineToFile_FailedCopyKeepsDestination(t *testing.T) {
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "timeline.jsonl")
	if err := os.WriteFile(srcPath, []byte("{\"wall_clock_sec\":60}\nnot-json\n"), 0644); err != nil {
		t.Fatal(err)
	}
	dstPath := filepath.Join(t.TempDir(), "copy.jsonl")
	if err := os.WriteFile(dstPath, []byte("keep me\n"), 0644); err != nil {
		t.Fatal(err)
	}

	if err := ExportTimelineToFile(srcPath, dstPath); err == nil {
		t.Fatal("export of a malformed timeline succeeded, want an error")
	}
	got, err := os.ReadFile(dstPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "keep me\n" {
		t.Errorf("destination = %q after failed export, want it untouched", got)
	}
	leftovers, err := filepath.Glob(filepath.Join(filepath.Dir(dstPath), ".copy.jsonl.tmp-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Errorf("temporary files left behind: %v", leftovers)
	}
}
