//go:build windows

package main

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

func inspectorColor(value string) uintptr {
	rgb, err := strconv.ParseUint(strings.TrimPrefix(value, "#"), 16, 24)
	if err != nil {
		return 0
	}
	return uintptr((rgb&0xff)<<16 | (rgb & 0xff00) | (rgb >> 16))
}

type inspectorHit struct {
	rect   RECT
	header bool
	action func()
}

var inspectorView = struct {
	accountID, connectionID string
	scroll, maxScroll       int32
	contentBottom           int32
	hoverX, hoverY          int32
	hovering                bool
	trackingLeave           bool
	expandDefaults          map[string]bool
	expanded                map[string]bool
	hits                    []inspectorHit
}{expanded: map[string]bool{}, expandDefaults: map[string]bool{}}

var (
	inspectorSaveDC              = modgdi32.NewProc("SaveDC")
	inspectorRestoreDC           = modgdi32.NewProc("RestoreDC")
	inspectorClip                = modgdi32.NewProc("IntersectClipRect")
	inspectorSetScrollInfo       = moduser32.NewProc("SetScrollInfo")
	inspectorGetScrollInfo       = moduser32.NewProc("GetScrollInfo")
	inspectorTrackMouseEvent     = moduser32.NewProc("TrackMouseEvent")
	inspectorRoundRect           = modgdi32.NewProc("RoundRect")
	inspectorGetStockObject      = modgdi32.NewProc("GetStockObject")
	inspectorEllipse             = modgdi32.NewProc("Ellipse")
	inspectorArc                 = modgdi32.NewProc("Arc")
	inspectorCreatePen           = modgdi32.NewProc("CreatePen")
	inspectorDeleteObject        = modgdi32.NewProc("DeleteObject")
	inspectorCompatibleBitmap    = modgdi32.NewProc("CreateCompatibleBitmap")
	inspectorBitBlt              = modgdi32.NewProc("BitBlt")
	inspectorGetTextExtent       = modgdi32.NewProc("GetTextExtentPoint32W")
	inspectorBorderBrush         syscall.Handle
	inspectorSelectedBrush       syscall.Handle
	inspectorGoldBrush           syscall.Handle
	inspectorSelectedBorderBrush syscall.Handle
	inspectorDividerBrush        syscall.Handle
	fontInspectorBrand           syscall.Handle
	fontInspectorH1              syscall.Handle
	fontInspectorH2              syscall.Handle
	fontInspectorSmall           syscall.Handle
	fontInspectorTileIcon        syscall.Handle
)

type inspectorScrollInfo struct {
	Size, Mask    uint32
	Min, Max      int32
	Page          uint32
	Pos, TrackPos int32
}

type inspectorTrackMouseEventStruct struct {
	Size      uint32
	Flags     uint32
	HwndTrack uintptr
	HoverTime uint32
}

type inspectorSize struct {
	CX, CY int32
}

func inspectorExpanded(key string) bool {
	if expanded, ok := inspectorView.expanded[inspectorView.connectionID+"\x00"+key]; ok {
		return expanded
	}
	if expanded, ok := inspectorView.expandDefaults[inspectorView.connectionID]; ok {
		return expanded
	}
	return key == "network"
}

func inspectorSetExpanded(key string, expanded bool) {
	inspectorView.expanded[inspectorView.connectionID+"\x00"+key] = expanded
}

func inspectorSetAllExpanded(expanded bool) {
	prefix := inspectorView.connectionID + "\x00"
	for key := range inspectorView.expanded {
		if strings.HasPrefix(key, prefix) {
			delete(inspectorView.expanded, key)
		}
	}
	inspectorView.expandDefaults[inspectorView.connectionID] = expanded
}

func inspectorConnectionType(kind string) string {
	if kind == "reader" {
		return "Reader"
	}
	return "Player"
}

func inspectorGoHome() {
	inspectorView.accountID = ""
	inspectorView.connectionID = ""
	inspectorView.scroll = 0
}

func inspectorSelectAccount(id string) {
	inspectorView.accountID = id
	inspectorView.connectionID = ""
	inspectorView.scroll = 0
}

func inspectorSelectConnection(id string) {
	inspectorView.connectionID = id
	inspectorView.scroll = 0
}

func inspectorReconcileSelection(accounts map[string][]inspectorConnection) {
	if inspectorView.accountID == "" {
		return
	}
	connections, ok := accounts[inspectorView.accountID]
	if !ok {
		inspectorGoHome()
		return
	}
	if inspectorView.connectionID == "" {
		return
	}
	for _, connection := range connections {
		if connection.ID == inspectorView.connectionID {
			return
		}
	}
	inspectorSelectConnection("")
}

func inspectorMouseMove(hwnd uintptr, x, y int32) {
	if !inspectorView.trackingLeave {
		tme := inspectorTrackMouseEventStruct{
			Size:      uint32(unsafe.Sizeof(inspectorTrackMouseEventStruct{})),
			Flags:     0x00000002, // TME_LEAVE
			HwndTrack: hwnd,
		}
		inspectorTrackMouseEvent.Call(uintptr(unsafe.Pointer(&tme)))
		inspectorView.trackingLeave = true
	}
	if inspectorView.hovering && inspectorView.hoverX == x && inspectorView.hoverY == y {
		return
	}
	inspectorView.hovering = true
	inspectorView.hoverX = x
	inspectorView.hoverY = y
	procInvalidateRect.Call(hwnd, 0, 0)
}

func inspectorMouseLeave(hwnd uintptr) {
	inspectorView.hovering = false
	inspectorView.trackingLeave = false
	procInvalidateRect.Call(hwnd, 0, 0)
}

func inspectorHasHover() bool {
	if !inspectorView.hovering {
		return false
	}
	x, y := inspectorView.hoverX, inspectorView.hoverY
	for i := len(inspectorView.hits) - 1; i >= 0; i-- {
		hit := inspectorView.hits[i]
		if !hit.header && (y < 68 || y >= inspectorView.contentBottom) {
			continue
		}
		if x >= hit.rect.Left && x < hit.rect.Right && y >= hit.rect.Top && y < hit.rect.Bottom {
			return true
		}
	}
	return false
}

func inspectorRectHovered(rect RECT, isHeader bool) bool {
	if !inspectorView.hovering {
		return false
	}
	x, y := inspectorView.hoverX, inspectorView.hoverY
	if !isHeader && (y < 68 || y >= inspectorView.contentBottom) {
		return false
	}
	return x >= rect.Left && x < rect.Right && y >= rect.Top && y < rect.Bottom
}

func inspectorMeasureText(hdc uintptr, text string, font syscall.Handle) int32 {
	if text == "" {
		return 0
	}
	utf16, err := syscall.UTF16FromString(text)
	if err != nil || len(utf16) <= 1 {
		return 0
	}
	procSelectObject.Call(hdc, uintptr(font))
	var sz inspectorSize
	inspectorGetTextExtent.Call(hdc, uintptr(unsafe.Pointer(&utf16[0])), uintptr(len(utf16)-1), uintptr(unsafe.Pointer(&sz)))
	return sz.CX
}

