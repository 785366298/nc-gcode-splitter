//go:build windows

package main

// 分段排序/合并窗口（双栏布局）：
// 左右 A/B 两栏各有工具栏（添加/删除/清空/升序/查看代码）和保存/另存为，
// 中间一列移动按钮（选中右移/选中左移/两栏互换/撤销）。
// 拖入 NC 文件按刀具拆成条目，条目可拖动实时换位、左右互拖；
// 保存按栏拼成新 NC 文件，绝不覆盖原文件。

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

var (
	procSetWindowLongPtrW    = user32.NewProc("SetWindowLongPtrW")
	procCallWindowProcW      = user32.NewProc("CallWindowProcW")
	procGetCursorPos         = user32.NewProc("GetCursorPos")
	procGetWindowRect        = user32.NewProc("GetWindowRect")
	procSetForegroundWindow  = user32.NewProc("SetForegroundWindow")
	procGetSaveFileNameW     = comdlg32.NewProc("GetSaveFileNameW")
	procDragQueryPoint       = shell32.NewProc("DragQueryPoint")
	procSetCursor            = user32.NewProc("SetCursor")
	procSetTimer             = user32.NewProc("SetTimer")
	procKillTimer            = user32.NewProc("KillTimer")
	procMoveWindow           = user32.NewProc("MoveWindow")
	procSetLayeredWindowAttr = user32.NewProc("SetLayeredWindowAttributes")
	procGetKeyState          = user32.NewProc("GetKeyState")
	procSetCapture           = user32.NewProc("SetCapture")
	procReleaseCapture       = user32.NewProc("ReleaseCapture")
	procSetFocus             = user32.NewProc("SetFocus")
	procIsWindow             = user32.NewProc("IsWindow")
	procDeleteObject         = gdi32.NewProc("DeleteObject")
	procCreateSolidBrush     = gdi32.NewProc("CreateSolidBrush")
	procCreatePen            = gdi32.NewProc("CreatePen")
	procSelectObject         = gdi32.NewProc("SelectObject")
	procRoundRect            = gdi32.NewProc("RoundRect")
	procDrawTextW            = user32.NewProc("DrawTextW")
)

const (
	wmLButtonDown    = 0x0201
	wmLButtonUp      = 0x0202
	wmLButtonDblClk  = 0x0203
	wmMouseMove      = 0x0200
	wmCaptureChanged = 0x0215
	wmTimer          = 0x0113
	wmKeyDown        = 0x0100
	wmKeyUp          = 0x0101
	lbAddString      = 0x0180
	lbResetContent   = 0x0184
	lbSetCurSel      = 0x0186
	lbGetCurSel      = 0x0188
	lbGetTopIndex    = 0x018E
	lbSetTopIndex    = 0x0197
	lbGetItemRect    = 0x0198
	lbItemFromPoint  = 0x01A9
	lbsNotify        = 0x0001
	lbsHasStrings    = 0x0040
	lbsNoIntegralH   = 0x0100
	lbsExtendedSel   = 0x0800
	lbGetSelCount    = 0x0190
	lbGetSelItems    = 0x0191
	lbSetSel         = 0x0185
	wmArrangeDone    = wmApp + 10
	wsCaption        = 0x00C00000
	wsSysMenu        = 0x00080000
	wsMinimizeBox    = 0x00020000
	ssRight          = 0x0002
	ssCenter         = 0x0001
	ssOwnerDraw      = 0x000D
	wmDrawItem       = 0x002B
)

// 控件 ID：每栏一组（base + side*100 + kind），中间列和状态栏单独编号
const (
	kindList = 1 + iota
	kindTitle
	kindPanelStatus
	kindAdd
	kindDelete
	kindClear
	kindSort
	kindCode
	kindFooter
	kindSave
	kindSaveAs
	kindSelectAll
)

const (
	idMidSelRight = 2301 + iota
	idMidSwap
	idMidSelLeft
	idMidUndo
	idBottomStatus
	idDropHint
)

func ctrlID(side, kind int) int { return 2000 + side*100 + kind }

type point struct{ x, y int32 }

var (
	dropCardFonts  [3]uintptr // 拖放卡片：图标/标题/正文字体
	arrangeHwnd    uintptr
	arrangeCtrl    = map[int]uintptr{}
	arrangeItems   [2][]SegmentItem // 0=A栏(左) 1=B栏(右)
	arrangeDirty   [2]bool
	arrangeSaving  bool
	savingSide     int
	arrangeSaveErr error
	arrangeSavedTo []string
	undoStack      [][2][]SegmentItem

	oldListProc   = map[uintptr]uintptr{}
	dragPotential bool
	dragging      bool
	dragSide      int
	dragIndex     int
	dragIndexes   []int // 正在拖的一组条目下标
	pendingGroup  []int // 按下时已选中的整组（防列表框按下瞬间把多选收成单选）
	boxSelecting  bool  // 正在自接管框选（Ctrl+拖动或空白处拖动）
	boxMoved      bool
	boxSide       int
	boxAnchor     int
	boxBaseSel    []int
	dragStart     point
	dragTargetOK  bool
	dragSnapshot  [2][]SegmentItem
	ghostHwnd     uintptr
	arrangeFont   uintptr
	arrangeFonts  []uintptr // 本窗口创建的字体，销毁时 DeleteObject
	// 回调只创建一次复用，避免反复开关窗口泄漏回调槽
	arrangeWndProcCb uintptr
	listBoxProcCb    uintptr
	codeViewProcCb   uintptr
	buttonProcCb     uintptr
	oldButtonProc    = map[uintptr]uintptr{}
)

func sideName(side int) string {
	if side == 0 {
		return "A"
	}
	return "B"
}

func arrangeMsg(text, title string, flags uintptr) int {
	return msgBoxOwner(arrangeHwnd, text, title, flags)
}

func copyItems(items []SegmentItem) []SegmentItem {
	return append([]SegmentItem{}, items...)
}

func pushUndo() {
	undoStack = append(undoStack, [2][]SegmentItem{copyItems(arrangeItems[0]), copyItems(arrangeItems[1])})
	if len(undoStack) > 50 {
		undoStack = undoStack[len(undoStack)-50:]
	}
}

func doUndo() {
	if savingGuard() {
		return
	}
	if len(undoStack) == 0 {
		arrStatus("没有可撤销的操作。")
		return
	}
	last := undoStack[len(undoStack)-1]
	undoStack = undoStack[:len(undoStack)-1]
	arrangeItems = last
	arrangeDirty = [2]bool{true, true}
	refreshArrange(-1, -1)
	arrStatus("已撤销上一步。")
}

func arrangeCallback() uintptr {
	if arrangeWndProcCb == 0 {
		arrangeWndProcCb = syscall.NewCallback(arrangeWndProc)
	}
	return arrangeWndProcCb
}

func listCallback() uintptr {
	if listBoxProcCb == 0 {
		listBoxProcCb = syscall.NewCallback(listBoxProc)
	}
	return listBoxProcCb
}

func codeViewCallback() uintptr {
	if codeViewProcCb == 0 {
		codeViewProcCb = syscall.NewCallback(codeViewProc)
	}
	return codeViewProcCb
}

// savingGuard 保存期间禁止一切修改列表的操作，统一入口拦截。
func savingGuard() bool {
	if arrangeSaving {
		arrStatus("正在保存，保存完成前不能修改列表。")
		return true
	}
	return false
}

