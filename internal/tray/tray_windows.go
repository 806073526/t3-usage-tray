package tray

import (
	"errors"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"

	"t3usagetray/internal/trayicon"
)

const (
	wmDestroy       = 0x0002
	wmClose         = 0x0010
	wmContextMenu   = 0x007B
	wmLButtonUp     = 0x0202
	wmLButtonDblClk = 0x0203
	wmRButtonUp     = 0x0205
	ninSelect       = 0x0400
	ninKeySelect    = 0x0401
	wmApp           = 0x8000
	wmTrayCallback  = wmApp + 1
	wmTrayExit      = wmApp + 3
	trayWindowClass = "T3UsageTrayWindow"

	nimAdd     = 0x00000000
	nimModify  = 0x00000001
	nimDelete  = 0x00000002
	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004

	mfString    = 0x00000000
	mfChecked   = 0x00000008
	mfSeparator = 0x00000800

	tpmLeftAlign   = 0x0000
	tpmRightButton = 0x0002
	tpmReturnCmd   = 0x0100
	tpmNoNotify    = 0x0080

	idOpen      = 1001
	idRefresh   = 1002
	idAutoStart = 1003
	idExit      = 1004
	idTopmost   = 1005
)

var (
	modUser32Tray                   = windows.NewLazySystemDLL("user32.dll")
	modShell32Tray                  = windows.NewLazySystemDLL("shell32.dll")
	modKernel32Tray                 = windows.NewLazySystemDLL("kernel32.dll")
	procRegisterClassExW            = modUser32Tray.NewProc("RegisterClassExW")
	procCreateWindowExW             = modUser32Tray.NewProc("CreateWindowExW")
	procDestroyWindow               = modUser32Tray.NewProc("DestroyWindow")
	procDefWindowProcW              = modUser32Tray.NewProc("DefWindowProcW")
	procGetMessageW                 = modUser32Tray.NewProc("GetMessageW")
	procTranslateMessage            = modUser32Tray.NewProc("TranslateMessage")
	procDispatchMessageW            = modUser32Tray.NewProc("DispatchMessageW")
	procPostQuitMessage             = modUser32Tray.NewProc("PostQuitMessage")
	procPostMessageW                = modUser32Tray.NewProc("PostMessageW")
	procSetForegroundWindow         = modUser32Tray.NewProc("SetForegroundWindow")
	procGetCursorPos                = modUser32Tray.NewProc("GetCursorPos")
	procCreatePopupMenu             = modUser32Tray.NewProc("CreatePopupMenu")
	procAppendMenuW                 = modUser32Tray.NewProc("AppendMenuW")
	procTrackPopupMenu              = modUser32Tray.NewProc("TrackPopupMenu")
	procDestroyMenu                 = modUser32Tray.NewProc("DestroyMenu")
	procShellNotifyIconW            = modShell32Tray.NewProc("Shell_NotifyIconW")
	procGetModuleHandleW            = modKernel32Tray.NewProc("GetModuleHandleW")
	procChangeWindowMessageFilterEx = modUser32Tray.NewProc("ChangeWindowMessageFilterEx")
)

type point struct {
	x int32
	y int32
}

type msg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      point
	private uint32
}

type wndClassEx struct {
	size       uint32
	style      uint32
	wndProc    uintptr
	clsExtra   int32
	wndExtra   int32
	instance   uintptr
	icon       uintptr
	cursor     uintptr
	background uintptr
	menuName   *uint16
	className  *uint16
	iconSm     uintptr
}

type notifyIconData struct {
	size            uint32
	hwnd            uintptr
	id              uint32
	flags           uint32
	callbackMessage uint32
	icon            uintptr
	tip             [128]uint16
	state           uint32
	stateMask       uint32
	info            [256]uint16
	version         uint32
	infoTitle       [64]uint16
	infoFlags       uint32
	guidItem        [16]byte
	balloonIcon     uintptr
}

type Callbacks struct {
	Title           string
	Toggle          func()
	Refresh         func()
	ToggleAutoStart func()
	ToggleTopmost   func()
	Exit            func()
}

type Tray struct {
	mu        sync.Mutex
	hwnd      uintptr
	ready     chan struct{}
	readyOnce sync.Once
	callbacks Callbacks
	icon      windows.Handle
	autoOn    bool
	topmostOn bool
	tip       string
}

func New(callbacks Callbacks) *Tray {
	if callbacks.Title == "" {
		callbacks.Title = "AI 会话用量助手"
	}
	return &Tray{
		callbacks: callbacks,
		ready:     make(chan struct{}),
		tip:       callbacks.Title,
	}
}

func (t *Tray) Ready() <-chan struct{} {
	return t.ready
}

