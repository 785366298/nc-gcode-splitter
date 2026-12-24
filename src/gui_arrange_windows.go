//go:build windows

package main

// 分段排序/合并窗口：左右两个列表框，拖入 NC 文件按刀具拆成条目，
// 条目可在同侧拖动排序、左右互拖；保存按左右分配各拼成一个新 NC 文件。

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
	procSetCapture           = user32.NewProc("SetCapture")
	procReleaseCapture       = user32.NewProc("ReleaseCapture")
	procGetCursorPos         = user32.NewProc("GetCursorPos")
	procGetWindowRect        = user32.NewProc("GetWindowRect")
	procSetForegroundWindow  = user32.NewProc("SetForegroundWindow")
	procGetSaveFileNameW     = comdlg32.NewProc("GetSaveFileNameW")
	procSetCursor            = user32.NewProc("SetCursor")
	procSetTimer             = user32.NewProc("SetTimer")
	procKillTimer            = user32.NewProc("KillTimer")
	procMoveWindow           = user32.NewProc("MoveWindow")
	procSetLayeredWindowAttr = user32.NewProc("SetLayeredWindowAttributes")
	procDragQueryPoint       = shell32.NewProc("DragQueryPoint")
)

const (
	wmLButtonDown    = 0x0201
	wmLButtonUp      = 0x0202
	wmMouseMove      = 0x0200
	wmCaptureChanged = 0x0215
	wmTimer          = 0x0113
	wmKeyDown        = 0x0100
	lbGetTopIndex    = 0x018E
	lbSetTopIndex    = 0x0197
	lbAddString      = 0x0180
	lbResetContent   = 0x0184
	lbSetCurSel      = 0x0186
	lbGetCurSel      = 0x0188
	lbGetItemRect    = 0x0198
	lbItemFromPoint  = 0x01A9
	lbsNotify        = 0x0001
	lbsHasStrings    = 0x0040
	lbsNoIntegralH   = 0x0100
	wmArrangeDone    = wmApp + 10
	wsCaption        = 0x00C00000
	wsSysMenu        = 0x00080000
	wsMinimizeBox    = 0x00020000
)

// 排序窗口控件 ID
const (
	idArrLeftList = 2001 + iota
	idArrRightList
	idArrLeftLabel
	idArrRightLabel
	idArrAddLeft
	idArrAddRight
	idArrClear
	idArrDelete
	idArrSave
	idArrSaveAs
	idArrStatus
	idArrMoveUp
	idArrMoveDown
	idArrToLeft
	idArrToRight
)

type point struct{ x, y int32 }

var (
	arrangeHwnd    uintptr
	arrangeCtrl    = map[int]uintptr{}
	arrangeItems   [2][]SegmentItem // 0=左 1=右
	arrangeSaving  bool
	arrangeSaveErr error
	arrangeSavedTo []string

	oldListProc = map[uintptr]uintptr{}
	// 拖动条目状态
	dragPotential bool
	dragging      bool
	dragSide      int
	dragIndex     int
	dragStart     point
	dragTargetOK  bool
	dragToSide    int
	dragToIndex   int              // 插入位置（按原列表算，0..len）
	dragSnapshot  [2][]SegmentItem // 拖动开始时的顺序，取消时恢复
	ghostHwnd     uintptr          // 跟随鼠标的半透明条目标签
	arrangeFont   uintptr
)

func arrangeMsg(text, title string, flags uintptr) int {
	return msgBoxOwner(arrangeHwnd, text, title, flags)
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
		lpfnWndProc:   syscall.NewCallback(arrangeWndProc),
		hInstance:     hInst,
		hIcon:         icon,
		hCursor:       cursor,
		hbrBackground: bgBrush,
		lpszClassName: className,
		hIconSm:       icon,
	}
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))) // 已注册过会失败，忽略即可

	style := uintptr(wsCaption | wsSysMenu | wsMinimizeBox)
	rc := rect{0, 0, int32(sc(980)), int32(sc(640))}
	procAdjustWindowRectEx.Call(uintptr(unsafe.Pointer(&rc)), style, 0, wsExAcceptFiles)
	hwnd, _, _ := procCreateWindowExW.Call(
		wsExAcceptFiles, u16ptr(className), u16ptr(u16("分段排序 / 合并")),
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
	return hwnd
}

