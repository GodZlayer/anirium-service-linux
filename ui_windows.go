//go:build windows

package main

import (
	"fmt"
	"image"
	_ "image/png"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

var (
	moduser32   = syscall.NewLazyDLL("user32.dll")
	modgdi32    = syscall.NewLazyDLL("gdi32.dll")
	modkernel32 = syscall.NewLazyDLL("kernel32.dll")
	modshell32  = syscall.NewLazyDLL("shell32.dll")

	procRegisterClassExW       = moduser32.NewProc("RegisterClassExW")
	procCreateWindowExW        = moduser32.NewProc("CreateWindowExW")
	procDefWindowProcW         = moduser32.NewProc("DefWindowProcW")
	procShowWindow             = moduser32.NewProc("ShowWindow")
	procUpdateWindow           = moduser32.NewProc("UpdateWindow")
	procGetMessageW            = moduser32.NewProc("GetMessageW")
	procTranslateMessage       = moduser32.NewProc("TranslateMessage")
	procDispatchMessageW       = moduser32.NewProc("DispatchMessageW")
	procPostQuitMessage        = moduser32.NewProc("PostQuitMessage")
	procSetForeground          = moduser32.NewProc("SetForegroundWindow")
	procBeginPaint             = moduser32.NewProc("BeginPaint")
	procEndPaint               = moduser32.NewProc("EndPaint")
	procFillRect               = moduser32.NewProc("FillRect")
	procCreateSolidBrush       = modgdi32.NewProc("CreateSolidBrush")
	procSetBkMode              = modgdi32.NewProc("SetBkMode")
	procSetTextColor           = modgdi32.NewProc("SetTextColor")
	procCreateFontW            = modgdi32.NewProc("CreateFontW")
	procSelectObject           = modgdi32.NewProc("SelectObject")
	procDrawTextW              = moduser32.NewProc("DrawTextW")
	procGetClientRect          = moduser32.NewProc("GetClientRect")
	procCreateDIBSection       = modgdi32.NewProc("CreateDIBSection")
	procCreateCompatibleDC     = modgdi32.NewProc("CreateCompatibleDC")
	procDeleteDC               = modgdi32.NewProc("DeleteDC")
	procStretchBlt             = modgdi32.NewProc("StretchBlt")
	procSetStretchBltMode      = modgdi32.NewProc("SetStretchBltMode")
	procGetModuleHandleW       = modkernel32.NewProc("GetModuleHandleW")
	procLoadCursorW            = moduser32.NewProc("LoadCursorW")
	procFindWindowW            = moduser32.NewProc("FindWindowW")
	procSendMessageW           = moduser32.NewProc("SendMessageW")
	procPostMessageW           = moduser32.NewProc("PostMessageW")
	procInvalidateRect         = moduser32.NewProc("InvalidateRect")
	procGetConsoleWindow       = modkernel32.NewProc("GetConsoleWindow")
	procLoadImageW             = moduser32.NewProc("LoadImageW")
	procGetCursorPos           = moduser32.NewProc("GetCursorPos")
	procCreatePopupMenu        = moduser32.NewProc("CreatePopupMenu")
	procAppendMenuW            = moduser32.NewProc("AppendMenuW")
	procTrackPopupMenuEx       = moduser32.NewProc("TrackPopupMenuEx")
	procDestroyMenu            = moduser32.NewProc("DestroyMenu")
	procRegisterWindowMessageW = moduser32.NewProc("RegisterWindowMessageW")
	procIsWindowVisible        = moduser32.NewProc("IsWindowVisible")

	procShellNotifyIconW = modshell32.NewProc("Shell_NotifyIconW")
	procSetWindowTextW   = moduser32.NewProc("SetWindowTextW")
)

var (
	msgTaskbarCreated uintptr
	activeTrayIcon    uintptr
	minimizeBtnHwnd   syscall.Handle
)

const (
	WS_OVERLAPPED  = 0x00000000
	WS_CAPTION     = 0x00C00000
	WS_SYSMENU     = 0x00080000
	WS_MINIMIZEBOX = 0x00020000
	WS_VISIBLE     = 0x10000000
	WS_CHILD       = 0x40000000
	BS_PUSHBUTTON  = 0x00000000

	SW_HIDE       = 0
	SW_SHOWNORMAL = 1
	SW_RESTORE    = 9

	WM_DESTROY = 0x0002
	WM_PAINT   = 0x000F
	WM_CLOSE   = 0x0010
	WM_COMMAND = 0x0111
	WM_SETICON = 0x0080

	ICON_SMALL = 0
	ICON_BIG   = 1

	IMAGE_ICON      = 1
	LR_LOADFROMFILE = 0x00000010

	DT_LEFT         = 0x00000000
	DT_CENTER       = 0x00000001
	DT_SINGLELINE   = 0x00000020
	DT_NOPREFIX     = 0x00000800
	DT_END_ELLIPSIS = 0x00008000
	TRANSPARENT     = 1
	HALFTONE        = 4
	SRCCOPY         = 0x00CC0020

	// Shell Tray Constants
	WM_USER           = 0x0400
	WM_TRAYICON       = WM_USER + 100
	WM_SHOW_WINDOW    = WM_USER + 101
	WM_REFRESH_LOCALE = WM_USER + 102
	NIM_ADD           = 0x00000000
	NIM_MODIFY        = 0x00000001
	NIM_DELETE        = 0x00000002
	NIF_MESSAGE       = 0x00000001
	NIF_ICON          = 0x00000002
	NIF_TIP           = 0x00000004
	WM_LBUTTONUP      = 0x0202
	WM_RBUTTONUP      = 0x0205
	WM_LBUTTONDBLCLK  = 0x0203

	MF_STRING       = 0x00000000
	MF_SEPARATOR    = 0x00000800
	TPM_BOTTOMALIGN = 0x0020
	TPM_LEFTALIGN   = 0x0000
	TPM_RETURNCMD   = 0x0100

	IDM_OPEN = 2001
	IDM_EXIT = 2002
)

type NOTIFYICONDATAW struct {
	CbSize           uint32
	_                [4]byte // Padding para alinhamento em 64-bit
	Hwnd             uintptr
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	_                [4]byte // Padding para alinhamento em 64-bit
	HIcon            uintptr
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	TimeoutOrVersion uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         [16]byte
	HBalloonIcon     uintptr
}

func addTrayIcon(hwnd uintptr, hIcon uintptr, tip string) {
	var nid NOTIFYICONDATAW
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	nid.Hwnd = hwnd
	nid.UID = 100
	nid.UFlags = NIF_MESSAGE | NIF_ICON | NIF_TIP
	nid.UCallbackMessage = WM_TRAYICON
	nid.HIcon = hIcon

	tipRunes := []rune(tip)
	for i, r := range tipRunes {
		if i >= 127 {
			break
		}
		nid.SzTip[i] = uint16(r)
	}

	ret, _, _ := procShellNotifyIconW.Call(NIM_ADD, uintptr(unsafe.Pointer(&nid)))
	if ret == 0 {
		sizes := []uint32{976, 968, 952, 936, 160, 88}
		for _, s := range sizes {
			nid.CbSize = s
			ret, _, _ = procShellNotifyIconW.Call(NIM_ADD, uintptr(unsafe.Pointer(&nid)))
			if ret != 0 {
				break
			}
		}
	}
}

func updateTrayIconTooltip(hwnd uintptr, hIcon uintptr, tip string) {
	if hwnd == 0 || hIcon == 0 {
		return
	}
	var nid NOTIFYICONDATAW
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	nid.Hwnd = hwnd
	nid.UID = 100
	nid.UFlags = NIF_MESSAGE | NIF_ICON | NIF_TIP
	nid.UCallbackMessage = WM_TRAYICON
	nid.HIcon = hIcon

	tipRunes := []rune(tip)
	for i, r := range tipRunes {
		if i >= 127 {
			break
		}
		nid.SzTip[i] = uint16(r)
	}

	ret, _, _ := procShellNotifyIconW.Call(NIM_MODIFY, uintptr(unsafe.Pointer(&nid)))
	if ret == 0 {
		sizes := []uint32{976, 968, 952, 936, 160, 88}
		for _, s := range sizes {
			nid.CbSize = s
			ret, _, _ = procShellNotifyIconW.Call(NIM_MODIFY, uintptr(unsafe.Pointer(&nid)))
			if ret != 0 {
				break
			}
		}
	}
}

func refreshNativeWindowLocale() {
	if globalHwnd != 0 {
		procPostMessageW.Call(uintptr(globalHwnd), WM_REFRESH_LOCALE, 0, 0)
	}
}

func removeTrayIcon(hwnd uintptr) {
	var nid NOTIFYICONDATAW
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	nid.Hwnd = hwnd
	nid.UID = 100
	ret, _, _ := procShellNotifyIconW.Call(NIM_DELETE, uintptr(unsafe.Pointer(&nid)))
	if ret == 0 {
		sizes := []uint32{976, 968, 952, 936, 160, 88}
		for _, s := range sizes {
			nid.CbSize = s
			ret, _, _ = procShellNotifyIconW.Call(NIM_DELETE, uintptr(unsafe.Pointer(&nid)))
			if ret != 0 {
				break
			}
		}
	}
}

type WNDCLASSEX struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     syscall.Handle
	HIcon         syscall.Handle
	HCursor       syscall.Handle
	HbrBackground syscall.Handle
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       syscall.Handle
}

