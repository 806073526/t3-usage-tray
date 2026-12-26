package usage

import (
	"database/sql"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// --- Protobuf test encoding helpers for Antigravity DB tests ---

func pbVarint(fieldNum int, v uint64) []byte {
	var out []byte
	out = binary.AppendUvarint(out, uint64((fieldNum<<3)|0))
	out = binary.AppendUvarint(out, v)
	return out
}

func pbBytes(fieldNum int, b []byte) []byte {
	var out []byte
	out = binary.AppendUvarint(out, uint64((fieldNum<<3)|2))
	out = binary.AppendUvarint(out, uint64(len(b)))
	out = append(out, b...)
	return out
}

func pbTimestamp(sec, nanos int64) []byte {
	var out []byte
	out = append(out, pbVarint(1, uint64(sec))...)
	out = append(out, pbVarint(2, uint64(nanos))...)
	return out
}

func pbAgyUsage(modelID, uncached, cached, output, reasoning int64, key11 string) []byte {
	var out []byte
	out = append(out, pbVarint(1, uint64(modelID))...)
	out = append(out, pbVarint(2, uint64(uncached))...)
	out = append(out, pbVarint(3, uint64(output))...)
	if cached > 0 {
		out = append(out, pbVarint(5, uint64(cached))...)
	}
	if reasoning > 0 {
		out = append(out, pbVarint(9, uint64(reasoning))...)
	}
	if key11 != "" {
		out = append(out, pbBytes(7, []byte(key11))...)
		out = append(out, pbBytes(11, []byte(key11))...)
		out = append(out, pbBytes(12, []byte(key11))...)
	}
	return out
}

func TestFullSessionScopeSearchPreservesTreeAndComparesWindow(t *testing.T) {
	dir := t.TempDir()
	db := openTestDB(t, filepath.Join(dir, "statev2.sqlite"))
	execAll(t, db, sideChatTestSchema)
	execAll(t, db, `
INSERT INTO projection_projects VALUES ('p1', 'evolWork', 'E:\evolWork');
INSERT INTO orchestration_v2_projection_threads VALUES
  ('parent-10871', 'p1', '常规巡检任务', 'codex', 'codex', '2026-12-10T10:00:00Z', '2026-12-15T12:00:00Z', NULL, '{}'),
  ('side-10871',   'p1', '侧聊补充排查', 'codex', 'codex', '2026-12-11T10:00:00Z', '2026-12-11T12:00:00Z', NULL, '{"lineage":{"sideChat":true,"parentThreadId":"parent-10871","rootThreadId":"parent-10871"}}'),
  ('sub-hit',      'p1', '定位 task:10871 报错', 'antigravity', 'antigravity', '2026-12-10T11:00:00Z', '2026-12-10T12:00:00Z', NULL, '{}'),
  ('sub-other',    'p1', '无关键词子代理', 'codex', 'codex', '2026-12-15T08:00:00Z', '2026-12-15T09:00:00Z', NULL, '{}');
INSERT INTO orchestration_v2_projection_provider_threads VALUES
  ('pt-p',   'parent-10871', 'codex',       '{"nativeThreadRef":{"nativeId":"nat-parent"}}'),
  ('pt-s',   'side-10871',   'codex',       '{"nativeThreadRef":{"nativeId":"nat-side"}}'),
  ('pt-sh',  'sub-hit',      'antigravity', '{"nativeThreadRef":{"nativeId":"nat-sub-hit"}}'),
  ('pt-so',  'sub-other',    'codex',       '{"nativeThreadRef":{"nativeId":"nat-sub-other"}}');
INSERT INTO orchestration_v2_projection_subagents VALUES
  ('sa-hit',   'parent-10871', 'sub-hit',   'antigravity', 'antigravity', 'pt-sh', 'completed', '2026-12-10T11:00:00Z', '2026-12-10T12:00:00Z', '2026-12-10T12:00:00Z'),
  ('sa-other', 'parent-10871', 'sub-other', 'codex',       'codex',       'pt-so', 'completed', '2026-12-15T08:00:00Z', '2026-12-15T09:00:00Z', '2026-12-15T09:00:00Z');
`)
	db.Close()

	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.Local)
	oldTs := now.Add(-5 * 24 * time.Hour).UnixMilli() // outside 24h window
	recentTs := now.Add(-2 * time.Hour).UnixMilli()   // inside 24h window

	// Parent (recent 1000 + old 500 = 1500), SideChat (old 300), SubOther (recent 400), SubHit (old 700, diff model)
	scanJSON := fmt.Sprintf(`{"files":{
		"C:\\x\\nat-parent.jsonl":{"p":"codex","cs":{"model":"gpt-6.2-sol","sessionId":"nat-parent"},"r":[
			[%d,0,0,500,0,0,0,0,null,null,0,null],
			[%d,0,0,1000,0,0,0,0,null,null,0,null]
		]},
		"C:\\x\\nat-side.jsonl":{"p":"codex","cs":{"model":"gpt-6.2-sol","sessionId":"nat-side"},"r":[
			[%d,0,0,300,0,0,0,0,null,null,0,null]
		]},
		"C:\\x\\nat-sub-other.jsonl":{"p":"codex","cs":{"model":"gpt-6.2-sol","sessionId":"nat-sub-other"},"r":[
			[%d,0,0,400,0,0,0,0,null,null,0,null]
		]}
	}}`, oldTs, recentTs, oldTs, recentTs)
	writeFileT(t, filepath.Join(dir, "usage-scan-cache-v22.json"), scanJSON)

	agyJSON := fmt.Sprintf(`{"version":1,"strings":["gemini-4-neon"],"databases":{
		"C:\\agy\\nat-sub-hit.db":{"m":[[1532,0]],"c":[
			[%d,0,1,700,0,0,0,0,"antigravity:11:r1",1532,4,2,["antigravity:11:r1"]]
		]}
	}}`, oldTs)
	writeFileT(t, filepath.Join(dir, "usage-antigravity-cache-v1.json"), agyJSON)

	store := NewStore(dir)

	// 1. Default FullSessionScope=true under 24h + single model filter + search "10871":
	//    Must locate the parent via sub-hit, keep ALL sidechats & subagents,
	//    report full-chain lifetime total (1500+300+400+700 = 2900), and show WindowStats = 1400.
	dashFull, err := store.Query(FilterParams{
		Range:           "24h",
		Model:           "gpt-6.2-sol",
		Query:           "10871",
		IncludeUnlinked: true,
	}, now)
	if err != nil {
		t.Fatalf("query full scope: %v", err)
	}
	if len(dashFull.Threads) != 1 {
		t.Fatalf("expected 1 matched parent thread, got %d", len(dashFull.Threads))
	}
	th := dashFull.Threads[0]
	if th.TotalStats.Total != 2900 {
		t.Fatalf("full scope total = %d, want 2900", th.TotalStats.Total)
	}
	if th.FullLifetimeStats == nil || th.FullLifetimeStats.Total != 2900 {
		t.Fatalf("expected FullLifetimeStats=2900, got %+v", th.FullLifetimeStats)
	}
	if th.WindowStats == nil || th.WindowStats.Total != 1400 {
		t.Fatalf("expected WindowStats=1400 (24h window), got %+v", th.WindowStats)
	}
	if len(th.SideChats) != 1 || len(th.Subagents) != 2 {
		t.Fatalf("expected full tree preserved (1 side, 2 subs), got side=%d sub=%d", len(th.SideChats), len(th.Subagents))
	}
	var hitMarked, nonHitKept bool
	for _, s := range th.Subagents {
		if s.ChildThreadID == "sub-hit" && s.SearchMatched {
			hitMarked = true
		}
		if s.ChildThreadID == "sub-other" && !s.SearchMatched {
			nonHitKept = true
		}
	}
	if !hitMarked || !nonHitKept {
		t.Fatalf("expected sub-hit marked SearchMatched and sub-other kept unmarked: %+v", th.Subagents)
	}

	// 2. FullSessionScope=false respects 24h + model filter (sub-hit is outside 24h so searching "10871" returns 0; searching "巡检" returns only in-window 1400).
	scopeOff := false
	dashScoped, err := store.Query(FilterParams{
		Range:            "24h",
		Model:            "gpt-6.2-sol",
		Query:            "巡检",
		FullSessionScope: &scopeOff,
		IncludeUnlinked:  true,
	}, now)
	if err != nil {
		t.Fatalf("query scoped: %v", err)
	}
	if len(dashScoped.Threads) != 1 || dashScoped.Threads[0].TotalStats.Total != 1400 {
		t.Fatalf("scoped total = %+v, want 1400", dashScoped.Threads)
	}
}