func openArrangeWindow() {
	if arrangeHwnd != 0 {
		procSetForegroundWindow.Call(arrangeHwnd)
		return
	}
	hInst, _, _ := procGetModuleHandleW.Call(0)
	cursor, _, _ := procLoadCursorW.Call(0, 32512)
	icon, _, _ := procLoadIconW.Call(hInst, 1)
	if icon == 0 {
		icon, _, _ = procLoadIconW.Call(0, 32512)
	}
	bgBrush, _, _ := procGetSysColorBrush.Call(5)
	className := u16("NCSplitArrangeWindow")
	wc := wndClassEx{
		cbSize:        uint32(unsafe.Sizeof(wndClassEx{})),
		lpfnWndProc:   arrangeCallback(),
		hInstance:     hInst,
		hIcon:         icon,
		hCursor:       cursor,
		hbrBackground: bgBrush,
		lpszClassName: className,
		hIconSm:       icon,
	}
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

	style := uintptr(wsCaption | wsSysMenu | wsMinimizeBox)
	rc := rect{0, 0, int32(sc(1180)), int32(sc(744))}
	procAdjustWindowRectEx.Call(uintptr(unsafe.Pointer(&rc)), style, 0, wsExAcceptFiles)
	hwnd, _, _ := procCreateWindowExW.Call(
		wsExAcceptFiles, u16ptr(className), u16ptr(u16("分段排序 / 合并 — 双栏刀具分段")),
		style, 0x80000000, 0x80000000,
		uintptr(int(rc.right-rc.left)), uintptr(int(rc.bottom-rc.top)),
		0, 0, hInst, 0)
	if hwnd == 0 {
		msgBox("排序窗口创建失败。", "G代码分割工具", mbOK|mbIconError)
		return
	}
	arrangeHwnd = hwnd
	buildArrangeControls()
	procDragAcceptFiles.Call(arrangeHwnd, 1)
	refreshArrange(-1, -1)
	procShowWindow.Call(arrangeHwnd, 1)
	procUpdateWindow.Call(arrangeHwnd)
}

func arrControl(class, text string, style, exStyle uintptr, x, y, w, h, id int, font uintptr) uintptr {
	hwnd := createControlParent(arrangeHwnd, class, text, style, exStyle, x, y, w, h, id, font)
	if id != 0 {
		arrangeCtrl[id] = hwnd
	}
	if class == "BUTTON" && hwnd != 0 {
		if buttonProcCb == 0 {
			buttonProcCb = syscall.NewCallback(buttonProc)
		}
		old, _, _ := procSetWindowLongPtrW.Call(hwnd, ^uintptr(3), buttonProcCb)
		oldButtonProc[hwnd] = old
	}
	return hwnd
}

// handleArrangeKey 窗口层快捷键：Ctrl+Z 撤销、Ctrl+A 全选、Delete 删除。
// 作用栏取当前有选中的一栏（默认 A 栏）。返回是否已处理。
func handleArrangeKey(wParam uintptr) bool {
	if dragging || boxSelecting || arrangeSaving {
		return false
	}
	ctrl, _, _ := procGetKeyState.Call(0x11)
	side := 0
	if len(selectedIndexes(1)) > 0 {
		side = 1
	}
	switch {
	case ctrl&0x8000 != 0 && (wParam == 'Z' || wParam == 'z'):
		doUndo()
	case ctrl&0x8000 != 0 && (wParam == 'A' || wParam == 'a'):
		clearOtherSelection(side)
		for i := range arrangeItems[side] {
			sendMsg(sideListHwnd(side), lbSetSel, 1, uintptr(i))
		}
		updateFooter(side)
	case wParam == 0x2E: // Delete
		deleteSelected(side)
	default:
		return false
	}
	return true
}

func buttonProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) (ret uintptr) {
	defer func() {
		if r := recover(); r != nil {
			ret = 0
		}
	}()
	if msg == wmKeyDown && handleArrangeKey(wParam) {
		return 0
	}
	r, _, _ := procCallWindowProcW.Call(oldButtonProc[hwnd], hwnd, uintptr(msg), wParam, lParam)
	return r
}

type drawItemStruct struct {
	ctlType    uint32
	ctlID      uint32
	itemID     uint32
	itemAction uint32
	itemState  uint32
	hwndItem   uintptr
	hDC        uintptr
	rcItem     rect
	itemData   uintptr
}

// drawDropCard 自绘中间列的拖放提示卡片：浅蓝底、蓝色虚线圆角边框、
// 大箭头 + 粗标题 + 说明，比原来的小灰框醒目得多。
func drawDropCard(lParam unsafe.Pointer) {
	dis := (*drawItemStruct)(unsafe.Pointer(lParam))
	hdc := dis.hDC
	rc := dis.rcItem
	brush, _, _ := procCreateSolidBrush.Call(0x00FEEADB)           // 浅蓝 RGB(219,234,254)
	pen, _, _ := procCreatePen.Call(1, uintptr(sc(2)), 0x00EB6325) // PS_DASH，蓝 RGB(37,99,235)
	oldBrush, _, _ := procSelectObject.Call(hdc, brush)
	oldPen, _, _ := procSelectObject.Call(hdc, pen)
	procRoundRect.Call(hdc, uintptr(rc.left+1), uintptr(rc.top+1), uintptr(rc.right-1), uintptr(rc.bottom-1),
		uintptr(sc(16)), uintptr(sc(16)))
	procSelectObject.Call(hdc, oldBrush)
	procSelectObject.Call(hdc, oldPen)
	procDeleteObject.Call(brush)
	procDeleteObject.Call(pen)
	procSetBkMode.Call(hdc, 1) // TRANSPARENT
	line := func(text string, font uintptr, color uintptr, y, h int) {
		oldFont, _, _ := procSelectObject.Call(hdc, font)
		procSetTextColor.Call(hdc, color)
		r := rect{rc.left + int32(sc(4)), rc.top + int32(sc(y)), rc.right - int32(sc(4)), rc.top + int32(sc(y+h))}
		procDrawTextW.Call(hdc, u16ptr(u16(text)), ^uintptr(0), uintptr(unsafe.Pointer(&r)), 0x0001|0x0020) // DT_CENTER|DT_SINGLELINE
		procSelectObject.Call(hdc, oldFont)
	}
	blue := uintptr(0x00EB6325)
	dark := uintptr(0x00514137) // RGB(55,65,81)
	line("↓", dropCardFonts[0], blue, 16, 46)
	line("拖入 NC 文件", dropCardFonts[1], blue, 70, 28)
	line("拖到 A 栏或 B 栏", dropCardFonts[2], dark, 108, 22)
	line("自动按刀具分段", dropCardFonts[2], dark, 132, 22)
	line("条目可拖动排序", dropCardFonts[2], dark, 156, 22)
	line("也可点「添加 NC」", dropCardFonts[2], 0x009A8A7A, 186, 20)
}

