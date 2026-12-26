package usage

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestResolveSessionTarget(t *testing.T) {
	store := &Store{
		snap: &snapshot{
			threads: map[string]*rawThread{
				"thread-abc": {
					ThreadID:      "thread-abc",
					Title:         "重构托盘设置",
					WorkspaceRoot: `E:\selfWork\t3-usage-tray`,
					Provider:      "codex",
					NativeIDs:     []string{"nat-1"},
				},
				"orca:76012203-7056-4855-a3c6-23f8ed754bc3": {
					ThreadID:      "orca:76012203-7056-4855-a3c6-23f8ed754bc3",
					Title:         "华仔个人助手",
					WorkspaceRoot: `E:\selfWork`,
					Provider:      "antigravity",
					IsOrca:        true,
				},
			},
		},
	}

	gotT3 := store.ResolveSessionTarget("thread-abc")
	if gotT3.Kind != "t3" || !gotT3.CanOpen || gotT3.RawID != "thread-abc" {
		t.Fatalf("unexpected t3 target: %+v", gotT3)
	}

	gotOrca := store.ResolveSessionTarget("orca:76012203-7056-4855-a3c6-23f8ed754bc3")
	if gotOrca.Kind != "orca" || !gotOrca.CanOpen || gotOrca.RawID != "76012203-7056-4855-a3c6-23f8ed754bc3" {
		t.Fatalf("unexpected orca target: %+v", gotOrca)
	}

	gotWeb := store.ResolveSessionTarget("gemini-web-mcp:5db81649d6e5e647")
	if gotWeb.Kind != "gemini-web" || !gotWeb.CanOpen || gotWeb.OpenURL != "https://gemini.google.com/app/5db81649d6e5e647" {
		t.Fatalf("unexpected gemini-web target: %+v", gotWeb)
	}

	gotWebUnscoped := store.ResolveSessionTarget("gemini-web-mcp:gemini-web-unscoped")
	if gotWebUnscoped.OpenURL != "https://gemini.google.com/app" {
		t.Fatalf("unexpected unscoped url: %+v", gotWebUnscoped)
	}

	gotUnlinked := store.ResolveSessionTarget("unlinked:019c1234")
	if gotUnlinked.Kind != "native" || gotUnlinked.CanOpen || len(gotUnlinked.NativeIDs) != 1 || gotUnlinked.NativeIDs[0] != "019c1234" {
		t.Fatalf("unexpected unlinked target: %+v", gotUnlinked)
	}
}

