package usage

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const GeminiWebMCPProvider = "gemini-web-mcp"

type geminiWebMCPRecord struct {
	TsMs      int64  `json:"tsMs"`
	SessionID string `json:"sessionId"`
	Title     string `json:"title"`
	ToolName  string `json:"toolName"`
	ReqBytes  int64  `json:"reqBytes"`
	RespBytes int64  `json:"respBytes"`
	InputEst  int64  `json:"inputEst"`
	OutputEst int64  `json:"outputEst"`
}

// DefaultGeminiWebMCPFile returns the default JSONL path populated by
// local-dev-mcp for Gemini Web tool-call usage estimates.
func DefaultGeminiWebMCPFile() string {
	if v := strings.TrimSpace(os.Getenv("GEMINI_WEB_USAGE_FILE")); v != "" {
		return v
	}
	dir, err := os.UserConfigDir()
	if err != nil || strings.TrimSpace(dir) == "" {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "T3UsageTray", "gemini-web-mcp-usage.jsonl")
}

func loadGeminiWebMCPUsage(path string, snap *snapshot) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if info.IsDir() {
		return nil
	}
	snap.health.GeminiWebMCPExists = true

	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	type sessionAgg struct {
		sessionID string
		title     string
		tools     map[string]struct{}
		events    []reqEvent
	}
	bySession := make(map[string]*sessionAgg)

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 16*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var rec geminiWebMCPRecord
		if jerr := json.Unmarshal([]byte(line), &rec); jerr != nil {
			continue
		}
		if rec.InputEst <= 0 && rec.OutputEst <= 0 {
			continue
		}
		sid := strings.TrimSpace(rec.SessionID)
		if sid == "" {
			sid = "gemini-web-unscoped"
		}
		agg, ok := bySession[sid]
		if !ok {
			agg = &sessionAgg{
				sessionID: sid,
				tools:     make(map[string]struct{}),
			}
			bySession[sid] = agg
		}
		if t := strings.TrimSpace(rec.Title); t != "" {
			agg.title = t
		}
		if tool := strings.TrimSpace(rec.ToolName); tool != "" {
			agg.tools[tool] = struct{}{}
		}
		agg.events = append(agg.events, reqEvent{
			TimestampMs:   rec.TsMs,
			Model:         GeminiWebMCPProvider,
			Provider:      GeminiWebMCPProvider,
			UncachedInput: rec.InputEst,
			Output:        rec.OutputEst,
		})
		snap.health.GeminiWebMCPEvents++
	}
	if err := sc.Err(); err != nil {
		return err
	}

	sids := make([]string, 0, len(bySession))
	for sid := range bySession {
		sids = append(sids, sid)
	}
	sort.Strings(sids)

	for _, sid := range sids {
		agg := bySession[sid]
		nid := "gemini-web-mcp:" + sid
		snap.eventsByNative[nid] = append(snap.eventsByNative[nid], agg.events...)

		title := agg.title
		if title == "" {
			if sid == "gemini-web-unscoped" {
				title = "Gemini 网页端 MCP 调用（未绑定会话）"
			} else {
				title = "Gemini 网页会话 " + shortID(sid)
			}
		}
		tid := nid
		snap.threads[tid] = &rawThread{
			ThreadID:    tid,
			ProjectID:   "gemini-web-mcp",
			Title:       title,
			Provider:    GeminiWebMCPProvider,
			NativeIDs:   []string{nid},
			IsEstimated: true,
			SourceLabel: "网页工具·估算",
		}
	}
	return nil
}
