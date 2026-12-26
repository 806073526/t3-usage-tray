package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"t3usagetray/internal/autostart"
	"t3usagetray/internal/tray"
	"t3usagetray/internal/trayicon"
	"t3usagetray/internal/usage"
	"t3usagetray/ui"
)

const (
	appName     = "T3UsageTray"
	windowTitle = "AI 会话用量助手"
)

type bridgeRequest struct {
	ID     string          `json:"id"`
	Action string          `json:"action"`
	Params json.RawMessage `json:"params"`
}

type bridgeResponse struct {
	ID    string `json:"id"`
	OK    bool   `json:"ok"`
	Data  any    `json:"data,omitempty"`
	Error string `json:"error,omitempty"`
}

func main() {
	dumpRange := flag.String("dump-json", "", "只读导出指定时间范围的聚合用量 JSON 并退出 (24h/today/yesterday/7d/30d/all/custom)")
	sinceFlag := flag.String("since", "", "自定义起始时间 (2006-01-02 或 2006-01-02 15:04 或 RFC3339)，与 --until 配合使用")
	untilFlag := flag.String("until", "", "自定义结束时间，留空表示至今")
	includeUnlinked := flag.Bool("include-unlinked", true, "dump-json 模式下是否包含未关联会话")
	dataDir := flag.String("data-dir", "", "覆盖默认 ~/.t3/userdata 目录")
	startHidden := flag.Bool("hidden", false, "启动时隐藏到托盘")
	configFile := flag.String("config", "", "覆盖默认设置文件（默认 %APPDATA%\\T3UsageTray\\settings.json）")
	noArchive := flag.Bool("no-archive", false, "忽略 Codex 归档会话（仅用 T3 扫描缓存）")
	flag.Parse()

	cfgPath := *configFile
	if cfgPath == "" {
		cfgPath = usage.DefaultConfigFile()
	}
	store := buildStore(*dataDir, cfgPath)
	dumpIncludeArchive := !*noArchive

	// CLI verification mode (no GUI/tray)
	if *dumpRange != "" {
		params := usage.FilterParams{
			Range:           *dumpRange,
			IncludeUnlinked: *includeUnlinked,
			SortBy:          "total",
			IncludeArchive:  &dumpIncludeArchive,
		}
		if *sinceFlag != "" || *untilFlag != "" {
			since, until, err := parseRangeFlags(*sinceFlag, *untilFlag)
			if err != nil {
				fmt.Fprintf(os.Stderr, "invalid time range: %v\n", err)
				os.Exit(1)
			}
			params.Range = "custom"
			params.SinceMs = since
			params.UntilMs = until
		}
		data, err := store.Query(params, time.Now())
		if err != nil {
			fmt.Fprintf(os.Stderr, "query failed: %v\n", err)
			os.Exit(1)
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(data)
		return
	}

	runtime.LockOSThread()

	if alreadyRunning() {
		showExistingWindow()
		return
	}
	if err := runGUI(store, cfgPath, *startHidden); err != nil {
		messageBox(windowTitle + " 启动失败：\n\n" + err.Error())
		os.Exit(1)
	}
}

// buildStore resolves data directories with CLI > saved settings > defaults
// precedence.  Saved settings live outside the repository and the read-only T3
// data directory so sharing the executable with a colleague just works.
func buildStore(dataDirFlag, configFile string) *usage.Store {
	paths := usage.DefaultPaths()
	if saved, err := usage.LoadSettings(configFile); err == nil {
		if saved.UserDataDir != "" {
			paths.UserDataDir = saved.UserDataDir
		}
		if saved.CodexSessions != "" {
			paths.CodexSessions = saved.CodexSessions
		}
		if saved.CodexArchived != "" {
			paths.CodexArchived = saved.CodexArchived
		}
		if saved.OrcaDataDir != "" {
			paths.OrcaDataDir = saved.OrcaDataDir
		}
		if saved.GeminiWebMCPFile != "" {
			paths.GeminiWebMCPFile = saved.GeminiWebMCPFile
		}
	}
	if strings.TrimSpace(dataDirFlag) != "" {
		paths.UserDataDir = dataDirFlag
	}
	return usage.NewStoreWithPaths(paths)
}

// parseRangeFlags turns CLI date strings into an inclusive UTC-ms window.
// A bare date as --until covers the whole local day.
func parseRangeFlags(since, until string) (int64, int64, error) {
	if since == "" {
		return 0, 0, fmt.Errorf("--since is required when --until is set")
	}
	sinceMs, err := parseBoundary(since, false)
	if err != nil {
		return 0, 0, fmt.Errorf("--since: %w", err)
	}
	if until == "" {
		return sinceMs, 0, nil
	}
	untilMs, err := parseBoundary(until, true)
	if err != nil {
		return 0, 0, fmt.Errorf("--until: %w", err)
	}
	return sinceMs, untilMs, nil
}

func parseBoundary(value string, endOfDay bool) (int64, error) {
	value = strings.TrimSpace(value)
	layouts := []string{"2006-01-02", "2006-01-02 15:04", "2006-01-02T15:04", time.RFC3339}
	for _, layout := range layouts {
		if t, err := time.ParseInLocation(layout, value, time.Local); err == nil {
			if layout == "2006-01-02" && endOfDay {
				t = t.Add(24*time.Hour - time.Millisecond)
			}
			return t.UnixMilli(), nil
		}
	}
	return 0, fmt.Errorf("无法解析 %q，可用格式：2006-01-02 / 2006-01-02 15:04 / RFC3339", value)
}

func alreadyRunning() bool {
	name, _ := windows.UTF16PtrFromString("Local\\T3UsageTraySingleInstance")
	h, _, err := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(name)))
	if h == 0 {
		return false
	}
	if errno, ok := err.(syscall.Errno); ok && errno == 183 {
		return true
	}
	return false
}

