package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"unsafe"

	"github.com/jchv/go-webview2/pkg/edge"
	"golang.org/x/sys/windows"

	"os/exec"
	"strings"
	"syscall"
	"t3usagetray/internal/trayicon"
)

const (
	cwUseDefault = 0x80000000

	smCxScreen = 0
	smCyScreen = 1

	wsOverlappedWindow = 0x00CF0000

	wmDestroy    = 0x0002
	wmMove       = 0x0003
	wmSize       = 0x0005
	wmClose      = 0x0010
	wmQuit       = 0x0012
	wmShowWindow = 0x0018
	wmMoving     = 0x0216
	wmDpiChanged = 0x02E0
	wmApp        = 0x8000

	sizeMinimized = 1

	swHide    = 0
	swShow    = 5
	swRestore = 9

	waInactive = 0
	gaRoot     = 2

	gwlExStyle      = ^uintptr(19) // -20 (cast to int32 in Win32)
	wsExTopmost     = 0x00000008
	swpNoSize       = 0x0001
	swpNoMove       = 0x0002
	swpNoZOrder     = 0x0004
	swpFrameChanged = 0x0020
	swpNoActivate   = 0x0010
	swpShowWindow   = 0x0040

	wmSetIcon = 0x0080
	iconSmall = 0
	iconBig   = 1
)

var (
	modUser32Main               = windows.NewLazySystemDLL("user32.dll")
	modKernel32Main             = windows.NewLazySystemDLL("kernel32.dll")
	procRegisterClassExW        = modUser32Main.NewProc("RegisterClassExW")
	procCreateWindowExW         = modUser32Main.NewProc("CreateWindowExW")
	procDefWindowProcW          = modUser32Main.NewProc("DefWindowProcW")
	procGetMessageW             = modUser32Main.NewProc("GetMessageW")
	procTranslateMessage        = modUser32Main.NewProc("TranslateMessage")
	procDispatchMessageW        = modUser32Main.NewProc("DispatchMessageW")
	procPostQuitMessage         = modUser32Main.NewProc("PostQuitMessage")
	procPostThreadMessageW      = modUser32Main.NewProc("PostThreadMessageW")
	procSetFocus                = modUser32Main.NewProc("SetFocus")
	procGetSystemMetrics        = modUser32Main.NewProc("GetSystemMetrics")
	procGetAncestor             = modUser32Main.NewProc("GetAncestor")
	procIsDialogMessageW        = modUser32Main.NewProc("IsDialogMessageW")
	procGetCurrentThreadID      = modKernel32Main.NewProc("GetCurrentThreadId")
	procGetModuleHandleW        = modKernel32Main.NewProc("GetModuleHandleW")
	procRedrawWindow            = modUser32Main.NewProc("RedrawWindow")
	procShowWindow              = modUser32Main.NewProc("ShowWindow")
	procUpdateWindow            = modUser32Main.NewProc("UpdateWindow")
	procIsWindowVisible         = modUser32Main.NewProc("IsWindowVisible")
	procIsIconic                = modUser32Main.NewProc("IsIconic")
	procDestroyWindow           = modUser32Main.NewProc("DestroyWindow")
	procSetForegroundWindowMain = modUser32Main.NewProc("SetForegroundWindow")
	procFindWindowW             = modUser32Main.NewProc("FindWindowW")
	procCreateMutexW            = modKernel32Main.NewProc("CreateMutexW")
	procEnumChildWindows        = modUser32Main.NewProc("EnumChildWindows")
	procSendMessageW            = modUser32Main.NewProc("SendMessageW")
	procSetWindowPos            = modUser32Main.NewProc("SetWindowPos")
	procGetWindowLongPtrW       = modUser32Main.NewProc("GetWindowLongPtrW")
	procSetWindowLongPtrW       = modUser32Main.NewProc("SetWindowLongPtrW")
	nativeWindowProcCallback    = windows.NewCallback(nativeWindowProc)
	showChildCallback           = windows.NewCallback(func(hwnd, _ uintptr) uintptr {
		procShowWindow.Call(hwnd, swShow)
		return 1
	})
)

type winPoint struct {
	x int32
	y int32
}

type winRect struct {
	left   int32
	top    int32
	right  int32
	bottom int32
}

type webViewController interface {
	HasController() bool
	Resize()
	NotifyParentWindowPositionChanged() error
}

type edgeChromiumAdapter struct {
	chromium *edge.Chromium
}

func (a edgeChromiumAdapter) HasController() bool {
	return a.chromium != nil && a.chromium.GetController() != nil
}

