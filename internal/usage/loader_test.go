package usage

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func TestStoreAggregationParentAndSubagents(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "statev2.sqlite")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()

	schema := `
CREATE TABLE projection_projects (
  project_id TEXT PRIMARY KEY,
  title TEXT NOT NULL,
  workspace_root TEXT NOT NULL
);
CREATE TABLE orchestration_v2_projection_threads (
  thread_id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL,
  title TEXT NOT NULL,
  default_provider TEXT NOT NULL,
  provider_instance_id TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  deleted_at TEXT,
  payload_json TEXT
);
CREATE TABLE orchestration_v2_projection_provider_sessions (
  provider_session_id TEXT PRIMARY KEY,
  thread_id TEXT,
  provider TEXT NOT NULL,
  model TEXT,
  updated_at TEXT NOT NULL
);
CREATE TABLE orchestration_v2_projection_provider_threads (
  provider_thread_id TEXT PRIMARY KEY,
  thread_id TEXT,
  provider TEXT NOT NULL,
  payload_json TEXT NOT NULL
);
CREATE TABLE orchestration_v2_projection_subagents (
  subagent_id TEXT PRIMARY KEY,
  thread_id TEXT NOT NULL,
  child_thread_id TEXT,
  provider TEXT NOT NULL,
  provider_instance_id TEXT,
  provider_thread_id TEXT,
  status TEXT NOT NULL,
  started_at TEXT,
  completed_at TEXT,
  updated_at TEXT NOT NULL
);
`
	if _, err := db.Exec(schema); err != nil {
		t.Fatalf("create schema: %v", err)
	}

	_, err = db.Exec(`
INSERT INTO projection_projects VALUES ('p1', 'selfWork', 'E:\selfWork');
INSERT INTO orchestration_v2_projection_threads VALUES
  ('parent-1', 'p1', '重构监控面板', 'magpie-codex', 'magpie-codex', '2026-12-14T10:00:00Z', '2026-12-14T12:00:00Z', NULL, '{"title":"重构监控面板"}'),
  ('child-1',  'p1', '子任务-前端样式', 'antigravity',  'antigravity',  '2026-12-14T10:05:00Z', '2026-12-14T10:30:00Z', NULL, '{"title":"子任务-前端样式"}');
INSERT INTO orchestration_v2_projection_provider_threads VALUES
  ('pt-parent', 'parent-1', 'magpie-codex', '{"nativeThreadRef":{"driver":"codex","nativeId":"sess-codex-1"}}'),
  ('pt-child',  'child-1',  'antigravity',  '{"nativeThreadRef":{"driver":"antigravity","nativeId":"conv-agy-1"}}');
INSERT INTO orchestration_v2_projection_subagents VALUES
  ('sub-1', 'parent-1', 'child-1', 'antigravity', 'antigravity', 'pt-child', 'completed', '2026-12-14T10:05:00Z', '2026-12-14T10:30:00Z', '2026-12-14T10:30:00Z');
`)
	if err != nil {
		t.Fatalf("insert data: %v", err)
	}
	db.Close()

	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.Local)
	ts1 := now.Add(-2 * time.Hour).UnixMilli()
	ts2 := now.Add(-1 * time.Hour).UnixMilli()

	scanJSON := `{
  "version": 18,
  "files": {
    "C:\\Users\\Administrator\\.codex\\sessions\\rollout-2026-12-15-sess-codex-1.jsonl": {
      "p": "codex",
      "cs": {"model": "ccs-workbuddy/deepseek-v4.1-flash", "sessionId": "sess-codex-1"},
      "r": [
        [` + int64Str(ts1) + `, 0, 0, 1000, 9000, 0, 500, 200, null, null, 0, null]
      ]
    },
    "C:\\Users\\Administrator\\.codex\\sessions\\rollout-2026-12-15-unlinked-99.jsonl": {
      "p": "codex",
      "cs": {"model": "codex/gpt-6.2-sol", "sessionId": "unlinked-99"},
      "r": [
        [` + int64Str(ts1) + `, 0, 0, 300, 700, 0, 100, 50, null, null, 0, null]
      ]
    }
  }
}`
	if err := os.WriteFile(filepath.Join(dir, "usage-scan-cache-v18.json"), []byte(scanJSON), 0o644); err != nil {
		t.Fatalf("write scan cache: %v", err)
	}

	agyJSON := `{
  "version": 1,
  "strings": ["unused", "gemini-4-hydrogen"],
  "databases": {
    "C:\\Users\\Administrator\\.t3\\userdata\\providers\\antigravity\\hash\\antigravity-acp\\conversations\\conv-agy-1.db": {
      "m": [[1525, 1]],
      "c": [
        [` + int64Str(ts2) + `, 9, 121, 2000, 18000, 0, 600, 150, "antigravity:1:x", 1525, 4, 2, ["antigravity:11:req-1"]]
      ]
    }
  }
}`
	if err := os.WriteFile(filepath.Join(dir, "usage-antigravity-cache-v1.json"), []byte(agyJSON), 0o644); err != nil {
		t.Fatalf("write agy cache: %v", err)
	}

	store := NewStore(dir)
	dash, err := store.Query(FilterParams{Range: "24h", IncludeUnlinked: false}, now)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(dash.Threads) != 1 {
		t.Fatalf("expected 1 root thread, got %d", len(dash.Threads))
	}
	th := dash.Threads[0]
	if th.SelfStats.Total != 10500 || th.SelfStats.UncachedInput != 1000 || th.SelfStats.CachedInput != 9000 || th.SelfStats.Output != 500 {
		t.Fatalf("unexpected self stats: %+v", th.SelfStats)
	}
	if len(th.Subagents) != 1 {
		t.Fatalf("expected 1 subagent, got %d", len(th.Subagents))
	}
	sub := th.Subagents[0]
	if sub.Stats.Total != 20600 || sub.Models[0] != "gemini-4-hydrogen" {
		t.Fatalf("unexpected subagent: %+v", sub)
	}
	if th.TotalStats.Total != 31100 {
		t.Fatalf("expected combined total 31100, got %d", th.TotalStats.Total)
	}
	if len(dash.Models) != 2 {
		t.Fatalf("expected 2 models, got %d", len(dash.Models))
	}

	// IncludeUnlinked should pick up unlinked-99
	dashAll, err := store.Query(FilterParams{Range: "24h", IncludeUnlinked: true}, now)
	if err != nil {
		t.Fatalf("query with unlinked: %v", err)
	}
	if dashAll.UnlinkedCount != 1 || dashAll.Summary.Total != 32200 {
		t.Fatalf("unexpected unlinked summary: count=%d total=%d", dashAll.UnlinkedCount, dashAll.Summary.Total)
	}
}

func int64Str(v int64) string {
	return time.UnixMilli(0).Add(time.Duration(v) * time.Millisecond).Format("")[:0] + itoa(v)
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	var buf [32]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}