func buildArrangeControls() {
	font := makeFont(10, false)
	arrangeFont = font
	fontTitle := makeFont(14, true)
	fontHint := makeFont(9, false)

	h := arrControl("STATIC", "分段排序 / 合并", wsChild|wsVisible, 0, 16, 12, 400, 24, 0, fontTitle)
	_ = h
	hint := arrControl("STATIC",
		"把 NC 文件拖进左或右列表（按主窗口当前的分段规则拆成刀具条目，可拖多个文件）。条目用鼠标拖动：同侧上下排序，左右互相移动。\r\n"+
			"保存：左、右各拼成一个新文件（原名_左 / 原名_右，只有一侧时为原名_重排），放在原文件旁，绝不覆盖原文件。另存为：自己选路径和文件名。",
		wsChild|wsVisible, 0, 16, 40, 948, 34, 0, fontHint)
	hintHwnds[hint] = true

	arrControl("STATIC", "左列表", wsChild|wsVisible, 0, 16, 80, 460, 20, idArrLeftLabel, font)
	arrControl("STATIC", "右列表", wsChild|wsVisible, 0, 504, 80, 460, 20, idArrRightLabel, font)

	listStyle := uintptr(wsChild | wsVisible | wsTabStop | wsVScroll | lbsNotify | lbsHasStrings | lbsNoIntegralH)
	left := arrControl("LISTBOX", "", listStyle, wsExClientEdge, 16, 104, 460, 384, idArrLeftList, font)
	right := arrControl("LISTBOX", "", listStyle, wsExClientEdge, 504, 104, 460, 384, idArrRightList, font)
	for _, lb := range []uintptr{left, right} {
		procDragAcceptFiles.Call(lb, 1)
		old, _, _ := procSetWindowLongPtrW.Call(lb, ^uintptr(3), // GWLP_WNDPROC = -4
			syscall.NewCallback(listBoxProc))
		oldListProc[lb] = old
	}

	arrControl("BUTTON", "添加文件到左列表…", wsChild|wsVisible|wsTabStop|bsPushButton, 0, 16, 496, 170, 30, idArrAddLeft, font)
	arrControl("BUTTON", "添加文件到右列表…", wsChild|wsVisible|wsTabStop|bsPushButton, 0, 504, 496, 170, 30, idArrAddRight, font)
	arrControl("BUTTON", "清空两边", wsChild|wsVisible|wsTabStop|bsPushButton, 0, 684, 496, 130, 30, idArrClear, font)
	arrControl("BUTTON", "删除选中条目", wsChild|wsVisible|wsTabStop|bsPushButton, 0, 824, 496, 140, 30, idArrDelete, font)
	// 选中条目后点按钮也能挪（拖动之外的保险操作）
	arrControl("BUTTON", "上移", wsChild|wsVisible|wsTabStop|bsPushButton, 0, 16, 534, 110, 30, idArrMoveUp, font)
	arrControl("BUTTON", "下移", wsChild|wsVisible|wsTabStop|bsPushButton, 0, 134, 534, 110, 30, idArrMoveDown, font)
	arrControl("BUTTON", "移到左列表", wsChild|wsVisible|wsTabStop|bsPushButton, 0, 252, 534, 140, 30, idArrToLeft, font)
	arrControl("BUTTON", "移到右列表", wsChild|wsVisible|wsTabStop|bsPushButton, 0, 400, 534, 140, 30, idArrToRight, font)

	arrControl("BUTTON", "保存", wsChild|wsVisible|wsTabStop|bsDefPushButton, 0, 16, 576, 180, 40, idArrSave, font)
	arrControl("BUTTON", "另存为…", wsChild|wsVisible|wsTabStop|bsPushButton, 0, 208, 576, 180, 40, idArrSaveAs, font)
	arrControl("STATIC", "把 NC 文件拖进任意一个列表开始。", wsChild|wsVisible, 0, 404, 586, 560, 20, idArrStatus, font)
}

func arrStatus(s string) {
	if h := arrangeCtrl[idArrStatus]; h != 0 {
		setText(h, s)
	}
}

func sideListHwnd(side int) uintptr {
	if side == 0 {
		return arrangeCtrl[idArrLeftList]
	}
	return arrangeCtrl[idArrRightList]
}