type POINT struct {
	X, Y int32
}

type MSG struct {
	Hwnd    syscall.Handle
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      POINT
}

type RECT struct {
	Left, Top, Right, Bottom int32
}

type PAINTSTRUCT struct {
	Hdc         syscall.Handle
	FErase      int32
	RcPaint     RECT
	FRestore    int32
	FIncUpdate  int32
	RgbReserved [32]byte
}

type BITMAPINFOHEADER struct {
	BiSize          uint32
	BiWidth         int32
	BiHeight        int32
	BiPlanes        uint16
	BiBitCount      uint16
	BiCompression   uint32
	BiSizeImage     uint32
	BiXPelsPerMeter int32
	BiYPelsPerMeter int32
	BiClrUsed       uint32
	BiClrImportant  uint32
}

type BITMAPINFO struct {
	Header BITMAPINFOHEADER
	Colors [1]uint32
}

var (
	globalHwnd     syscall.Handle
	logoHBitmap    syscall.Handle
	logoWidth      int
	logoHeight     int
	bgBrush        syscall.Handle
	cardBrush      syscall.Handle
	cardTelemBrush syscall.Handle
	fontTitle      syscall.Handle
	fontSubtitle   syscall.Handle
	fontStatus     syscall.Handle
	fontMetricVal  syscall.Handle
	fontMetricLbl  syscall.Handle
	fontMix        syscall.Handle
	fontBtn        syscall.Handle
)