func (t *Tray) Run(ico []byte) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	iconHandle, err := trayicon.LoadIcon(ico)
	if err != nil {
		return err
	}
	defer trayicon.DestroyIcon(iconHandle)

	t.mu.Lock()
	t.icon = iconHandle
	t.mu.Unlock()

	hinst, _, _ := procGetModuleHandleW.Call(0)
	className, _ := windows.UTF16PtrFromString(trayWindowClass)
	title, _ := windows.UTF16PtrFromString(t.callbacks.Title)
	proc := windows.NewCallback(t.wndProc)
	wc := wndClassEx{
		size:      uint32(unsafe.Sizeof(wndClassEx{})),
		wndProc:   proc,
		instance:  hinst,
		className: className,
	}
	if atom, _, errno := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); atom == 0 {
		return errors.New("注册托盘窗口类失败：" + errno.Error())
	}
	hwnd, _, errno := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(className)), uintptr(unsafe.Pointer(title)), 0, 0, 0, 0, 0, 0, 0, hinst, 0)
	if hwnd == 0 {
		return errors.New("创建托盘窗口失败：" + errno.Error())
	}
	defer func() {
		t.mu.Lock()
		t.hwnd = 0
		t.mu.Unlock()
		procDestroyWindow.Call(hwnd)
	}()

	t.mu.Lock()
	t.hwnd = hwnd
	tip := t.tip
	t.mu.Unlock()

	for _, m := range []uintptr{0x004A, 0x0049, wmTrayCallback} {
		procChangeWindowMessageFilterEx.Call(hwnd, m, 1, 0)
	}

	nid := notifyIconData{
		size:            uint32(unsafe.Sizeof(notifyIconData{})),
		hwnd:            hwnd,
		id:              1,
		flags:           nifMessage | nifIcon | nifTip,
		callbackMessage: wmTrayCallback,
		icon:            uintptr(iconHandle),
	}
	copy(nid.tip[:], windows.StringToUTF16(truncateTip(tip)))
	if ok, _, errno := procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid))); ok == 0 {
		return errors.New("添加托盘图标失败：" + errno.Error())
	}
	defer func() { procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid))) }()

	t.readyOnce.Do(func() { close(t.ready) })

	var m msg
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
	return nil
}

func (t *Tray) wndProc(hwnd, message, wParam, lParam uintptr) uintptr {
	switch message {
	case wmTrayCallback:
		switch lParam & 0xFFFF {
		case wmLButtonUp, wmLButtonDblClk, ninSelect, ninKeySelect:
			t.invoke(t.callbacks.Toggle)
		case wmRButtonUp, wmContextMenu:
			t.showMenu()
		}
		return 0
	case wmClose, wmTrayExit, wmDestroy:
		procPostQuitMessage.Call(0)
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, message, wParam, lParam)
	return r
}

func (t *Tray) invoke(fn func()) {
	if fn != nil {
		go fn()
	}
}

func (t *Tray) showMenu() {
	hMenu, _, _ := procCreatePopupMenu.Call()
	if hMenu == 0 {
		return
	}
	defer procDestroyMenu.Call(hMenu)

	t.mu.Lock()
	autoOn := t.autoOn
	topmostOn := t.topmostOn
	t.mu.Unlock()

	appendMenu(hMenu, mfString, idOpen, "显示 / 隐藏面板")
	appendMenu(hMenu, mfString, idRefresh, "刷新用量数据")
	appendMenu(hMenu, mfSeparator, 0, "")
	autoFlags := uintptr(mfString)
	if autoOn {
		autoFlags |= mfChecked
	}
	appendMenu(hMenu, autoFlags, idAutoStart, "开机自启")
	pinFlags := uintptr(mfString)
	if topmostOn {
		pinFlags |= mfChecked
	}
	appendMenu(hMenu, pinFlags, idTopmost, "窗口置顶")
	appendMenu(hMenu, mfSeparator, 0, "")
	appendMenu(hMenu, mfString, idExit, "退出")

	pt := point{}
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procSetForegroundWindow.Call(t.hwnd)
	cmd, _, _ := procTrackPopupMenu.Call(hMenu, tpmLeftAlign|tpmRightButton|tpmReturnCmd|tpmNoNotify, uintptr(pt.x), uintptr(pt.y), 0, t.hwnd, 0)
	procPostMessageW.Call(t.hwnd, 0, 0, 0)

	switch cmd {
	case idOpen:
		t.invoke(t.callbacks.Toggle)
	case idRefresh:
		t.invoke(t.callbacks.Refresh)
	case idAutoStart:
		t.invoke(t.callbacks.ToggleAutoStart)
	case idTopmost:
		t.invoke(t.callbacks.ToggleTopmost)
	case idExit:
		t.invoke(t.callbacks.Exit)
	}
}

func appendMenu(menu, flags, id uintptr, text string) {
	ptr, _ := windows.UTF16PtrFromString(text)
	procAppendMenuW.Call(menu, flags, id, uintptr(unsafe.Pointer(ptr)))
}

func (t *Tray) SetAutoStart(enabled bool) {
	t.mu.Lock()
	t.autoOn = enabled
	t.mu.Unlock()
}

func (t *Tray) SetTopmost(enabled bool) {
	t.mu.Lock()
	t.topmostOn = enabled
	t.mu.Unlock()
}

func (t *Tray) SetTooltip(tip string) {
	t.mu.Lock()
	t.tip = tip
	hwnd := t.hwnd
	icon := t.icon
	t.mu.Unlock()
	if hwnd == 0 || icon == 0 {
		return
	}
	nid := notifyIconData{
		size:  uint32(unsafe.Sizeof(notifyIconData{})),
		hwnd:  hwnd,
		id:    1,
		flags: nifTip,
	}
	copy(nid.tip[:], windows.StringToUTF16(truncateTip(tip)))
	procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
}

func (t *Tray) Close() {
	t.mu.Lock()
	hwnd := t.hwnd
	t.mu.Unlock()
	if hwnd != 0 {
		procPostMessageW.Call(hwnd, wmTrayExit, 0, 0)
	}
}

func truncateTip(s string) string {
	r := []rune(s)
	if len(r) > 120 {
		return string(r[:120])
	}
	return s
}