// refreshArrange 重填两个列表；selSide/selIndex 指定刷新后选中哪一项（-1 不选）。
func refreshArrange(selSide, selIndex int) {
	for side := 0; side < 2; side++ {
		lb := sideListHwnd(side)
		if lb == 0 {
			continue
		}
		top := int(int32(sendMsg(lb, lbGetTopIndex, 0, 0)))
		sendMsg(lb, lbResetContent, 0, 0)
		for _, it := range arrangeItems[side] {
			sendMsg(lb, lbAddString, 0, u16ptr(u16(it.Display())))
		}
		if top > 0 {
			sendMsg(lb, lbSetTopIndex, uintptr(top), 0)
		}
		if selSide == side && selIndex >= 0 && selIndex < len(arrangeItems[side]) {
			sendMsg(lb, lbSetCurSel, uintptr(selIndex), 0)
		}
	}
	if h := arrangeCtrl[idArrLeftLabel]; h != 0 {
		setText(h, fmt.Sprintf("左列表（%d 个分段）", len(arrangeItems[0])))
	}
	if h := arrangeCtrl[idArrRightLabel]; h != 0 {
		setText(h, fmt.Sprintf("右列表（%d 个分段）", len(arrangeItems[1])))
	}
	has := len(arrangeItems[0])+len(arrangeItems[1]) > 0 && !arrangeSaving
	enable(arrangeCtrl[idArrSave], has)
	enable(arrangeCtrl[idArrSaveAs], has)
}

// mainSettings 读主窗口当前分段设置（排序窗口拆分时用同一套规则）。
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
	preset, custom, toolComment, header := mainSettings()
	added := 0
	var failures []string
	for _, p := range paths {
		items, err := ParseSegments(p, preset, custom, toolComment, header)
		if err != nil {
			failures = append(failures, err.Error())
			continue
		}
		arrangeItems[side] = append(arrangeItems[side], items...)
		added += len(items)
	}
	refreshArrange(side, len(arrangeItems[side])-added)
	sideName := "左"
	if side == 1 {
		sideName = "右"
	}
	if added > 0 {
		arrStatus(fmt.Sprintf("已把 %d 个分段加进%s列表。拖动条目可排序或左右移动。", added, sideName))
	}
	if len(failures) > 0 {
		arrangeMsg(strings.Join(failures, "\n\n"), "有文件没加进来", mbOK|mbIconWarning)
	}
}