func buildArrangeControls() {
	font := makeFont(10, false)
	arrangeFont = font
	fontTitle := makeFont(14, true)
	fontHint := makeFont(9, false)
	arrangeFonts = []uintptr{font, fontTitle, fontHint}

	arrControl("STATIC", "双栏 NC 刀具分段", wsChild|wsVisible, 0, 16, 12, 400, 24, 0, fontTitle)
	hint := arrControl("STATIC",
		"把 NC 文件拖进 A 栏或 B 栏，按主窗口当前规则按刀具分段；条目可拖动排序/跨栏移动，保存按栏生成新文件，不覆盖原文件。",
		wsChild|wsVisible, 0, 16, 40, 1148, 18, 0, fontHint)
	hintHwnds[hint] = true

	for side := 0; side < 2; side++ {
		x := 16
		if side == 1 {
			x = 664
		}
		arrControl("STATIC", "", wsChild|wsVisible, 0, x, 68, 300, 20, ctrlID(side, kindTitle), font)
		st := arrControl("STATIC", "", wsChild|wsVisible|ssRight, 0, x+300, 68, 200, 20, ctrlID(side, kindPanelStatus), fontHint)
		hintHwnds[st] = true
		// 工具栏
		arrControl("BUTTON", "添加 NC", wsChild|wsVisible|wsTabStop|bsPushButton, 0, x, 94, 96, 32, ctrlID(side, kindAdd), font)
		arrControl("BUTTON", "删除", wsChild|wsVisible|wsTabStop|bsPushButton, 0, x+104, 94, 80, 32, ctrlID(side, kindDelete), font)
		arrControl("BUTTON", "清空", wsChild|wsVisible|wsTabStop|bsPushButton, 0, x+192, 94, 80, 32, ctrlID(side, kindClear), font)
		arrControl("BUTTON", "刀号升序", wsChild|wsVisible|wsTabStop|bsPushButton, 0, x+280, 94, 104, 32, ctrlID(side, kindSort), font)
		arrControl("BUTTON", "查看代码", wsChild|wsVisible|wsTabStop|bsPushButton, 0, x+392, 94, 108, 32, ctrlID(side, kindCode), font)
		// 列表
		listStyle := uintptr(wsChild | wsVisible | wsTabStop | wsVScroll | lbsNotify | lbsHasStrings | lbsNoIntegralH | lbsExtendedSel)
		lb := arrControl("LISTBOX", "", listStyle, wsExClientEdge, x, 132, 500, 520, ctrlID(side, kindList), font)
		procDragAcceptFiles.Call(lb, 1)
		old, _, _ := procSetWindowLongPtrW.Call(lb, ^uintptr(3), listCallback())
		oldListProc[lb] = old
		// 栏脚：选中信息 + 保存/另存为
		arrControl("STATIC", "未选择刀具段", wsChild|wsVisible, 0, x, 668, 180, 20, ctrlID(side, kindFooter), fontHint)
		arrControl("BUTTON", "全选/取消", wsChild|wsVisible|wsTabStop|bsPushButton, 0, x+186, 660, 104, 36, ctrlID(side, kindSelectAll), font)
		arrControl("BUTTON", "保存", wsChild|wsVisible|wsTabStop|bsPushButton, 0, x+298, 660, 96, 36, ctrlID(side, kindSave), font)
		arrControl("BUTTON", "另存为", wsChild|wsVisible|wsTabStop|bsDefPushButton, 0, x+402, 660, 98, 36, ctrlID(side, kindSaveAs), font)
	}

	// 中间移动列
	midX := 528
	ml := arrControl("STATIC", "移动操作", wsChild|wsVisible|ssCenter, 0, midX, 180, 124, 20, 0, fontHint)
	hintHwnds[ml] = true
	midBtns := []struct {
		id   int
		text string
	}{
		{idMidSelRight, "选中右移 →"},
		{idMidSelLeft, "← 选中左移"},
		{idMidSwap, "两栏互换"},
		{idMidUndo, "撤销 (Ctrl+Z)"},
	}
	for i, b := range midBtns {
		arrControl("BUTTON", b.text, wsChild|wsVisible|wsTabStop|bsPushButton, 0, midX, 208+i*54, 124, 40, b.id, font)
	}
	// 拖放提示卡片：大号蓝色虚线框（自绘，见 drawDropCard），与列表等高对齐
	dropCardFonts = [3]uintptr{makeFont(26, true), makeFont(12, true), makeFont(10, false)}
	arrangeFonts = append(arrangeFonts, dropCardFonts[:]...)
	arrControl("STATIC", "", wsChild|wsVisible|ssOwnerDraw, 0, midX, 436, 124, 216, idDropHint, 0)

	// 底部状态栏
	arrControl("STATIC", "", wsChild|wsVisible, 0, 16, 712, 660, 20, idBottomStatus, fontHint)
	scHint := arrControl("STATIC", "双击 查看代码 · Ctrl+拖动 框选 · Ctrl+Z 撤销 · Delete 删除 · 拖拽 排序/跨栏",
		wsChild|wsVisible|ssRight, 0, 700, 712, 464, 20, 0, fontHint)
	hintHwnds[scHint] = true
}

func arrStatus(s string) {
	if h := arrangeCtrl[idBottomStatus]; h != 0 {
		setText(h, s)
	}
}

func sideListHwnd(side int) uintptr { return arrangeCtrl[ctrlID(side, kindList)] }

func rowText(i int, it SegmentItem) string {
	desc := it.Label
	if it.Name != "" {
		desc += "  " + it.Name
	}
	return fmt.Sprintf("%d    %s    %s", i+1, desc, filepath.Base(it.SourcePath))
}

func refreshArrange(selSide, selIndex int) {
	if selIndex >= 0 {
		refreshArrangeMulti(selSide, []int{selIndex})
	} else {
		refreshArrangeMulti(selSide, nil)
	}
}

func refreshArrangeMulti(selSide int, selIndexes []int) {
	totalLines := 0
	sources := map[string]bool{}
	for side := 0; side < 2; side++ {
		items := arrangeItems[side]
		lines := 0
		for _, it := range items {
			lines += it.Lines
			sources[it.SourcePath] = true
		}
		totalLines += lines
		if h := arrangeCtrl[ctrlID(side, kindTitle)]; h != 0 {
			setText(h, fmt.Sprintf("NC 分段列表 %s    %d 段", sideName(side), len(items)))
		}
		if h := arrangeCtrl[ctrlID(side, kindPanelStatus)]; h != 0 {
			state := "已保存"
			if arrangeDirty[side] {
				state = "未保存"
			}
			if len(items) == 0 {
				state = "空栏"
			}
			setText(h, fmt.Sprintf("%s 栏清单 · %s · %d 行代码", sideName(side), state, lines))
		}
		lb := sideListHwnd(side)
		if lb != 0 {
			top := int(int32(sendMsg(lb, lbGetTopIndex, 0, 0)))
			sendMsg(lb, lbResetContent, 0, 0)
			for i, it := range items {
				sendMsg(lb, lbAddString, 0, u16ptr(u16(rowText(i, it))))
			}
			if top > 0 {
				sendMsg(lb, lbSetTopIndex, uintptr(top), 0)
			}
			if selSide == side {
				for _, si := range selIndexes {
					if si >= 0 && si < len(items) {
						sendMsg(lb, lbSetSel, 1, uintptr(si))
					}
				}
			}
		}
		has := len(items) > 0 && !arrangeSaving
		enable(arrangeCtrl[ctrlID(side, kindSave)], has)
		enable(arrangeCtrl[ctrlID(side, kindSaveAs)], has)
		updateFooter(side)
	}
	_ = totalLines
	_ = sources
}

func bottomTotals() string {
	totalLines := 0
	sources := map[string]bool{}
	for side := 0; side < 2; side++ {
		for _, it := range arrangeItems[side] {
			totalLines += it.Lines
			sources[it.SourcePath] = true
		}
	}
	return fmt.Sprintf("来自 %d 个 NC 文件 · 共 %d 个刀具段 · %d 行代码",
		len(sources), len(arrangeItems[0])+len(arrangeItems[1]), totalLines)
}

// clearOtherSelection 选中一栏时清掉另一栏的选中，避免两栏同时选中搞混。
func clearOtherSelection(side int) {
	other := 1 - side
	for i := range arrangeItems[other] {
		sendMsg(sideListHwnd(other), lbSetSel, 0, uintptr(i))
	}
	updateFooter(other)
}