func TestOpenSessionRouting(t *testing.T) {
	origT3Res, origT3Run := resolveLocalT3LauncherFn, runLocalT3CLIFn
	origOrcaRes, origOrcaRun := resolveLocalOrcaLauncherFn, runLocalOrcaCLIFn
	origOpenURL := openExternalURLFn
	t.Cleanup(func() {
		resolveLocalT3LauncherFn, runLocalT3CLIFn = origT3Res, origT3Run
		resolveLocalOrcaLauncherFn, runLocalOrcaCLIFn = origOrcaRes, origOrcaRun
		openExternalURLFn = origOpenURL
	})

	store := &Store{}

	// 1. Gemini Web opens URL directly.
	var openedURL string
	openExternalURLFn = func(u string) error {
		openedURL = u
		return nil
	}
	if _, err := store.OpenSession(context.Background(), "gemini-web-mcp:5db81649d6e5e647"); err != nil {
		t.Fatalf("OpenSession(gemini-web) failed: %v", err)
	}
	if openedURL != "https://gemini.google.com/app/5db81649d6e5e647" {
		t.Fatalf("unexpected openedURL: %q", openedURL)
	}

	// 2. T3 Code queries `thread show --json --messages 0 <id>` and opens thread.link.
	var t3Args []string
	openedURL = ""
	resolveLocalT3LauncherFn = func() (localT3Launcher, error) {
		return localT3Launcher{exePath: "T3 Code.exe", prefixArgs: []string{"bin.mjs"}, electronMode: true}, nil
	}
	runLocalT3CLIFn = func(_ context.Context, _ localT3Launcher, args []string) (string, string, error) {
		t3Args = append([]string(nil), args...)
		return `{"thread":{"threadId":"thread-999","link":"https://app.t3.codes/threads/env-1/thread-999"}}`, "", nil
	}
	if _, err := store.OpenSession(context.Background(), "thread-999"); err != nil {
		t.Fatalf("OpenSession(t3) failed: %v", err)
	}
	wantT3 := []string{"bin.mjs", "thread", "show", "--json", "--messages", "0", "thread-999"}
	if !reflect.DeepEqual(t3Args, wantT3) {
		t.Fatalf("t3 args = %v, want %v", t3Args, wantT3)
	}
	if openedURL != "https://app.t3.codes/threads/env-1/thread-999" {
		t.Fatalf("expected T3 link to open, got %q", openedURL)
	}

	// 2b. T3 Code falls back to `t3 app <workspace>` when link is absent.
	var t3Calls [][]string
	runLocalT3CLIFn = func(_ context.Context, _ localT3Launcher, args []string) (string, string, error) {
		t3Calls = append(t3Calls, append([]string(nil), args...))
		return `{"thread":{"threadId":"thread-nolink"}}`, "", nil
	}
	store.snap = &snapshot{
		threads: map[string]*rawThread{
			"thread-nolink": {ThreadID: "thread-nolink", WorkspaceRoot: `E:\selfWork`},
		},
	}
	if _, err := store.OpenSession(context.Background(), "thread-nolink"); err != nil {
		t.Fatalf("OpenSession(t3 fallback) failed: %v", err)
	}
	if len(t3Calls) != 2 || !reflect.DeepEqual(t3Calls[1], []string{"bin.mjs", "app", `E:\selfWork`}) {
		t.Fatalf("unexpected t3 fallback calls: %v", t3Calls)
	}

	// 2c. Orca preview invokes `orca agent read <id> --limit <n> --json`.
	var orcaPreviewArgs []string
	resolveLocalOrcaLauncherFn = func() (localOrcaLauncher, error) {
		return localOrcaLauncher{exePath: "orca.exe"}, nil
	}
	runLocalOrcaCLIFn = func(_ context.Context, _ localOrcaLauncher, args []string) (string, string, error) {
		orcaPreviewArgs = append([]string(nil), args...)
		return `{"ok":true,"result":{"state":"done","agent":"antigravity","entries":[{"kind":"message","role":"user","text":"检查一下白名单"},{"kind":"message","role":"assistant","text":"已生效"}]}}`, "", nil
	}
	orcaPrev, err := store.PreviewSession(context.Background(), "orca:sess-preview-1", 12)
	if err != nil {
		t.Fatalf("PreviewSession(orca) failed: %v", err)
	}
	wantRead := []string{"agent", "read", "sess-preview-1", "--limit", "12", "--json"}
	if !reflect.DeepEqual(orcaPreviewArgs, wantRead) {
		t.Fatalf("orca preview args = %v, want %v", orcaPreviewArgs, wantRead)
	}
	if len(orcaPrev.Items) != 2 || orcaPrev.Status != "done" {
		t.Fatalf("unexpected orca preview: status=%q items=%+v", orcaPrev.Status, orcaPrev.Items)
	}

	// 3. Orca Bot chat resolves Bot name and runs `bot chats open <id> --bot <name> --focus --json`.
	var orcaCalls [][]string
	resolveLocalOrcaLauncherFn = func() (localOrcaLauncher, error) {
		return localOrcaLauncher{exePath: "orca.exe"}, nil
	}
	runLocalOrcaCLIFn = func(_ context.Context, _ localOrcaLauncher, args []string) (string, string, error) {
		orcaCalls = append(orcaCalls, append([]string(nil), args...))
		if len(args) >= 2 && args[0] == "agent" && args[1] == "show" {
			return `{"ok":true,"result":{"places":[{"workspace":"华仔个人助手","worktreeId":"folder:123"}]}}`, "", nil
		}
		if len(args) >= 2 && args[0] == "bot" && args[1] == "list" {
			return `{"ok":true,"result":{"bots":[{"name":"技术组长"},{"name":"华仔个人助手"}]}}`, "", nil
		}
		return `{"ok":true}`, "", nil
	}
	if _, err := store.OpenSession(context.Background(), "orca:sess-bot-1"); err != nil {
		t.Fatalf("OpenSession(orca bot) failed: %v", err)
	}
	if len(orcaCalls) != 3 {
		t.Fatalf("expected 3 orca calls, got %d: %v", len(orcaCalls), orcaCalls)
	}
	wantOpen := []string{"bot", "chats", "open", "sess-bot-1", "--bot", "华仔个人助手", "--focus", "--json"}
	if !reflect.DeepEqual(orcaCalls[2], wantOpen) {
		t.Fatalf("orca open args = %v, want %v", orcaCalls[2], wantOpen)
	}

	// 4. Unlinked session returns clear error.
	if _, err := store.OpenSession(context.Background(), "unlinked:abc"); err == nil {
		t.Fatalf("expected error for unlinked session")
	}
}