func utf16Ptr(s string) *uint16 {
	p, _ := syscall.UTF16PtrFromString(s)
	return p
}

// Prepara o bitmap da logo para desenho rápido via Win32 GDI
func prepareLogoBitmap() {
	reader := &byteReader{b: logoData}
	img, _, err := image.Decode(reader)
	if err != nil {
		return
	}
	bounds := img.Bounds()
	w := bounds.Dx()
	h := bounds.Dy()
	logoWidth = w
	logoHeight = h

	var bmi BITMAPINFO
	bmi.Header.BiSize = uint32(unsafe.Sizeof(bmi.Header))
	bmi.Header.BiWidth = int32(w)
	bmi.Header.BiHeight = -int32(h) // top-down
	bmi.Header.BiPlanes = 1
	bmi.Header.BiBitCount = 32
	bmi.Header.BiCompression = 0 // BI_RGB

	var pBits unsafe.Pointer
	hbm, _, _ := procCreateDIBSection.Call(
		0,
		uintptr(unsafe.Pointer(&bmi)),
		0,
		uintptr(unsafe.Pointer(&pBits)),
		0,
		0,
	)

	if hbm != 0 && pBits != nil {
		logoHBitmap = syscall.Handle(hbm)
		pixels := (*[1 << 28]byte)(pBits)[: w*h*4 : w*h*4]
		idx := 0
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				r, g, b, a := img.At(x+bounds.Min.X, y+bounds.Min.Y).RGBA()
				a8 := byte(a >> 8)
				r8 := byte(r >> 8)
				g8 := byte(g >> 8)
				b8 := byte(b >> 8)

				// Premultiply / compositing against dark background #0B0B0D (11, 11, 13)
				if a8 < 255 {
					alpha := float64(a8) / 255.0
					r8 = byte(float64(r8)*alpha + 11.0*(1.0-alpha))
					g8 = byte(float64(g8)*alpha + 11.0*(1.0-alpha))
					b8 = byte(float64(b8)*alpha + 13.0*(1.0-alpha))
				}
				pixels[idx] = b8
				pixels[idx+1] = g8
				pixels[idx+2] = r8
				pixels[idx+3] = a8
				idx += 4
			}
		}
	}
}