func (a edgeChromiumAdapter) Resize() {
	if a.chromium != nil {
		a.chromium.Resize()
	}
}

func (a edgeChromiumAdapter) NotifyParentWindowPositionChanged() error {
	if a.chromium == nil {
		return nil
	}
	return a.chromium.NotifyParentWindowPositionChanged()
}

type winMsg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      winPoint
	private uint32
}

type wndClassExW struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cnClsExtra    int32
	cbWndExtra    int32
	hInstance     uintptr
	hIcon         uintptr
	hCursor       uintptr
	hbrBackground uintptr
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       uintptr
}

type nativeWebView struct {
	hwnd       uintptr
	mainThread uintptr
	chromium   *edge.Chromium
	m          sync.Mutex
	dispatchq  []func()
	onMessage  func(string)
	topmost    bool
	onTopmost  func(bool)
}

var (
	nativeViewsMu sync.RWMutex
	nativeViews   = map[uintptr]*nativeWebView{}
)

func getNativeView(hwnd uintptr) *nativeWebView {
	nativeViewsMu.RLock()
	defer nativeViewsMu.RUnlock()
	return nativeViews[hwnd]
}

func setNativeView(hwnd uintptr, view *nativeWebView) {
	nativeViewsMu.Lock()
	defer nativeViewsMu.Unlock()
	if view == nil {
		delete(nativeViews, hwnd)
		return
	}
	nativeViews[hwnd] = view
}

func newNativeWebView(title string, width, height int, dataPath string, startHidden bool, onMessage func(string)) (*nativeWebView, error) {
	chromium := edge.NewChromium()
	view := &nativeWebView{
		chromium:  chromium,
		onMessage: onMessage,
	}
	view.mainThread, _, _ = procGetCurrentThreadID.Call()
	chromium.DataPath = dataPath
	chromium.SetPermission(edge.CoreWebView2PermissionKindClipboardRead, edge.CoreWebView2PermissionStateAllow)
	chromium.MessageCallback = func(msg string) {
		if view.onMessage != nil {
			view.onMessage(msg)
		}
	}

	hinst, _, _ := procGetModuleHandleW.Call(0)
	className, _ := windows.UTF16PtrFromString("T3UsageWebViewClass")
	wc := wndClassExW{
		cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		hInstance:     hinst,
		lpszClassName: className,
		lpfnWndProc:   nativeWindowProcCallback,
	}
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

	if width <= 0 {
		width = 1220
	}
	if height <= 0 {
		height = 780
	}
	screenW, _, _ := procGetSystemMetrics.Call(smCxScreen)
	screenH, _, _ := procGetSystemMetrics.Call(smCyScreen)
	posX := uintptr(cwUseDefault)
	posY := uintptr(cwUseDefault)
	if int(screenW) > width && int(screenH) > height {
		posX = uintptr((int(screenW) - width) / 2)
		posY = uintptr((int(screenH) - height) / 2)
	}

	windowName, _ := windows.UTF16PtrFromString(title)
	hwnd, _, err := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(windowName)),
		wsOverlappedWindow,
		posX,
		posY,
		uintptr(width),
		uintptr(height),
		0,
		0,
		hinst,
		0,
	)
	if hwnd == 0 {
		return nil, fmt.Errorf("创建主窗口失败：%w", err)
	}
	view.hwnd = hwnd
	setNativeView(hwnd, view)

	if startHidden {
		procShowWindow.Call(hwnd, swHide)
	} else {
		procShowWindow.Call(hwnd, swShow)
		procUpdateWindow.Call(hwnd)
		procSetFocus.Call(hwnd)
	}

	if !chromium.Embed(hwnd) {
		setNativeView(hwnd, nil)
		procDestroyWindow.Call(hwnd)
		return nil, errors.New("无法初始化 Microsoft Edge WebView2")
	}
	settings, err := chromium.GetSettings()
	if err != nil {
		setNativeView(hwnd, nil)
		procDestroyWindow.Call(hwnd)
		return nil, fmt.Errorf("读取 WebView2 设置失败：%w", err)
	}
	_ = settings.PutAreDefaultContextMenusEnabled(true)
	_ = settings.PutAreDevToolsEnabled(true)
	chromium.Resize()
	if startHidden {
		_ = chromium.Hide()
	}
	return view, nil
}

