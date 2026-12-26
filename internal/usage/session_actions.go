package usage

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

const (
	sessionCLITimeout      = 12 * time.Second
	defaultPreviewLimit    = 20
	maxPreviewLimit        = 50
	maxPreviewItemRunes    = 700
	maxRolloutPreviewBytes = 4 * 1024 * 1024
)

// SessionTarget describes how a tracked thread/session maps to a local client or web URL.
type SessionTarget struct {
	ThreadID      string
	Kind          string // "t3", "orca", "gemini-web", "native"
	KindLabel     string
	RawID         string
	Title         string
	WorkspaceRoot string
	Provider      string
	NativeIDs     []string
	CanOpen       bool
	OpenLabel     string
	OpenURL       string
}

type ToolCount struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

type SessionPreviewItem struct {
	Role      string `json:"role"` // "user", "assistant", "tool", "system"
	Label     string `json:"label"`
	Timestamp string `json:"timestamp,omitempty"`
	Text      string `json:"text"`
	Meta      string `json:"meta,omitempty"`
}

type SessionPreview struct {
	ThreadID      string               `json:"threadId"`
	Title         string               `json:"title"`
	Kind          string               `json:"kind"`
	KindLabel     string               `json:"kindLabel"`
	WorkspaceRoot string               `json:"workspaceRoot,omitempty"`
	Provider      string               `json:"provider,omitempty"`
	Status        string               `json:"status,omitempty"`
	CanOpen       bool                 `json:"canOpen"`
	OpenLabel     string               `json:"openLabel,omitempty"`
	OpenURL       string               `json:"openUrl,omitempty"`
	SourceNote    string               `json:"sourceNote,omitempty"`
	TopTools      []ToolCount          `json:"topTools,omitempty"`
	Items         []SessionPreviewItem `json:"items"`
}

type localT3Launcher struct {
	exePath      string
	prefixArgs   []string
	t3Home       string
	electronMode bool
}

type localOrcaLauncher struct {
	exePath string
}

// Test hooks so unit tests can verify command routing and parsing without spawning GUI apps.
var (
	resolveLocalT3LauncherFn   = resolveLocalT3Launcher
	runLocalT3CLIFn            = runLocalT3CLI
	resolveLocalOrcaLauncherFn = resolveLocalOrcaLauncher
	runLocalOrcaCLIFn          = runLocalOrcaCLI
	openExternalURLFn          = openExternalURL
)

// classifyRawThread determines the source tag and pre-computed open/preview availability
// using only already-loaded snapshot state (no CLI spawning during list rendering).
func classifyRawThread(t *rawThread, snap *snapshot) (sourceKind, sourceLabel string, canOpen, canPreview bool, hint string) {
	if t == nil {
		return "other", "本地", false, false, "无会话记录"
	}
	hasRollout := false
	if snap != nil {
		for _, nid := range t.NativeIDs {
			if snap.rolloutFiles[nid] != "" {
				hasRollout = true
				break
			}
		}
	}
	tid := strings.TrimSpace(t.ThreadID)
	switch {
	case strings.HasPrefix(tid, "gemini-web-mcp:") || t.Provider == GeminiWebMCPProvider || t.IsEstimated:
		lbl := t.SourceLabel
		if lbl == "" {
			lbl = "网页工具·估算"
		}
		return "gemini-web", lbl, true, true, ""
	case strings.HasPrefix(tid, "orca:"):
		return "orca", "Orca", true, true, ""
	case strings.HasPrefix(tid, "orca-native:"):
		if hasRollout {
			return "orca", "Orca", false, true, "历史记录"
		}
		return "orca", "Orca", false, false, "历史·无正文"
	case strings.HasPrefix(tid, "import:codex:"):
		return "codex", "Codex", true, true, ""
	case t.IsOrca:
		return "orca", "Orca", false, hasRollout, "历史记录"
	default:
		// Active T3 Code thread from statev2.sqlite (WHERE deleted_at IS NULL).
		return "t3", "T3", true, true, ""
	}
}

func classifyUnlinkedNative(provider string, wasDeletedT3, hasRollout bool) (sourceKind, sourceLabel, hint string) {
	if wasDeletedT3 {
		if hasRollout {
			return "t3", "T3", "已删除"
		}
		return "t3", "T3", "已删除·无正文"
	}
	lowProv := strings.ToLower(strings.TrimSpace(provider))
	if hasRollout || strings.Contains(lowProv, "codex") {
		if hasRollout {
			return "codex", "Codex", "仅本地记录"
		}
		return "codex", "Codex", "无本地正文"
	}
	return "other", "本地", "仅用量记录"
}

