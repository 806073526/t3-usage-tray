package usage

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// AppSettings is the persisted user configuration for data directories.
// Empty values mean "use the built-in default for the current user".
type AppSettings struct {
	UserDataDir      string `json:"userDataDir,omitempty"`
	CodexSessions    string `json:"codexSessions,omitempty"`
	CodexArchived    string `json:"codexArchived,omitempty"`
	OrcaDataDir      string `json:"orcaDataDir,omitempty"`
	GeminiWebMCPFile string `json:"geminiWebMcpFile,omitempty"`
	// AlwaysOnTop controls whether the main window stays above other windows.
	// It defaults to true so the tray panel remains reachable without extra
	// setup, and can be turned off from the top-right toggle.
	AlwaysOnTop *bool `json:"alwaysOnTop,omitempty"`
}

// EffectivePaths merges saved overrides with defaults.
func (a AppSettings) EffectivePaths() Paths {
	p := DefaultPaths()
	if strings.TrimSpace(a.UserDataDir) != "" {
		p.UserDataDir = strings.TrimSpace(a.UserDataDir)
	}
	if strings.TrimSpace(a.CodexSessions) != "" {
		p.CodexSessions = strings.TrimSpace(a.CodexSessions)
	}
	if strings.TrimSpace(a.CodexArchived) != "" {
		p.CodexArchived = strings.TrimSpace(a.CodexArchived)
	}
	if strings.TrimSpace(a.OrcaDataDir) != "" {
		p.OrcaDataDir = strings.TrimSpace(a.OrcaDataDir)
	}
	if strings.TrimSpace(a.GeminiWebMCPFile) != "" {
		p.GeminiWebMCPFile = strings.TrimSpace(a.GeminiWebMCPFile)
	}
	return p
}

func LoadSettings(path string) (AppSettings, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return AppSettings{}, nil
		}
		return AppSettings{}, err
	}
	var s AppSettings
	if err := json.Unmarshal(raw, &s); err != nil {
		return AppSettings{}, fmt.Errorf("解析设置文件失败: %w", err)
	}
	return s, nil
}

// TopmostEnabled resolves the effective "always on top" state. A missing value
// defaults to a normal window so the panel never forces itself above others.
func (a AppSettings) TopmostEnabled() bool {
	if a.AlwaysOnTop == nil {
		return false
	}
	return *a.AlwaysOnTop
}

func SaveSettings(path string, s AppSettings) error {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("设置文件路径为空")
	}
	s.UserDataDir = strings.TrimSpace(s.UserDataDir)
	s.CodexSessions = strings.TrimSpace(s.CodexSessions)
	s.CodexArchived = strings.TrimSpace(s.CodexArchived)
	s.OrcaDataDir = strings.TrimSpace(s.OrcaDataDir)
	s.GeminiWebMCPFile = strings.TrimSpace(s.GeminiWebMCPFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(raw, '\n'), 0o644)
}

// ValidatePaths checks the user's directory selections before they are saved.
// Returning a readable message lets the settings UI point directly at the
// offending field instead of failing silently at the next query.
type PathValidation struct {
	OK      bool              `json:"ok"`
	Errors  []string          `json:"errors,omitempty"`
	Checked map[string]bool   `json:"checked,omitempty"`
	Detail  map[string]string `json:"detail,omitempty"`
}

func ValidatePaths(p Paths) PathValidation {
	v := PathValidation{OK: true, Checked: map[string]bool{}, Detail: map[string]string{}}
	addErr := func(field, msg string) {
		v.OK = false
		v.Errors = append(v.Errors, fmt.Sprintf("%s: %s", field, msg))
	}
	if strings.TrimSpace(p.UserDataDir) == "" {
		addErr("T3 数据目录", "不能为空")
	} else if info, err := os.Stat(p.UserDataDir); err != nil || !info.IsDir() {
		addErr("T3 数据目录", "目录不存在: "+p.UserDataDir)
	} else {
		v.Checked["userDataDir"] = true
		if fileExists(filepath.Join(p.UserDataDir, "statev2.sqlite")) {
			v.Detail["userDataDir"] = "已找到 statev2.sqlite"
		} else {
			v.Detail["userDataDir"] = "目录存在，但未找到 statev2.sqlite（可能路径不对）"
		}
		if fileExists(filepath.Join(p.UserDataDir, "usage-scan-cache-v22.json")) {
			v.Detail["userDataDir"] += "、usage-scan-cache-v22.json"
		} else if fileExists(filepath.Join(p.UserDataDir, "usage-scan-cache-v18.json")) {
			v.Detail["userDataDir"] += "、usage-scan-cache-v18.json"
		} else {
			v.Detail["userDataDir"] += "，且未找到 usage-scan-cache-v22/v18.json"
		}
	}
	for field, val := range map[string]string{
		"Codex 会话目录": p.CodexSessions,
		"Codex 归档目录": p.CodexArchived,
	} {
		if strings.TrimSpace(val) == "" {
			continue
		}
		if info, err := os.Stat(val); err != nil || !info.IsDir() {
			addErr(field, "目录不存在: "+val)
		} else {
			v.Checked[field] = true
		}
	}
	if strings.TrimSpace(p.OrcaDataDir) != "" && dirExists(p.OrcaDataDir) {
		v.Checked["orcaDataDir"] = true
	}
	if strings.TrimSpace(p.GeminiWebMCPFile) != "" {
		if info, err := os.Stat(p.GeminiWebMCPFile); err == nil && !info.IsDir() {
			v.Checked["geminiWebMcpFile"] = true
			v.Detail["geminiWebMcpFile"] = fmt.Sprintf("已找到记录文件 (%d B)", info.Size())
		} else if info != nil && info.IsDir() {
			addErr("Gemini 网页端 MCP 记录文件", "不能是目录: "+p.GeminiWebMCPFile)
		} else {
			v.Detail["geminiWebMcpFile"] = "尚未生成记录文件（由 local-dev-mcp 自动追加）"
		}
	}
	return v
}