func nativeWindowProc(hwnd, msg, wp, lp uintptr) uintptr {
	view := getNativeView(hwnd)
	if view == nil {
		r, _, _ := procDefWindowProcW.Call(hwnd, msg, wp, lp)
		return r
	}
	var ctrl webViewController
	if view.chromium != nil {
		ctrl = edgeChromiumAdapter{chromium: view.chromium}
	}
	handled, ret := dispatchNativeWindowMessage(
		ctrl,
		hwnd,
		msg,
		wp,
		lp,
		func(h uintptr, rect winRect) {
			w := rect.right - rect.left
			ht := rect.bottom - rect.top
			procSetWindowPos.Call(h, 0, uintptr(rect.left), uintptr(rect.top), uintptr(w), uintptr(ht), swpNoZOrder|swpNoActivate)
		},
		func() { view.hide() },
		func() {
			setNativeView(hwnd, nil)
			procPostQuitMessage.Call(0)
		},
	)
	if handled {
		return ret
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, msg, wp, lp)
	return r
}

func dispatchNativeWindowMessage(
	ctrl webViewController,
	hwnd, msg, wp, lp uintptr,
	applySuggestedRect func(hwnd uintptr, rect winRect),
	onHide func(),
	onDestroy func(),
) (handled bool, result uintptr) {
	switch msg {
	case wmSize:
		if wp != sizeMinimized && ctrl != nil && ctrl.HasController() {
			ctrl.Resize()
		}
		return true, 0
	case wmMove:
		if ctrl != nil && ctrl.HasController() {
			_ = ctrl.NotifyParentWindowPositionChanged()
		}
		return true, 0
	case wmMoving:
		if ctrl != nil && ctrl.HasController() {
			_ = ctrl.NotifyParentWindowPositionChanged()
		}
		return false, 0
	case wmDpiChanged:
		if lp != 0 && applySuggestedRect != nil {
			rect := *(*winRect)(unsafe.Pointer(lp))
			applySuggestedRect(hwnd, rect)
		}
		if ctrl != nil && ctrl.HasController() {
			ctrl.Resize()
			_ = ctrl.NotifyParentWindowPositionChanged()
		}
		return true, 0
	case wmClose:
		// The title-bar close button must hide to the tray, not quit: only the
		// tray menu's "退出" action destroys the window and exits.
		if onHide != nil {
			onHide()
		}
		return true, 0
	case wmQuit:
		return true, 0
	case wmDestroy:
		if onDestroy != nil {
			onDestroy()
		}
		return true, 0
	default:
		return false, 0
	}
}

func (v *nativeWebView) syncVisible() {
	procEnumChildWindows.Call(v.hwnd, showChildCallback, 0)
	if v.chromium.GetController() != nil {
		_ = v.chromium.Show()
		v.chromium.Resize()
		_ = v.chromium.NotifyParentWindowPositionChanged()
	}
	const rdwInvalidateEraseAllChildren = 0x0001 | 0x0004 | 0x0080 | 0x0100
	procRedrawWindow.Call(v.hwnd, 0, 0, rdwInvalidateEraseAllChildren)
}

func (v *nativeWebView) isVisible() bool {
	if v.hwnd == 0 {
		return false
	}
	vis, _, _ := procIsWindowVisible.Call(v.hwnd)
	return vis != 0
}

func (v *nativeWebView) show() {
	if v.hwnd == 0 {
		return
	}
	if iconic, _, _ := procIsIconic.Call(v.hwnd); iconic != 0 {
		procShowWindow.Call(v.hwnd, swRestore)
	} else {
		procShowWindow.Call(v.hwnd, swShow)
	}
	v.syncVisible()
	procUpdateWindow.Call(v.hwnd)
	// Re-assert the saved z-order state whenever the window is shown, since
	// Windows may drop the topmost z-order bit while a window is hidden.
	v.setTopmost(v.topmost)
	procSetForegroundWindowMain.Call(v.hwnd)
	v.chromium.Focus()
}

func (v *nativeWebView) hide() {
	if v.chromium.GetController() != nil {
		_ = v.chromium.Hide()
	}
	procShowWindow.Call(v.hwnd, swHide)
}

func (v *nativeWebView) toggle() {
	if v.isVisible() {
		v.hide()
	} else {
		v.show()
	}
}