// ResolveSessionTarget determines the source client, jumpability, and local native IDs
// for a threadId / childThreadId displayed in the dashboard.
func (s *Store) ResolveSessionTarget(threadID string) SessionTarget {
	tid := strings.TrimSpace(threadID)
	target := SessionTarget{ThreadID: tid}
	if tid == "" {
		target.Kind = "native"
		target.KindLabel = "未知会话"
		return target
	}

	// Look up metadata in the current snapshot if available.
	s.mu.RLock()
	snap := s.snap
	var rt *rawThread
	var isKnownUnlinked bool
	var deletedTitle string
	if snap != nil {
		rt = snap.threads[tid]
		if rt == nil {
			if _, ok := snap.eventsByNative[tid]; ok {
				isKnownUnlinked = true
			} else if snap.rolloutFiles[tid] != "" {
				isKnownUnlinked = true
			}
			if dt, ok := snap.deletedT3ByNative[tid]; ok {
				isKnownUnlinked = true
				deletedTitle = dt
			}
		}
	}
	s.mu.RUnlock()

	if rt != nil {
		target.Title = rt.Title
		target.WorkspaceRoot = rt.WorkspaceRoot
		target.Provider = rt.Provider
		if len(rt.NativeIDs) > 0 {
			target.NativeIDs = append([]string(nil), rt.NativeIDs...)
		}
	}

	switch {
	case strings.HasPrefix(tid, "gemini-web-mcp:"):
		raw := strings.TrimSpace(strings.TrimPrefix(tid, "gemini-web-mcp:"))
		target.Kind = "gemini-web"
		target.KindLabel = "Gemini 网页工具"
		target.RawID = raw
		target.CanOpen = true
		target.OpenLabel = "在浏览器打开"
		if raw == "" || raw == "gemini-web-unscoped" {
			target.OpenURL = "https://gemini.google.com/app"
		} else {
			target.OpenURL = "https://gemini.google.com/app/" + raw
		}
		if target.Title == "" {
			target.Title = "Gemini 网页会话 " + shortID(raw)
		}

	case strings.HasPrefix(tid, "orca:"):
		raw := strings.TrimSpace(strings.TrimPrefix(tid, "orca:"))
		raw = strings.TrimSpace(strings.TrimPrefix(raw, "orca_session_id:"))
		target.Kind = "orca"
		target.KindLabel = "Orca"
		target.RawID = raw
		target.CanOpen = raw != "" && !strings.HasPrefix(raw, "-")
		target.OpenLabel = "在 Orca 中打开"
		if target.Title == "" {
			target.Title = "Orca 会话 " + shortID(raw)
		}

	case strings.HasPrefix(tid, "orca-native:"):
		raw := strings.TrimSpace(strings.TrimPrefix(tid, "orca-native:"))
		target.Kind = "native"
		target.KindLabel = "Orca 历史记录"
		target.RawID = raw
		target.CanOpen = false
		if len(target.NativeIDs) == 0 && raw != "" {
			target.NativeIDs = []string{raw}
		}

	case strings.HasPrefix(tid, "unlinked:") || isKnownUnlinked:
		raw := strings.TrimSpace(strings.TrimPrefix(tid, "unlinked:"))
		target.Kind = "native"
		if deletedTitle != "" {
			target.KindLabel = "T3 已删除"
			if target.Title == "" {
				target.Title = deletedTitle
			}
		} else {
			target.KindLabel = "Codex / 本地会话"
		}
		target.RawID = raw
		target.CanOpen = false
		if len(target.NativeIDs) == 0 && raw != "" {
			target.NativeIDs = []string{raw}
		}

	default:
		// T3 Code main thread, imported Codex thread, side chat, or child thread.
		target.Kind = "t3"
		if strings.HasPrefix(tid, "import:codex:") {
			target.KindLabel = "Codex (T3)"
		} else {
			target.KindLabel = "T3 Code"
		}
		target.RawID = tid
		target.CanOpen = !strings.HasPrefix(tid, "-")
		target.OpenLabel = "打开 T3 会话"
		if target.Title == "" {
			target.Title = "T3 会话 " + shortID(tid)
		}
	}

	return target
}

// OpenSession opens or focuses the given session in its native desktop client or browser.
func (s *Store) OpenSession(ctx context.Context, threadID string) (string, error) {
	target := s.ResolveSessionTarget(threadID)
	if !target.CanOpen {
		return "", errors.New("该会话未绑定 T3 / Orca / Gemini 网页端，暂不支持应用内跳转（可点击「预览」查看本地记录）")
	}

	runCtx, cancel := withSessionTimeout(ctx, sessionCLITimeout)
	defer cancel()

	switch target.Kind {
	case "gemini-web":
		if err := openExternalURLFn(target.OpenURL); err != nil {
			return "", err
		}
		return "已在浏览器打开 Gemini 网页会话", nil

	case "t3":
		msg, err := openLocalT3Session(runCtx, target.RawID, target.WorkspaceRoot)
		if err != nil {
			return "", err
		}
		return msg, nil

	case "orca":
		if err := openLocalOrcaSession(runCtx, target.RawID, target.WorkspaceRoot); err != nil {
			return "", err
		}
		return "已在 Orca 中打开会话", nil

	default:
		return "", errors.New("暂不支持打开该类型的会话")
	}
}