func TestAntigravityNativeScanIncrementalAndDedupeWithCache(t *testing.T) {
	dataDir := t.TempDir()
	agyRoot := t.TempDir()
	sessRoot := filepath.Join(agyRoot, "sess-hash-1")
	logDir := filepath.Join(sessRoot, "log")
	convDir := filepath.Join(sessRoot, "conversations")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(convDir, 0o755); err != nil {
		t.Fatal(err)
	}

	convID := "11112222-3333-4444-5555-666677778888"
	now := time.Date(2026, 12, 26, 20, 0, 0, 0, time.Local)
	t1 := now.Add(-1 * time.Hour)
	t2 := now.Add(-30 * time.Minute)

	// 1. Write acp-server-*.log with session title, cwd, and ResponseID
	logPath := filepath.Join(logDir, "acp-server-20261226_190000-1001.log")
	logLines := fmt.Sprintf(
		"I1226 %s.123000 1 server.go:1] Loading/Resuming session: %s, cwd: E:\\selfWork\n"+
			"I1226 %s.456000 1 updates.go:1] Sending session_info_update for session %s: title=\"原生日志标题测试\"\n"+
			"I1226 %s.789000 1 http_helpers.go:974] URL: https://daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse Trace: 0x1 ResponseID: resp-key-1\n",
		t1.Format("15:04:05"), convID,
		t1.Format("15:04:05"), convID,
		t1.Format("15:04:05"),
	)
	writeFileT(t, logPath, logLines)

	// 2. Write conversations/<convID>.db with TWO requests: resp-key-1 (also in cache) and resp-key-2 (new, not in cache!)
	dbPath := filepath.Join(convDir, convID+".db")
	db := openTestDB(t, dbPath)
	execAll(t, db, `
CREATE TABLE gen_metadata (idx INTEGER PRIMARY KEY, data BLOB);
CREATE TABLE steps (idx INTEGER PRIMARY KEY, step_type INTEGER, metadata BLOB);
`)
	// gen_metadata rows (f1 -> {f3: 1525, f4: usage, f19: "gemini-4-hydrogen"})
	var gm1Inner []byte
	gm1Inner = append(gm1Inner, pbVarint(3, 1525)...)
	gm1Inner = append(gm1Inner, pbBytes(4, pbAgyUsage(1525, 1000, 500, 200, 50, "resp-key-1"))...)
	gm1Inner = append(gm1Inner, pbBytes(19, []byte("gemini-4-hydrogen"))...)
	gm1 := pbBytes(1, gm1Inner)

	var gm2Inner []byte
	gm2Inner = append(gm2Inner, pbVarint(3, 1525)...)
	gm2Inner = append(gm2Inner, pbBytes(4, pbAgyUsage(1525, 300, 700, 100, 20, "resp-key-2"))...)
	gm2Inner = append(gm2Inner, pbBytes(19, []byte("gemini-4-hydrogen"))...)
	gm2 := pbBytes(1, gm2Inner)

	if _, err := db.Exec(`INSERT INTO gen_metadata VALUES (0, ?), (1, ?)`, gm1, gm2); err != nil {
		t.Fatal(err)
	}
	// step rows carrying exact timestamps
	var st1 []byte
	st1 = append(st1, pbBytes(7, pbTimestamp(t1.Unix(), 123_000_000))...)
	st1 = append(st1, pbBytes(9, pbAgyUsage(1525, 1000, 500, 200, 50, "resp-key-1"))...)
	st1 = append(st1, pbVarint(11, 1525)...)
	var st2 []byte
	st2 = append(st2, pbBytes(7, pbTimestamp(t2.Unix(), 456_000_000))...)
	st2 = append(st2, pbBytes(9, pbAgyUsage(1525, 300, 700, 100, 20, "resp-key-2"))...)
	st2 = append(st2, pbVarint(11, 1525)...)
	if _, err := db.Exec(`INSERT INTO steps VALUES (1, 15, ?), (2, 15, ?)`, st1, st2); err != nil {
		t.Fatal(err)
	}
	db.Close()

	// 3. Write overlapping usage-antigravity-cache-v1.json containing resp-key-1 ONLY
	cacheJSON := fmt.Sprintf(`{"version":1,"strings":["gemini-4-hydrogen"],"databases":{
		%q: {"m":[[1525,0]],"c":[
			[%d,0,1,1000,500,0,200,50,"antigravity:11:resp-key-1",1525,4,2,["antigravity:11:resp-key-1","antigravity:7:resp-key-1"]]
		]}
	}}`, dbPath, t1.UnixMilli())
	writeFileT(t, filepath.Join(dataDir, "usage-antigravity-cache-v1.json"), cacheJSON)

	store := NewStoreWithPaths(Paths{
		UserDataDir: dataDir,
		AgyRoots:    []string{agyRoot},
	})
	dash, err := store.Query(FilterParams{Range: "24h", IncludeUnlinked: true}, now)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	// Deduplicated sum: resp-key-1 (1000+500+200=1700, NOT doubled!) + resp-key-2 (300+700+100=1100) = 2800
	if dash.Summary.Total != 2800 || dash.Summary.Requests != 2 {
		t.Fatalf("expected deduplicated total=2800 across 2 requests, got total=%d reqs=%d", dash.Summary.Total, dash.Summary.Requests)
	}
	if dash.Health.AgyLogFiles != 1 || dash.Health.AgyDirectDBs != 1 {
		t.Fatalf("unexpected agy health: %+v", dash.Health)
	}

	// 4. Append new title update to acp-server log incrementally and verify tail scan picks it up
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fmt.Fprintf(f, "I1226 %s.111000 1 updates.go:1] Sending session_info_update for session %s: title=\"增量更新后的标题\"\n", t2.Format("15:04:05"), convID)
	f.Close()

	if err := store.Refresh(false); err != nil {
		t.Fatal(err)
	}
	dash2, err := store.Query(FilterParams{Range: "24h", IncludeUnlinked: true}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(dash2.Threads) != 1 || dash2.Threads[0].Title != "增量更新后的标题" {
		t.Fatalf("expected incremental log tail title update, got %+v", dash2.Threads)
	}
}

func TestOrcaReadOnlyAttributionAndWorkerTree(t *testing.T) {
	dataDir := t.TempDir()
	orcaDir := t.TempDir()
	codexSessDir := t.TempDir()

	profDir := filepath.Join(orcaDir, "profiles", "local-default")
	if err := os.MkdirAll(profDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. profile-state.db
	pdb := openTestDB(t, filepath.Join(profDir, "profile-state.db"))
	execAll(t, pdb, `CREATE TABLE profile_state_documents (domain TEXT PRIMARY KEY, payload TEXT);`)
	botsJSON := `[
		{"id":"b-lead","name":"技术组长","folder":"bot","folderWorkspaceId":"fw-lead","agent":"antigravity","chatSessionId":"orca-lead-home"},
		{"id":"b-be","name":"后端工程师","folder":"bot-4","folderWorkspaceId":"fw-be","agent":"codex","chatSessionId":"orca-be-home"},
		{"id":"b-self","name":"华仔个人助手","folder":"bot-7","folderWorkspaceId":"fw-self","agent":"antigravity","chatSessionId":"orca-self-home"}
	]`
	fwJSON := `[
		{"id":"fw-lead","name":"技术组长","folderPath":"C:\\Users\\Administrator\\.orca\\bots\\bot"},
		{"id":"fw-be","name":"后端工程师","folderPath":"C:\\Users\\Administrator\\.orca\\bots\\bot-4"},
		{"id":"fw-self","name":"华仔个人助手","folderPath":"C:\\Users\\Administrator\\.orca\\bots\\bot-7"}
	]`
	if _, err := pdb.Exec(`INSERT INTO profile_state_documents VALUES ('bots', ?), ('folderWorkspaces', ?)`, botsJSON, fwJSON); err != nil {
		t.Fatal(err)
	}
	pdb.Close()

	// 2. agent-session-domain.db (parent lead session, worker session, self assistant session)
	adb := openTestDB(t, filepath.Join(orcaDir, "agent-session-domain.db"))
	execAll(t, adb, `
CREATE TABLE agent_session_records (session_id TEXT PRIMARY KEY, record_json TEXT);
CREATE TABLE journal_items (session_id TEXT, codex_thread_id TEXT);
`)
	leadRec := `{"sessionId":"orca-lead-task","provider":"antigravity","conversationName":"task:10896 方案评审","location":{"workspaceId":"folder:fw-lead"},"providerHandleChain":[{"handle":{"nativeId":"agy-lead-1"}}]}`
	workerRec := `{"sessionId":"orca-worker-1","provider":"antigravity","conversationName":"task:10896 只读调研","location":{"workspaceId":"repo1::E:\\evolWork"},"providerHandleChain":[{"handle":{"nativeId":"agy-worker-1"}}]}`
	selfRec := `{"sessionId":"orca-self-home","provider":"antigravity","conversationName":"Home","location":{"workspaceId":"folder:fw-self"},"providerHandleChain":[{"handle":{"nativeId":"agy-self-1"}}]}`
	if _, err := adb.Exec(`INSERT INTO agent_session_records VALUES ('orca-lead-task', ?), ('orca-worker-1', ?), ('orca-self-home', ?)`, leadRec, workerRec, selfRec); err != nil {
		t.Fatal(err)
	}
	adb.Close()

	// 3. orchestration.db (links orca-lead-task -> orca-worker-1)
	odb := openTestDB(t, filepath.Join(orcaDir, "orchestration.db"))
	execAll(t, odb, `
CREATE TABLE tasks (id TEXT PRIMARY KEY, display_name TEXT, task_title TEXT, status TEXT, created_at TEXT, completed_at TEXT);
CREATE TABLE worker_dock_facts (dispatch_id TEXT PRIMARY KEY, source TEXT, state TEXT);
CREATE TABLE worker_terminal_resources (id TEXT PRIMARY KEY, origin_dispatch_id TEXT, pane_key TEXT);
CREATE TABLE message_dispatch_provenance (dispatch_id TEXT PRIMARY KEY, task_id TEXT);
CREATE TABLE bot_groups (id TEXT PRIMARY KEY, record TEXT);
CREATE TABLE bot_requests (message_id TEXT PRIMARY KEY, to_bot_id TEXT, send_key TEXT, taken_by TEXT, created_at TEXT);
INSERT INTO tasks VALUES ('task-10896', 'task:10896 只读调研', 'task:10896 只读调研', 'succeeded', '2026-12-26T06:00:00Z', '2026-12-26T06:30:00Z');
INSERT INTO worker_dock_facts VALUES ('ctx-1', 'orca-lead-task', 'succeeded');
INSERT INTO worker_terminal_resources VALUES ('wtr-1', 'ctx-1', 'structured-agent-session-orca-worker-1:abc');
INSERT INTO message_dispatch_provenance VALUES ('ctx-1', 'task-10896');
`)
	odb.Close()

	// 4. Antigravity cache for the 3 Orca Agy sessions + a Codex rollout in .orca/bots/bot-4 (fallback by cwd!)
	now := time.Date(2026, 12, 26, 18, 0, 0, 0, time.Local)
	ts := now.Add(-1 * time.Hour).UnixMilli()
	agyJSON := fmt.Sprintf(`{"version":1,"strings":["gemini-4-neon"],"databases":{
		"C:\\agy\\agy-lead-1.db":{"m":[[1532,0]],"c":[[%d,0,1,1000,0,0,100,0,"antigravity:11:a1",1532,4,2,["antigravity:11:a1"]]]},
		"C:\\agy\\agy-worker-1.db":{"m":[[1532,0]],"c":[[%d,0,1,2000,0,0,200,0,"antigravity:11:a2",1532,4,2,["antigravity:11:a2"]]]},
		"C:\\agy\\agy-self-1.db":{"m":[[1532,0]],"c":[[%d,0,1,500,0,0,50,0,"antigravity:11:a3",1532,4,2,["antigravity:11:a3"]]]}
	}}`, ts, ts, ts)
	writeFileT(t, filepath.Join(dataDir, "usage-antigravity-cache-v1.json"), agyJSON)

	codexBot4ID := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	writeLiveTestRollout(t, codexSessDir, codexBot4ID, []string{
		`{"type":"session_meta","payload":{"id":"` + codexBot4ID + `","model_provider":"codex","cwd":"C:\\Users\\Administrator\\.orca\\bots\\bot-4"}}`,
		liveRolloutLineReq(ts, rolloutTokenUsage{InputTokens: 400, OutputTokens: 40, TotalTokens: 440}, "gpt-6.2-sol"),
	})

	store := NewStoreWithPaths(Paths{
		UserDataDir:   dataDir,
		OrcaDataDir:   orcaDir,
		CodexSessions: codexSessDir,
	})
	// IncludeUnlinked=false: ALL Orca sessions + bot-4 cwd rollout must be attributed (not unlinked!)
	dash, err := store.Query(FilterParams{Range: "24h", IncludeUnlinked: false}, now)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if dash.UnlinkedCount != 0 || dash.LinkedCount != 3 || dash.SubagentCount != 1 {
		t.Fatalf("expected 3 linked roots (lead+worker merged, self, bot-4) and 1 subagent, got linked=%d sub=%d unlinked=%d", dash.LinkedCount, dash.SubagentCount, dash.UnlinkedCount)
	}
	byID := map[string]ThreadUsage{}
	for _, th := range dash.Threads {
		byID[th.ThreadID] = th
	}
	lead := byID["orca:orca-lead-task"]
	if lead.Title != "[技术组长] task:10896 方案评审" || lead.WorkspaceRoot != normalizeWorkspacePath("E:/evolWork") || lead.TotalStats.Total != 3300 || len(lead.Subagents) != 1 {
		t.Fatalf("unexpected lead thread: %+v", lead)
	}
	self := byID["orca:orca-self-home"]
	if self.Title != "[华仔个人助手] 主对话" || self.WorkspaceRoot != normalizeWorkspacePath("E:/selfWork") || self.TotalStats.Total != 550 {
		t.Fatalf("unexpected self thread: %+v", self)
	}
	bot4 := byID["orca-native:"+codexBot4ID]
	if bot4.WorkspaceRoot != normalizeWorkspacePath("E:/evolWork") || !bot4.IsOrca || bot4.TotalStats.Total != 440 {
		t.Fatalf("unexpected bot-4 fallback thread: %+v", bot4)
	}
	_ = sql.ErrNoRows
}

func TestGeminiWebMCPUsageReaderAndToggle(t *testing.T) {
	dataDir := t.TempDir()
	jsonlPath := filepath.Join(t.TempDir(), "gemini-web-mcp-usage.jsonl")
	now := time.Date(2026, 12, 26, 21, 0, 0, 0, time.Local)
	ts := now.Add(-15 * time.Minute).UnixMilli()

	content := fmt.Sprintf(
		"{\"tsMs\":%d,\"sessionId\":\"08894afcab724d23\",\"title\":\"任务 10871 网页协同\",\"toolName\":\"read_file\",\"reqBytes\":120,\"respBytes\":800,\"inputEst\":30,\"outputEst\":200}\n"+
			"not-valid-json\n"+
			"{\"tsMs\":%d,\"sessionId\":\"08894afcab724d23\",\"title\":\"\",\"toolName\":\"search_code\",\"reqBytes\":80,\"respBytes\":400,\"inputEst\":20,\"outputEst\":100}\n",
		ts, ts+1000,
	)
	writeFileT(t, jsonlPath, content)

	store := NewStoreWithPaths(Paths{
		UserDataDir:      dataDir,
		GeminiWebMCPFile: jsonlPath,
	})

	dash, err := store.Query(FilterParams{Range: "24h", IncludeUnlinked: false}, now)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(dash.Threads) != 1 {
		t.Fatalf("expected 1 gemini-web-mcp thread, got %d", len(dash.Threads))
	}
	th := dash.Threads[0]
	if th.Provider != GeminiWebMCPProvider || !th.IsEstimated || th.SourceLabel != "网页工具·估算" {
		t.Fatalf("unexpected provider/estimated flags: %+v", th)
	}
	if th.Title != "任务 10871 网页协同" || th.TotalStats.Total != 350 || th.TotalStats.UncachedInput != 50 || th.TotalStats.Output != 300 {
		t.Fatalf("unexpected aggregated gemini web stats: %+v", th)
	}
	if dash.Health.GeminiWebMCPEvents != 2 || !dash.Health.GeminiWebMCPExists {
		t.Fatalf("unexpected health: %+v", dash.Health)
	}

	// Toggle off
	off := false
	dashOff, err := store.Query(FilterParams{Range: "24h", IncludeGeminiWebMCP: &off}, now)
	if err != nil {
		t.Fatalf("query toggle off: %v", err)
	}
	if len(dashOff.Threads) != 0 || dashOff.Summary.Total != 0 {
		t.Fatalf("expected 0 threads when IncludeGeminiWebMCP=false, got %d", len(dashOff.Threads))
	}
}