func droppedFiles(hDrop uintptr) []string {
	count, _, _ := procDragQueryFileW.Call(hDrop, 0xFFFFFFFF, 0, 0)
	var paths []string
	buf := make([]uint16, 1024)
	for i := uintptr(0); i < count; i++ {
		n, _, _ := procDragQueryFileW.Call(hDrop, i, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		if n > 0 {
			paths = append(paths, syscall.UTF16ToString(buf[:n]))
		}
	}
	procDragFinish.Call(hDrop)
	return paths
}

func arrangeWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) (ret uintptr) {
	defer func() {
		if r := recover(); r != nil {
			ret = 0
		}
	}()
	switch msg {
	case wmCommand:
		switch int(wParam & 0xFFFF) {
		case idArrAddLeft:
			if p := pickNCFile(arrangeHwnd); p != "" {
				addFilesToSide(0, []string{p})
			}
		case idArrAddRight:
			if p := pickNCFile(arrangeHwnd); p != "" {
				addFilesToSide(1, []string{p})
			}
		case idArrDelete:
			deleteSelected()
		case idArrMoveUp:
			moveSelectedByButton(-1, -1)
		case idArrMoveDown:
			moveSelectedByButton(1, -1)
		case idArrToLeft:
			moveSelectedByButton(0, 0)
		case idArrToRight:
			moveSelectedByButton(0, 1)
		case idArrClear:
			if len(arrangeItems[0])+len(arrangeItems[1]) == 0 {
				return 0
			}
			if arrangeMsg("确定清空左右两个列表吗？\n（只是清掉列表，原文件不受影响。）", "确认清空", mbYesNo|mbIconQuest) == idYes {
				arrangeItems = [2][]SegmentItem{}
				refreshArrange(-1, -1)
				arrStatus("列表已清空。把 NC 文件拖进任意一个列表开始。")
			}
		case idArrSave:
			arrangeSave(false)
		case idArrSaveAs:
			arrangeSave(true)
		}
		return 0
	case wmDropFiles:
		var pt point
		procDragQueryPoint.Call(wParam, uintptr(unsafe.Pointer(&pt)))
		side := 0
		if int(pt.x) > sc(490) {
			side = 1
		}
		addFilesToSide(side, droppedFiles(wParam))
		return 0
	case wmArrangeDone:
		arrangeSaving = false
		refreshArrange(-1, -1)
		if arrangeSaveErr != nil {
			arrStatus("保存失败，看弹窗说明。")
			arrangeMsg(arrangeSaveErr.Error(), "保存失败", mbOK|mbIconError)
		} else {
			arrStatus("保存完成：" + strings.Join(arrangeSavedTo, "；"))
			arrangeMsg("保存完成！已生成新文件（原文件没动）：\n\n"+strings.Join(arrangeSavedTo, "\n"),
				"保存完成", mbOK|mbIconInfo)
		}
		return 0
	case wmCtlColorStatic:
		if hintHwnds[lParam] {
			procSetTextColor.Call(wParam, 0x00707070)
			procSetBkMode.Call(wParam, 1)
			brush, _, _ := procGetSysColorBrush.Call(5)
			return brush
		}
	case wmClose:
		if arrangeSaving {
			arrangeMsg("正在保存，请等保存完成再关窗口。", "请稍等", mbOK|mbIconWarning)
			return 0
		}
		procDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		arrangeHwnd = 0
		arrangeCtrl = map[int]uintptr{}
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return r
}

// moveSelectedByButton 按钮挪条目：delta=-1 上移/+1 下移；toSide=0/1 移到对侧末尾。
func moveSelectedByButton(delta, toSide int) {
	for side := 0; side < 2; side++ {
		sel := int(int32(sendMsg(sideListHwnd(side), lbGetCurSel, 0, 0)))
		if sel < 0 || sel >= len(arrangeItems[side]) {
			continue
		}
		if toSide >= 0 {
			if toSide == side {
				arrStatus("条目已经在这一侧了。")
				return
			}
			left, right := MoveItem(arrangeItems[0], arrangeItems[1], side, sel, toSide, len(arrangeItems[toSide]))
			arrangeItems[0], arrangeItems[1] = left, right
			refreshArrange(toSide, len(arrangeItems[toSide])-1)
			arrStatus("已移到另一侧列表末尾。")
			return
		}
		target := sel + delta
		if target < 0 || target >= len(arrangeItems[side]) {
			arrStatus("已经到头了，挪不动。")
			return
		}
		left, right := MoveItem(arrangeItems[0], arrangeItems[1], side, sel, side, target)
		arrangeItems[0], arrangeItems[1] = left, right
		refreshArrange(side, target)
		arrStatus("已移动条目位置。")
		return
	}
	arrangeMsg("先在左或右列表里点选一个条目，再点移动按钮。", "还差一步", mbOK|mbIconWarning)
}

func deleteSelected() {
	for side := 0; side < 2; side++ {
		sel := int(int32(sendMsg(sideListHwnd(side), lbGetCurSel, 0, 0)))
		if sel >= 0 && sel < len(arrangeItems[side]) {
			arrangeItems[side] = append(arrangeItems[side][:sel], arrangeItems[side][sel+1:]...)
			refreshArrange(side, sel)
			arrStatus("已删除选中的分段条目（原文件不受影响）。")
			return
		}
	}
	arrangeMsg("先在左或右列表里点选一个条目，再点「删除选中条目」。", "还差一步", mbOK|mbIconWarning)
}

// ---- 列表框子类：拖文件进来 + 鼠标拖条目 ----

func listBoxProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) (ret uintptr) {
	defer func() {
		if r := recover(); r != nil {
			ret = 0
		}
	}()
	side := 0
	if hwnd == arrangeCtrl[idArrRightList] {
		side = 1
	}
	switch msg {
	case wmDropFiles:
		addFilesToSide(side, droppedFiles(wParam))
		return 0
	case wmLButtonDown:
		x := int(int16(lParam & 0xFFFF))
		y := int(int16((lParam >> 16) & 0xFFFF))
		idx := itemIndexAt(side, x, y)
		// 先让系统处理选中，再记录可能的拖动
		r, _, _ := procCallWindowProcW.Call(oldListProc[hwnd], hwnd, uintptr(msg), wParam, lParam)
		if idx >= 0 && idx < len(arrangeItems[side]) && !arrangeSaving {
			dragPotential = true
			dragging = false
			dragSide = side
			dragIndex = idx
			dragStart = cursorPos()
		}
		return r
	case wmMouseMove:
		if dragPotential {
			pt := cursorPos()
			if !dragging {
				dx := int(pt.x - dragStart.x)
				dy := int(pt.y - dragStart.y)
				if dx*dx+dy*dy < sc(5)*sc(5) {
					break
				}
				dragging = true
				dragSnapshot = [2][]SegmentItem{
					append([]SegmentItem{}, arrangeItems[0]...),
					append([]SegmentItem{}, arrangeItems[1]...),
				}
				createGhost(arrangeItems[dragSide][dragIndex].Display(), pt)
				procSetTimer.Call(hwnd, 1, 50, 0)
				// 注意：列表框在按下时已被系统捕获鼠标，后续移动/松开消息都会发到这里。
				// 不要再 SetCapture 抢一次——那会触发 WM_CAPTURECHANGED 把拖动误取消（v1.2.0 的 bug）。
			}
			moveGhost(pt)
			if cur, _, _ := procLoadCursorW.Call(0, 32646); cur != 0 { // IDC_SIZEALL
				procSetCursor.Call(cur)
			}
			updateDragTarget(pt)
			return 0
		}
	case wmLButtonUp:
		if dragging {
			finishDrag()
			dragPotential = false
			dragging = false
			return 0
		}
		dragPotential = false
	case wmKeyDown:
		if dragging && wParam == 0x1B { // Esc 取消拖动，恢复原顺序
			cancelDrag()
			return 0
		}
	case wmTimer:
		if dragging {
			pt := cursorPos()
			autoScroll(pt)
			moveGhost(pt)
			updateDragTarget(pt)
			return 0
		}
	case wmCaptureChanged:
		// lParam 是新获得捕获的窗口；还是自己就别取消拖动
		if lParam != hwnd {
			if dragging {
				cancelDrag()
			}
			dragPotential = false
			dragging = false
		}
	}
	r, _, _ := procCallWindowProcW.Call(oldListProc[hwnd], hwnd, uintptr(msg), wParam, lParam)
	return r
}