// PreviewSession returns a read-only summary of recent messages or tool calls for the session.
func (s *Store) PreviewSession(ctx context.Context, threadID string, limit int) (*SessionPreview, error) {
	if limit <= 0 {
		limit = defaultPreviewLimit
	}
	if limit > maxPreviewLimit {
		limit = maxPreviewLimit
	}

	target := s.ResolveSessionTarget(threadID)
	preview := &SessionPreview{
		ThreadID:      target.ThreadID,
		Title:         target.Title,
		Kind:          target.Kind,
		KindLabel:     target.KindLabel,
		WorkspaceRoot: target.WorkspaceRoot,
		Provider:      target.Provider,
		CanOpen:       target.CanOpen,
		OpenLabel:     target.OpenLabel,
		OpenURL:       target.OpenURL,
		Items:         []SessionPreviewItem{},
	}

	runCtx, cancel := withSessionTimeout(ctx, sessionCLITimeout)
	defer cancel()

	switch target.Kind {
	case "gemini-web":
		if err := s.fillGeminiWebPreview(preview, target.RawID, limit); err != nil {
			preview.SourceNote = "读取 Gemini 网页端工具日志失败：" + err.Error()
		}
		return preview, nil

	case "t3":
		if ok := fillT3CLIPreview(runCtx, preview, target.RawID, limit); ok && len(preview.Items) > 0 {
			return preview, nil
		}
		if s.fillRolloutPreview(preview, target.NativeIDs, limit) {
			if preview.SourceNote == "" {
				preview.SourceNote = "来源：本地 Codex rollout 只读解析"
			}
			return preview, nil
		}
		if preview.SourceNote == "" {
			preview.SourceNote = "未获取到可预览的对话记录（T3 桌面端未运行或会话已归档）"
		}
		return preview, nil

	case "orca":
		if ok := fillOrcaCLIPreview(runCtx, preview, target.RawID, limit); ok && len(preview.Items) > 0 {
			return preview, nil
		}
		if s.fillRolloutPreview(preview, target.NativeIDs, limit) {
			if preview.SourceNote == "" {
				preview.SourceNote = "来源：本地 Codex rollout 只读解析（Orca CLI 未返回条目）"
			}
			return preview, nil
		}
		if preview.SourceNote == "" {
			preview.SourceNote = "未获取到可预览的 Orca 对话内容（可能为历史归档或桌面端未运行）"
		}
		return preview, nil

	default:
		if s.fillRolloutPreview(preview, target.NativeIDs, limit) {
			preview.SourceNote = "来源：本地 Codex rollout 只读解析"
			return preview, nil
		}
		preview.SourceNote = "未找到对应的本地 rollout 对话文件（可能仅保留在用量缓存或 Antigravity 加密日志中）"
		return preview, nil
	}
}

// ---------- T3 Code CLI Jump & Preview ----------

func openLocalT3Session(ctx context.Context, threadID, workspaceRoot string) (string, error) {
	if threadID == "" || strings.HasPrefix(threadID, "-") {
		return "", errors.New("无效的 T3 Code 会话 ID")
	}
	launcher, err := resolveLocalT3LauncherFn()
	if err != nil {
		return "", err
	}
	if isWindowsBatch(launcher.exePath) && !launcher.electronMode {
		return "", errors.New("当前 T3 Code CLI 为批处理入口，请确认 T3 Code 桌面端已安装")
	}

	// 1. Query `t3 thread show --json --messages 0 <id>` for the direct thread link.
	showArgs := append([]string{}, launcher.prefixArgs...)
	showArgs = append(showArgs, "thread", "show", "--json", "--messages", "0", threadID)
	stdout, stderr, showErr := runLocalT3CLIFn(ctx, launcher, showArgs)
	if showErr == nil {
		var parsed struct {
			Thread *struct {
				Link string `json:"link"`
			} `json:"thread"`
			Link string `json:"link"`
		}
		if parseLooseJSONObject(stdout, &parsed) == nil {
			link := strings.TrimSpace(parsed.Link)
			if parsed.Thread != nil && strings.TrimSpace(parsed.Thread.Link) != "" {
				link = strings.TrimSpace(parsed.Thread.Link)
			}
			if link != "" {
				if err := openExternalURLFn(link); err != nil {
					return "", err
				}
				return "已打开 T3 会话直达链接", nil
			}
		}
	} else {
		detail := strings.ToLower(firstNonEmptyStr(stderr, stdout, showErr.Error()))
		if strings.Contains(detail, "not found") || strings.Contains(detail, "unknown thread") || strings.Contains(detail, "does not exist") {
			return "", errors.New("该 T3 会话已删除或不存在，无法打开")
		}
	}

	// 2. Fallback: open the project in the running T3 Code desktop app via `t3 app [<workspaceRoot>]`.
	appArgs := append([]string{}, launcher.prefixArgs...)
	appArgs = append(appArgs, "app")
	if ws := strings.TrimSpace(workspaceRoot); ws != "" {
		appArgs = append(appArgs, ws)
	}
	stdout2, stderr2, runErr := runLocalT3CLIFn(ctx, launcher, appArgs)
	if runErr != nil {
		detail := firstNonEmptyStr(strings.TrimSpace(stderr2), strings.TrimSpace(stdout2), runErr.Error())
		return "", fmt.Errorf("打开 T3 Code 失败：%s", actionTruncate(detail, 260))
	}
	return "已在 T3 Code 桌面端打开对应项目", nil
}