type byteReader struct {
	b   []byte
	pos int
}

func (r *byteReader) Read(p []byte) (n int, err error) {
	if r.pos >= len(r.b) {
		return 0, fmt.Errorf("EOF")
	}
	n = copy(p, r.b[r.pos:])
	r.pos += n
	return n, nil
}

func wndProc(hwnd uintptr, msg uintptr, wParam uintptr, lParam uintptr) uintptr {
	defer func() {
		if r := recover(); r != nil {
			appendLog("Native window callback failed")
		}
	}()
	// Se a barra de tarefas do Windows reiniciar (ex: explorer.exe crash/refresh), recria o ícone da bandeja
	if msgTaskbarCreated != 0 && msg == msgTaskbarCreated {
		if activeTrayIcon != 0 {
			ui := currentServiceUIStrings()
			addTrayIcon(hwnd, activeTrayIcon, fmt.Sprintf(ui.TrayTooltipFormat, globalPort))
		}
		return 0
	}
	switch msg {
	case WM_SHOW_WINDOW:
		showNativeWindow()
		return 0
	case WM_REFRESH_LOCALE:
		ui := currentServiceUIStrings()
		winTitle := fmt.Sprintf(ui.WindowTitleFormat, visibleServiceVersion())
		procSetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(utf16Ptr(winTitle))))
		if minimizeBtnHwnd != 0 {
			procSetWindowTextW.Call(uintptr(minimizeBtnHwnd), uintptr(unsafe.Pointer(utf16Ptr(ui.MinimizeToTray))))
		}
		if activeTrayIcon != 0 {
			updateTrayIconTooltip(hwnd, activeTrayIcon, fmt.Sprintf(ui.TrayTooltipFormat, globalPort))
		}
		procInvalidateRect.Call(hwnd, 0, 0)
		return 0
	case WM_TRAYICON:
		switch lParam {
		case WM_LBUTTONUP, WM_LBUTTONDBLCLK:
			showNativeWindow()
			return 0
		case WM_RBUTTONUP:
			var pt POINT
			procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))

			hMenu, _, _ := procCreatePopupMenu.Call()
			if hMenu != 0 {
				procSetForeground.Call(uintptr(hwnd))
				ui := currentServiceUIStrings()
				openText := utf16Ptr(ui.TrayOpen)
				exitText := utf16Ptr(ui.TrayExit)

				procAppendMenuW.Call(hMenu, MF_STRING, IDM_OPEN, uintptr(unsafe.Pointer(openText)))
				procAppendMenuW.Call(hMenu, MF_SEPARATOR, 0, 0)
				procAppendMenuW.Call(hMenu, MF_STRING, IDM_EXIT, uintptr(unsafe.Pointer(exitText)))

				cmd, _, _ := procTrackPopupMenuEx.Call(
					hMenu,
					TPM_RETURNCMD|TPM_BOTTOMALIGN|TPM_LEFTALIGN,
					uintptr(pt.X),
					uintptr(pt.Y),
					uintptr(hwnd),
					0,
				)

				if cmd == IDM_OPEN {
					showNativeWindow()
				} else if cmd == IDM_EXIT {
					removeTrayIcon(hwnd)
					swarmMu.RLock()
					shutdownFn := shutdownTorrentClient
					swarmMu.RUnlock()
					if shutdownFn != nil {
						shutdownFn()
					}
					os.Exit(0)
				}
				procDestroyMenu.Call(hMenu)
			}
			return 0
		}

	case WM_CLOSE:
		// Fechar a janela esconde e minimiza para a bandeja
		procShowWindow.Call(uintptr(hwnd), SW_HIDE)
		return 0

	case WM_COMMAND:
		id := wParam & 0xFFFF
		if id == 1001 { // Botão Minimizar
			procShowWindow.Call(uintptr(hwnd), SW_HIDE)
			return 0
		}

	case 0x0200: // WM_MOUSEMOVE
		x := int32(int16(lParam & 0xffff))
		y := int32(int16((lParam >> 16) & 0xffff))
		inspectorMouseMove(hwnd, x, y)
		return 0
	case 0x02A3: // WM_MOUSELEAVE
		inspectorMouseLeave(hwnd)
		return 0
	case 0x0020: // WM_SETCURSOR
		if lParam&0xffff == 1 && inspectorHasHover() {
			hHand, _, _ := procLoadCursorW.Call(0, 32649) // IDC_HAND
			if hHand != 0 {
				moduser32.NewProc("SetCursor").Call(hHand)
				return 1
			}
		}
	case 0x0201: // WM_LBUTTONDOWN
		x := int32(int16(lParam & 0xffff))
		y := int32(int16((lParam >> 16) & 0xffff))
		inspectorHitTest(hwnd, x, y)
		return 0
	case 0x020A: // WM_MOUSEWHEEL
		delta := int32(int16((wParam >> 16) & 0xffff))
		inspectorScroll(hwnd, -delta)
		return 0
	case 0x0115: // WM_VSCROLL
		inspectorScrollMessage(hwnd, wParam)
		return 0
	case 0x0005: // WM_SIZE
		resizeInspectorWebView()
		procInvalidateRect.Call(hwnd, 0, 0)
		return 0
	case 0x0014: // WM_ERASEBKGND
		return 1
	case WM_PAINT:
		var ps PAINTSTRUCT
		hdc, _, _ := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		if hdc != 0 && !isInspectorWebViewActive() {
			var rc RECT
			procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
			paintNativeInspectorBuffered(hdc, rc)
		}
		procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		return 0

	case WM_DESTROY:
		procPostQuitMessage.Call(0)
		return 0
	}

	ret, _, _ := procDefWindowProcW.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
	return ret
}