// setTopmost switches the main window between always-on-top and normal
// z-order.  It intentionally never activates or resizes the window so toggling
// while hidden in the tray cannot pop the panel open.
func (v *nativeWebView) setTopmost(enabled bool) {
	if v.hwnd == 0 {
		return
	}
	v.topmost = enabled
	exStyle, _, _ := procGetWindowLongPtrW.Call(v.hwnd, gwlExStyle)
	if enabled {
		exStyle |= wsExTopmost
	} else {
		exStyle &^= wsExTopmost
	}
	procSetWindowLongPtrW.Call(v.hwnd, gwlExStyle, exStyle)
	insertAfter := ^uintptr(1) // HWND_NOTOPMOST (-2)
	if enabled {
		insertAfter = ^uintptr(0) // HWND_TOPMOST (-1)
	}
	flags := uintptr(swpNoSize | swpNoMove | swpNoActivate | swpFrameChanged)
	if enabled && v.isVisible() {
		flags |= swpShowWindow
	}
	procSetWindowPos.Call(v.hwnd, insertAfter, 0, 0, 0, 0, flags)
}

func (v *nativeWebView) isTopmost() bool {
	if v.hwnd == 0 {
		return false
	}
	exStyle, _, _ := procGetWindowLongPtrW.Call(v.hwnd, gwlExStyle)
	return exStyle&wsExTopmost != 0
}

// setWindowIconData installs an in-memory ICO as both the small and large
// window icons so the title bar and taskbar match the tray icon exactly.
func (v *nativeWebView) setWindowIconData(smallICO, bigICO []byte) {
	if v.hwnd == 0 || (len(smallICO) == 0 && len(bigICO) == 0) {
		return
	}
	if len(smallICO) > 0 {
		if hIcon, err := trayicon.LoadIcon(smallICO); err == nil && hIcon != 0 {
			procSendMessageW.Call(v.hwnd, wmSetIcon, iconSmall, uintptr(hIcon))
		}
	}
	if len(bigICO) > 0 {
		if hIcon, err := trayicon.LoadIcon(bigICO); err == nil && hIcon != 0 {
			procSendMessageW.Call(v.hwnd, wmSetIcon, iconBig, uintptr(hIcon))
		}
	}
}

func (v *nativeWebView) dispatch(fn func()) {
	v.m.Lock()
	v.dispatchq = append(v.dispatchq, fn)
	v.m.Unlock()
	procPostThreadMessageW.Call(v.mainThread, wmApp, 0, 0)
}

func (v *nativeWebView) setHTML(html string) {
	v.chromium.NavigateToString(html)
}

func (v *nativeWebView) eval(js string) {
	v.chromium.Eval(js)
}

func (v *nativeWebView) emit(event string, payload any) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	evRaw, _ := json.Marshal(event)
	js := fmt.Sprintf("window.__onHostEvent && window.__onHostEvent(%s, %s);", string(evRaw), string(raw))
	v.dispatch(func() {
		v.eval(js)
	})
}

func (v *nativeWebView) destroy() {
	if v.hwnd != 0 {
		procDestroyWindow.Call(v.hwnd)
	}
}

// pickFolder shows the standard Windows folder picker (owned by the WebView
// window) and returns the selected path.  It uses the built-in Shell.Application
// COM object through PowerShell in STA mode so no extra Go dependencies are
// needed and the dialog inherits the user's normal Explorer look.
func pickFolder(wv *nativeWebView, title, initial string) (string, error) {
	if title == "" {
		title = "选择文件夹"
	}
	script := `$shell = New-Object -ComObject Shell.Application
$folder = $null
$initial = $env:T3_PICK_INITIAL
if ($initial -and (Test-Path -LiteralPath $initial)) { $folder = $shell.Namespace($initial) }
$result = $shell.BrowseForFolder(0, $env:T3_PICK_TITLE, 0x0011, $folder)
if ($result -ne $null) { Write-Output $result.Self.Path }`
	cmd := exec.Command("powershell", "-NoProfile", "-STA", "-WindowStyle", "Hidden", "-Command", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	cmd.Env = append(cmd.Environ(), "T3_PICK_TITLE="+title, "T3_PICK_INITIAL="+initial)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	path := strings.TrimSpace(string(out))
	return path, nil
}

func (v *nativeWebView) run() {
	var m winMsg
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			return
		}
		if m.message == wmApp {
			v.m.Lock()
			q := append([]func(){}, v.dispatchq...)
			v.dispatchq = nil
			v.m.Unlock()
			for _, fn := range q {
				fn()
			}
			continue
		}
		if m.message == wmQuit {
			return
		}
		root, _, _ := procGetAncestor.Call(m.hwnd, gaRoot)
		if handled, _, _ := procIsDialogMessageW.Call(root, uintptr(unsafe.Pointer(&m))); handled != 0 {
			continue
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}