func fillT3CLIPreview(ctx context.Context, preview *SessionPreview, threadID string, limit int) bool {
	launcher, err := resolveLocalT3LauncherFn()
	if err != nil {
		preview.SourceNote = "未检测到本机 T3 CLI：" + err.Error()
		return false
	}
	args := append([]string{}, launcher.prefixArgs...)
	args = append(args, "thread", "show", "--json", "--messages", fmt.Sprintf("%d", limit), threadID)
	stdout, stderr, runErr := runLocalT3CLIFn(ctx, launcher, args)
	if runErr != nil {
		detail := firstNonEmptyStr(strings.TrimSpace(stderr), strings.TrimSpace(stdout), runErr.Error())
		preview.SourceNote = "T3 CLI 读取失败：" + actionTruncate(detail, 180)
		return false
	}

	var parsed struct {
		Thread *struct {
			Title  string `json:"title"`
			Status string `json:"status"`
		} `json:"thread"`
		Title    string            `json:"title"`
		Status   string            `json:"status"`
		Messages []json.RawMessage `json:"messages"`
	}
	if err := parseLooseJSONObject(stdout, &parsed); err != nil {
		preview.SourceNote = "解析 T3 会话输出失败"
		return false
	}
	if parsed.Thread != nil {
		if t := strings.TrimSpace(parsed.Thread.Title); t != "" {
			preview.Title = t
		}
		if st := strings.TrimSpace(parsed.Thread.Status); st != "" {
			preview.Status = st
		}
	} else {
		if t := strings.TrimSpace(parsed.Title); t != "" {
			preview.Title = t
		}
		if st := strings.TrimSpace(parsed.Status); st != "" {
			preview.Status = st
		}
	}

	toolCounts := map[string]int{}
	items := make([]SessionPreviewItem, 0, len(parsed.Messages))
	for _, raw := range parsed.Messages {
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		role := strings.ToLower(strings.TrimSpace(anyString(m["role"])))
		if role == "" {
			role = strings.ToLower(strings.TrimSpace(anyString(m["kind"])))
		}
		text := extractFlexibleText(m["text"], m["content"], m["message"], m["body"], m["summary"])
		if toolName := strings.TrimSpace(firstNonEmptyStr(anyString(m["toolName"]), anyString(m["tool"]))); toolName != "" {
			toolCounts[toolName]++
			if text == "" {
				text = "调用工具：" + toolName
			}
		}
		if strings.TrimSpace(text) == "" {
			continue
		}
		ts := formatAnyTimestamp(firstNonEmptyStr(anyString(m["createdAt"]), anyString(m["timestamp"]), anyString(m["updatedAt"])))
		normRole, label := normalizePreviewRole(role)
		items = append(items, SessionPreviewItem{
			Role:      normRole,
			Label:     label,
			Timestamp: ts,
			Text:      actionTruncate(text, maxPreviewItemRunes),
		})
	}

	if len(items) > limit {
		items = items[len(items)-limit:]
	}
	preview.Items = items
	preview.TopTools = sortedTopTools(toolCounts, 8)
	preview.SourceNote = fmt.Sprintf("来源：T3 Code CLI 只读读取（展示最近 %d 条）", len(items))
	return true
}

func resolveLocalT3Launcher() (localT3Launcher, error) {
	defaultHome := defaultLocalT3Home()
	var cmdCandidates []string
	if defaultHome != "" {
		cmdCandidates = append(cmdCandidates, filepath.Join(defaultHome, "bin", "t3.cmd"))
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		p := filepath.Join(home, ".t3", "bin", "t3.cmd")
		if p != filepath.Join(defaultHome, "bin", "t3.cmd") {
			cmdCandidates = append(cmdCandidates, p)
		}
	}
	for _, candidate := range cmdCandidates {
		if fileExists(candidate) {
			if parsed, ok := parseLocalT3CmdWrapper(candidate, defaultHome); ok {
				return parsed, nil
			}
			return localT3Launcher{exePath: candidate, t3Home: defaultHome}, nil
		}
	}

	for _, localAppData := range localAppDataCandidates() {
		for _, exeName := range []string{"T3 Code (Nightly).exe", "T3 Code.exe"} {
			exePath := filepath.Join(localAppData, "Programs", "t3code", exeName)
			if l, ok := buildElectronT3(exePath, defaultHome); ok {
				return l, nil
			}
		}
	}

	if looked, err := exec.LookPath("t3"); err == nil && looked != "" {
		if isWindowsBatch(looked) {
			if parsed, ok := parseLocalT3CmdWrapper(looked, defaultHome); ok {
				return parsed, nil
			}
		}
		return localT3Launcher{exePath: looked, t3Home: defaultHome}, nil
	}
	return localT3Launcher{}, errors.New("未检测到本机 T3 Code（已检查 ~/.t3/bin/t3.cmd 与 LocalAppData\\Programs\\t3code）")
}

func buildElectronT3(exePath, t3Home string) (localT3Launcher, bool) {
	if !fileExists(exePath) {
		return localT3Launcher{}, false
	}
	entry := filepath.Join(filepath.Dir(exePath), "resources", "server.asar", "apps", "server", "dist", "bin.mjs")
	if !asarOrRegularFileExists(entry) {
		return localT3Launcher{}, false
	}
	return localT3Launcher{
		exePath:      exePath,
		prefixArgs:   []string{entry},
		t3Home:       t3Home,
		electronMode: true,
	}, true
}

func parseLocalT3CmdWrapper(cmdPath, fallbackHome string) (localT3Launcher, bool) {
	raw, err := os.ReadFile(cmdPath)
	if err != nil {
		return localT3Launcher{}, false
	}
	t3Home := fallbackHome
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if idx := strings.Index(strings.ToUpper(trimmed), `"T3CODE_HOME=`); idx >= 0 {
			rest := trimmed[idx+len(`"T3CODE_HOME=`):]
			if end := strings.IndexByte(rest, '"'); end > 0 {
				t3Home = rest[:end]
			}
		}
		if !strings.HasSuffix(trimmed, "%*") || !strings.HasPrefix(trimmed, `"`) {
			continue
		}
		quoted := splitQuotedTokens(trimmed)
		if len(quoted) >= 2 && fileExists(quoted[0]) && asarOrRegularFileExists(quoted[1]) {
			return localT3Launcher{
				exePath:      quoted[0],
				prefixArgs:   []string{quoted[1]},
				t3Home:       t3Home,
				electronMode: true,
			}, true
		}
	}
	return localT3Launcher{}, false
}