const (
	inspectorDTRight   = 0x00000002
	inspectorDTVCenter = 0x00000004
	inspectorWrapFlags = 0x0010 | 0x2000 | DT_NOPREFIX
)

func inspectorText(hdc uintptr, text string, rect RECT, font syscall.Handle, color uintptr) {
	procSelectObject.Call(hdc, uintptr(font))
	procSetTextColor.Call(hdc, color)
	p := utf16Ptr(text)
	if p != nil {
		procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(p)), ^uintptr(0), uintptr(unsafe.Pointer(&rect)), DT_LEFT|DT_SINGLELINE|inspectorDTVCenter|DT_END_ELLIPSIS|DT_NOPREFIX)
	}
}

func inspectorRightText(hdc uintptr, text string, rect RECT, font syscall.Handle, color uintptr) {
	procSelectObject.Call(hdc, uintptr(font))
	procSetTextColor.Call(hdc, color)
	p := utf16Ptr(text)
	if p != nil {
		procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(p)), ^uintptr(0), uintptr(unsafe.Pointer(&rect)), inspectorDTRight|DT_SINGLELINE|inspectorDTVCenter|DT_END_ELLIPSIS|DT_NOPREFIX)
	}
}

func inspectorCenteredText(hdc uintptr, text string, rect RECT, font syscall.Handle, color uintptr) {
	procSelectObject.Call(hdc, uintptr(font))
	procSetTextColor.Call(hdc, color)
	if p := utf16Ptr(text); p != nil {
		procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(p)), ^uintptr(0), uintptr(unsafe.Pointer(&rect)), DT_CENTER|DT_SINGLELINE|inspectorDTVCenter|DT_END_ELLIPSIS|DT_NOPREFIX)
	}
}

func inspectorWrappedHeight(hdc uintptr, text string, width int32, font syscall.Handle) int32 {
	if text == "" {
		return 0
	}
	ptr := utf16Ptr(text)
	if ptr == nil {
		return 0
	}
	procSelectObject.Call(hdc, uintptr(font))
	rect := RECT{Right: max(1, width)}
	procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(ptr)), ^uintptr(0), uintptr(unsafe.Pointer(&rect)), inspectorWrapFlags|0x0400)
	return max(0, rect.Bottom-rect.Top)
}

func inspectorWrappedText(hdc uintptr, text string, rect RECT, font syscall.Handle, color uintptr) {
	ptr := utf16Ptr(text)
	if ptr == nil || text == "" {
		return
	}
	procSelectObject.Call(hdc, uintptr(font))
	procSetTextColor.Call(hdc, color)
	procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(ptr)), ^uintptr(0), uintptr(unsafe.Pointer(&rect)), inspectorWrapFlags)
}

func inspectorWrappedRightText(hdc uintptr, text string, rect RECT, font syscall.Handle, color uintptr) {
	ptr := utf16Ptr(text)
	if ptr == nil || text == "" {
		return
	}
	procSelectObject.Call(hdc, uintptr(font))
	procSetTextColor.Call(hdc, color)
	procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(ptr)), ^uintptr(0), uintptr(unsafe.Pointer(&rect)), inspectorWrapFlags|inspectorDTRight)
}

func inspectorFill(hdc uintptr, rect RECT, brush syscall.Handle) {
	procFillRect.Call(hdc, uintptr(unsafe.Pointer(&rect)), uintptr(brush))
}

func inspectorRoundedWithBorder(hdc uintptr, rect RECT, fillBrush, borderBrush syscall.Handle, radius uintptr) {
	nullPen, _, _ := inspectorGetStockObject.Call(8)
	oldPen, _, _ := procSelectObject.Call(hdc, nullPen)
	oldBrush, _, _ := procSelectObject.Call(hdc, uintptr(borderBrush))
	inspectorRoundRect.Call(hdc, uintptr(rect.Left), uintptr(rect.Top), uintptr(rect.Right), uintptr(rect.Bottom), radius, radius)
	procSelectObject.Call(hdc, uintptr(fillBrush))
	innerR := radius
	if innerR > 2 {
		innerR -= 2
	}
	inspectorRoundRect.Call(hdc, uintptr(rect.Left+1), uintptr(rect.Top+1), uintptr(rect.Right-1), uintptr(rect.Bottom-1), innerR, innerR)
	procSelectObject.Call(hdc, oldPen)
	procSelectObject.Call(hdc, oldBrush)
}

func inspectorRoundedFillOnly(hdc uintptr, rect RECT, fillBrush syscall.Handle, radius uintptr) {
	nullPen, _, _ := inspectorGetStockObject.Call(8)
	oldPen, _, _ := procSelectObject.Call(hdc, nullPen)
	oldBrush, _, _ := procSelectObject.Call(hdc, uintptr(fillBrush))
	inspectorRoundRect.Call(hdc, uintptr(rect.Left), uintptr(rect.Top), uintptr(rect.Right), uintptr(rect.Bottom), radius, radius)
	procSelectObject.Call(hdc, oldPen)
	procSelectObject.Call(hdc, oldBrush)
}

func inspectorRounded(hdc uintptr, rect RECT, brush syscall.Handle) {
	inspectorRoundedWithBorder(hdc, rect, brush, inspectorBorderBrush, 16)
}

func inspectorFallbackBrush(b, fallback syscall.Handle) syscall.Handle {
	if b != 0 {
		return b
	}
	return fallback
}

func inspectorFallbackFont(f, fallback syscall.Handle) syscall.Handle {
	if f != 0 {
		return f
	}
	return fallback
}

func inspectorButton(hdc uintptr, rect RECT, label string, selected, isHeader bool, font syscall.Handle, action func()) {
	fillBrush := cardBrush
	borderBrush := inspectorBorderBrush
	color := inspectorColor(inspectorColors.Text)
	if selected {
		color = inspectorColor(inspectorColors.Accent)
		fillBrush = inspectorSelectedBrush
		borderBrush = inspectorFallbackBrush(inspectorSelectedBorderBrush, inspectorBorderBrush)
	}
	if inspectorRectHovered(rect, isHeader) {
		borderBrush = inspectorFallbackBrush(inspectorGoldBrush, inspectorBorderBrush)
	}
	inspectorRoundedWithBorder(hdc, rect, fillBrush, borderBrush, 16)
	inspectorCenteredText(hdc, label, RECT{rect.Left + 8, rect.Top, rect.Right - 8, rect.Bottom}, font, color)
	inspectorView.hits = append(inspectorView.hits, inspectorHit{rect: rect, header: isHeader, action: action})
}