func cursorPos() point {
	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	return pt
}

// itemIndexAt 列表客户区坐标 (x,y) 处的条目下标，没有返回 -1。
func itemIndexAt(side, x, y int) int {
	lParam := uintptr(uint32(uint16(x)) | uint32(uint16(y))<<16)
	r := sendMsg(sideListHwnd(side), lbItemFromPoint, 0, lParam)
	if r>>16 != 0 { // 高字非 0 = 点在条目区之外
		return -1
	}
	return int(r & 0xFFFF)
}

// insertionIndexAt 屏幕坐标 pt 落在某侧列表时算插入位置（0..len），不在列表内返回 -1。
func insertionIndexAt(side int, pt point) int {
	var rc rect
	procGetWindowRect.Call(sideListHwnd(side), uintptr(unsafe.Pointer(&rc)))
	if pt.x < rc.left || pt.x >= rc.right || pt.y < rc.top || pt.y >= rc.bottom {
		return -1
	}
	clientY := int(pt.y - rc.top)
	items := arrangeItems[side]
	for i := range items {
		var ir rect
		if sendMsg(sideListHwnd(side), lbGetItemRect, uintptr(i), uintptr(unsafe.Pointer(&ir))) == ^uintptr(0) {
			continue
		}
		if clientY < int(ir.top+ir.bottom)/2 {
			return i
		}
	}
	return len(items)
}

// updateDragTarget 拖动中实时换位：条目跟着鼠标走，松手即定版，不用猜落点。
func updateDragTarget(pt point) {
	dragTargetOK = false
	for side := 0; side < 2; side++ {
		idx := insertionIndexAt(side, pt)
		if idx < 0 {
			continue
		}
		dragTargetOK = true
		dragToSide = side
		dragToIndex = idx
		// 已在目标位置（插入点在自己前面或后面都算原地）就不动
		if side == dragSide && (idx == dragIndex || idx == dragIndex+1) {
			return
		}
		toIndex := idx
		if side == dragSide && toIndex > dragIndex {
			toIndex--
		}
		left, right := MoveItem(arrangeItems[0], arrangeItems[1], dragSide, dragIndex, side, toIndex)
		arrangeItems[0], arrangeItems[1] = left, right
		dragSide, dragIndex = side, toIndex
		refreshArrange(dragSide, dragIndex)
		sideName := "左"
		if side == 1 {
			sideName = "右"
		}
		arrStatus(fmt.Sprintf("正在拖动：条目已到%s列表第 %d 个位置，松开鼠标定版，Esc 取消。", sideName, dragIndex+1))
		return
	}
	arrStatus("把条目拖回左或右列表里松开；拖到列表外松开会恢复原顺序。")
}