func runLocalT3CLI(ctx context.Context, launcher localT3Launcher, args []string) (string, string, error) {
	cmd := exec.CommandContext(ctx, launcher.exePath, args...)
	configureHiddenCmd(cmd)
	env := os.Environ()
	if launcher.electronMode {
		if launcher.t3Home != "" {
			env = actionSetEnvVar(env, "T3CODE_HOME", launcher.t3Home)
		}
		env = actionSetEnvVar(env, "ELECTRON_RUN_AS_NODE", "1")
		env = actionSetEnvVar(env, "T3CODE_DESKTOP_CLI_LAUNCHER", "1")
	}
	cmd.Env = env
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return outBuf.String(), errBuf.String(), errors.New("调用本机 T3 Code CLI 超时")
	}
	return outBuf.String(), errBuf.String(), err
}

// ---------- Orca CLI Jump & Preview ----------

type orcaPlaceInfo struct {
	Workspace      string `json:"workspace"`
	WorktreeID     string `json:"worktreeId"`
	Title          string `json:"title"`
	State          string `json:"state"`
	MainAgentState string `json:"mainAgentState"`
	Agent          string `json:"agent"`
}

func openLocalOrcaSession(ctx context.Context, rawID, workspaceRoot string) error {
	if rawID == "" || strings.HasPrefix(rawID, "-") {
		return errors.New("无效的 Orca 会话 ID")
	}
	launcher, err := resolveLocalOrcaLauncherFn()
	if err != nil {
		return err
	}

	// 1. Inspect where the session lives; if it's a Bot chat, use `orca bot chats open`.
	if place, ok := queryOrcaPlace(ctx, launcher, rawID); ok {
		if wsName := strings.TrimSpace(place.Workspace); wsName != "" {
			if bots := queryOrcaBotNames(ctx, launcher); len(bots) > 0 {
				for _, b := range bots {
					if strings.EqualFold(b, wsName) {
						stdout, stderr, runErr := runLocalOrcaCLIFn(ctx, launcher, []string{"bot", "chats", "open", rawID, "--bot", b, "--focus", "--json"})
						if runErr == nil && extractOrcaCLIError(stdout) == "" {
							return nil
						}
						_ = stderr
						break
					}
				}
			}
		}
		if wt := strings.TrimSpace(place.WorktreeID); wt != "" && !strings.HasPrefix(strings.ToLower(wt), "folder:") {
			stdout, stderr, runErr := runLocalOrcaCLIFn(ctx, launcher, []string{"open", "--new-window", "--worktree", wt, "--json"})
			if runErr == nil && extractOrcaCLIError(stdout) == "" {
				return nil
			}
			_ = stderr
		}
	}

	// 2. Fallback: open workspace or focus Orca window.
	args := []string{"open", "--json"}
	if ws := strings.TrimSpace(workspaceRoot); ws != "" {
		args = []string{"open", "--new-window", "--worktree", "path:" + ws, "--json"}
	}
	stdout, stderr, runErr := runLocalOrcaCLIFn(ctx, launcher, args)
	if runErr != nil || extractOrcaCLIError(stdout) != "" {
		if strings.TrimSpace(workspaceRoot) != "" {
			if out2, _, err2 := runLocalOrcaCLIFn(ctx, launcher, []string{"open", "--json"}); err2 == nil && extractOrcaCLIError(out2) == "" {
				return nil
			}
		}
		detail := firstNonEmptyStr(extractOrcaCLIError(stdout), strings.TrimSpace(stderr), strings.TrimSpace(stdout))
		if detail == "" && runErr != nil {
			detail = runErr.Error()
		}
		return fmt.Errorf("打开 Orca 会话失败：%s", actionTruncate(detail, 260))
	}
	return nil
}

