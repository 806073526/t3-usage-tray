package usage

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func openTestDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	return db
}

func execAll(t *testing.T, db *sql.DB, stmts string) {
	t.Helper()
	if _, err := db.Exec(stmts); err != nil {
		t.Fatalf("exec schema/data: %v", err)
	}
}

func writeFileT(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

const sideChatTestSchema = `
CREATE TABLE projection_projects (project_id TEXT PRIMARY KEY, title TEXT NOT NULL, workspace_root TEXT NOT NULL);
CREATE TABLE orchestration_v2_projection_threads (
  thread_id TEXT PRIMARY KEY, project_id TEXT NOT NULL, title TEXT NOT NULL,
  default_provider TEXT NOT NULL, provider_instance_id TEXT,
  created_at TEXT NOT NULL, updated_at TEXT NOT NULL, deleted_at TEXT, payload_json TEXT
);
CREATE TABLE orchestration_v2_projection_provider_sessions (
  provider_session_id TEXT PRIMARY KEY, thread_id TEXT, provider TEXT NOT NULL, model TEXT, updated_at TEXT NOT NULL
);
CREATE TABLE orchestration_v2_projection_provider_threads (
  provider_thread_id TEXT PRIMARY KEY, thread_id TEXT, provider TEXT NOT NULL, payload_json TEXT NOT NULL
);
CREATE TABLE orchestration_v2_projection_subagents (
  subagent_id TEXT PRIMARY KEY, thread_id TEXT NOT NULL, child_thread_id TEXT,
  provider TEXT NOT NULL, provider_instance_id TEXT, provider_thread_id TEXT,
  status TEXT NOT NULL, started_at TEXT, completed_at TEXT, updated_at TEXT NOT NULL
);
`

func sideChatScanJSON(ts int64) string {
	return `{"files":{
		"C:\\a\\rollout-2026-12-14-11111111-1111-1111-1111-111111111111.jsonl":{"p":"codex","cs":{"model":"parent-model","sessionId":"parent-1"},"r":[[` + itoa(ts) + `,0,0,100,900,0,10,5,null,null,0,null]]},
		"C:\\a\\rollout-2026-12-14-22222222-2222-2222-2222-222222222222.jsonl":{"p":"codex","cs":{"model":"side-model","sessionId":"side-codex"},"r":[[` + itoa(ts) + `,0,0,200,800,0,20,5,null,null,0,null]]},
		"C:\\a\\rollout-2026-12-14-33333333-3333-3333-3333-333333333333.jsonl":{"p":"codex","cs":{"model":"nested-model","sessionId":"side-nested-sub"},"r":[[` + itoa(ts) + `,0,0,400,600,0,40,5,null,null,0,null]]},
		"C:\\a\\rollout-2026-12-14-44444444-4444-4444-4444-444444444444.jsonl":{"p":"codex","cs":{"model":"task-model","sessionId":"sub-native"},"r":[[` + itoa(ts) + `,0,0,500,500,0,50,5,null,null,0,null]]}
	}}`
}

func sideChatAgyJSON(ts int64) string {
	return `{"version":1,"strings":["gemini-4-hydrogen","side-agy"],"databases":{
	"C:\\agy\\conversations\\side-agy.db":{"m":[[1525,0]],"c":[
		[` + itoa(ts) + `,0,1,300,700,0,30,5,"antigravity:11:req-side-agy",1525,4,2,["antigravity:11:req-side-agy"]]
	]}}}`
}

func TestSideChatsMergeIntoParent(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "statev2.sqlite")
	db := openTestDB(t, dbPath)
	execAll(t, db, sideChatTestSchema)
	execAll(t, db, `
INSERT INTO projection_projects VALUES ('p1', 'selfWork', 'E:\selfWork');
INSERT INTO orchestration_v2_projection_threads VALUES
  ('parent-1', 'p1', '主会话', 'magpie-codex', 'magpie-codex', '2026-12-14T10:00:00Z', '2026-12-14T12:00:00Z', NULL, '{}'),
  ('side-1',   'p1', '侧聊一', 'magpie-codex', 'magpie-codex', '2026-12-14T10:10:00Z', '2026-12-14T10:20:00Z', NULL, '{"lineage":{"sideChat":true,"relationshipToParent":"fork","parentThreadId":"parent-1","rootThreadId":"parent-1"}}'),
  ('side-2',   'p1', '侧聊二', 'antigravity',  'antigravity',  '2026-12-14T10:30:00Z', '2026-12-14T10:40:00Z', NULL, '{"lineage":{"sideChat":true,"relationshipToParent":"fork","parentThreadId":"parent-1","rootThreadId":"parent-1"}}'),
  ('side-sub', 'p1', '侧聊派生的子任务', 'magpie-codex', 'magpie-codex', '2026-12-14T10:15:00Z', '2026-12-14T10:18:00Z', NULL, '{}'),
  ('sub-1',    'p1', '普通子任务', 'magpie-codex', 'magpie-codex', '2026-12-14T10:05:00Z', '2026-12-14T10:09:00Z', NULL, '{}');
INSERT INTO orchestration_v2_projection_provider_threads VALUES
  ('pt-parent', 'parent-1', 'codex', '{"nativeThreadRef":{"driver":"codex","nativeId":"parent-1"}}'),
  ('pt-side-codex', 'side-1', 'codex', '{"nativeThreadRef":{"driver":"codex","nativeId":"side-codex"}}'),
  ('pt-side-agy', 'side-2', 'antigravity', '{"nativeThreadRef":{"driver":"antigravity","nativeId":"side-agy"}}'),
  ('pt-side-sub', 'side-sub', 'codex', '{"nativeThreadRef":{"driver":"codex","nativeId":"side-nested-sub"}}'),
  ('pt-sub-1', 'sub-1', 'codex', '{"nativeThreadRef":{"driver":"codex","nativeId":"sub-native"}}');
INSERT INTO orchestration_v2_projection_subagents VALUES
  ('orch-sub-1', 'parent-1', 'sub-1', 'magpie-codex', 'magpie-codex', 'pt-sub-1', 'completed', '2026-12-14T10:05:00Z', '2026-12-14T10:09:00Z', '2026-12-14T10:09:00Z'),
  ('orch-side-sub', 'side-1', 'side-sub', 'magpie-codex', 'magpie-codex', 'pt-side-sub', 'completed', '2026-12-14T10:15:00Z', '2026-12-14T10:18:00Z', '2026-12-14T10:18:00Z');
`)
	db.Close()

	ts := time.Date(2026, 12, 14, 20, 0, 0, 0, time.Local).UnixMilli()
	writeFileT(t, filepath.Join(dir, "usage-scan-cache-v18.json"), sideChatScanJSON(ts))
	writeFileT(t, filepath.Join(dir, "usage-antigravity-cache-v1.json"), sideChatAgyJSON(ts))

	store := NewStore(dir)
	dash, err := store.Query(FilterParams{Range: "24h", IncludeUnlinked: true}, time.Date(2026, 12, 15, 10, 0, 0, 0, time.Local))
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(dash.Threads) != 1 {
		t.Fatalf("expected side chats folded into 1 root thread, got %d", len(dash.Threads))
	}
	th := dash.Threads[0]
	if th.ThreadID != "parent-1" {
		t.Fatalf("unexpected root %s", th.ThreadID)
	}
	// parent self 1010 + side-codex 1020 + side-agy 1030 + nested 1040 + sub 1050 = 5150
	if th.SelfStats.Total != 1010 {
		t.Fatalf("parent self total = %d, want 1010", th.SelfStats.Total)
	}
	if len(th.SideChats) != 2 {
		t.Fatalf("expected 2 side chats, got %d: %+v", len(th.SideChats), th.SideChats)
	}
	if th.SideChatsStats.Total != 1020+1030+1040 {
		t.Fatalf("side chats total = %d, want %d", th.SideChatsStats.Total, 1020+1030+1040)
	}
	if len(th.Subagents) != 1 || th.Subagents[0].Stats.Total != 1050 {
		t.Fatalf("expected only the direct subagent 1050, got %+v", th.Subagents)
	}
	if th.TotalStats.Total != 1010+1020+1030+1040+1050 {
		t.Fatalf("grand total = %d, want 5150", th.TotalStats.Total)
	}
	if dash.Summary.Total != 5150 {
		t.Fatalf("summary total = %d, want 5150", dash.Summary.Total)
	}
	if dash.LinkedCount != 1 || dash.SideChatCount != 2 || dash.SubagentCount != 1 || dash.UnlinkedCount != 0 {
		t.Fatalf("unexpected counts: linked=%d side=%d sub=%d unlinked=%d", dash.LinkedCount, dash.SideChatCount, dash.SubagentCount, dash.UnlinkedCount)
	}
	if len(dash.Models) != 5 {
		t.Fatalf("expected 5 models (parent, side-codex, gemini-4-hydrogen, nested, task), got %d: %+v", len(dash.Models), dash.Models)
	}
}