func initNativeWindow(port int) {
	appendLog(fmt.Sprintf("initNativeWindow started with port=%d", port))
	runtime.LockOSThread()
	globalPort = port

	tbMsg, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(utf16Ptr("TaskbarCreated"))))
	msgTaskbarCreated = tbMsg

	prepareLogoBitmap()

	// GDI Brushes
	hBgBrush, _, _ := procCreateSolidBrush.Call(inspectorColor(inspectorColors.Background))
	bgBrush = syscall.Handle(hBgBrush)

	hCardBrush, _, _ := procCreateSolidBrush.Call(inspectorColor(inspectorColors.Container))
	cardBrush = syscall.Handle(hCardBrush)

	hCardTelemBrush, _, _ := procCreateSolidBrush.Call(inspectorColor(inspectorColors.Subcontainer))
	cardTelemBrush = syscall.Handle(hCardTelemBrush)
	hInspectorBorderBrush, _, _ := procCreateSolidBrush.Call(inspectorColor(inspectorColors.Border))
	inspectorBorderBrush = syscall.Handle(hInspectorBorderBrush)
	hInspectorSelectedBrush, _, _ := procCreateSolidBrush.Call(inspectorColor(inspectorColors.Selected))
	inspectorSelectedBrush = syscall.Handle(hInspectorSelectedBrush)
	hInspectorGoldBrush, _, _ := procCreateSolidBrush.Call(inspectorColor(inspectorColors.Accent))
	inspectorGoldBrush = syscall.Handle(hInspectorGoldBrush)
	hInspectorSelBorderBrush, _, _ := procCreateSolidBrush.Call(inspectorColor("#806338"))
	inspectorSelectedBorderBrush = syscall.Handle(hInspectorSelBorderBrush)
	hInspectorDividerBrush, _, _ := procCreateSolidBrush.Call(inspectorColor("#23232A"))
	inspectorDividerBrush = syscall.Handle(hInspectorDividerBrush)

	// Fontes Modernas (Segoe UI) — matching anirium-service.html typography
	fBrand, _, _ := procCreateFontW.Call(
		26, 0, 0, 0, 800, 0, 0, 0, 0, 0, 0, 5, 0,
		uintptr(unsafe.Pointer(utf16Ptr("Segoe UI"))),
	)
	fontInspectorBrand = syscall.Handle(fBrand)

	fH1, _, _ := procCreateFontW.Call(
		26, 0, 0, 0, 700, 0, 0, 0, 0, 0, 0, 5, 0,
		uintptr(unsafe.Pointer(utf16Ptr("Segoe UI"))),
	)
	fontInspectorH1 = syscall.Handle(fH1)

	fH2, _, _ := procCreateFontW.Call(
		19, 0, 0, 0, 700, 0, 0, 0, 0, 0, 0, 5, 0,
		uintptr(unsafe.Pointer(utf16Ptr("Segoe UI"))),
	)
	fontInspectorH2 = syscall.Handle(fH2)

	fSmall, _, _ := procCreateFontW.Call(
		13, 0, 0, 0, 400, 0, 0, 0, 0, 0, 0, 5, 0,
		uintptr(unsafe.Pointer(utf16Ptr("Segoe UI"))),
	)
	fontInspectorSmall = syscall.Handle(fSmall)

	fTileIcon, _, _ := procCreateFontW.Call(
		25, 0, 0, 0, 400, 0, 0, 0, 0, 0, 0, 5, 0,
		uintptr(unsafe.Pointer(utf16Ptr("Segoe UI Symbol"))),
	)
	fontInspectorTileIcon = syscall.Handle(fTileIcon)

	fTitle, _, _ := procCreateFontW.Call(
		26, 0, 0, 0, 700, 0, 0, 0, 0, 0, 0, 5, 0,
		uintptr(unsafe.Pointer(utf16Ptr("Segoe UI"))),
	)
	fontTitle = syscall.Handle(fTitle)

	fStatus, _, _ := procCreateFontW.Call(
		17, 0, 0, 0, 600, 0, 0, 0, 0, 0, 0, 0, 0,
		uintptr(unsafe.Pointer(utf16Ptr("Segoe UI"))),
	)
	fontStatus = syscall.Handle(fStatus)

	fSub, _, _ := procCreateFontW.Call(
		15, 0, 0, 0, 400, 0, 0, 0, 0, 0, 0, 0, 0,
		uintptr(unsafe.Pointer(utf16Ptr("Segoe UI"))),
	)
	fontSubtitle = syscall.Handle(fSub)

	fMetricVal, _, _ := procCreateFontW.Call(
		16, 0, 0, 0, 700, 0, 0, 0, 0, 0, 0, 0, 0,
		uintptr(unsafe.Pointer(utf16Ptr("Segoe UI"))),
	)
	fontMetricVal = syscall.Handle(fMetricVal)

	fMetricLbl, _, _ := procCreateFontW.Call(
		12, 0, 0, 0, 600, 0, 0, 0, 0, 0, 0, 0, 0,
		uintptr(unsafe.Pointer(utf16Ptr("Segoe UI"))),
	)
	fontMetricLbl = syscall.Handle(fMetricLbl)

	fMix, _, _ := procCreateFontW.Call(
		14, 0, 0, 0, 500, 0, 0, 0, 0, 0, 0, 0, 0,
		uintptr(unsafe.Pointer(utf16Ptr("Segoe UI"))),
	)
	fontMix = syscall.Handle(fMix)

	fBtn, _, _ := procCreateFontW.Call(
		15, 0, 0, 0, 600, 0, 0, 0, 0, 0, 0, 0, 0,
		uintptr(unsafe.Pointer(utf16Ptr("Segoe UI"))),
	)
	fontBtn = syscall.Handle(fBtn)

	hInstance, _, _ := procGetModuleHandleW.Call(0)
	hCursor, _, _ := procLoadCursorW.Call(0, 32512) // IDC_ARROW

	// Prepara e carrega o arquivo de ícone (.ico) nativo para a janela e barra de tarefas do Windows
	var hIconBig, hIconSm uintptr
	icoTempPath := filepath.Join(os.TempDir(), "anirium_tray_app.ico")
	if len(iconData) > 0 {
		_ = os.WriteFile(icoTempPath, iconData, 0644)
		pPath := utf16Ptr(icoTempPath)
		hIconBig, _, _ = procLoadImageW.Call(
			0,
			uintptr(unsafe.Pointer(pPath)),
			IMAGE_ICON,
			32, 32,
			LR_LOADFROMFILE,
		)
		hIconSm, _, _ = procLoadImageW.Call(
			0,
			uintptr(unsafe.Pointer(pPath)),
			IMAGE_ICON,
			16, 16,
			LR_LOADFROMFILE,
		)
	}

	// Carrega do recurso compilado (.syso) caso necessário
	if hIconBig == 0 {
		hIconBig, _, _ = procLoadImageW.Call(hInstance, 1, IMAGE_ICON, 32, 32, 0)
	}
	if hIconSm == 0 {
		hIconSm, _, _ = procLoadImageW.Call(hInstance, 1, IMAGE_ICON, 16, 16, 0)
	}
	if hIconBig == 0 {
		procLoadIconW := moduser32.NewProc("LoadIconW")
		hIconBig, _, _ = procLoadIconW.Call(0, 32512)
	}
	if hIconSm == 0 {
		hIconSm = hIconBig
	}

	className := utf16Ptr("AniriumServiceGUIClass")
	var wc WNDCLASSEX
	wc.CbSize = uint32(unsafe.Sizeof(wc))
	wc.Style = 0x0002 | 0x0001 // CS_HREDRAW | CS_VREDRAW
	wc.LpfnWndProc = syscall.NewCallback(wndProc)
	wc.HInstance = syscall.Handle(hInstance)
	wc.HIcon = syscall.Handle(hIconBig)
	wc.HIconSm = syscall.Handle(hIconSm)
	wc.HCursor = syscall.Handle(hCursor)
	wc.HbrBackground = bgBrush
	wc.LpszClassName = className

	rReg, _, _ := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	appendLog(fmt.Sprintf("Native window class registered: %t", rReg != 0))

	procGetSystemMetrics := moduser32.NewProc("GetSystemMetrics")
	scrW, _, _ := procGetSystemMetrics.Call(0)
	scrH, _, _ := procGetSystemMetrics.Call(1)

	winW := int32(1020)
	winH := int32(760)
	posX := int32(200)
	posY := int32(150)
	if scrW > 0 && scrH > 0 {
		posX = (int32(scrW) - winW) / 2
		posY = (int32(scrH) - winH) / 2
	}

	initialUI := currentServiceUIStrings()
	hwnd, _, _ := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(utf16Ptr(fmt.Sprintf(initialUI.WindowTitleFormat, visibleServiceVersion())))),
		WS_OVERLAPPED|WS_CAPTION|WS_SYSMENU|WS_MINIMIZEBOX|0x00040000|0x00010000|0x00200000|WS_VISIBLE,
		uintptr(posX), uintptr(posY), uintptr(winW), uintptr(winH),
		0, 0, hInstance, 0,
	)
	appendLog(fmt.Sprintf("Native window created: %t", hwnd != 0))
	globalHwnd = syscall.Handle(hwnd)
	if hwnd != 0 {
		dwm := syscall.NewLazyDLL("dwmapi.dll")
		darkMode := uint32(1)
		_, _, _ = dwm.NewProc("DwmSetWindowAttribute").Call(
			hwnd,
			20, // DWMWA_USE_IMMERSIVE_DARK_MODE
			uintptr(unsafe.Pointer(&darkMode)),
			unsafe.Sizeof(darkMode),
		)
	}

	// Define explicitamente os ícones na janela e na barra de tarefas (Alt+Tab e Favicon)
	if hIconBig != 0 {
		procSendMessageW.Call(uintptr(globalHwnd), WM_SETICON, ICON_BIG, hIconBig)
	}
	if hIconSm != 0 {
		procSendMessageW.Call(uintptr(globalHwnd), WM_SETICON, ICON_SMALL, hIconSm)
	} else if hIconBig != 0 {
		procSendMessageW.Call(uintptr(globalHwnd), WM_SETICON, ICON_SMALL, hIconBig)
	}

	// Adiciona o Ícone na Bandeja do Sistema (Windows System Tray)
	trayIconHandle := hIconSm
	if trayIconHandle == 0 {
		trayIconHandle = hIconBig
	}
	activeTrayIcon = trayIconHandle
	appendLog("Adding tray icon")
	addTrayIcon(uintptr(globalHwnd), trayIconHandle, fmt.Sprintf(initialUI.TrayTooltipFormat, globalPort))

	// Exibe a janela nativa com todas as informações e telemetrias ao iniciar
	procShowWindow.Call(uintptr(globalHwnd), SW_SHOWNORMAL)
	procUpdateWindow.Call(uintptr(globalHwnd))
	procSetForeground.Call(uintptr(globalHwnd))
	appendLog("Window shown and brought to foreground")

	if err := startNativeInspectorStream(); err != nil {
		appendLog("Native inspector stream unavailable")
	} else if hwnd != 0 {
		if initInspectorWebView(hwnd, inspectorWebUIURL) {
			appendLog("Inspector WebView2 initialized")
		} else {
			appendLog("Inspector WebView2 unavailable, using GDI fallback")
		}
	}

	var msg MSG
	appendLog("Starting GetMessage loop...")
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if ret == 0 {
			appendLog("GetMessage returned 0 (WM_QUIT)")
			break
		}
		if int32(ret) == -1 {
			appendLog("Native message loop failed")
			time.Sleep(50 * time.Millisecond)
			continue
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}
	appendLog("Exited GetMessage loop, removing tray icon...")
	removeTrayIcon(uintptr(globalHwnd))
}

