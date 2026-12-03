//go:build windows

// Package tray 用纯 Win32 调用实现 Windows 托盘图标（无第三方依赖）。
package tray

import (
	"runtime"
	"syscall"
	"unsafe"
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	shell32  = syscall.NewLazyDLL("shell32.dll")

	pRegisterClassExW    = user32.NewProc("RegisterClassExW")
	pCreateWindowExW     = user32.NewProc("CreateWindowExW")
	pDefWindowProcW      = user32.NewProc("DefWindowProcW")
	pDestroyWindow       = user32.NewProc("DestroyWindow")
	pGetMessageW         = user32.NewProc("GetMessageW")
	pTranslateMessage    = user32.NewProc("TranslateMessage")
	pDispatchMessageW    = user32.NewProc("DispatchMessageW")
	pPostQuitMessage     = user32.NewProc("PostQuitMessage")
	pCreatePopupMenu     = user32.NewProc("CreatePopupMenu")
	pDestroyMenu         = user32.NewProc("DestroyMenu")
	pAppendMenuW         = user32.NewProc("AppendMenuW")
	pTrackPopupMenu      = user32.NewProc("TrackPopupMenu")
	pSetForegroundWindow = user32.NewProc("SetForegroundWindow")
	pGetCursorPos        = user32.NewProc("GetCursorPos")
	pLoadIconW           = user32.NewProc("LoadIconW")
	pMessageBoxW         = user32.NewProc("MessageBoxW")
	pPostMessageW        = user32.NewProc("PostMessageW")
	pGetModuleHandleW    = kernel32.NewProc("GetModuleHandleW")
	pShellNotifyIconW    = shell32.NewProc("Shell_NotifyIconW")
)

const (
	wmDestroy      = 0x0002
	wmCommand      = 0x0111
	wmApp          = 0x8000
	wmLButtonUp    = 0x0202
	wmRButtonUp    = 0x0205
	wmTrayMsg      = wmApp + 1
	csDblClks      = 0x0008
	niFMessage     = 0x0001
	niFIcon        = 0x0002
	niFTip         = 0x0004
	nimAdd         = 0
	nimModify      = 1
	nimDelete      = 2
	mfString       = 0x0000
	tpmReturnCmd   = 0x0100
	idiApplication = 32512
	mbOK           = 0x0
	mbIconInfo     = 0x40
)

type wndClassEx struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     syscall.Handle
	hIcon         syscall.Handle
	hCursor       syscall.Handle
	hbrBackground syscall.Handle
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       syscall.Handle
}

type point struct{ x, y int32 }

type msgStruct struct {
	hwnd    syscall.Handle
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      point
}

type notifyIconData struct {
	cbSize           uint32
	hWnd             syscall.Handle
	uID              uint32
	uFlags           uint32
	uCallbackMessage uint32
	hIcon            syscall.Handle
	szTip            [128]uint16
	dwState          uint32
	dwStateMask      uint32
	szInfo           [256]uint16
	uVersion         uint32
	szInfoTitle      [64]uint16
	dwInfoFlags      uint32
	guidItem         [16]byte
	hBalloonIcon     syscall.Handle
}

var (
	statusFn func() string
	exitFn   func()
	trayHwnd syscall.Handle
	iconData notifyIconData
	callback uintptr
)

func utf16(s string) []uint16 {
	r := syscall.StringToUTF16(s)
	return r
}

// Start 创建托盘图标并进入消息循环（阻塞，建议在独立 goroutine 调用）。
func Start(tip string, status func() string, onExit func(), logf func(string, ...any)) {
	statusFn = status
	exitFn = onExit
	go func() {
		defer func() {
			// 任何界面异常都不能影响主程序运行
			recover()
		}()
		runtime.LockOSThread()
		run(tip, logf)
	}()
}

func run(tip string, logf func(string, ...any)) {
	hInst, _, _ := pGetModuleHandleW.Call(0)
	className := utf16("lynetTrayWnd")
	callback = syscall.NewCallback(wndProc)

	wc := wndClassEx{
		style:         csDblClks,
		lpfnWndProc:   callback,
		hInstance:     syscall.Handle(hInst),
		lpszClassName: &className[0],
	}
	wc.cbSize = uint32(unsafe.Sizeof(wc))
	if r, _, _ := pRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		logf("托盘：注册窗口类失败")
		return
	}
	hwnd, _, _ := pCreateWindowExW.Call(
		0, uintptr(unsafe.Pointer(&className[0])), uintptr(unsafe.Pointer(&className[0])),
		0, 0, 0, 0, 0, 0, 0, hInst, 0)
	if hwnd == 0 {
		logf("托盘：创建窗口失败")
		return
	}
	trayHwnd = syscall.Handle(hwnd)

	icon, _, _ := pLoadIconW.Call(0, uintptr(idiApplication))

	iconData = notifyIconData{
		hWnd:             trayHwnd,
		uID:              1,
		uFlags:           niFMessage | niFIcon | niFTip,
		uCallbackMessage: wmTrayMsg,
		hIcon:            syscall.Handle(icon),
	}
	t := utf16(tip)
	copy(iconData.szTip[:], t)
	iconData.cbSize = uint32(unsafe.Sizeof(iconData))
	if r, _, _ := pShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&iconData))); r == 0 {
		logf("托盘：Shell_NotifyIcon 失败")
		return
	}
	logf("托盘图标已就绪")

	var m msgStruct
	for {
		r, _, _ := pGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		pTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		pDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
	pShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&iconData)))
}

func wndProc(hwnd, uMsg, wParam, lParam uintptr) uintptr {
	switch uMsg {
	case wmTrayMsg:
		switch lParam & 0xffff {
		case wmRButtonUp, wmLButtonUp:
			showMenu(hwnd)
			return 0
		}
	case wmCommand:
		switch wParam & 0xffff {
		case 1001:
			if statusFn != nil {
				title := utf16("lynet")
				body := utf16(statusFn())
				pMessageBoxW.Call(0, uintptr(unsafe.Pointer(&body[0])), uintptr(unsafe.Pointer(&title[0])), mbOK|mbIconInfo)
			}
			return 0
		case 1002:
			if exitFn != nil {
				go exitFn()
			}
			return 0
		}
	case wmDestroy:
		pPostQuitMessage.Call(0)
		return 0
	}
	r, _, _ := pDefWindowProcW.Call(hwnd, uMsg, wParam, lParam)
	return r
}

func showMenu(hwnd uintptr) {
	hMenu, _, _ := pCreatePopupMenu.Call()
	defer pDestroyMenu.Call(hMenu)
	i1 := utf16("查看运行状态")
	i2 := utf16("退出 lynet")
	pAppendMenuW.Call(hMenu, mfString, 1001, uintptr(unsafe.Pointer(&i1[0])))
	pAppendMenuW.Call(hMenu, mfString, 1002, uintptr(unsafe.Pointer(&i2[0])))

	var p point
	pGetCursorPos.Call(uintptr(unsafe.Pointer(&p)))
	pSetForegroundWindow.Call(hwnd)
	cmd, _, _ := pTrackPopupMenu.Call(hMenu, tpmReturnCmd, uintptr(p.x), uintptr(p.y), 0, hwnd, 0)
	if cmd != 0 {
		pPostMessageW.Call(hwnd, wmCommand, cmd, 0)
	}
}