func TestOrphanSideChatSurfacesAsTopLevel(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "statev2.sqlite")
	db := openTestDB(t, dbPath)
	execAll(t, db, sideChatTestSchema)
	execAll(t, db, `
INSERT INTO projection_projects VALUES ('p1', 'selfWork', 'E:\selfWork');
INSERT INTO orchestration_v2_projection_threads VALUES
  ('orphan-1', 'p1', '失去父会话的侧聊', 'magpie-codex', 'magpie-codex', '2026-12-14T10:10:00Z', '2026-12-14T10:20:00Z', NULL, '{"lineage":{"sideChat":true,"relationshipToParent":"fork","parentThreadId":"gone-parent","rootThreadId":"gone-parent"}}');
`)
	db.Close()

	ts := time.Date(2026, 12, 14, 20, 0, 0, 0, time.Local).UnixMilli()
	writeFileT(t, filepath.Join(dir, "usage-scan-cache-v18.json"),
		`{"files":{"C:\\a\\rollout-2026-12-14-11111111-1111-1111-1111-111111111111.jsonl":{"p":"codex","cs":{"model":"orphan-model","sessionId":"orphan-native"},"r":[[`+itoa(ts)+`,0,0,70,30,0,7,2,null,null,0,null]]}}}`)
	writeFileT(t, filepath.Join(dir, "usage-antigravity-cache-v1.json"), `{"version":1,"strings":[],"databases":{}}`)

	// point the orphan side chat at the native session above
	db2 := openTestDB(t, dbPath)
	execAll(t, db2, `INSERT INTO orchestration_v2_projection_provider_threads VALUES ('pt-orphan','orphan-1','codex','{"nativeThreadRef":{"nativeId":"orphan-native"}}');`)
	db2.Close()

	store := NewStore(dir)
	dash, err := store.Query(FilterParams{Range: "24h", IncludeUnlinked: true}, time.Date(2026, 12, 15, 10, 0, 0, 0, time.Local))
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(dash.Threads) != 1 {
		t.Fatalf("orphan side chat should surface as its own thread, got %d threads", len(dash.Threads))
	}
	th := dash.Threads[0]
	if !th.IsSideChat || th.ThreadID != "orphan-1" {
		t.Fatalf("expected orphan side chat thread, got %+v", th)
	}
	if th.TotalStats.Total != 107 {
		t.Fatalf("orphan usage lost: %d", th.TotalStats.Total)
	}
	if dash.UnlinkedCount != 1 || dash.Summary.Total != 107 {
		t.Fatalf("unexpected orphan dashboard counts: unlinked=%d total=%d", dash.UnlinkedCount, dash.Summary.Total)
	}
}