func hideConsoleWindow() {
	consoleHwnd, _, _ := procGetConsoleWindow.Call()
	if consoleHwnd != 0 {
		procShowWindow.Call(consoleHwnd, SW_HIDE)
	}
}

// focusExistingInstance restores a running instance's window, or asks it to
// reopen the UI through the loopback endpoint when the HWND is not available.
func focusExistingInstance(port int) bool {
	targetClass := utf16Ptr("AniriumServiceGUIClass")
	existingHwnd, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(targetClass)), 0)
	if existingHwnd != 0 {
		appendLog("Restoring existing window")
		procShowWindow.Call(existingHwnd, SW_RESTORE)
		procShowWindow.Call(existingHwnd, SW_SHOWNORMAL)
		procSetForeground.Call(existingHwnd)
		return true
	}
	uiClient := &http.Client{Timeout: 500 * time.Millisecond}
	resp, err := uiClient.Post(fmt.Sprintf("http://127.0.0.1:%d/ui/show", port), "application/json", nil)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	appendLog("Requested existing instance to restore window via loopback")
	return true
}

func refreshInspectorWindow() {
	if globalHwnd != 0 {
		procInvalidateRect.Call(uintptr(globalHwnd), 0, 0)
	}
}

func showNativeWindow() {
	if globalHwnd != 0 {
		procShowWindow.Call(uintptr(globalHwnd), SW_RESTORE)
		procShowWindow.Call(uintptr(globalHwnd), SW_SHOWNORMAL)
		procSetForeground.Call(uintptr(globalHwnd))
	}
}
