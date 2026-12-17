package usage

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestAntigravityDuplicatesMergeByMax(t *testing.T) {
	dir := t.TempDir()
	ts := int64(1794894384373)
	doc := fmt.Sprintf(`{
  "version": 1,
  "strings": ["gemini-4-hydrogen", "conv-a"],
  "databases": {
    "C:\\agy\\conversations\\conv-a.db": {
      "m": [[1525, 0]],
      "c": [
        [%d, 0, 1, 14955, 0, 0, 266, 212, "antigravity:11:req-1", 1525, 4, 2, ["antigravity:11:req-1", "antigravity:7:bot-1"]],
        [%d, 0, 1, 14955, 0, 0, 266, 212, "antigravity:11:req-1", 1525, 4, 1, ["antigravity:11:req-1", "antigravity:7:bot-1"]],
        [%d, 0, 1, 14955, 0, 0, 266, 212, "antigravity:11:req-1", 1525, 4, 1, ["antigravity:11:req-1"]],
        [%d, 0, 1, 1200, 400, 0, 50, 10, "antigravity:11:req-2", 1525, 4, 2, ["antigravity:11:req-2"]]
      ]
    }
  }
}`, ts, ts+1, ts+1, ts+2)
	path := filepath.Join(dir, "usage-antigravity-cache-v1.json")
	if err := os.WriteFile(path, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}

	snap := &snapshot{
		nativeLabel:    make(map[string]string),
		eventsByNative: make(map[string][]reqEvent),
	}
	if err := loadAntigravityCache(path, snap); err != nil {
		t.Fatalf("load: %v", err)
	}

	events := snap.eventsByNative["conv-a"]
	if len(events) != 2 {
		t.Fatalf("expected 2 deduped events, got %d: %+v", len(events), events)
	}
	first := events[0]
	if first.UncachedInput != 14955 || first.Output != 266 || first.CachedInput != 0 {
		t.Fatalf("duplicates should collapse to one record, got %+v", first)
	}
	if first.TimestampMs != ts {
		t.Fatalf("expected earliest timestamp for equal quality, got %d", first.TimestampMs)
	}
	if events[1].UncachedInput != 1200 || events[1].CachedInput != 400 {
		t.Fatalf("second request should stay intact, got %+v", events[1])
	}
}

func TestAntigravityRowsWithoutKeysStayDistinct(t *testing.T) {
	dir := t.TempDir()
	ts := int64(1794894384373)
	doc := fmt.Sprintf(`{
  "version": 1,
  "strings": ["gemini-4-neon"],
  "databases": {
    "C:\\agy\\conversations\\conv-b.db": {
      "m": [[1532, 0]],
      "c": [
        [%d, 0, 0, 100, 0, 0, 10, 0, null, 1532, 4, 2, []],
        [%d, 0, 0, 200, 0, 0, 20, 0, null, 1532, 4, 2, []]
      ]
    }
  }
}`, ts, ts+1)
	path := filepath.Join(dir, "usage-antigravity-cache-v1.json")
	if err := os.WriteFile(path, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}

	snap := &snapshot{
		nativeLabel:    make(map[string]string),
		eventsByNative: make(map[string][]reqEvent),
	}
	if err := loadAntigravityCache(path, snap); err != nil {
		t.Fatalf("load: %v", err)
	}
	if got := len(snap.eventsByNative["conv-b"]); got != 2 {
		t.Fatalf("rows without shared keys must not be merged, got %d", got)
	}
}