func fillOrcaCLIPreview(ctx context.Context, preview *SessionPreview, rawID string, limit int) bool {
	launcher, err := resolveLocalOrcaLauncherFn()
	if err != nil {
		preview.SourceNote = "未检测到本机 Orca CLI：" + err.Error()
		return false
	}
	// `orca agent read` reads the conversation transcript (works for both live and closed chats).
	args := []string{"agent", "read", rawID, "--limit", fmt.Sprintf("%d", limit), "--json"}
	stdout, stderr, runErr := runLocalOrcaCLIFn(ctx, launcher, args)
	if runErr != nil {
		detail := firstNonEmptyStr(extractOrcaCLIError(stdout), strings.TrimSpace(stderr), strings.TrimSpace(stdout), runErr.Error())
		preview.SourceNote = "Orca CLI 读取失败：" + actionTruncate(detail, 180)
		return false
	}
	var parsed struct {
		OK     bool `json:"ok"`
		Result struct {
			Title    string            `json:"title"`
			State    string            `json:"state"`
			Agent    string            `json:"agent"`
			Places   []orcaPlaceInfo   `json:"places"`
			Entries  []json.RawMessage `json:"entries"`
			Messages []json.RawMessage `json:"messages"`
		} `json:"result"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := parseLooseJSONObject(stdout, &parsed); err != nil || !parsed.OK {
		if parsed.Error != nil && parsed.Error.Message != "" {
			preview.SourceNote = "Orca 返回错误：" + actionTruncate(parsed.Error.Message, 180)
		}
		return false
	}
	if parsed.Result.State != "" {
		preview.Status = parsed.Result.State
	}
	if preview.Provider == "" && parsed.Result.Agent != "" {
		preview.Provider = parsed.Result.Agent
	}
	if len(parsed.Result.Places) > 0 {
		p := parsed.Result.Places[0]
		if t := strings.TrimSpace(p.Title); t != "" && preview.Title == "" {
			preview.Title = t
		}
		if preview.Status == "" {
			preview.Status = firstNonEmptyStr(p.MainAgentState, p.State)
		}
		if preview.Provider == "" && p.Agent != "" {
			preview.Provider = p.Agent
		}
	}

	rawEntries := parsed.Result.Entries
	if len(rawEntries) == 0 {
		rawEntries = parsed.Result.Messages
	}
	toolCounts := map[string]int{}
	items := make([]SessionPreviewItem, 0, len(rawEntries))
	for _, raw := range rawEntries {
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		role := strings.ToLower(strings.TrimSpace(firstNonEmptyStr(anyString(m["role"]), anyString(m["kind"]), anyString(m["type"]))))
		toolName := strings.TrimSpace(firstNonEmptyStr(anyString(m["toolName"]), anyString(m["tool"]), anyString(m["name"])))
		text := extractFlexibleText(m["text"], m["content"], m["body"], m["message"], m["summary"], m["output"])
		if strings.Contains(role, "tool") && toolName != "" {
			toolCounts[toolName]++
			if text == "" {
				status := strings.TrimSpace(anyString(m["status"]))
				if status != "" {
					text = fmt.Sprintf("工具 %s（%s）", toolName, status)
				} else {
					text = "调用工具：" + toolName
				}
			}
		}
		if strings.TrimSpace(text) == "" {
			continue
		}
		ts := formatAnyTimestamp(firstNonEmptyStr(anyString(m["createdAt"]), anyString(m["timestamp"]), anyString(m["at"])))
		normRole, label := normalizePreviewRole(role)
		if normRole == "tool" && toolName != "" {
			label = "工具 · " + toolName
		}
		items = append(items, SessionPreviewItem{
			Role:      normRole,
			Label:     label,
			Timestamp: ts,
			Text:      actionTruncate(text, maxPreviewItemRunes),
		})
	}
	if len(items) > limit {
		items = items[len(items)-limit:]
	}
	preview.Items = items
	preview.TopTools = sortedTopTools(toolCounts, 8)
	if len(items) > 0 {
		preview.SourceNote = fmt.Sprintf("来源：Orca CLI 只读读取（展示最近 %d 条）", len(items))
	}
	return true
}

func queryOrcaPlace(ctx context.Context, launcher localOrcaLauncher, rawID string) (orcaPlaceInfo, bool) {
	stdout, _, err := runLocalOrcaCLIFn(ctx, launcher, []string{"agent", "show", rawID, "--json"})
	if err != nil {
		return orcaPlaceInfo{}, false
	}
	var parsed struct {
		OK     bool `json:"ok"`
		Result struct {
			Places []orcaPlaceInfo `json:"places"`
		} `json:"result"`
	}
	if err := parseLooseJSONObject(stdout, &parsed); err != nil || !parsed.OK || len(parsed.Result.Places) == 0 {
		return orcaPlaceInfo{}, false
	}
	return parsed.Result.Places[0], true
}

func queryOrcaBotNames(ctx context.Context, launcher localOrcaLauncher) []string {
	stdout, _, err := runLocalOrcaCLIFn(ctx, launcher, []string{"bot", "list", "--json"})
	if err != nil {
		return nil
	}
	var resp struct {
		OK     bool `json:"ok"`
		Result struct {
			Bots []struct {
				Name string `json:"name"`
			} `json:"bots"`
		} `json:"result"`
	}
	if err := parseLooseJSONObject(stdout, &resp); err != nil || !resp.OK {
		return nil
	}
	out := make([]string, 0, len(resp.Result.Bots))
	for _, b := range resp.Result.Bots {
		if n := strings.TrimSpace(b.Name); n != "" {
			out = append(out, n)
		}
	}
	return out
}

func resolveLocalOrcaLauncher() (localOrcaLauncher, error) {
	if envCmd := strings.TrimSpace(os.Getenv("ORCA_CLI_COMMAND")); envCmd != "" {
		if fileExists(envCmd) {
			return preferNativeOrca(envCmd), nil
		}
	}
	if runtime.GOOS == "windows" {
		for _, localAppData := range localAppDataCandidates() {
			binDir := filepath.Join(localAppData, "Programs", "Orca", "resources", "bin")
			for _, name := range []string{"orca.exe", "orca.cmd"} {
				candidate := filepath.Join(binDir, name)
				if fileExists(candidate) {
					return preferNativeOrca(candidate), nil
				}
			}
		}
		for _, bin := range []string{"orca.exe", "orca"} {
			if looked, err := exec.LookPath(bin); err == nil && looked != "" {
				return preferNativeOrca(looked), nil
			}
		}
		return localOrcaLauncher{}, errors.New("未检测到本机 Orca CLI（已检查 AppData\\Local\\Programs\\Orca\\resources\\bin）")
	}
	for _, bin := range []string{"/Applications/Orca.app/Contents/Resources/bin/orca", "/opt/homebrew/bin/orca", "/usr/local/bin/orca"} {
		if fileExists(bin) {
			return localOrcaLauncher{exePath: bin}, nil
		}
	}
	if looked, err := exec.LookPath("orca"); err == nil && looked != "" {
		return localOrcaLauncher{exePath: looked}, nil
	}
	return localOrcaLauncher{}, errors.New("未检测到本机 Orca CLI")
}

func preferNativeOrca(p string) localOrcaLauncher {
	if isWindowsBatch(p) {
		sibling := filepath.Join(filepath.Dir(p), "orca.exe")
		if fileExists(sibling) {
			return localOrcaLauncher{exePath: sibling}
		}
	}
	return localOrcaLauncher{exePath: p}
}

func runLocalOrcaCLI(ctx context.Context, launcher localOrcaLauncher, args []string) (string, string, error) {
	cmd := exec.CommandContext(ctx, launcher.exePath, args...)
	configureHiddenCmd(cmd)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return outBuf.String(), errBuf.String(), errors.New("调用本机 Orca CLI 超时")
	}
	return outBuf.String(), errBuf.String(), err
}

func extractOrcaCLIError(stdout string) string {
	var parsed struct {
		OK    *bool `json:"ok"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := parseLooseJSONObject(stdout, &parsed); err != nil {
		return ""
	}
	if parsed.OK != nil && !*parsed.OK && parsed.Error != nil {
		return strings.TrimSpace(parsed.Error.Message)
	}
	return ""
}

// ---------- Gemini Web MCP Preview ----------

func (s *Store) fillGeminiWebPreview(preview *SessionPreview, chatID string, limit int) error {
	s.mu.RLock()
	path := s.geminiWebMCPFile
	s.mu.RUnlock()
	if strings.TrimSpace(path) == "" {
		path = DefaultGeminiWebMCPFile()
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	toolCounts := map[string]int{}
	var allItems []SessionPreviewItem
	var totalReq, totalResp int64

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 16*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var rec geminiWebMCPRecord
		if json.Unmarshal([]byte(line), &rec) != nil {
			continue
		}
		sid := strings.TrimSpace(rec.SessionID)
		if sid == "" {
			sid = "gemini-web-unscoped"
		}
		if sid != chatID {
			continue
		}
		if t := strings.TrimSpace(rec.Title); t != "" {
			preview.Title = t
		}
		tool := strings.TrimSpace(rec.ToolName)
		if tool == "" {
			tool = "mcp_tool"
		}
		toolCounts[tool]++
		totalReq += rec.ReqBytes
		totalResp += rec.RespBytes
		ts := ""
		if rec.TsMs > 0 {
			ts = time.UnixMilli(rec.TsMs).Format("01-02 15:04:05")
		}
		allItems = append(allItems, SessionPreviewItem{
			Role:      "tool",
			Label:     tool,
			Timestamp: ts,
			Text:      fmt.Sprintf("请求 %s · 返回 %s", formatBytesShort(rec.ReqBytes), formatBytesShort(rec.RespBytes)),
			Meta:      fmt.Sprintf("估算输入 %d / 输出 %d tokens", rec.InputEst, rec.OutputEst),
		})
	}
	if err := sc.Err(); err != nil {
		return err
	}

	totalCalls := len(allItems)
	if len(allItems) > limit {
		allItems = allItems[len(allItems)-limit:]
	}
	preview.Items = allItems
	preview.TopTools = sortedTopTools(toolCounts, 8)
	preview.SourceNote = fmt.Sprintf("来源：local-dev-mcp 工具日志（共 %d 次调用，累计载荷 %s，展示最近 %d 条）",
		totalCalls, formatBytesShort(totalReq+totalResp), len(allItems))
	return nil
}

// ---------- Codex Rollout JSONL Fallback Preview ----------

func (s *Store) fillRolloutPreview(preview *SessionPreview, nativeIDs []string, limit int) bool {
	if len(nativeIDs) == 0 {
		return false
	}
	s.mu.RLock()
	dirs := []string{s.codexSessions, s.codexArchived}
	s.mu.RUnlock()

	want := make(map[string]struct{}, len(nativeIDs))
	for _, id := range nativeIDs {
		if id = strings.TrimSpace(id); id != "" {
			want[id] = struct{}{}
		}
	}
	var matchedFiles []string
	for _, dir := range dirs {
		if strings.TrimSpace(dir) == "" || !dirExists(dir) {
			continue
		}
		for _, f := range codexRolloutFiles(dir) {
			nid := sessionIDFromRolloutPath(f)
			if _, ok := want[nid]; ok {
				matchedFiles = append(matchedFiles, f)
			}
		}
	}
	if len(matchedFiles) == 0 {
		return false
	}

	toolCounts := map[string]int{}
	var items []SessionPreviewItem

	for _, fpath := range matchedFiles {
		f, err := os.Open(fpath)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 32*1024), maxRolloutPreviewBytes)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var row struct {
				Timestamp string          `json:"timestamp"`
				Type      string          `json:"type"`
				Payload   json.RawMessage `json:"payload"`
			}
			if json.Unmarshal([]byte(line), &row) != nil {
				continue
			}
			if row.Type != "response_item" && row.Type != "event_msg" {
				continue
			}
			var payload map[string]any
			if json.Unmarshal(row.Payload, &payload) != nil {
				continue
			}
			ptype := strings.ToLower(strings.TrimSpace(anyString(payload["type"])))
			switch ptype {
			case "function_call", "custom_tool_call":
				if name := strings.TrimSpace(anyString(payload["name"])); name != "" {
					toolCounts[name]++
				}
			case "message":
				role := strings.ToLower(strings.TrimSpace(anyString(payload["role"])))
				if role != "user" && role != "assistant" {
					continue
				}
				text := extractFlexibleText(payload["content"], payload["text"])
				text = strings.TrimSpace(text)
				if text == "" {
					continue
				}
				// Skip boilerplate system/environment injection wrappers in user messages.
				if role == "user" && (strings.HasPrefix(text, "<environment_context>") || strings.HasPrefix(text, "# AGENTS.md")) {
					continue
				}
				normRole, label := normalizePreviewRole(role)
				items = append(items, SessionPreviewItem{
					Role:      normRole,
					Label:     label,
					Timestamp: formatAnyTimestamp(row.Timestamp),
					Text:      actionTruncate(text, maxPreviewItemRunes),
				})
			case "user_message":
				text := strings.TrimSpace(extractFlexibleText(payload["message"], payload["text"]))
				if text == "" {
					continue
				}
				items = append(items, SessionPreviewItem{
					Role:      "user",
					Label:     "用户",
					Timestamp: formatAnyTimestamp(row.Timestamp),
					Text:      actionTruncate(text, maxPreviewItemRunes),
				})
			}
		}
		_ = f.Close()
	}

	if len(items) == 0 && len(toolCounts) == 0 {
		return false
	}
	// Keep first user prompt + most recent messages when exceeding limit.
	if len(items) > limit {
		first := items[0]
		tail := items[len(items)-(limit-1):]
		combined := make([]SessionPreviewItem, 0, limit)
		combined = append(combined, first)
		combined = append(combined, tail...)
		items = combined
	}
	preview.Items = items
	preview.TopTools = sortedTopTools(toolCounts, 8)
	return true
}