func inspectorUserCard(hdc uintptr, rect RECT, id, caption string, action func()) {
	center := (rect.Left + rect.Right) / 2
	avatar := RECT{center - 58, rect.Top, center + 58, rect.Top + 116}
	fillBrush := cardBrush
	if inspectorRectHovered(rect, false) {
		fillBrush = cardTelemBrush
	}
	inspectorRoundedWithBorder(hdc, avatar, fillBrush, inspectorFallbackBrush(inspectorGoldBrush, inspectorBorderBrush), 36)

	// Outlined person icon matching the SVG in anirium-service.html
	pen, _, _ := inspectorCreatePen.Call(0, 3, inspectorColor(inspectorColors.Accent))
	if pen != 0 {
		nullBrush, _, _ := inspectorGetStockObject.Call(5) // NULL_BRUSH
		oldPen, _, _ := procSelectObject.Call(hdc, pen)
		oldBrush, _, _ := procSelectObject.Call(hdc, nullBrush)
		// Head circle (cx=32, cy=21, r=11 in 64x64 viewBox -> ~60px icon centered in 116x116)
		inspectorEllipse.Call(hdc, uintptr(center-11), uintptr(avatar.Top+28), uintptr(center+11), uintptr(avatar.Top+50))
		// Shoulders arc (r=20)
		inspectorArc.Call(
			hdc,
			uintptr(center-22), uintptr(avatar.Top+56), uintptr(center+22), uintptr(avatar.Top+100),
			uintptr(center+22), uintptr(avatar.Top+78),
			uintptr(center-22), uintptr(avatar.Top+78),
		)
		procSelectObject.Call(hdc, oldBrush)
		procSelectObject.Call(hdc, oldPen)
		inspectorDeleteObject.Call(pen)
	}

	inspectorCenteredText(hdc, id, RECT{rect.Left + 4, avatar.Bottom + 10, rect.Right - 4, avatar.Bottom + 32}, fontMetricVal, inspectorColor(inspectorColors.Text))
	inspectorCenteredText(hdc, caption, RECT{rect.Left + 4, avatar.Bottom + 34, rect.Right - 4, avatar.Bottom + 54}, inspectorFallbackFont(fontInspectorSmall, fontSubtitle), inspectorColor(inspectorColors.Secondary))
	inspectorView.hits = append(inspectorView.hits, inspectorHit{rect: rect, action: action})
}

func inspectorHitTest(hwnd uintptr, x, y int32) {
	for i := len(inspectorView.hits) - 1; i >= 0; i-- {
		hit := inspectorView.hits[i]
		if !hit.header && (y < 68 || y >= inspectorView.contentBottom) {
			continue
		}
		if x >= hit.rect.Left && x < hit.rect.Right && y >= hit.rect.Top && y < hit.rect.Bottom {
			hit.action()
			procInvalidateRect.Call(hwnd, 0, 0)
			return
		}
	}
}

func inspectorScroll(hwnd uintptr, amount int32) {
	inspectorView.scroll = max(0, min(inspectorView.maxScroll, inspectorView.scroll+amount))
	procInvalidateRect.Call(hwnd, 0, 0)
}

func inspectorScrollMessage(hwnd, command uintptr) {
	var rc RECT
	procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
	page := max(1, rc.Bottom-116)
	switch command & 0xffff {
	case 0:
		inspectorScroll(hwnd, -40)
	case 1:
		inspectorScroll(hwnd, 40)
	case 2:
		inspectorScroll(hwnd, -page)
	case 3:
		inspectorScroll(hwnd, page)
	case 4, 5:
		info := inspectorScrollInfo{Size: uint32(unsafe.Sizeof(inspectorScrollInfo{})), Mask: 0x10}
		inspectorGetScrollInfo.Call(hwnd, 1, uintptr(unsafe.Pointer(&info)))
		inspectorScroll(hwnd, info.TrackPos-inspectorView.scroll)
	case 6:
		inspectorScroll(hwnd, -inspectorView.scroll)
	case 7:
		inspectorScroll(hwnd, inspectorView.maxScroll-inspectorView.scroll)
	}
}

// Paint into a memory bitmap first so live updates do not expose partially
// redrawn controls. Fall back to direct painting if GDI resources are scarce.
func paintNativeInspectorBuffered(hdc uintptr, rc RECT) {
	width, height := rc.Right-rc.Left, rc.Bottom-rc.Top
	if width <= 0 || height <= 0 {
		return
	}
	memoryDC, _, _ := procCreateCompatibleDC.Call(hdc)
	if memoryDC == 0 {
		paintNativeInspector(hdc, rc)
		return
	}
	defer procDeleteDC.Call(memoryDC)
	bitmap, _, _ := inspectorCompatibleBitmap.Call(hdc, uintptr(width), uintptr(height))
	if bitmap == 0 {
		paintNativeInspector(hdc, rc)
		return
	}
	defer inspectorDeleteObject.Call(bitmap)
	oldBitmap, _, _ := procSelectObject.Call(memoryDC, bitmap)
	if oldBitmap == 0 || oldBitmap == ^uintptr(0) {
		paintNativeInspector(hdc, rc)
		return
	}
	defer procSelectObject.Call(memoryDC, oldBitmap)
	paintNativeInspector(memoryDC, rc)
	if copied, _, _ := inspectorBitBlt.Call(hdc, 0, 0, uintptr(width), uintptr(height), memoryDC, 0, 0, SRCCOPY); copied == 0 {
		paintNativeInspector(hdc, rc)
	}
}