func updateFooter(side int) {
	h := arrangeCtrl[ctrlID(side, kindFooter)]
	if h == 0 {
		return
	}
	idxs := selectedIndexes(side)
	if len(idxs) == 0 {
		setText(h, "未选择刀具段")
		return
	}
	if len(idxs) > 1 {
		setText(h, fmt.Sprintf("已选 %d 段", len(idxs)))
		return
	}
	sel := idxs[0]
	it := arrangeItems[side][sel]
	desc := it.Label
	if it.Name != "" {
		desc += " " + it.Name
	}
	setText(h, fmt.Sprintf("已选第 %d 段：%s（%d 行）", sel+1, desc, it.Lines))
}

func selectedIndexes(side int) []int {
	count := int(int32(sendMsg(sideListHwnd(side), lbGetSelCount, 0, 0)))
	if count <= 0 {
		return nil
	}
	buf := make([]int32, count)
	n := int(int32(sendMsg(sideListHwnd(side), lbGetSelItems, uintptr(count), uintptr(unsafe.Pointer(&buf[0])))))
	var out []int
	for i := 0; i < n && i < count; i++ {
		if int(buf[i]) >= 0 && int(buf[i]) < len(arrangeItems[side]) {
			out = append(out, int(buf[i]))
		}
	}
	return out
}

func toggleSelectAll(side int) {
	if savingGuard() {
		return
	}
	clearOtherSelection(side)
	if len(arrangeItems[side]) == 0 {
		return
	}
	all := len(selectedIndexes(side)) == len(arrangeItems[side])
	for i := range arrangeItems[side] {
		v := uintptr(1)
		if all {
			v = 0
		}
		sendMsg(sideListHwnd(side), lbSetSel, v, uintptr(i))
	}
	updateFooter(side)
}

func mainSettings() (preset int, custom string, toolComment bool, header int) {
	preset = int(sendMsg(controls[idPresetCombo], cbGetCurSel, 0, 0))
	header = int(sendMsg(controls[idHeaderCombo], cbGetCurSel, 0, 0))
	if preset < 0 {
		preset = 0
	}
	if header < 0 {
		header = 0
	}
	custom = strings.TrimSpace(getText(controls[idCustomEdit]))
	toolComment = sendMsg(controls[idToolCommentCheck], bmGetCheck, 0, 0) == 1
	return
}

func addFilesToSide(side int, paths []string) {
	if savingGuard() {
		return
	}
	preset, custom, toolComment, header := mainSettings()
	var parsed []SegmentItem
	var failures []string
	for _, p := range paths {
		items, err := ParseSegments(p, preset, custom, toolComment, header)
		if err != nil {
			failures = append(failures, err.Error())
			continue
		}
		parsed = append(parsed, items...)
	}
	if len(parsed) > 0 {
		pushUndo()
		arrangeItems[side] = append(arrangeItems[side], parsed...)
		arrangeDirty[side] = true
		refreshArrange(side, len(arrangeItems[side])-len(parsed))
		arrStatus(fmt.Sprintf("就绪 · 已把 %d 个分段加进 %s 栏。%s", len(parsed), sideName(side), bottomTotals()))
	}
	if len(failures) > 0 {
		arrangeMsg(strings.Join(failures, "\n\n"), "有文件没加进来", mbOK|mbIconWarning)
	}
}