// ---------- Small Pure Helpers ----------

func withSessionTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Deadline(); ok {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, d)
}

func defaultLocalT3Home() string {
	if env := strings.TrimSpace(os.Getenv("T3CODE_HOME")); env != "" {
		return filepath.Clean(env)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".t3")
	}
	return ""
}

func localAppDataCandidates() []string {
	var dirs []string
	if v := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); v != "" {
		dirs = append(dirs, v)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" && runtime.GOOS == "windows" {
		fallback := filepath.Join(home, "AppData", "Local")
		if len(dirs) == 0 || !strings.EqualFold(dirs[0], fallback) {
			dirs = append(dirs, fallback)
		}
	}
	return dirs
}

func isWindowsBatch(p string) bool {
	low := strings.ToLower(strings.TrimSpace(p))
	return strings.HasSuffix(low, ".cmd") || strings.HasSuffix(low, ".bat")
}

func asarOrRegularFileExists(p string) bool {
	lower := strings.ToLower(p)
	if idx := strings.Index(lower, ".asar"); idx >= 0 {
		return fileExists(p[:idx+5])
	}
	return fileExists(p)
}

func splitQuotedTokens(line string) []string {
	var out []string
	rem := line
	for {
		start := strings.IndexByte(rem, '"')
		if start < 0 {
			break
		}
		rem = rem[start+1:]
		end := strings.IndexByte(rem, '"')
		if end < 0 {
			break
		}
		out = append(out, rem[:end])
		rem = rem[end+1:]
	}
	return out
}