func TestSideChatRecursiveChainNoDoubleCount(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "statev2.sqlite")
	db := openTestDB(t, dbPath)
	execAll(t, db, sideChatTestSchema)
	execAll(t, db, `
INSERT INTO projection_projects VALUES ('p1', 'selfWork', 'E:\selfWork');
INSERT INTO orchestration_v2_projection_threads VALUES
  ('parent-1', 'p1', '主会话', 'magpie-codex', 'magpie-codex', '2026-12-14T10:00:00Z', '2026-12-14T12:00:00Z', NULL, '{}'),
  ('side-a',   'p1', '侧聊A', 'magpie-codex', 'magpie-codex', '2026-12-14T10:10:00Z', '2026-12-14T10:20:00Z', NULL, '{"lineage":{"sideChat":true,"parentThreadId":"parent-1","rootThreadId":"parent-1"}}'),
  ('side-b',   'p1', '侧聊B', 'magpie-codex', 'magpie-codex', '2026-12-14T10:30:00Z', '2026-12-14T10:40:00Z', NULL, '{"lineage":{"sideChat":true,"parentThreadId":"side-a","rootThreadId":"parent-1"}}');
INSERT INTO orchestration_v2_projection_provider_threads VALUES
  ('pt-parent', 'parent-1', 'codex', '{"nativeThreadRef":{"nativeId":"parent-1"}}'),
  ('pt-side-a', 'side-a', 'codex', '{"nativeThreadRef":{"nativeId":"side-a"}}'),
  ('pt-side-b', 'side-b', 'codex', '{"nativeThreadRef":{"nativeId":"side-b"}}');
`)
	db.Close()
	ts := time.Date(2026, 12, 14, 20, 0, 0, 0, time.Local).UnixMilli()
	writeFileT(t, filepath.Join(dir, "usage-scan-cache-v18.json"),
		`{"files":{
			"C:\\a\\rollout-2026-12-14-11111111-1111-1111-1111-111111111111.jsonl":{"p":"codex","cs":{"model":"m","sessionId":"parent-1"},"r":[[`+itoa(ts)+`,0,0,100,0,0,10,0,null,null,0,null]]},
			"C:\\a\\rollout-2026-12-14-22222222-2222-2222-2222-222222222222.jsonl":{"p":"codex","cs":{"model":"m","sessionId":"side-a"},"r":[[`+itoa(ts)+`,0,0,200,0,0,20,0,null,null,0,null]]},
			"C:\\a\\rollout-2026-12-14-33333333-3333-3333-3333-333333333333.jsonl":{"p":"codex","cs":{"model":"m","sessionId":"side-b"},"r":[[`+itoa(ts)+`,0,0,300,0,0,30,0,null,null,0,null]]}
		}}`)
	writeFileT(t, filepath.Join(dir, "usage-antigravity-cache-v1.json"), `{"version":1,"strings":[],"databases":{}}`)

	store := NewStore(dir)
	dash, err := store.Query(FilterParams{Range: "24h", IncludeUnlinked: true}, time.Date(2026, 12, 15, 10, 0, 0, 0, time.Local))
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(dash.Threads) != 1 {
		t.Fatalf("expected nested side chats folded into the root, got %d threads", len(dash.Threads))
	}
	th := dash.Threads[0]
	if th.TotalStats.Total != 110+220+330 {
		t.Fatalf("grand total = %d, want 660 (no double count)", th.TotalStats.Total)
	}
	if dash.Summary.Total != 660 {
		t.Fatalf("summary total = %d, want 660", dash.Summary.Total)
	}
}