func showExistingWindow() {
	class, _ := windows.UTF16PtrFromString("T3UsageWebViewClass")
	name, _ := windows.UTF16PtrFromString(windowTitle)
	hwnd, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(name)))
	if hwnd == 0 {
		return
	}
	if iconic, _, _ := procIsIconic.Call(hwnd); iconic != 0 {
		procShowWindow.Call(hwnd, swRestore)
	} else {
		procShowWindow.Call(hwnd, swShow)
	}
	procSetForegroundWindowMain.Call(hwnd)
}

func messageBox(text string) {
	body, _ := windows.UTF16PtrFromString(text)
	caption, _ := windows.UTF16PtrFromString(windowTitle)
	windows.MessageBox(0, body, caption, 0x00000010)
}

func runGUI(store *usage.Store, configFile string, startHidden bool) error {
	auto, _ := autostart.New(appName)
	autoOn, _ := auto.Enabled()
	loadedSettings, _ := usage.LoadSettings(configFile)

	localAppData := os.Getenv("LOCALAPPDATA")
	if localAppData == "" {
		localAppData = os.TempDir()
	}
	wvDataPath := filepath.Join(localAppData, appName, "webview2")
	_ = os.MkdirAll(wvDataPath, 0o755)

	var (
		wv       *nativeWebView
		tr       *tray.Tray
		quitOnce sync.Once
	)

	updateTooltip := func() {
		if tr == nil {
			return
		}
		data, err := store.Query(usage.FilterParams{Range: "today", IncludeUnlinked: true}, time.Now())
		if err != nil {
			return
		}
		tr.SetTooltip(fmt.Sprintf("AI 会话用量助手 | 今日 %s (%d 会话)", formatTokensShort(data.Summary.Total), data.LinkedCount+data.UnlinkedCount))
	}

	var handleMessage func(raw string)
	handleMessage = func(raw string) {
		var req bridgeRequest
		if err := json.Unmarshal([]byte(raw), &req); err != nil {
			return
		}
		go func() {
			resp := bridgeResponse{ID: req.ID, OK: true}
			switch req.Action {
			case "query":
				var p usage.FilterParams
				_ = json.Unmarshal(req.Params, &p)
				data, err := store.Query(p, time.Now())
				if err != nil {
					resp.OK = false
					resp.Error = err.Error()
				} else {
					resp.Data = data
				}
			case "refresh":
				if err := store.Refresh(true); err != nil {
					resp.OK = false
					resp.Error = err.Error()
				} else {
					var p usage.FilterParams
					_ = json.Unmarshal(req.Params, &p)
					data, err := store.Query(p, time.Now())
					if err != nil {
						resp.OK = false
						resp.Error = err.Error()
					} else {
						resp.Data = data
						go updateTooltip()
					}
				}
			case "getSettings":
				saved, _ := usage.LoadSettings(configFile)
				paths := store.Paths()
				resp.Data = map[string]any{
					"settings":   saved,
					"defaults":   usage.DefaultPaths(),
					"paths":      paths,
					"configFile": configFile,
					"validation": usage.ValidatePaths(paths),
				}
			case "saveSettings":
				var next usage.AppSettings
				if err := json.Unmarshal(req.Params, &next); err != nil {
					resp.OK = false
					resp.Error = "参数格式错误"
					break
				}
				effective := next.EffectivePaths()
				validation := usage.ValidatePaths(effective)
				if !validation.OK {
					resp.OK = false
					resp.Error = validation.Errors[0]
					resp.Data = validation
					break
				}
				if err := usage.SaveSettings(configFile, next); err != nil {
					resp.OK = false
					resp.Error = "保存设置失败: " + err.Error()
					break
				}
				store.SetPaths(effective)
				if err := store.Refresh(true); err != nil {
					resp.OK = false
					resp.Error = "已保存设置，但重新读取数据失败: " + err.Error()
					break
				}
				resp.Data = map[string]any{
					"settings":   next,
					"defaults":   usage.DefaultPaths(),
					"paths":      effective,
					"configFile": configFile,
					"validation": validation,
				}
				go updateTooltip()
			case "resetSettings":
				if err := usage.SaveSettings(configFile, usage.AppSettings{}); err != nil {
					resp.OK = false
					resp.Error = "恢复默认失败: " + err.Error()
					break
				}
				effective := usage.DefaultPaths()
				store.SetPaths(effective)
				_ = store.Refresh(true)
				resp.Data = map[string]any{
					"settings":   usage.AppSettings{},
					"defaults":   effective,
					"paths":      effective,
					"configFile": configFile,
					"validation": usage.ValidatePaths(effective),
				}
				go updateTooltip()
			case "validateSettings":
				var next usage.AppSettings
				_ = json.Unmarshal(req.Params, &next)
				effective := next.EffectivePaths()
				resp.Data = usage.ValidatePaths(effective)
			case "getWindowState":
				enabled := wv.isTopmost()
				resp.Data = map[string]any{"alwaysOnTop": enabled}
			case "setAlwaysOnTop":
				var p struct {
					Enabled *bool `json:"enabled"`
				}
				if err := json.Unmarshal(req.Params, &p); err != nil || p.Enabled == nil {
					resp.OK = false
					resp.Error = "参数格式错误"
					break
				}
				enabled := *p.Enabled
				wv.dispatch(func() { wv.setTopmost(enabled) })
				saved, _ := usage.LoadSettings(configFile)
				saved.AlwaysOnTop = &enabled
				_ = usage.SaveSettings(configFile, saved)
				resp.Data = map[string]any{"alwaysOnTop": enabled}
			case "pickFolder":
				var p struct {
					Title   string `json:"title"`
					Initial string `json:"initial"`
				}
				_ = json.Unmarshal(req.Params, &p)
				path, err := pickFolder(wv, p.Title, p.Initial)
				if err != nil {
					resp.OK = false
					resp.Error = err.Error()
				} else {
					resp.Data = map[string]any{"path": path}
				}
			case "openSession":
				var p struct {
					ThreadID string `json:"threadId"`
				}
				if err := json.Unmarshal(req.Params, &p); err != nil || strings.TrimSpace(p.ThreadID) == "" {
					resp.OK = false
					resp.Error = "缺少会话 ID"
					break
				}
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				msg, err := store.OpenSession(ctx, p.ThreadID)
				cancel()
				if err != nil {
					resp.OK = false
					resp.Error = err.Error()
				} else {
					resp.Data = map[string]any{"message": msg}
				}
			case "previewSession":
				var p struct {
					ThreadID string `json:"threadId"`
					Limit    int    `json:"limit"`
				}
				if err := json.Unmarshal(req.Params, &p); err != nil || strings.TrimSpace(p.ThreadID) == "" {
					resp.OK = false
					resp.Error = "缺少会话 ID"
					break
				}
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				preview, err := store.PreviewSession(ctx, p.ThreadID, p.Limit)
				cancel()
				if err != nil {
					resp.OK = false
					resp.Error = err.Error()
				} else {
					resp.Data = preview
				}
			case "hide":
				wv.dispatch(func() { wv.hide() })
			default:
				resp.OK = false
				resp.Error = "unknown action: " + req.Action
			}
			wv.emit("response", resp)
		}()
	}

	var err error
	wv, err = newNativeWebView(windowTitle, 1240, 800, wvDataPath, startHidden, handleMessage)
	if err != nil {
		return err
	}
	wv.setWindowIconData(trayicon.EncodeICO(16), trayicon.EncodeICO(32))
	initialTopmost := loadedSettings.TopmostEnabled()
	wv.setTopmost(initialTopmost)

	persistTopmost := func(next bool) {
		saved, _ := usage.LoadSettings(configFile)
		saved.AlwaysOnTop = &next
		_ = usage.SaveSettings(configFile, saved)
		if tr != nil {
			tr.SetTopmost(next)
		}
	}
	wv.onTopmost = persistTopmost

	shutdown := func() {
		quitOnce.Do(func() {
			if tr != nil {
				tr.Close()
			}
			wv.dispatch(func() {
				wv.destroy()
			})
		})
	}

	tr = tray.New(tray.Callbacks{
		Title: "AI 会话用量助手",
		Toggle: func() {
			wv.dispatch(func() {
				wv.toggle()
			})
		},
		Refresh: func() {
			_ = store.Refresh(true)
			updateTooltip()
			wv.emit("refresh", map[string]any{"ts": time.Now().UnixMilli(), "source": "tray"})
		},
		ToggleAutoStart: func() {
			cur, _ := auto.Enabled()
			if err := auto.SetEnabled(!cur); err == nil {
				tr.SetAutoStart(!cur)
			}
		},
		ToggleTopmost: func() {
			wv.dispatch(func() {
				next := !wv.isTopmost()
				wv.setTopmost(next)
				persistTopmost(next)
			})
		},
		Exit: shutdown,
	})
	tr.SetAutoStart(autoOn)
	tr.SetTopmost(initialTopmost)

	ico := trayicon.DefaultICO()
	go func() {
		_ = tr.Run(ico)
	}()

	// Initial background load, tooltip update, and change detection.  The
	// window only re-queries when T3's cache files actually changed, so an
	// already-open window never stays stuck on an older snapshot.
	go func() {
		<-tr.Ready()
		_ = store.Refresh(true)
		updateTooltip()
		lastCacheMs := int64(0)
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			_ = store.Refresh(false)
			updateTooltip()
			data, err := store.Query(usage.FilterParams{Range: "today", IncludeUnlinked: true}, time.Now())
			if err != nil {
				continue
			}
			dataMs := data.Health.DataUpdatedMs
			if dataMs == 0 {
				dataMs = data.Health.ScanCacheUpdatedMs
			}
			if lastCacheMs != 0 && dataMs != lastCacheMs {
				if wv.isVisible() {
					wv.emit("refresh", map[string]any{"ts": time.Now().UnixMilli(), "source": "auto"})
				}
			}
			lastCacheMs = dataMs
		}
	}()

	wv.setHTML(ui.IndexHTML)
	wv.run()
	return nil
}

func formatTokensShort(n int64) string {
	switch {
	case n >= 1_000_000_000:
		return fmt.Sprintf("%.2fB", float64(n)/1e9)
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1_000:
		return fmt.Sprintf("%.1fK", float64(n)/1e3)
	default:
		return fmt.Sprintf("%d", n)
	}
}