func droppedFiles(hDrop uintptr) []string {
	count, _, _ := procDragQueryFileW.Call(hDrop, 0xFFFFFFFF, 0, 0)
	var paths []string
	buf := make([]uint16, 32768)
	for i := uintptr(0); i < count; i++ {
		n, _, _ := procDragQueryFileW.Call(hDrop, i, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		if n > 0 {
			paths = append(paths, syscall.UTF16ToString(buf[:n]))
		}
	}
	procDragFinish.Call(hDrop)
	return paths
}

func arrangeWndProc(hwnd uintptr, msg uint32, wParam uintptr, lParam unsafe.Pointer) (ret uintptr) {
	defer func() {
		if r := recover(); r != nil {
			ret = 0
		}
	}()
	switch msg {
	case wmCommand:
		id := int(wParam & 0xFFFF)
		code := int(wParam >> 16)
		// 列表选中变化更新栏脚
		for side := 0; side < 2; side++ {
			if id == ctrlID(side, kindList) && code == 1 { // LBN_SELCHANGE
				updateFooter(side)
				return 0
			}
		}
		switch id {
		case idMidSelRight:
			moveSelectedToOther(0)
		case idMidSelLeft:
			moveSelectedToOther(1)
		case idMidSwap:
			if savingGuard() {
				return 0
			}
			if len(arrangeItems[0])+len(arrangeItems[1]) > 0 {
				pushUndo()
				arrangeItems[0], arrangeItems[1] = arrangeItems[1], arrangeItems[0]
				arrangeDirty = [2]bool{true, true}
				refreshArrange(-1, -1)
				arrStatus("两栏已互换。" + bottomTotals())
			}
		case idMidUndo:
			doUndo()
		default:
			for side := 0; side < 2; side++ {
				switch id {
				case ctrlID(side, kindAdd):
					if p := pickNCFile(arrangeHwnd); p != "" {
						addFilesToSide(side, []string{p})
					}
				case ctrlID(side, kindDelete):
					deleteSelected(side)
				case ctrlID(side, kindClear):
					clearSide(side)
				case ctrlID(side, kindSort):
					sortSide(side)
				case ctrlID(side, kindCode):
					viewCode(side)
				case ctrlID(side, kindSave):
					arrangeSaveSide(side, false)
				case ctrlID(side, kindSaveAs):
					arrangeSaveSide(side, true)
				case ctrlID(side, kindSelectAll):
					toggleSelectAll(side)
				}
			}
		}
		return 0
	case wmDropFiles:
		if arrangeSaving {
			droppedFiles(wParam) // 释放拖放句柄
			arrStatus("正在保存，保存完成前不能修改列表。")
			return 0
		}
		var pt point
		procDragQueryPoint.Call(wParam, uintptr(unsafe.Pointer(&pt)))
		side := 0
		if int(pt.x) > sc(590) {
			side = 1
		}
		addFilesToSide(side, droppedFiles(wParam))
		return 0
	case wmKeyDown:
		if handleArrangeKey(wParam) {
			return 0
		}
	case wmArrangeDone:
		arrangeSaving = false
		if arrangeSaveErr != nil {
			refreshArrange(-1, -1)
			arrStatus("保存失败，看弹窗说明。")
			arrangeMsg(arrangeSaveErr.Error(), "保存失败", mbOK|mbIconError)
		} else {
			arrangeDirty[savingSide] = false
			refreshArrange(-1, -1)
			arrStatus("保存完成：" + strings.Join(arrangeSavedTo, "；") + "。" + bottomTotals())
			arrangeMsg("保存完成！已生成新文件（原文件没动）：\n\n"+strings.Join(arrangeSavedTo, "\n")+
				"\n\n提醒：开头保留首个 %/O 号，中间的 %/O 号已剔除；中间的 M30/M02 已改成 M01（可选停止，不能替代程序结束）；结尾统一 M30。"+
				"\n上机前请核对程序头、坐标系、刀补与模态状态。",
				"保存完成", mbOK|mbIconInfo)
		}
		return 0
	case wmDrawItem:
		if wParam == idDropHint {
			drawDropCard(lParam)
			return 1
		}
	case wmCtlColorStatic:
		procSetBkMode.Call(wParam, 1) // TRANSPARENT
		if hintHwnds[uintptr(lParam)] {
			procSetTextColor.Call(wParam, 0x00707070)
		}
		brush, _, _ := procGetSysColorBrush.Call(5)
		return brush
	case wmClose:
		if arrangeSaving {
			arrangeMsg("正在保存，保存完成前不能关窗口。", "请稍等", mbOK|mbIconWarning)
			return 0
		}
		procDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		destroyGhost()
		if codeViewHwnd != 0 {
			if ok, _, _ := procIsWindow.Call(codeViewHwnd); ok != 0 {
				procDestroyWindow.Call(codeViewHwnd)
			}
			codeViewHwnd = 0
		}
		for _, f := range arrangeFonts {
			if f != 0 {
				procDeleteObject.Call(f)
			}
		}
		arrangeFonts = nil
		arrangeFont = 0
		arrangeSaving = false
		dragPotential = false
		dragging = false
		boxSelecting = false
		boxMoved = false
		boxBaseSel = nil
		dragIndexes = nil
		pendingGroup = nil
		dragSnapshot = [2][]SegmentItem{}
		undoStack = nil
		oldListProc = map[uintptr]uintptr{}
		oldButtonProc = map[uintptr]uintptr{}
		arrangeHwnd = 0
		arrangeCtrl = map[int]uintptr{}
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, uintptr(lParam))
	return r
}

func moveSelectedToOther(side int) {
	if savingGuard() {
		return
	}
	idxs := selectedIndexes(side)
	if len(idxs) == 0 {
		arrangeMsg(fmt.Sprintf("先在 %s 栏里点选条目（可 Ctrl/Shift 多选）。", sideName(side)), "还差一步", mbOK|mbIconWarning)
		return
	}
	pushUndo()
	other := 1 - side
	left, right, start := MoveItems(arrangeItems[0], arrangeItems[1], side, idxs, other, len(arrangeItems[other]))
	arrangeItems[0], arrangeItems[1] = left, right
	arrangeDirty = [2]bool{true, true}
	var sel []int
	for i := 0; i < len(idxs); i++ {
		sel = append(sel, start+i)
	}
	refreshArrangeMulti(other, sel)
	arrStatus(fmt.Sprintf("已把 %d 个条目移到 %s 栏末尾。%s", len(idxs), sideName(other), bottomTotals()))
}

func deleteSelected(side int) {
	if savingGuard() {
		return
	}
	idxs := selectedIndexes(side)
	if len(idxs) == 0 {
		arrangeMsg(fmt.Sprintf("先在 %s 栏里点选条目（可多选），再点「删除」。", sideName(side)), "还差一步", mbOK|mbIconWarning)
		return
	}
	pushUndo()
	del := map[int]bool{}
	for _, i := range idxs {
		del[i] = true
	}
	var keep []SegmentItem
	for i, it := range arrangeItems[side] {
		if !del[i] {
			keep = append(keep, it)
		}
	}
	arrangeItems[side] = keep
	arrangeDirty[side] = true
	refreshArrange(side, idxs[0])
	arrStatus(fmt.Sprintf("已删除 %d 个分段条目（原文件不受影响，Ctrl+Z 可撤销）。", len(idxs)))
}

func clearSide(side int) {
	if savingGuard() {
		return
	}
	if len(arrangeItems[side]) == 0 {
		return
	}
	if arrangeMsg(fmt.Sprintf("确定清空 %s 栏吗？\n（只是清掉列表，原文件不受影响，Ctrl+Z 可撤销。）", sideName(side)),
		"确认清空", mbYesNo|mbIconQuest) != idYes {
		return
	}
	pushUndo()
	arrangeItems[side] = nil
	arrangeDirty[side] = true
	refreshArrange(-1, -1)
	arrStatus(fmt.Sprintf("%s 栏已清空。%s", sideName(side), bottomTotals()))
}

func sortSide(side int) {
	if savingGuard() {
		return
	}
	if len(arrangeItems[side]) < 2 {
		return
	}
	pushUndo()
	SortItemsByTool(arrangeItems[side])
	arrangeDirty[side] = true
	refreshArrange(side, 0)
	arrStatus(fmt.Sprintf("%s 栏已按刀号升序（程序头在最前）。", sideName(side)))
}

// ---- 查看代码 ----

var codeViewHwnd uintptr

func viewCode(side int) {
	idxs := selectedIndexes(side)
	sel := -1
	if len(idxs) > 0 {
		sel = idxs[0]
	}
	if sel < 0 {
		arrangeMsg(fmt.Sprintf("先在 %s 栏里点选一个条目，再点「查看代码」。", sideName(side)), "还差一步", mbOK|mbIconWarning)
		return
	}
	it := arrangeItems[side][sel]
	f, err := os.Open(it.SourcePath)
	if err != nil {
		arrangeMsg("打不开来源文件："+err.Error(), "查看代码失败", mbOK|mbIconError)
		return
	}
	defer f.Close()
	const capBytes = 256 * 1024
	n := it.End - it.Start
	truncated := false
	if n > capBytes {
		n = capBytes
		truncated = true
	}
	buf := make([]byte, n)
	if _, err := f.ReadAt(buf, it.Start); err != nil && len(buf) > 0 {
		// 读不满也尽量显示已读部分
	}
	text := decodeText(buf)
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\n", "\r\n")
	if truncated {
		text += "\r\n……（太长，只显示前 256KB）"
	}
	openCodeView(fmt.Sprintf("%s %s — %s", it.Label, it.Name, filepath.Base(it.SourcePath)), text)
}

func openCodeView(title, text string) {
	if codeViewHwnd != 0 {
		if ok, _, _ := procIsWindow.Call(codeViewHwnd); ok != 0 {
			procDestroyWindow.Call(codeViewHwnd)
		}
		codeViewHwnd = 0
	}
	hInst, _, _ := procGetModuleHandleW.Call(0)
	cursor, _, _ := procLoadCursorW.Call(0, 32512)
	bgBrush, _, _ := procGetSysColorBrush.Call(5)
	className := u16("NCSplitCodeView")
	wc := wndClassEx{
		cbSize:        uint32(unsafe.Sizeof(wndClassEx{})),
		lpfnWndProc:   codeViewCallback(),
		hInstance:     hInst,
		hCursor:       cursor,
		hbrBackground: bgBrush,
		lpszClassName: className,
	}
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	style := uintptr(wsCaption | wsSysMenu | wsMinimizeBox)
	rc := rect{0, 0, int32(sc(760)), int32(sc(560))}
	procAdjustWindowRectEx.Call(uintptr(unsafe.Pointer(&rc)), style, 0, 0)
	hwnd, _, _ := procCreateWindowExW.Call(0, u16ptr(className), u16ptr(u16(title)),
		style, 0x80000000, 0x80000000,
		uintptr(int(rc.right-rc.left)), uintptr(int(rc.bottom-rc.top)),
		arrangeHwnd, 0, hInst, 0)
	if hwnd == 0 {
		return
	}
	codeViewHwnd = hwnd
	edit := createControlParent(hwnd, "EDIT", text,
		wsChild|wsVisible|wsVScroll|esMultiLine|esReadOnly|esAutoVScroll|esWantReturn,
		wsExClientEdge, 8, 8, 744, 544, 0, arrangeFont)
	_ = edit
	procShowWindow.Call(hwnd, 1)
	procUpdateWindow.Call(hwnd)
}

func codeViewProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) (ret uintptr) {
	defer func() {
		if r := recover(); r != nil {
			ret = 0
		}
	}()
	switch msg {
	case wmClose:
		procDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		codeViewHwnd = 0
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return r
}

// ---- 列表框子类：拖文件进来 + 鼠标拖条目 + 快捷键 ----

func listBoxProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) (ret uintptr) {
	defer func() {
		if r := recover(); r != nil {
			ret = 0
		}
	}()
	side := 0
	if hwnd == sideListHwnd(1) {
		side = 1
	}
	switch msg {
	case wmDropFiles:
		addFilesToSide(side, droppedFiles(wParam))
		return 0
	case wmLButtonDblClk:
		// 双击条目 = 查看代码
		x := int(int16(lParam & 0xFFFF))
		y := int(int16((lParam >> 16) & 0xFFFF))
		if idx := itemIndexAt(side, x, y); idx >= 0 && idx < len(arrangeItems[side]) {
			clearOtherSelection(side)
			for i := range arrangeItems[side] {
				v := uintptr(0)
				if i == idx {
					v = 1
				}
				sendMsg(sideListHwnd(side), lbSetSel, v, uintptr(i))
			}
			sendMsg(sideListHwnd(side), lbSetCurSel, uintptr(idx), 0)
			updateFooter(side)
			viewCode(side)
		}
		return 0
	case wmLButtonDown:
		x := int(int16(lParam & 0xFFFF))
		y := int(int16((lParam >> 16) & 0xFFFF))
		idx := itemIndexAt(side, x, y)
		// Ctrl+按下 或 空白处按下：自接管框选（系统框选从下往上会漏起始段）
		ctrlAtDown, _, _ := procGetKeyState.Call(0x11)
		if idx < 0 && ctrlAtDown&0x8000 == 0 {
			// 空白处单击：取消该栏选中，不进框选锚点逻辑
			procSetFocus.Call(hwnd)
			for i := range arrangeItems[side] {
				sendMsg(sideListHwnd(side), lbSetSel, 0, uintptr(i))
			}
			clearOtherSelection(side)
			updateFooter(side)
			return 0
		}
		if !arrangeSaving && len(arrangeItems[side]) > 0 && (ctrlAtDown&0x8000 != 0 || idx < 0) {
			anchor := idx
			if anchor < 0 {
				anchor = nearestIndexAt(side, y)
			}
			if anchor >= 0 {
				boxSelecting = true
				boxMoved = false
				boxSide = side
				boxAnchor = anchor
				if ctrlAtDown&0x8000 != 0 {
					boxBaseSel = selectedIndexes(side)
				} else {
					boxBaseSel = nil
				}
				dragStart = cursorPos()
				procSetFocus.Call(hwnd)
				procSetCapture.Call(hwnd)
				clearOtherSelection(side)
				return 0
			}
		}
		// 按下前先记下已选中的整组：列表框默认处理会在按下瞬间把多选收成单选，
		// 不记下来框选完就拖不过去（v1.3.5 的 bug）
		preSel := selectedIndexes(side)
		r, _, _ := procCallWindowProcW.Call(oldListProc[hwnd], hwnd, uintptr(msg), wParam, lParam)
		clearOtherSelection(side)
		// 按住 Ctrl/Shift 按下是框选/连选，不启动条目拖动，交给列表框自己处理
		ctrlDown, _, _ := procGetKeyState.Call(0x11)
		shiftDown, _, _ := procGetKeyState.Call(0x10)
		if idx >= 0 && idx < len(arrangeItems[side]) && !arrangeSaving &&
			ctrlDown&0x8000 == 0 && shiftDown&0x8000 == 0 {
			dragPotential = true
			dragging = false
			dragSide = side
			dragIndex = idx
			dragStart = cursorPos()
			pendingGroup = nil
			for _, i := range preSel {
				if i == idx && len(preSel) > 1 {
					pendingGroup = preSel
				}
			}
			if len(pendingGroup) > 1 {
				// 恢复整组选中显示，让用户看到拖的是整组
				for _, i := range pendingGroup {
					sendMsg(sideListHwnd(side), lbSetSel, 1, uintptr(i))
				}
			}
		}
		updateFooter(side)
		return r
	case wmMouseMove:
		if boxSelecting {
			pt := cursorPos()
			dx := int(pt.x - dragStart.x)
			dy := int(pt.y - dragStart.y)
			if dx*dx+dy*dy >= sc(4)*sc(4) {
				boxMoved = true
			}
			if boxMoved {
				applyBoxSelection(pt)
			}
			return 0
		}
		if dragPotential {
			pt := cursorPos()
			if !dragging {
				dx := int(pt.x - dragStart.x)
				dy := int(pt.y - dragStart.y)
				if dx*dx+dy*dy < sc(5)*sc(5) {
					break
				}
				dragging = true
				dragSnapshot = [2][]SegmentItem{copyItems(arrangeItems[0]), copyItems(arrangeItems[1])}
				// 拖的是已选中的一组就整组走（优先用按下前记下的整组），否则只拖当前一条
				dragIndexes = pendingGroup
				if len(dragIndexes) == 0 {
					dragIndexes = selectedIndexes(dragSide)
				}
				inGroup := false
				for _, i := range dragIndexes {
					if i == dragIndex {
						inGroup = true
					}
				}
				if !inGroup || len(dragIndexes) == 0 {
					dragIndexes = []int{dragIndex}
				}
				ghostText := arrangeItems[dragSide][dragIndex].Display()
				if len(dragIndexes) > 1 {
					ghostText = fmt.Sprintf("%d 个分段", len(dragIndexes))
				}
				createGhost(ghostText, pt)
				procSetTimer.Call(hwnd, 1, 50, 0)
				// 列表框按下时已被系统捕获鼠标，不要再 SetCapture 抢（会误取消拖动）
			}
			moveGhost(pt)
			if cur, _, _ := procLoadCursorW.Call(0, 32646); cur != 0 { // IDC_SIZEALL
				procSetCursor.Call(cur)
			}
			updateDragTarget(pt)
			return 0
		}
	case wmLButtonUp:
		if boxSelecting {
			boxSelecting = false
			procReleaseCapture.Call()
			if !boxMoved {
				// 没拖动 = Ctrl+点选切换这一段
				sel := map[int]bool{}
				for _, i := range boxBaseSel {
					sel[i] = true
				}
				if sel[boxAnchor] {
					delete(sel, boxAnchor)
				} else {
					sel[boxAnchor] = true
				}
				for i := range arrangeItems[boxSide] {
					v := uintptr(0)
					if sel[i] {
						v = 1
					}
					sendMsg(sideListHwnd(boxSide), lbSetSel, v, uintptr(i))
				}
			}
			if idxs := selectedIndexes(boxSide); len(idxs) > 0 {
				sendMsg(sideListHwnd(boxSide), lbSetCurSel, uintptr(idxs[0]), 0)
			}
			updateFooter(boxSide)
			return 0
		}
		if dragging {
			ok := dragTargetOK
			finishDrag()
			// 必须把「松开鼠标」还给列表框处理，否则它内部的框选状态不结束，
			// 之后鼠标上下划还会继续改选中（v1.3.2 的 bug）。
			procCallWindowProcW.Call(oldListProc[hwnd], hwnd, uintptr(msg), wParam, lParam)
			// 默认处理可能把多选收成单选，恢复移动后的整组选中
			if ok {
				refreshArrangeMulti(dragSide, dragIndexes)
			} else {
				refreshArrange(-1, -1)
			}
			updateFooter(0)
			updateFooter(1)
			return 0
		}
		dragPotential = false
		r, _, _ := procCallWindowProcW.Call(oldListProc[hwnd], hwnd, uintptr(msg), wParam, lParam)
		clearOtherSelection(side)
		updateFooter(side)
		return r
	case wmKeyDown:
		ctrl, _, _ := procGetKeyState.Call(0x11) // VK_CONTROL
		switch {
		case dragging && wParam == 0x1B: // Esc
			cancelDrag()
			return 0
		case boxSelecting && wParam == 0x1B: // Esc 取消框选，恢复框选前选中
			boxSelecting = false
			procReleaseCapture.Call()
			for i := range arrangeItems[boxSide] {
				v := uintptr(0)
				for _, b := range boxBaseSel {
					if b == i {
						v = 1
					}
				}
				sendMsg(sideListHwnd(boxSide), lbSetSel, v, uintptr(i))
			}
			updateFooter(boxSide)
			return 0
		case dragging || boxSelecting:
			return 0 // 拖动/框选中忽略其他按键，防状态打乱
		case arrangeSaving:
			return 0
		case ctrl&0x8000 != 0 && (wParam == 'Z' || wParam == 'z'):
			doUndo()
			return 0
		case ctrl&0x8000 != 0 && (wParam == 'A' || wParam == 'a'):
			clearOtherSelection(side)
			for i := range arrangeItems[side] {
				sendMsg(sideListHwnd(side), lbSetSel, 1, uintptr(i))
			}
			updateFooter(side)
			return 0
		case wParam == 0x2E: // Delete
			deleteSelected(side)
			return 0
		}
	case wmKeyUp:
		r, _, _ := procCallWindowProcW.Call(oldListProc[hwnd], hwnd, uintptr(msg), wParam, lParam)
		clearOtherSelection(side)
		updateFooter(side)
		return r
	case wmTimer:
		if dragging {
			pt := cursorPos()
			autoScroll(pt)
			moveGhost(pt)
			updateDragTarget(pt)
			return 0
		}
	case wmCaptureChanged:
		if lParam != hwnd {
			if dragging {
				cancelDrag()
			}
			if boxSelecting {
				boxSelecting = false
				updateFooter(boxSide)
			}
			dragPotential = false
			dragging = false
		}
	}
	r, _, _ := procCallWindowProcW.Call(oldListProc[hwnd], hwnd, uintptr(msg), wParam, lParam)
	return r
}