func actionSetEnvVar(env []string, key, value string) []string {
	prefix := strings.ToUpper(key) + "="
	out := make([]string, 0, len(env)+1)
	replaced := false
	for _, entry := range env {
		if strings.HasPrefix(strings.ToUpper(entry), prefix) {
			if !replaced {
				out = append(out, key+"="+value)
				replaced = true
			}
			continue
		}
		out = append(out, entry)
	}
	if !replaced {
		out = append(out, key+"="+value)
	}
	return out
}

func parseLooseJSONObject(raw string, target any) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return errors.New("empty json output")
	}
	if err := json.Unmarshal([]byte(trimmed), target); err == nil {
		return nil
	}
	start := strings.IndexByte(trimmed, '{')
	end := strings.LastIndexByte(trimmed, '}')
	if start >= 0 && end > start {
		return json.Unmarshal([]byte(trimmed[start:end+1]), target)
	}
	return errors.New("invalid json output")
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func actionTruncate(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "…"
}

func anyString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return fmt.Sprintf("%.0f", x)
	default:
		return ""
	}
}

func extractFlexibleText(vals ...any) string {
	for _, v := range vals {
		switch x := v.(type) {
		case string:
			if s := strings.TrimSpace(x); s != "" {
				return s
			}
		case []any:
			var parts []string
			for _, elem := range x {
				if m, ok := elem.(map[string]any); ok {
					t := firstNonEmptyStr(anyString(m["text"]), anyString(m["input_text"]), anyString(m["output_text"]), anyString(m["content"]))
					if t != "" {
						parts = append(parts, t)
					}
				} else if s, ok := elem.(string); ok && strings.TrimSpace(s) != "" {
					parts = append(parts, strings.TrimSpace(s))
				}
			}
			if len(parts) > 0 {
				return strings.Join(parts, "\n")
			}
		case map[string]any:
			if s := firstNonEmptyStr(anyString(x["text"]), anyString(x["content"]), anyString(x["message"])); s != "" {
				return s
			}
		}
	}
	return ""
}

func normalizePreviewRole(role string) (string, string) {
	switch {
	case strings.Contains(role, "user") || strings.Contains(role, "human"):
		return "user", "用户"
	case strings.Contains(role, "assistant") || strings.Contains(role, "model") || strings.Contains(role, "bot"):
		return "assistant", "助手"
	case strings.Contains(role, "tool") || strings.Contains(role, "function"):
		return "tool", "工具"
	default:
		return "system", "系统"
	}
}

func formatAnyTimestamp(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.Local().Format("01-02 15:04:05")
		}
	}
	return raw
}

func sortedTopTools(counts map[string]int, maxItems int) []ToolCount {
	if len(counts) == 0 {
		return nil
	}
	out := make([]ToolCount, 0, len(counts))
	for name, cnt := range counts {
		out = append(out, ToolCount{Name: name, Count: cnt})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Name < out[j].Name
	})
	if maxItems > 0 && len(out) > maxItems {
		out = out[:maxItems]
	}
	return out
}

func formatBytesShort(n int64) string {
	switch {
	case n >= 1024*1024:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	case n >= 1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%d B", n)
	}
}