func endDragCommon() {
	procKillTimer.Call(sideListHwnd(0), 1)
	procKillTimer.Call(sideListHwnd(1), 1)
	destroyGhost()
	dragPotential = false
	dragging = false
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
	refreshArrange(side, index)
	sideName := "左"
	if side == 1 {
		sideName = "右"
	}
	arrStatus(fmt.Sprintf("已移动到%s列表第 %d 个位置。", sideName, index+1))
}

func cancelDrag() {
	endDragCommon()
	arrangeItems = dragSnapshot
	refreshArrange(-1, -1)
	arrStatus("已取消拖动，恢复原顺序。")
}

// autoScroll 鼠标靠近列表上下边缘时自动滚动，条目多时也能拖到底。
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
	// WS_POPUP|WS_BORDER，扩展样式：分层半透明+不挡鼠标+置顶+不进任务栏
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
	procSetLayeredWindowAttr.Call(ghostHwnd, 0, 205, 2) // LWA_ALPHA
	procShowWindow.Call(ghostHwnd, 4)                   // SW_SHOWNOACTIVATE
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

// ---- 保存 ----

func arrangeSave(saveAs bool) {
	if arrangeSaving {
		return
	}
	left, right := arrangeItems[0], arrangeItems[1]
	if len(left)+len(right) == 0 {
		arrangeMsg("左右列表都是空的。\n先把 NC 文件拖进任意一个列表。", "还差一步", mbOK|mbIconWarning)
		return
	}
	var leftPath, rightPath string
	if saveAs {
		defLeft, defRight := DefaultSavePaths(left, right)
		suggest := defLeft
		if suggest == "" {
			suggest = defRight
		}
		chosen := pickSaveFile(arrangeHwnd, filepath.Dir(suggest), filepath.Base(suggest))
		if chosen == "" {
			return // 用户取消
		}
		leftPath, rightPath = SaveAsPaths(chosen, left, right)
	} else {
		leftPath, rightPath = DefaultSavePaths(left, right)
	}

	type job struct {
		items []SegmentItem
		path  string
	}
	var jobs []job
	if len(left) > 0 {
		jobs = append(jobs, job{left, leftPath})
	}
	if len(right) > 0 {
		jobs = append(jobs, job{right, rightPath})
	}
	// 先检查：不许覆盖原文件；覆盖其他已有文件要确认
	var existing []string
	for _, j := range jobs {
		absOut, _ := filepath.Abs(j.path)
		for _, it := range append(append([]SegmentItem{}, left...), right...) {
			if absSrc, err := filepath.Abs(it.SourcePath); err == nil && absSrc == absOut {
				arrangeMsg(fmt.Sprintf("输出文件和原文件重名：\n%s\n\n为保护原文件不能这样保存，请换个文件名。", j.path),
					"不能覆盖原文件", mbOK|mbIconWarning)
				return
			}
		}
		if _, err := os.Stat(j.path); err == nil {
			existing = append(existing, j.path)
		}
	}
	if len(existing) > 0 {
		if arrangeMsg("下面文件已经存在，保存会覆盖它们（原文件不受影响）：\n\n"+
			strings.Join(existing, "\n")+"\n\n确定继续吗？", "确认覆盖", mbYesNo|mbIconQuest) != idYes {
			arrStatus("已取消保存。")
			return
		}
	}

	arrangeSaving = true
	refreshArrange(-1, -1)
	arrStatus("正在保存，请稍等……")
	go func() {
		arrangeSavedTo = nil
		arrangeSaveErr = nil
		for _, j := range jobs {
			if err := WriteSegments(j.items, j.path); err != nil {
				arrangeSaveErr = err
				break
			}
			arrangeSavedTo = append(arrangeSavedTo, j.path)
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
	fileBuf := make([]uint16, 1024)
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
	fileBuf := make([]uint16, 1024)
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
		lpstrTitle:   u16("另存为（两侧都有分段时自动加 _左/_右）"),
		flags:        0x00080000 | 0x00000800 | 0x00000008, // EXPLORER|PATHMUSTEXIST|HIDEREADONLY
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