// nearestIndexAt 空白处按下时找最近的条目下标作框选锚点。
func nearestIndexAt(side, clientY int) int {
	n := len(arrangeItems[side])
	if n == 0 {
		return -1
	}
	for i := 0; i < n; i++ {
		var ir rect
		if sendMsg(sideListHwnd(side), lbGetItemRect, uintptr(i), uintptr(unsafe.Pointer(&ir))) == ^uintptr(0) {
			continue
		}
		if clientY < int(ir.bottom) {
			return i
		}
	}
	return n - 1
}

// applyBoxSelection 锚点到当前鼠标位置整段选中（含锚点，上下方向都不漏），
// Ctrl 框选与原有选中合并。
func applyBoxSelection(pt point) {
	var rc rect
	procGetWindowRect.Call(sideListHwnd(boxSide), uintptr(unsafe.Pointer(&rc)))
	cur := nearestIndexAt(boxSide, int(pt.y-rc.top))
	if cur < 0 {
		return
	}
	lo, hi := boxAnchor, cur
	if lo > hi {
		lo, hi = hi, lo
	}
	sel := map[int]bool{}
	for _, i := range boxBaseSel {
		sel[i] = true
	}
	for i := lo; i <= hi; i++ {
		sel[i] = true
	}
	for i := range arrangeItems[boxSide] {
		v := uintptr(0)
		if sel[i] {
			v = 1
		}
		sendMsg(sideListHwnd(boxSide), lbSetSel, v, uintptr(i))
	}
	updateFooter(boxSide)
}