func paintNativeInspector(hdc uintptr, rc RECT) {
	nativeInspector.RLock()
	snapshot, connected := nativeInspector.snapshot, nativeInspector.connected
	nativeInspector.RUnlock()
	data := snapshot.Delta.Inspector
	if data == nil {
		data = &inspectorData{}
	}
	ui := serviceUIStringsForLocale(snapshot.Delta.Locale)
	s := ui.Inspector
	inspectorView.hits = nil
	inspectorFill(hdc, rc, bgBrush)
	procSetBkMode.Call(hdc, TRANSPARENT)

	// Header (68px height, padding 18px 28px, border-bottom 1px solid #303036)
	const headerHeight int32 = 68
	const footerHeight int32 = 48
	fBrand := inspectorFallbackFont(fontInspectorBrand, fontTitle)
	fH1 := inspectorFallbackFont(fontInspectorH1, fontTitle)
	fH2 := inspectorFallbackFont(fontInspectorH2, fontStatus)
	fSmall := inspectorFallbackFont(fontInspectorSmall, fontSubtitle)
	fTile := inspectorFallbackFont(fontInspectorTileIcon, fontTitle)
	goldBorder := inspectorFallbackBrush(inspectorGoldBrush, inspectorBorderBrush)
	dividerBrush := inspectorFallbackBrush(inspectorDividerBrush, inspectorBorderBrush)
	_ = fH1
	_ = fH2
	_ = fSmall
	_ = fTile
	_ = goldBorder
	_ = dividerBrush
	brandText := "ANIRIUM+"
	brandW := inspectorMeasureText(hdc, brandText, fBrand)
	inspectorText(hdc, brandText, RECT{28, 12, 28 + brandW + 8, 56}, fBrand, inspectorColor(inspectorColors.Accent))
	rawVersion := strings.TrimPrefix(snapshot.Delta.Version, "v")
	if idx := strings.Index(rawVersion, " "); idx > 0 {
		rawVersion = rawVersion[:idx]
	}
	if rawVersion == "" {
		rawVersion = serviceVersion
	}
	versionLabel := "Service v" + rawVersion
	inspectorText(hdc, versionLabel, RECT{28 + brandW + 16, 16, rc.Right - 96, 56}, fSmall, inspectorColor(inspectorColors.Secondary))
	inspectorButton(hdc, RECT{rc.Right - 76, 15, rc.Right - 28, 53}, "⌂", inspectorView.accountID == "", true, fontStatus, inspectorGoHome)
	inspectorFill(hdc, RECT{0, headerHeight - 1, rc.Right, headerHeight}, inspectorBorderBrush)

	accounts := map[string][]inspectorConnection{}
	for _, connection := range data.Connections {
		accounts[connection.AccountID] = append(accounts[connection.AccountID], connection)
	}
	accountIDs := make([]string, 0, len(accounts))
	for id := range accounts {
		accountIDs = append(accountIDs, id)
	}
	sort.Strings(accountIDs)
	inspectorReconcileSelection(accounts)

	contentBottom := max(headerHeight, rc.Bottom-footerHeight)
	inspectorView.contentBottom = contentBottom
	saved, _, _ := inspectorSaveDC.Call(hdc)
	inspectorClip.Call(hdc, 0, uintptr(headerHeight), uintptr(rc.Right), uintptr(contentBottom))

	// Centered max-width 1100px main container with 24px padding
	maxMainW := min(int32(1100), rc.Right)
	mainOrigin := (rc.Right - maxMainW) / 2
	left := mainOrigin + 24
	right := max(left+1, mainOrigin+maxMainW-24)
	y := headerHeight + 24 - inspectorView.scroll

	// Key-value row inside an accordion body
	bodyBg := cardBrush
	bodyPad := int32(0)
	kvRowIndex := 0
	line := func(label, value string) {
		rowLeft := left + bodyPad
		rowRight := right - bodyPad
		innerLeft := rowLeft + 15
		innerRight := rowRight - 15
		avail := max(int32(60), innerRight-innerLeft)
		split := innerLeft + min(int32(220), avail/2)
		valueLeft := split + 12
		if label == "" {
			valueLeft = innerLeft
		}
		labelHeight := inspectorWrappedHeight(hdc, label, split-innerLeft, fontSubtitle)
		valueHeight := inspectorWrappedHeight(hdc, value, innerRight-valueLeft, fontMix)
		height := max(int32(34), max(labelHeight, valueHeight)+16)

		inspectorFill(hdc, RECT{rowLeft, y, rowRight, y + height}, bodyBg)
		inspectorFill(hdc, RECT{rowLeft, y, rowLeft + 1, y + height}, inspectorBorderBrush)
		inspectorFill(hdc, RECT{rowRight - 1, y, rowRight, y + height}, inspectorBorderBrush)
		if kvRowIndex > 0 {
			inspectorFill(hdc, RECT{innerLeft, y, innerRight, y + 1}, inspectorDividerBrush)
		}
		if label != "" {
			inspectorWrappedText(hdc, label, RECT{innerLeft, y + 8, split, y + height - 6}, fontSubtitle, inspectorColor(inspectorColors.Secondary))
			inspectorWrappedRightText(hdc, value, RECT{valueLeft, y + 8, innerRight, y + height - 6}, fontMix, inspectorColor(inspectorColors.Text))
		} else {
			inspectorWrappedText(hdc, value, RECT{innerLeft, y + 8, innerRight, y + height - 6}, fontSubtitle, inspectorColor(inspectorColors.Secondary))
		}
		y += height
		kvRowIndex++
	}

	if inspectorView.accountID == "" {
		// Home screen: centered hero + profiles + global telemetry metrics
		y += 16
		inspectorCenteredText(hdc, s.Users, RECT{left, y, right, y + 34}, fontInspectorH1, inspectorColor(inspectorColors.Text))
		y += 40
		inspectorCenteredText(hdc, s.ChooseUser, RECT{left, y, right, y + 22}, fontSubtitle, inspectorColor(inspectorColors.Secondary))
		y += 38

		if len(accountIDs) == 0 {
			inspectorCenteredText(hdc, s.NoUsers, RECT{left, y, right, y + 28}, fontSubtitle, inspectorColor(inspectorColors.Secondary))
			y += 48
		} else {
			profileWidth := min(int32(180), right-left)
			profileGap := int32(30)
			profileColumns := max(int32(1), min(int32(len(accountIDs)), (right-left+profileGap)/(profileWidth+profileGap)))
			for i, id := range accountIDs {
				id := id
				column := int32(i) % profileColumns
				row := int32(i) / profileColumns
				countInRow := min(profileColumns, int32(len(accountIDs))-row*profileColumns)
				rowWidth := countInRow*profileWidth + (countInRow-1)*profileGap
				x := left + (right-left-rowWidth)/2 + column*(profileWidth+profileGap)
				cardTop := y + row*184
				caption := fmt.Sprintf("%d %s", len(accounts[id]), s.ActiveConnections)
				inspectorUserCard(hdc, RECT{x, cardTop, x + profileWidth, cardTop + 174}, id, caption, func() { inspectorSelectAccount(id) })
			}
			y += (int32(len(accountIDs))+profileColumns-1)/profileColumns*184 + 28
		}

		inspectorText(hdc, s.GlobalTelemetry, RECT{left, y, right, y + 26}, fontInspectorH2, inspectorColor(inspectorColors.Text))
		y += 36

		columns := int32(1)
		if right-left >= 700 {
			columns = 4
		} else if right-left >= 360 {
			columns = 2
		}
		cardWidth := (right - left - (columns-1)*12) / columns
		metrics := []struct{ label, value string }{
			{s.Download, snapshot.Delta.TotalDownloaded},
			{s.Upload, snapshot.Delta.TotalUploaded},
			{s.Peers, fmt.Sprint(snapshot.Delta.Peers)},
			{s.LocalConnections, fmt.Sprint(snapshot.Delta.ActiveSessions)},
		}
		for i, metric := range metrics {
			column, row := int32(i)%columns, int32(i)/columns
			x := left + column*(cardWidth+12)
			top := y + row*96
			rect := RECT{x, top, x + cardWidth, top + 84}
			inspectorRoundedWithBorder(hdc, rect, cardBrush, inspectorBorderBrush, 24)
			inspectorText(hdc, metric.label, RECT{x + 18, top + 14, x + cardWidth - 18, top + 34}, fontInspectorSmall, inspectorColor(inspectorColors.Secondary))
			inspectorText(hdc, metric.value, RECT{x + 18, top + 38, x + cardWidth - 18, top + 72}, fontInspectorH1, inspectorColor(inspectorColors.Accent))
		}
		y += (int32(len(metrics)) + columns - 1) / columns * 96
	} else {
		// User tabs bar (.tabs with bottom border)
		inspectorButton(hdc, RECT{left, y, left + 44, y + 38}, "‹", false, false, fontStatus, inspectorGoHome)
		tabX := left + 52
		for _, id := range accountIDs {
			id := id
			tabW := max(int32(84), min(int32(220), inspectorMeasureText(hdc, id, fontMix)+32))
			if tabX > left && tabX+tabW > right {
				tabX = left
				y += 46
			}
			inspectorButton(hdc, RECT{tabX, y, min(right, tabX+tabW), y + 38}, id, id == inspectorView.accountID, false, fontMix, func() { inspectorSelectAccount(id) })
			tabX += tabW + 8
		}
		y += 50
		inspectorFill(hdc, RECT{left, y, right, y + 1}, inspectorBorderBrush)
		y += 16

		connections := accounts[inspectorView.accountID]
		if inspectorView.connectionID == "" {
			inspectorText(hdc, s.ConnectionsOf+" "+inspectorView.accountID, RECT{left, y, right, y + 34}, fontInspectorH1, inspectorColor(inspectorColors.Text))
			y += 46
			if len(connections) == 0 {
				inspectorText(hdc, s.NoConnections, RECT{left, y, right, y + 26}, fontSubtitle, inspectorColor(inspectorColors.Secondary))
				y += 32
			}
			for _, c := range connections {
				c := c
				label := inspectorConnectionType(c.Type)
				if c.Episode > 0 {
					label += fmt.Sprintf("  •  %s %02d", s.Episode, c.Episode)
				}
				title := c.Title
				if title == "" {
					title = s.Unavailable
				}
				textLeft := left + 18 + 52 + 16
				textRight := right - 38
				titleHeight := max(int32(22), inspectorWrappedHeight(hdc, title, max(int32(80), textRight-textLeft), fontMetricVal))
				cardH := max(int32(88), 54+titleHeight)
				rect := RECT{left, y, right, y + cardH}
				borderBrush := inspectorBorderBrush
				if inspectorRectHovered(rect, false) {
					borderBrush = inspectorGoldBrush
				}
				inspectorRoundedWithBorder(hdc, rect, cardBrush, borderBrush, 24)

				// Left icon tile (52x52, #30271a, gold icon)
				tileTop := y + (cardH-52)/2
				tileRect := RECT{left + 18, tileTop, left + 18 + 52, tileTop + 52}
				inspectorRoundedFillOnly(hdc, tileRect, inspectorSelectedBrush, 18)
				tileGlyph := "▣"
				if c.Type == "reader" {
					tileGlyph = "▤"
				}
				inspectorCenteredText(hdc, tileGlyph, tileRect, fontInspectorTileIcon, inspectorColor(inspectorColors.Accent))

				// Middle stack
				inspectorText(hdc, label, RECT{textLeft, y + 14, textRight, y + 32}, fontInspectorSmall, inspectorColor(inspectorColors.Secondary))
				inspectorWrappedText(hdc, title, RECT{textLeft, y + 34, textRight, y + 34 + titleHeight}, fontMetricVal, inspectorColor(inspectorColors.Text))
				inspectorText(hdc, "●  "+s.SessionActive, RECT{textLeft, y + 38 + titleHeight, textRight, y + 58 + titleHeight}, fontInspectorSmall, inspectorColor(inspectorColors.Success))

				// Right chevron
				inspectorCenteredText(hdc, "›", RECT{right - 34, y, right - 12, y + cardH}, fontInspectorH1, inspectorColor(inspectorColors.Secondary))

				inspectorView.hits = append(inspectorView.hits, inspectorHit{rect: rect, action: func() { inspectorSelectConnection(c.ID) }})
				y += cardH + 10
			}
		} else {
			var selected inspectorConnection
			inspectorButton(hdc, RECT{left, y, left + 44, y + 38}, "▦", false, false, fontStatus, func() { inspectorSelectConnection("") })
			tabX = left + 52
			for idx, c := range connections {
				c := c
				label := fmt.Sprintf("%s %d", inspectorConnectionType(c.Type), idx+1)
				tabW := max(int32(84), min(int32(180), inspectorMeasureText(hdc, label, fontMix)+32))
				if tabX > left && tabX+tabW > right {
					tabX = left
					y += 46
				}
				inspectorButton(hdc, RECT{tabX, y, min(right, tabX+tabW), y + 38}, label, c.ID == inspectorView.connectionID, false, fontMix, func() { inspectorSelectConnection(c.ID) })
				tabX += tabW + 8
				if c.ID == inspectorView.connectionID {
					selected = c
				}
			}
			y += 50
			inspectorFill(hdc, RECT{left, y, right, y + 1}, inspectorBorderBrush)
			y += 16

			// Hero card
			caption := inspectorConnectionType(selected.Type)
			if selected.Episode > 0 {
				caption += fmt.Sprintf("  •  %s %02d", s.Episode, selected.Episode)
			}
			title := selected.Title
			if title == "" {
				title = s.Unavailable
			}
			titleHeight := max(int32(30), inspectorWrappedHeight(hdc, title, max(int32(80), right-left-36), fontInspectorH1))
			heroH := 68 + titleHeight
			hero := RECT{left, y, right, y + heroH}
			inspectorRoundedWithBorder(hdc, hero, cardBrush, inspectorBorderBrush, 24)
			inspectorText(hdc, caption, RECT{left + 18, y + 14, right - 18, y + 32}, fontInspectorSmall, inspectorColor(inspectorColors.Secondary))
			inspectorWrappedText(hdc, title, RECT{left + 18, y + 36, right - 18, y + 36 + titleHeight}, fontInspectorH1, inspectorColor(inspectorColors.Text))
			inspectorText(hdc, "●  "+s.SessionActive, RECT{left + 18, y + 42 + titleHeight, right - 18, y + 62 + titleHeight}, fontInspectorSmall, inspectorColor(inspectorColors.Success))
			y += heroH + 20

			// Toolbar: Telemetria + compact right-aligned Expandir tudo / Recolher tudo
			collapseW := max(int32(96), inspectorMeasureText(hdc, s.CollapseAll, fontInspectorSmall)+24)
			expandW := max(int32(96), inspectorMeasureText(hdc, s.ExpandAll, fontInspectorSmall)+24)
			collapseLeft := right - collapseW
			expandLeft := collapseLeft - 8 - expandW
			inspectorText(hdc, s.Telemetry, RECT{left, y, expandLeft - 12, y + 32}, fontInspectorH2, inspectorColor(inspectorColors.Text))
			inspectorButton(hdc, RECT{expandLeft, y + 1, expandLeft + expandW, y + 31}, s.ExpandAll, false, false, fontInspectorSmall, func() { inspectorSetAllExpanded(true) })
			inspectorButton(hdc, RECT{collapseLeft, y + 1, right, y + 31}, s.CollapseAll, false, false, fontInspectorSmall, func() { inspectorSetAllExpanded(false) })
			y += 44

			// Unified accordion group (<details>)
			group := func(key, title, summary string, details func()) {
				expanded := inspectorExpanded(key)
				arrow := "›"
				if expanded {
					arrow = "⌄"
				}
				headerRect := RECT{left, y, right, y + 62}
				borderBrush := inspectorBorderBrush
				if inspectorRectHovered(headerRect, false) {
					borderBrush = inspectorGoldBrush
				}
				inspectorRoundedWithBorder(hdc, headerRect, cardBrush, borderBrush, 20)
				inspectorCenteredText(hdc, arrow, RECT{left + 12, y, left + 36, y + 60}, fontInspectorH1, inspectorColor(inspectorColors.Accent))
				inspectorText(hdc, title, RECT{left + 42, y + 11, right - 14, y + 31}, fontMetricVal, inspectorColor(inspectorColors.Text))
				if summary != "" {
					inspectorText(hdc, summary, RECT{left + 42, y + 33, right - 14, y + 53}, fontInspectorSmall, inspectorColor(inspectorColors.Secondary))
				}
				inspectorView.hits = append(inspectorView.hits, inspectorHit{rect: headerRect, action: func() { inspectorSetExpanded(key, !expanded) }})
				y += 62
				if expanded {
					// Seamlessly join summary and body inside the same card
					inspectorFill(hdc, RECT{left + 1, y - 6, right - 1, y}, cardBrush)
					inspectorFill(hdc, RECT{left, y - 6, left + 1, y}, inspectorBorderBrush)
					inspectorFill(hdc, RECT{right - 1, y - 6, right, y}, inspectorBorderBrush)
					inspectorFill(hdc, RECT{left, y, right, y + 1}, inspectorBorderBrush)
					y++
					bodyBg = cardBrush
					bodyPad = 0
					kvRowIndex = 0
					details()
					// Bottom padding + bottom border
					inspectorFill(hdc, RECT{left, y, right, y + 6}, cardBrush)
					inspectorFill(hdc, RECT{left, y, left + 1, y + 6}, inspectorBorderBrush)
					inspectorFill(hdc, RECT{right - 1, y, right, y + 6}, inspectorBorderBrush)
					inspectorFill(hdc, RECT{left, y + 6, right, y + 7}, inspectorBorderBrush)
					y += 7
				}
				y += 9
			}

			nestedGroup := func(key, title, summary string, details func()) {
				expanded := inspectorExpanded(key)
				arrow := "›"
				if expanded {
					arrow = "⌄"
				}
				// Outer card background behind nested margin
				inspectorFill(hdc, RECT{left, y, right, y + 8}, cardBrush)
				inspectorFill(hdc, RECT{left, y, left + 1, y + 8}, inspectorBorderBrush)
				inspectorFill(hdc, RECT{right - 1, y, right, y + 8}, inspectorBorderBrush)
				y += 8

				nLeft, nRight := left+15, right-15
				h := int32(44)
				if summary != "" {
					h = 54
				}
				inspectorFill(hdc, RECT{left, y, right, y + h}, cardBrush)
				inspectorFill(hdc, RECT{left, y, left + 1, y + h}, inspectorBorderBrush)
				inspectorFill(hdc, RECT{right - 1, y, right, y + h}, inspectorBorderBrush)

				headerRect := RECT{nLeft, y, nRight, y + h}
				borderBrush := inspectorBorderBrush
				if inspectorRectHovered(headerRect, false) {
					borderBrush = inspectorGoldBrush
				}
				inspectorRoundedWithBorder(hdc, headerRect, cardTelemBrush, borderBrush, 16)
				inspectorCenteredText(hdc, arrow, RECT{nLeft + 10, y, nLeft + 32, y + h}, fontInspectorH2, inspectorColor(inspectorColors.Accent))
				if summary != "" {
					inspectorText(hdc, title, RECT{nLeft + 36, y + 8, nRight - 12, y + 26}, fontMix, inspectorColor(inspectorColors.Text))
					inspectorText(hdc, summary, RECT{nLeft + 36, y + 28, nRight - 12, y + 46}, fontInspectorSmall, inspectorColor(inspectorColors.Secondary))
				} else {
					inspectorText(hdc, title, RECT{nLeft + 36, y, nRight - 12, y + h}, fontMix, inspectorColor(inspectorColors.Text))
				}
				inspectorView.hits = append(inspectorView.hits, inspectorHit{rect: headerRect, action: func() { inspectorSetExpanded(key, !expanded) }})
				y += h
				if expanded {
					inspectorFill(hdc, RECT{left, y, right, y + 1}, cardBrush)
					inspectorFill(hdc, RECT{left, y, left + 1, y + 1}, inspectorBorderBrush)
					inspectorFill(hdc, RECT{right - 1, y, right, y + 1}, inspectorBorderBrush)
					inspectorFill(hdc, RECT{nLeft, y, nRight, y + 1}, inspectorBorderBrush)
					y++
					prevBg, prevPad, prevIdx := bodyBg, bodyPad, kvRowIndex
					bodyBg = cardTelemBrush
					bodyPad = 15
					kvRowIndex = 0
					nestedStartY := y
					details()
					// Fill outer card margins beside nested body
					if y > nestedStartY {
						inspectorFill(hdc, RECT{left + 1, nestedStartY, nLeft, y}, cardBrush)
						inspectorFill(hdc, RECT{nRight, nestedStartY, right - 1, y}, cardBrush)
						inspectorFill(hdc, RECT{left, nestedStartY, left + 1, y}, inspectorBorderBrush)
						inspectorFill(hdc, RECT{right - 1, nestedStartY, right, y}, inspectorBorderBrush)
					}
					inspectorFill(hdc, RECT{left, y, right, y + 1}, cardBrush)
					inspectorFill(hdc, RECT{left, y, left + 1, y + 1}, inspectorBorderBrush)
					inspectorFill(hdc, RECT{right - 1, y, right, y + 1}, inspectorBorderBrush)
					inspectorFill(hdc, RECT{nLeft, y, nRight, y + 1}, inspectorBorderBrush)
					y++
					bodyBg, bodyPad, kvRowIndex = prevBg, prevPad, prevIdx
				}
			}

			shared := selected.Generation == data.Resource.Generation && selected.Generation != 0
			group("identity", s.Identity, s.Account+" • "+s.Session, func() {
				line(s.Account, selected.AccountID)
				line(s.Session, selected.ID)
				line(s.Status, s.SessionActive)
				line(s.Generation, fmt.Sprint(selected.Generation))
			})
			workSummary := selected.Title
			if workSummary == "" {
				workSummary = s.Unavailable
			}
			group("work", s.Work, workSummary, func() {
				line(s.Work, selected.Title)
				if selected.Season > 0 {
					line(s.Season, fmt.Sprint(selected.Season))
				}
				if selected.Episode > 0 {
					line(s.Episode, fmt.Sprint(selected.Episode))
				}
				if selected.Identity.WorkID != "" {
					line(s.WorkID, selected.Identity.WorkID)
				}
				if selected.Identity.EpisodeID != "" {
					line(s.EpisodeID, selected.Identity.EpisodeID)
				}
				if selected.Playback != nil {
					line(s.Position, fmt.Sprintf("%.1f s", selected.Playback.Position))
				} else if shared && data.Resource.Playback != nil {
					line("", s.Shared)
					line(s.Position, fmt.Sprintf("%.1f s", data.Resource.Playback.Position))
				}
			})
			inventorySummary := func(values []string) string {
				if !shared || len(values) == 0 {
					return s.Unavailable
				}
				return strings.Join(values, ", ")
			}
			bufferSummary, deliverySummary := s.Unavailable, s.Unavailable
			if shared && data.Resource.Window != nil {
				bufferSummary = fmt.Sprintf("%.1f s • %s", data.Resource.Window.DeliveredDuration, s.Shared)
				switch data.Resource.Window.Status {
				case "preparing":
					deliverySummary = s.Preparing
				case "ready":
					deliverySummary = s.Ready
				case "stalled":
					deliverySummary = s.Stalled
				}
			}
			addonIDs := append([]string(nil), selected.InstalledAddonIDs...)
			for _, id := range selected.AuthorizedAddonIDs {
				if !containsString(addonIDs, id) {
					addonIDs = append(addonIDs, id)
				}
			}
			if shared {
				for _, source := range data.Resource.Sources {
					for _, id := range source.AddonIDs {
						if !containsString(addonIDs, id) {
							addonIDs = append(addonIDs, id)
						}
					}
				}
			}
			addonSummary := s.Unavailable
			if len(addonIDs) > 0 {
				addonSummary = fmt.Sprint(len(addonIDs))
			}
			group("addons", s.Addons, addonSummary, func() {
				for _, id := range addonIDs {
					id := id
					nestedGroup("addon:"+selected.ID+":"+id, id, "", func() {
						yesNo := func(value bool) string {
							if value {
								return s.Yes
							}
							return s.No
						}
						if selected.InstalledAddonIDs != nil {
							line(s.Installed, yesNo(containsString(selected.InstalledAddonIDs, id)))
						} else {
							line(s.Installed, s.Unavailable)
						}
						if selected.AuthorizedAddonIDs != nil {
							line(s.Authorized, yesNo(containsString(selected.AuthorizedAddonIDs, id)))
						} else {
							line(s.Authorized, s.Unavailable)
						}
						for _, search := range selected.Searches {
							if search.ID != id {
								continue
							}
							line(s.Priority, fmt.Sprint(search.Priority))
							line(s.Searches, fmt.Sprint(search.Started))
							line(s.Results, fmt.Sprint(search.Results))
							if search.SourceSearches > 0 {
								line(s.RawSources, fmt.Sprint(search.RawResults))
								line(s.RejectedSources, fmt.Sprint(search.RejectedResults))
							}
							line(s.Completed, fmt.Sprint(search.Completed))
							line(s.Canceled, fmt.Sprint(search.Canceled))
							manifest := ""
							switch search.ManifestStatus {
							case "ok":
								manifest = s.ManifestOK
							case "offline", "timeout":
								manifest = s.ManifestOffline
							case "invalid_ref", "invalid_manifest":
								manifest = s.ManifestInvalid
							case "unsupported":
								manifest = s.ManifestUnsupported
							}
							if manifest != "" {
								line(s.Manifest, manifest)
							}
						}
						if shared {
							for _, source := range data.Resource.Sources {
								if !containsString(source.AddonIDs, id) {
									continue
								}
								name := source.InfoHash
								if name == "" {
									name = source.ID[:min(12, len(source.ID))]
								}
								line(s.Source, name)
							}
						}
					})
				}
				if len(addonIDs) == 0 {
					line("", s.Unavailable)
				}
			})
			sourceSummary := s.Unavailable
			discoveryStatus := s.DiscoveryPending
			if data.Resource.DiscoveryComplete {
				discoveryStatus = s.DiscoveryComplete
			}
			if shared {
				sourceSummary = fmt.Sprintf("%d • %s", len(data.Resource.Sources), discoveryStatus)
			}
			group("sources", s.Sources, sourceSummary, func() {
				if !shared {
					line("", s.Unavailable)
					return
				}
				line("", s.Shared)
				line(s.Status, discoveryStatus)
				for _, source := range data.Resource.Sources {
					source := source
					name := source.InfoHash
					if name == "" {
						name = source.ID[:min(12, len(source.ID))]
					}
					nestedGroup("source:"+source.ID, s.Source+"  "+name, "", func() {
						yesNo := func(value bool) string {
							if value {
								return s.Yes
							}
							return s.No
						}
						line(s.Discovered, yesNo(source.Discovered))
						line(s.Validated, yesNo(source.Validated))
						line(s.Available, yesNo(source.Available))
						if source.FileName != "" {
							line(s.FileName, source.FileName)
						}
						for _, title := range source.Titles {
							line(s.Titles, title)
						}
						for _, stream := range source.Streams {
							label := s.Video
							if stream.Type == "audio" {
								label = s.Audio
							} else if stream.Type == "subtitle" {
								label = s.Subtitles
							}
							value := stream.Codec
							if stream.Language != "" {
								value += "  •  " + stream.Language
							}
							if stream.Width > 0 && stream.Height > 0 {
								value += fmt.Sprintf("  •  %d × %d", stream.Width, stream.Height)
							}
							if stream.Channels > 0 {
								value += fmt.Sprintf("  •  %d ch", stream.Channels)
							}
							line(label, value)
						}
						for _, id := range source.AddonIDs {
							line(s.Addons, id)
						}
					})
				}
			})
			inventory := func(values []string) {
				if !shared {
					line("", s.Unavailable)
					return
				}
				line("", s.Shared)
				if len(values) == 0 {
					line("", s.Unavailable)
				} else {
					for _, v := range values {
						line("", v)
					}
				}
			}
			group("video", s.Video, inventorySummary(data.Resource.Qualities), func() {
				if selected.Playback != nil && selected.Playback.Quality != "" {
					line(s.Selected, selected.Playback.Quality)
				} else if shared && data.Resource.Playback != nil && data.Resource.Playback.Quality != "" {
					line("", s.Shared)
					line(s.Selected, data.Resource.Playback.Quality)
				}
				inventory(data.Resource.Qualities)
				if !shared || data.Resource.Window == nil {
					return
				}
				window := data.Resource.Window
				if window.Quality != "" {
					line(s.Quality, window.Quality)
				}
				for _, source := range data.Resource.Sources {
					if source.ID != window.VideoSourceID {
						continue
					}
					name := source.InfoHash
					if name == "" {
						name = source.ID[:min(12, len(source.ID))]
					}
					line(s.Source, name)
					for _, addon := range source.AddonIDs {
						line(s.Addons, addon)
					}
				}
			})
			showTrack := func(track inspectorTrack) {
				label := track.Language
				if track.Selected {
					label += " • " + s.Selected
				}
				line("", label)
				if track.Codec != "" {
					line(s.Codec, track.Codec)
				}
				if track.Channels > 0 {
					line(s.Channels, fmt.Sprint(track.Channels))
				}
				for _, addon := range track.AddonIDs {
					line(s.Addons, addon)
				}
				for _, source := range data.Resource.Sources {
					if source.ID != track.SourceID {
						continue
					}
					name := source.InfoHash
					if name == "" {
						name = source.ID[:min(12, len(source.ID))]
					}
					line(s.Source, name)
					for _, addon := range source.AddonIDs {
						line(s.Addons, addon)
					}
				}
			}
			showInventoryTracks := func(prefix string, tracks []inspectorTrack) {
				for _, track := range tracks {
					track := track
					label := track.Language
					if label == "" {
						label = s.Unavailable
					}
					nestedGroup(prefix+":"+track.ID, label, "", func() {
						showTrack(track)
					})
				}
			}
			group("audio", s.Audio, inventorySummary(data.Resource.Audios), func() {
				if selected.Playback != nil && selected.Playback.Audio != "" {
					line(s.Selected, selected.Playback.Audio)
				} else if shared && data.Resource.Playback != nil && data.Resource.Playback.Audio != "" {
					line("", s.Shared)
					line(s.Selected, data.Resource.Playback.Audio)
				}
				inventory(data.Resource.Audios)
				if shared {
					showInventoryTracks("audio-track", data.Resource.AudioCandidates)
				}
				if shared && data.Resource.Window != nil {
					for _, track := range data.Resource.Window.AudioTracks {
						showTrack(track)
					}
				}
			})
			group("subtitles", s.Subtitles, inventorySummary(data.Resource.Subtitles), func() {
				inventory(data.Resource.Subtitles)
				if shared {
					showInventoryTracks("subtitle-track", data.Resource.SubtitleTracks)
				}
				if shared && data.Resource.Window != nil && data.Resource.Window.SubtitleTrack != nil {
					showTrack(*data.Resource.Window.SubtitleTrack)
				}
			})
			group("buffer", s.Buffer, bufferSummary, func() {
				if selected.Playback != nil {
					line(s.Selected, fmt.Sprintf("%.0f s", selected.Playback.BufferSeconds))
				} else if shared && data.Resource.Playback != nil {
					line("", s.Shared)
					line(s.Selected, fmt.Sprintf("%.0f s", data.Resource.Playback.BufferSeconds))
				}
				if !shared || data.Resource.Window == nil {
					line("", s.Unavailable)
					return
				}
				window := data.Resource.Window
				line("", s.Shared)
				line(s.WindowStart, fmt.Sprintf("%.1f s", window.Start))
				line(s.Duration, fmt.Sprintf("%.1f s", window.Duration))
				line(s.Buffered, fmt.Sprintf("%.1f s", window.DeliveredDuration))
			})
			group("network", s.Network, fmt.Sprintf("%d %s • %s", snapshot.Delta.Peers, s.Peers, s.Shared), func() {
				line("", s.Shared)
				line(s.Peers, fmt.Sprint(snapshot.Delta.Peers))
				line(s.DownloadRate, snapshot.Delta.DownloadRate)
				line(s.UploadRate, snapshot.Delta.UploadRate)
				line(ui.LabelTotalDownload, snapshot.Delta.TotalDownloaded)
				line(ui.LabelTotalUpload, snapshot.Delta.TotalUploaded)
			})
			group("storage", s.Storage, s.Shared, func() {
				if !shared || data.Resource.Window == nil {
					line("", s.Unavailable)
					return
				}
				line("", s.Shared)
				line(s.CacheBytes, fmt.Sprint(data.Resource.Window.CacheBytes))
			})
			group("delivery", s.Delivery, deliverySummary, func() {
				line("", s.Shared)
				line(s.LogFailures, fmt.Sprint(data.LogFailures))
				if !shared || data.Resource.Window == nil {
					line("", s.Unavailable)
					return
				}
				status := s.Unavailable
				switch data.Resource.Window.Status {
				case "preparing":
					status = s.Preparing
				case "ready":
					status = s.Ready
				case "stalled":
					status = s.Stalled
				}
				line(s.Status, status)
			})
		}
	}

	inspectorView.maxScroll = max(0, y+inspectorView.scroll+24-contentBottom)
	if inspectorView.scroll > inspectorView.maxScroll {
		inspectorView.scroll = inspectorView.maxScroll
		if globalHwnd != 0 {
			procInvalidateRect.Call(uintptr(globalHwnd), 0, 0)
		}
	}
	page := max(int32(1), contentBottom-headerHeight)
	info := inspectorScrollInfo{Size: uint32(unsafe.Sizeof(inspectorScrollInfo{})), Mask: 0x7, Max: inspectorView.maxScroll + page - 1, Page: uint32(page), Pos: inspectorView.scroll}
	if globalHwnd != 0 {
		inspectorSetScrollInfo.Call(uintptr(globalHwnd), 1, uintptr(unsafe.Pointer(&info)), 1)
	}
	inspectorRestoreDC.Call(hdc, saved)

	// Footer (48px height, border-top 1px solid #303036, left status, right LAN URL)
	footerTop := max(int32(0), rc.Bottom-footerHeight)
	inspectorFill(hdc, RECT{0, footerTop, rc.Right, footerTop + 1}, inspectorBorderBrush)
	status, statusColor := s.Active, inspectorColor(inspectorColors.Success)
	if !connected {
		status, statusColor = s.Disconnected, inspectorColor(inspectorColors.Error)
	}
	inspectorText(hdc, "●  "+status, RECT{28, footerTop + 1, rc.Right / 2, rc.Bottom}, fontInspectorSmall, statusColor)
	inspectorRightText(hdc, snapshot.Delta.LanURL, RECT{rc.Right / 2, footerTop + 1, rc.Right - 28, rc.Bottom}, fontInspectorSmall, inspectorColor(inspectorColors.Secondary))
}