func TestPreviewSessionGeminiWebAndRollout(t *testing.T) {
	tmp := t.TempDir()

	// Gemini Web MCP JSONL preview
	jsonlPath := filepath.Join(tmp, "gemini-web-mcp-usage.jsonl")
	jsonlContent := strings.Join([]string{
		`{"tsMs":1766700000000,"sessionId":"chat-1","title":"托盘改造","toolName":"read_file","reqBytes":120,"respBytes":2400,"inputEst":40,"outputEst":800}`,
		`{"tsMs":1766700060000,"sessionId":"chat-1","title":"托盘改造","toolName":"edit_file","reqBytes":500,"respBytes":100,"inputEst":160,"outputEst":32}`,
		`{"tsMs":1766700120000,"sessionId":"chat-1","title":"托盘改造","toolName":"read_file","reqBytes":90,"respBytes":1800,"inputEst":30,"outputEst":600}`,
		`{"tsMs":1766700180000,"sessionId":"other-chat","title":"别的会话","toolName":"list_roots","reqBytes":20,"respBytes":300,"inputEst":6,"outputEst":100}`,
	}, "\n")
	if err := os.WriteFile(jsonlPath, []byte(jsonlContent), 0o644); err != nil {
		t.Fatal(err)
	}

	// Codex rollout fallback preview
	codexDir := filepath.Join(tmp, "codex_sessions")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rolloutFile := filepath.Join(codexDir, "rollout-2026-12-26T10-00-00-019c9999-aaaa-bbbb-cccc-111122223333.jsonl")
	rolloutLines := strings.Join([]string{
		`{"timestamp":"2026-12-26T10:00:01Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"帮我排查一下托盘刷新问题"}]}}`,
		`{"timestamp":"2026-12-26T10:00:03Z","type":"response_item","payload":{"type":"function_call","name":"exec_command"}}`,
		`{"timestamp":"2026-12-26T10:00:05Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"已定位到 WM_DPICHANGED 未触发 WebView2 Bounds 同步。"}]}}`,
	}, "\n")
	if err := os.WriteFile(rolloutFile, []byte(rolloutLines), 0o644); err != nil {
		t.Fatal(err)
	}

	store := &Store{
		geminiWebMCPFile: jsonlPath,
		codexSessions:    codexDir,
	}

	webPrev, err := store.PreviewSession(context.Background(), "gemini-web-mcp:chat-1", 10)
	if err != nil {
		t.Fatalf("PreviewSession(gemini-web) failed: %v", err)
	}
	if webPrev.Title != "托盘改造" || len(webPrev.Items) != 3 {
		t.Fatalf("unexpected web preview: title=%q items=%d", webPrev.Title, len(webPrev.Items))
	}
	if len(webPrev.TopTools) < 2 || webPrev.TopTools[0].Name != "read_file" || webPrev.TopTools[0].Count != 2 {
		t.Fatalf("unexpected top tools: %+v", webPrev.TopTools)
	}

	rollPrev, err := store.PreviewSession(context.Background(), "unlinked:019c9999-aaaa-bbbb-cccc-111122223333", 10)
	if err != nil {
		t.Fatalf("PreviewSession(unlinked rollout) failed: %v", err)
	}
	if len(rollPrev.Items) != 2 || rollPrev.Items[0].Role != "user" || rollPrev.Items[1].Role != "assistant" {
		t.Fatalf("unexpected rollout preview items: %+v", rollPrev.Items)
	}
	if len(rollPrev.TopTools) != 1 || rollPrev.TopTools[0].Name != "exec_command" {
		t.Fatalf("unexpected rollout top tools: %+v", rollPrev.TopTools)
	}
}