func cursorPos() point {
	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	return pt
}

func itemIndexAt(side, x, y int) int {
	lParam := uintptr(uint32(uint16(x)) | uint32(uint16(y))<<16)
	r := sendMsg(sideListHwnd(side), lbItemFromPoint, 0, lParam)
	if r>>16 != 0 {
		return -1
	}
	return int(r & 0xFFFF)
}

func insertionIndexAt(side int, pt point) int {
	var rc rect
	procGetWindowRect.Call(sideListHwnd(side), uintptr(unsafe.Pointer(&rc)))
	if pt.x < rc.left || pt.x >= rc.right || pt.y < rc.top || pt.y >= rc.bottom {
		return -1
	}
	clientY := int(pt.y - rc.top)
	for i := range arrangeItems[side] {
		var ir rect
		if sendMsg(sideListHwnd(side), lbGetItemRect, uintptr(i), uintptr(unsafe.Pointer(&ir))) == ^uintptr(0) {
			continue
		}
		if clientY < int(ir.top+ir.bottom)/2 {
			return i
		}
	}
	return len(arrangeItems[side])
}

// updateDragTarget 拖动中实时换位：条目跟着鼠标走，松手即定版。
func updateDragTarget(pt point) {
	dragTargetOK = false
	for side := 0; side < 2; side++ {
		idx := insertionIndexAt(side, pt)
		if idx < 0 {
			continue
		}
		dragTargetOK = true
		// 整组已在目标位置就不动（插入点在组首之前或组尾之后都算原地）
		// 插入点落在整组原跨度内（含非连续多选）就不动，避免整组被压紧改顺序
		if side == dragSide && len(dragIndexes) > 0 &&
			idx >= dragIndexes[0] && idx <= dragIndexes[len(dragIndexes)-1]+1 {
			return
		}
		groupSize := len(dragIndexes)
		left, right, start := MoveItems(arrangeItems[0], arrangeItems[1], dragSide, dragIndexes, side, idx)
		if start < 0 {
			return
		}
		arrangeItems[0], arrangeItems[1] = left, right
		dragSide = side
		dragIndex = start
		dragIndexes = nil
		for i := 0; i < groupSize; i++ {
			dragIndexes = append(dragIndexes, start+i)
		}
		refreshArrangeMulti(dragSide, dragIndexes)
		arrStatus(fmt.Sprintf("正在拖动：已到 %s 栏第 %d 个位置，松开鼠标定版，Esc 取消。", sideName(side), dragIndex+1))
		return
	}
	arrStatus("把条目拖回 A 栏或 B 栏里松开；拖到列表外松开会恢复原顺序。")
}

func endDragCommon() {
	procKillTimer.Call(sideListHwnd(0), 1)
	procKillTimer.Call(sideListHwnd(1), 1)
	destroyGhost()
	dragPotential = false
	dragging = false
}

func sameOrder(a, b [2][]SegmentItem) bool {
	for side := 0; side < 2; side++ {
		if len(a[side]) != len(b[side]) {
			return false
		}
		for i := range a[side] {
			if a[side][i] != b[side][i] {
				return false
			}
		}
	}
	return true
}

func finishDrag() {
	ok := dragTargetOK
	side, index := dragSide, dragIndex
	endDragCommon()
	if !ok {
		arrangeItems = dragSnapshot
		refreshArrange(-1, -1)
		arrStatus("已取消移动，恢复拖动前的顺序。")
		return
	}
	if sameOrder(dragSnapshot, arrangeItems) {
		refreshArrangeMulti(side, dragIndexes)
		arrStatus("顺序没有变化。")
		return
	}
	undoStack = append(undoStack, dragSnapshot)
	if len(undoStack) > 50 {
		undoStack = undoStack[len(undoStack)-50:]
	}
	arrangeDirty = [2]bool{true, true}
	refreshArrangeMulti(side, dragIndexes)
	arrStatus(fmt.Sprintf("已移动 %d 个条目到 %s 栏第 %d 个位置。%s", len(dragIndexes), sideName(side), index+1, bottomTotals()))
}

