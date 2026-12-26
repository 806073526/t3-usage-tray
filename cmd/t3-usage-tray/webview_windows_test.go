package main

import (
	"testing"
	"unsafe"
)

type fakeWebViewCtrl struct {
	hasCtrl    bool
	resizes    int
	moveNotify int
}

func (f *fakeWebViewCtrl) HasController() bool { return f.hasCtrl }
func (f *fakeWebViewCtrl) Resize()             { f.resizes++ }
func (f *fakeWebViewCtrl) NotifyParentWindowPositionChanged() error {
	f.moveNotify++
	return nil
}

func TestDispatchNativeWindowMessageResizeMoveDPI(t *testing.T) {
	ctrl := &fakeWebViewCtrl{hasCtrl: true}

	// WM_SIZE normal/maximized triggers Resize
	handled, ret := dispatchNativeWindowMessage(ctrl, 1, wmSize, 0, 0, nil, nil, nil)
	if !handled || ret != 0 || ctrl.resizes != 1 {
		t.Fatalf("WM_SIZE normal: handled=%v ret=%d resizes=%d", handled, ret, ctrl.resizes)
	}

	// WM_SIZE with SIZE_MINIMIZED must NOT resize
	handled, ret = dispatchNativeWindowMessage(ctrl, 1, wmSize, sizeMinimized, 0, nil, nil, nil)
	if !handled || ret != 0 || ctrl.resizes != 1 {
		t.Fatalf("WM_SIZE minimized should skip resize: resizes=%d", ctrl.resizes)
	}

	// WM_MOVE notifies WebView2 parent position changed
	handled, ret = dispatchNativeWindowMessage(ctrl, 1, wmMove, 0, 0, nil, nil, nil)
	if !handled || ret != 0 || ctrl.moveNotify != 1 {
		t.Fatalf("WM_MOVE: handled=%v moveNotify=%d", handled, ctrl.moveNotify)
	}

	// WM_MOVING notifies WebView2 and falls through to DefWindowProcW (handled=false)
	handled, _ = dispatchNativeWindowMessage(ctrl, 1, wmMoving, 0, 0, nil, nil, nil)
	if handled || ctrl.moveNotify != 2 {
		t.Fatalf("WM_MOVING: handled=%v moveNotify=%d", handled, ctrl.moveNotify)
	}

	// WM_DPICHANGED applies suggested RECT and resizes WebView2
	suggested := winRect{left: 100, top: 80, right: 1340, bottom: 880}
	var gotRect winRect
	handled, ret = dispatchNativeWindowMessage(
		ctrl,
		42,
		wmDpiChanged,
		0,
		uintptr(unsafe.Pointer(&suggested)),
		func(hwnd uintptr, r winRect) {
			if hwnd != 42 {
				t.Fatalf("unexpected hwnd %d", hwnd)
			}
			gotRect = r
		},
		nil,
		nil,
	)
	if !handled || ret != 0 || gotRect != suggested || ctrl.resizes != 2 || ctrl.moveNotify != 3 {
		t.Fatalf("WM_DPICHANGED failed: handled=%v gotRect=%+v resizes=%d moveNotify=%d", handled, gotRect, ctrl.resizes, ctrl.moveNotify)
	}
}