func cancelDrag() {
	// 通知列表框取消内部框选/捕获状态，避免之后鼠标移动还改选中
	for side := 0; side < 2; side++ {
		sendMsg(sideListHwnd(side), 0x001F, 0, 0) // WM_CANCELMODE
	}
	endDragCommon()
	arrangeItems = dragSnapshot
	refreshArrange(-1, -1)
	arrStatus("已取消拖动，恢复原顺序。")
}

func autoScroll(pt point) {
	for side := 0; side < 2; side++ {
		var rc rect
		procGetWindowRect.Call(sideListHwnd(side), uintptr(unsafe.Pointer(&rc)))
		if pt.x < rc.left || pt.x >= rc.right {
			continue
		}
		top := int(int32(sendMsg(sideListHwnd(side), lbGetTopIndex, 0, 0)))
		edge := int32(sc(24))
		switch {
		case pt.y >= rc.top && pt.y < rc.top+edge && top > 0:
			sendMsg(sideListHwnd(side), lbSetTopIndex, uintptr(top-1), 0)
		case pt.y < rc.bottom && pt.y > rc.bottom-edge:
			sendMsg(sideListHwnd(side), lbSetTopIndex, uintptr(top+1), 0)
		}
	}
}

// ---- 跟随鼠标的半透明条目标签 ----

func createGhost(text string, pt point) {
	destroyGhost()
	if r := []rune(text); len(r) > 36 {
		text = string(r[:36]) + "…"
	}
	hwnd, _, _ := procCreateWindowExW.Call(
		0x00080000|0x00000020|0x00000008|0x00000080,
		u16ptr(u16("STATIC")), u16ptr(u16("  "+text)),
		0x80000000|wsBorder,
		uintptr(int(pt.x)+sc(14)), uintptr(int(pt.y)+sc(16)),
		uintptr(sc(320)), uintptr(sc(26)),
		arrangeHwnd, 0, 0, 0)
	if hwnd == 0 {
		return
	}
	ghostHwnd = hwnd
	if arrangeFont != 0 {
		sendMsg(ghostHwnd, wmSetFont, arrangeFont, 1)
	}
	procSetLayeredWindowAttr.Call(ghostHwnd, 0, 205, 2)
	procShowWindow.Call(ghostHwnd, 4) // SW_SHOWNOACTIVATE
}

func moveGhost(pt point) {
	if ghostHwnd != 0 {
		procMoveWindow.Call(ghostHwnd,
			uintptr(int(pt.x)+sc(14)), uintptr(int(pt.y)+sc(16)),
			uintptr(sc(320)), uintptr(sc(26)), 1)
	}
}

func destroyGhost() {
	if ghostHwnd != 0 {
		procDestroyWindow.Call(ghostHwnd)
		ghostHwnd = 0
	}
}

// ---- 保存（按栏） ----

func arrangeSaveSide(side int, saveAs bool) {
	if arrangeSaving {
		return
	}
	items := arrangeItems[side]
	if len(items) == 0 {
		arrangeMsg(fmt.Sprintf("%s 栏是空的。\n先把 NC 文件拖进 %s 栏。", sideName(side), sideName(side)), "还差一步", mbOK|mbIconWarning)
		return
	}
	leftPath, rightPath := DefaultSavePaths(arrangeItems[0], arrangeItems[1])
	outPath := leftPath
	if side == 1 {
		outPath = rightPath
	}
	if saveAs {
		chosen := pickSaveFile(arrangeHwnd, filepath.Dir(outPath), filepath.Base(outPath))
		if chosen == "" {
			return
		}
		// 两栏都有条目时自动加 _左/_右，避免两栏另存为同一文件互相覆盖
		lp, rp := SaveAsPaths(chosen, arrangeItems[0], arrangeItems[1])
		outPath = lp
		if side == 1 {
			outPath = rp
		}
	}
	absOut, _ := filepath.Abs(outPath)
	for _, it := range append(copyItems(arrangeItems[0]), arrangeItems[1]...) {
		if absSrc, err := filepath.Abs(it.SourcePath); err == nil && strings.EqualFold(absSrc, absOut) {
			arrangeMsg(fmt.Sprintf("输出文件和原文件重名：\n%s\n\n为保护原文件不能这样保存，请换个文件名。", outPath),
				"不能覆盖原文件", mbOK|mbIconWarning)
			return
		}
	}
	if _, err := os.Stat(outPath); err == nil {
		if arrangeMsg("下面文件已经存在，保存会覆盖它（原文件不受影响）：\n\n"+outPath+"\n\n确定继续吗？",
			"确认覆盖", mbYesNo|mbIconQuest) != idYes {
			arrStatus("已取消保存。")
			return
		}
	}
	arrangeSaving = true
	savingSide = side
	refreshArrange(-1, -1)
	arrStatus(fmt.Sprintf("正在保存 %s 栏，请稍等……", sideName(side)))
	itemsCopy := copyItems(items)
	go func() {
		arrangeSavedTo = nil
		arrangeSaveErr = WriteSegments(itemsCopy, outPath)
		if arrangeSaveErr == nil {
			arrangeSavedTo = []string{outPath}
		}
		procPostMessageW.Call(arrangeHwnd, wmArrangeDone, 0, 0)
	}()
}

// ---- 文件对话框 ----

func ncFilter() []uint16 {
	filterStr := "NC 程序文件 (*.nc;*.txt;*.tap;*.cnc;*.mpf;*.eia;*.min;*.gcode)\x00" +
		"*.nc;*.txt;*.tap;*.cnc;*.mpf;*.eia;*.min;*.gcode\x00" +
		"所有文件 (*.*)\x00*.*\x00\x00"
	filter := make([]uint16, 0, len(filterStr))
	for _, r := range filterStr {
		filter = append(filter, uint16(r))
	}
	return filter
}

func pickNCFile(owner uintptr) string {
	filter := ncFilter()
	fileBuf := make([]uint16, 32768)
	ofn := openFileName{
		lStructSize:  uint32(unsafe.Sizeof(openFileName{})),
		hwndOwner:    owner,
		lpstrFilter:  &filter[0],
		nFilterIndex: 1,
		lpstrFile:    &fileBuf[0],
		nMaxFile:     uint32(len(fileBuf)),
		lpstrTitle:   u16("选择 NC 程序文件"),
		flags:        0x00080000 | 0x00001000 | 0x00000008,
	}
	r, _, _ := procGetOpenFileNameW.Call(uintptr(unsafe.Pointer(&ofn)))
	if r == 0 {
		return ""
	}
	return syscall.UTF16ToString(fileBuf)
}

func pickSaveFile(owner uintptr, initialDir, initialName string) string {
	filter := ncFilter()
	fileBuf := make([]uint16, 32768)
	if u, err := syscall.UTF16FromString(initialName); err == nil && len(u) < len(fileBuf) {
		copy(fileBuf, u)
	}
	ofn := openFileName{
		lStructSize:  uint32(unsafe.Sizeof(openFileName{})),
		hwndOwner:    owner,
		lpstrFilter:  &filter[0],
		nFilterIndex: 1,
		lpstrFile:    &fileBuf[0],
		nMaxFile:     uint32(len(fileBuf)),
		lpstrTitle:   u16("另存为"),
		flags:        0x00080000 | 0x00000800 | 0x00000008,
		lpstrDefExt:  u16("nc"),
	}
	if initialDir != "" {
		ofn.lpstrInitialDir = u16(initialDir)
	}
	r, _, _ := procGetSaveFileNameW.Call(uintptr(unsafe.Pointer(&ofn)))
	if r == 0 {
		return ""
	}
	return syscall.UTF16ToString(fileBuf)
}
