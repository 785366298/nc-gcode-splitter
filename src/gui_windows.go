//go:build windows

package main

// Windows 图形界面：直接调用 Win32 系统控件，单文件 exe、免安装、不用装运行库。

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	comdlg32 = syscall.NewLazyDLL("comdlg32.dll")
	shell32  = syscall.NewLazyDLL("shell32.dll")
	comctl32 = syscall.NewLazyDLL("comctl32.dll")
	gdi32    = syscall.NewLazyDLL("gdi32.dll")
	ole32    = syscall.NewLazyDLL("ole32.dll")
)

var (
	procRegisterClassExW      = user32.NewProc("RegisterClassExW")
	procCreateWindowExW       = user32.NewProc("CreateWindowExW")
	procDefWindowProcW        = user32.NewProc("DefWindowProcW")
	procGetMessageW           = user32.NewProc("GetMessageW")
	procTranslateMessage      = user32.NewProc("TranslateMessage")
	procDispatchMessageW      = user32.NewProc("DispatchMessageW")
	procPostQuitMessage       = user32.NewProc("PostQuitMessage")
	procPostMessageW          = user32.NewProc("PostMessageW")
	procSendMessageW          = user32.NewProc("SendMessageW")
	procSetWindowTextW        = user32.NewProc("SetWindowTextW")
	procGetWindowTextW        = user32.NewProc("GetWindowTextW")
	procGetWindowTextLengthW  = user32.NewProc("GetWindowTextLengthW")
	procEnableWindow          = user32.NewProc("EnableWindow")
	procMessageBoxW           = user32.NewProc("MessageBoxW")
	procLoadCursorW           = user32.NewProc("LoadCursorW")
	procLoadIconW             = user32.NewProc("LoadIconW")
	procGetSysColorBrush      = user32.NewProc("GetSysColorBrush")
	procSetProcessDpiAwareCtx = user32.NewProc("SetProcessDpiAwarenessContext")
	procAdjustWindowRectEx    = user32.NewProc("AdjustWindowRectEx")
	procShowWindow            = user32.NewProc("ShowWindow")
	procUpdateWindow          = user32.NewProc("UpdateWindow")
	procGetDC                 = user32.NewProc("GetDC")
	procReleaseDC             = user32.NewProc("ReleaseDC")
	procDestroyWindow         = user32.NewProc("DestroyWindow")
	procGetModuleHandleW      = kernel32.NewProc("GetModuleHandleW")
	procAttachConsole         = kernel32.NewProc("AttachConsole")
	procGetOpenFileNameW      = comdlg32.NewProc("GetOpenFileNameW")
	procSHBrowseForFolderW    = shell32.NewProc("SHBrowseForFolderW")
	procSHGetPathFromIDListW  = shell32.NewProc("SHGetPathFromIDListW")
	procDragAcceptFiles       = shell32.NewProc("DragAcceptFiles")
	procDragQueryFileW        = shell32.NewProc("DragQueryFileW")
	procDragFinish            = shell32.NewProc("DragFinish")
	procShellExecuteW         = shell32.NewProc("ShellExecuteW")
	procInitCommonControlsEx  = comctl32.NewProc("InitCommonControlsEx")
	procCreateFontW           = gdi32.NewProc("CreateFontW")
	procGetDeviceCaps         = gdi32.NewProc("GetDeviceCaps")
	procSetTextColor          = gdi32.NewProc("SetTextColor")
	procSetBkMode             = gdi32.NewProc("SetBkMode")
	procCoInitializeEx        = ole32.NewProc("CoInitializeEx")
	procCoTaskMemFree         = ole32.NewProc("CoTaskMemFree")
)

const (
	wsOverlappedWindow = 0x00CF0000
	wsChild            = 0x40000000
	wsVisible          = 0x10000000
	wsTabStop          = 0x00010000
	wsVScroll          = 0x00200000
	wsBorder           = 0x00800000
	wsExClientEdge     = 0x00000200
	wsExAcceptFiles    = 0x00000010

	esAutoHScroll = 0x0080
	esMultiLine   = 0x0004
	esReadOnly    = 0x0800
	esAutoVScroll = 0x0040
	esWantReturn  = 0x1000

	bsPushButton    = 0x0000
	bsDefPushButton = 0x0001
	bsAutoCheckBox  = 0x0003
	bsGroupBox      = 0x0007

	cbsDropDownList = 0x0003
	cbsHasStrings   = 0x0200
	cbAddString     = 0x0143
	cbSetCurSel     = 0x014E
	cbGetCurSel     = 0x0147
	cbnSelChange    = 1

	bmGetCheck = 0x00F0
	bmSetCheck = 0x00F1

	wmDestroy        = 0x0002
	wmClose          = 0x0010
	wmSetFont        = 0x0030
	wmCommand        = 0x0111
	wmDropFiles      = 0x0233
	wmCtlColorStatic = 0x0138
	wmApp            = 0x8000
	wmProgress       = wmApp + 1
	wmLog            = wmApp + 2
	wmDone           = wmApp + 3

	emSetSel       = 0x00B1
	emReplaceSel   = 0x00C2
	emScrollCaret  = 0x00B7
	emSetCueBanner = 0x1501

	pbmSetRange32 = 0x0406
	pbmSetPos     = 0x0402

	mbOK          = 0x0000
	mbYesNo       = 0x0004
	mbIconError   = 0x0010
	mbIconWarning = 0x0030
	mbIconInfo    = 0x0040
	mbIconQuest   = 0x0020
	idYes         = 6
)

// 控件 ID
const (
	idInputEdit = 1001 + iota
	idInputBrowse
	idOutputEdit
	idOutputBrowse
	idPresetCombo
	idCustomEdit
	idHeaderCombo
	idFolderEdit
	idTemplateEdit
	idClearCheck
	idVerifyCheck
	idWrapCheck
	idToolCommentCheck
	idStartBtn
	idOpenBtn
	idProgress
	idLogEdit
	idStatus
	idRuleHint
	idArrangeBtn
)

var (
	mainHwnd    uintptr
	controls    = map[int]uintptr{}
	hintHwnds   = map[uintptr]bool{}
	scaleFactor = 1.0
	running     bool

	logMu    sync.Mutex
	logQueue []string

	doneResult *Result
	doneErr    error
	lastFolder string // 最近一次成功输出的文件夹
)

func u16(s string) *uint16 {
	s = strings.ReplaceAll(s, "\x00", " ") // 含 NUL 会让 UTF16PtrFromString 失败返回 nil
	p, err := syscall.UTF16PtrFromString(s)
	if err != nil || p == nil {
		p, _ = syscall.UTF16PtrFromString("")
	}
	return p
}
func u16ptr(p *uint16) uintptr { return uintptr(unsafe.Pointer(p)) }

func sendMsg(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	r, _, _ := procSendMessageW.Call(hwnd, uintptr(msg), wParam, lParam)
	return r
}
func setText(hwnd uintptr, s string) {
	procSetWindowTextW.Call(hwnd, u16ptr(u16(s)))
}
func getText(hwnd uintptr) string {
	n, _, _ := procGetWindowTextLengthW.Call(hwnd)
	if n == 0 {
		return ""
	}
	buf := make([]uint16, n+1)
	procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), n+1)
	return syscall.UTF16ToString(buf)
}
func enable(hwnd uintptr, on bool) {
	v := uintptr(0)
	if on {
		v = 1
	}
	procEnableWindow.Call(hwnd, v)
}
func msgBox(text, title string, flags uintptr) int {
	return msgBoxOwner(mainHwnd, text, title, flags)
}
func msgBoxOwner(owner uintptr, text, title string, flags uintptr) int {
	r, _, _ := procMessageBoxW.Call(owner, u16ptr(u16(text)), u16ptr(u16(title)), flags)
	return int(r)
}
func sc(v int) int { return int(float64(v)*scaleFactor + 0.5) }

func createControl(class, text string, style, exStyle uintptr, x, y, w, h, id int, font uintptr) uintptr {
	return createControlParent(mainHwnd, class, text, style, exStyle, x, y, w, h, id, font)
}

func createControlParent(parent uintptr, class, text string, style, exStyle uintptr, x, y, w, h, id int, font uintptr) uintptr {
	hwnd, _, _ := procCreateWindowExW.Call(
		exStyle, u16ptr(u16(class)), u16ptr(u16(text)), style,
		uintptr(sc(x)), uintptr(sc(y)), uintptr(sc(w)), uintptr(sc(h)),
		parent, uintptr(id), 0, 0)
	if hwnd != 0 && font != 0 {
		sendMsg(hwnd, wmSetFont, font, 1)
	}
	if id != 0 && parent == mainHwnd {
		controls[id] = hwnd
	}
	return hwnd
}

func makeFont(pt int, bold bool) uintptr {
	weight := uintptr(400)
	if bold {
		weight = 700
	}
	height := -int(float64(pt) * 96 * scaleFactor / 72)
	h, _, _ := procCreateFontW.Call(
		uintptr(height), 0, 0, 0, weight, 0, 0, 0,
		1, 0, 0, 5, 0, u16ptr(u16("Microsoft YaHei UI")))
	return h
}

type wndClassEx struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     uintptr
	hIcon         uintptr
	hCursor       uintptr
	hbrBackground uintptr
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       uintptr
}

type msg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	ptX     int32
	ptY     int32
}

type rect struct{ left, top, right, bottom int32 }

func runGUI() {
	// 关键：窗口创建和消息循环必须固定在同一个系统线程。
	// Go 协程默认会在线程间迁移，不锁的话 Windows 消息发错线程，界面直接未响应。
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	// DPI 感知（高分屏不模糊），老系统没有这个 API 就跳过（直接 Call 缺失的 LazyDLL 会 panic）
	if procSetProcessDpiAwareCtx.Find() == nil {
		procSetProcessDpiAwareCtx.Call(^uintptr(3)) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 = -4
	}
	procCoInitializeEx.Call(0, 2) // COINIT_APARTMENTTHREADED

	// 通用控件（进度条等）
	type initCC struct {
		dwSize uint32
		dwICC  uint32
	}
	icc := initCC{dwSize: 8, dwICC: 0x20} // ICC_PROGRESS_CLASS
	procInitCommonControlsEx.Call(uintptr(unsafe.Pointer(&icc)))

	// 缩放比例
	if dc, _, _ := procGetDC.Call(0); dc != 0 {
		dpi, _, _ := procGetDeviceCaps.Call(dc, 90) // LOGPIXELSY
		procReleaseDC.Call(0, dc)
		if dpi >= 72 && dpi <= 480 {
			scaleFactor = float64(dpi) / 96
		}
	}

	hInst, _, _ := procGetModuleHandleW.Call(0)
	cursor, _, _ := procLoadCursorW.Call(0, 32512) // IDC_ARROW
	icon, _, _ := procLoadIconW.Call(hInst, 1)     // exe 内嵌图标（资源 ID 1）
	if icon == 0 {
		icon, _, _ = procLoadIconW.Call(0, 32512) // IDI_APPLICATION
	}
	bgBrush, _, _ := procGetSysColorBrush.Call(5) // COLOR_WINDOW

	className := u16("NCSplitToolWindow")
	wc := wndClassEx{
		cbSize:        uint32(unsafe.Sizeof(wndClassEx{})),
		lpfnWndProc:   syscall.NewCallback(wndProc),
		hInstance:     hInst,
		hIcon:         icon,
		hCursor:       cursor,
		hbrBackground: bgBrush,
		lpszClassName: className,
		hIconSm:       icon,
	}
	if r, _, _ := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		msgBox("窗口创建失败，程序无法启动。", "G代码分割工具", mbOK|mbIconError)
		return
	}

	// 客户区 780x736，换算成窗口大小
	rc := rect{0, 0, int32(sc(780)), int32(sc(736))}
	procAdjustWindowRectEx.Call(uintptr(unsafe.Pointer(&rc)), wsOverlappedWindow, 0, wsExAcceptFiles)
	winW := int(rc.right - rc.left)
	winH := int(rc.bottom - rc.top)

	hwnd, _, _ := procCreateWindowExW.Call(
		wsExAcceptFiles, u16ptr(className), u16ptr(u16("CNC G代码分割工具 v1.9.3")),
		wsOverlappedWindow,
		0x80000000, 0x80000000, uintptr(winW), uintptr(winH), // CW_USEDEFAULT
		0, 0, hInst, 0)
	if hwnd == 0 {
		msgBox("窗口创建失败，程序无法启动。", "G代码分割工具", mbOK|mbIconError)
		return
	}
	mainHwnd = hwnd
	buildControls()
	procDragAcceptFiles.Call(mainHwnd, 1)
	procShowWindow.Call(mainHwnd, 1) // SW_SHOWNORMAL
	procUpdateWindow.Call(mainHwnd)

	var m msg
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func label(text string, x, y, w, h int, font uintptr, hint bool) uintptr {
	hwnd := createControl("STATIC", text, wsChild|wsVisible, 0, x, y, w, h, 0, font)
	lastLabelHwnd = hwnd
	if hint {
		hintHwnds[hwnd] = true
	}
	return hwnd
}

var presetHints = []string{
	"认 T01 M06、T1M6、N10 T03 M06、单独 M06；纯 T 行的下一行是 M06 也算一把刀。注释里的 M06 不算。",
	"每行只要以 T 刀号开头就切一刀（适合没有 M06、只靠 T 行换刀的程序）。",
	"只认单独的 M06 / M6 行切分；紧挨着的纯 T 行归新段（给出刀号），同行带 T 或运动的 M06 不切。",
	"在右边框里填关键词，行里包含它就切一刀（不分大小写），例如 TOOL CALL。",
	"在右边框里填正则，例如 (?i)^\\s*T\\d+\\s*M0?6 ；可用 (?P<tool>\\d+) 指定刀号。",
}

func buildControls() {
	font := makeFont(10, false)
	fontTitle := makeFont(15, true)
	fontHint := makeFont(9, false)

	label("CNC G代码分割工具", 16, 12, 400, 26, fontTitle, false)
	label("按刀具把 NC 程序切成一段一段：不改内容、不乱序、不丢行，编码和换行原样保留。", 16, 40, 748, 18, fontHint, true)

	// 1. 文件和输出位置
	createControl("BUTTON", "1. 选择文件和输出位置", wsChild|wsVisible|bsGroupBox, 0, 16, 64, 748, 112, 0, font)
	label("NC 文件：", 28, 92, 66, 20, font, false)
	createControl("EDIT", "", wsChild|wsVisible|wsTabStop|esAutoHScroll, wsExClientEdge, 96, 89, 520, 24, idInputEdit, font)
	sendMsg(controls[idInputEdit], emSetCueBanner, 1, u16ptr(u16("点右边「浏览」选择，或把文件直接拖进窗口")))
	createControl("BUTTON", "浏览…", wsChild|wsVisible|wsTabStop|bsPushButton, 0, 624, 89, 92, 24, idInputBrowse, font)
	label("输出位置：", 28, 128, 66, 20, font, false)
	createControl("EDIT", "", wsChild|wsVisible|wsTabStop|esAutoHScroll, wsExClientEdge, 96, 125, 520, 24, idOutputEdit, font)
	sendMsg(controls[idOutputEdit], emSetCueBanner, 1, u16ptr(u16("选好 NC 文件后自动填它所在的文件夹，也可自己改")))
	createControl("BUTTON", "浏览…", wsChild|wsVisible|wsTabStop|bsPushButton, 0, 624, 125, 92, 24, idOutputBrowse, font)
	label("分段文件会放进输出位置下面新建的文件夹里（文件夹名在下面参数里定）。", 96, 152, 620, 16, fontHint, true)

	// 2. 分割参数
	createControl("BUTTON", "2. 分割参数（一般不用改，默认就能用）", wsChild|wsVisible|bsGroupBox, 0, 16, 186, 748, 196, 0, font)
	label("分段规则：", 28, 214, 66, 20, font, false)
	createControl("COMBOBOX", "", wsChild|wsVisible|wsTabStop|cbsDropDownList|cbsHasStrings|wsVScroll, 0, 96, 211, 400, 200, idPresetCombo, font)
	presets := []string{
		"默认：T刀号 + M06 换刀行",
		"以 T 刀号开头的行分段",
		"只认 M06 / M6 换刀行",
		"自定义关键词",
		"自定义正则表达式（高级）",
	}
	for _, p := range presets {
		sendMsg(controls[idPresetCombo], cbAddString, 0, u16ptr(u16(p)))
	}
	sendMsg(controls[idPresetCombo], cbSetCurSel, 0, 0)
	createControl("EDIT", "", wsChild|wsVisible|wsTabStop|esAutoHScroll, wsExClientEdge, 504, 211, 212, 24, idCustomEdit, font)
	enable(controls[idCustomEdit], false)
	hint := createControl("STATIC", presetHints[0], wsChild|wsVisible, 0, 96, 238, 620, 16, idRuleHint, fontHint)
	hintHwnds[hint] = true

	label("程序头：", 28, 262, 66, 20, font, false)
	createControl("COMBOBOX", "", wsChild|wsVisible|wsTabStop|cbsDropDownList|cbsHasStrings|wsVScroll, 0, 96, 259, 400, 120, idHeaderCombo, font)
	sendMsg(controls[idHeaderCombo], cbAddString, 0, u16ptr(u16("单独一段（默认，第一把刀之前的内容不丢）")))
	sendMsg(controls[idHeaderCombo], cbAddString, 0, u16ptr(u16("并入第一段")))
	sendMsg(controls[idHeaderCombo], cbSetCurSel, 0, 0)
	label("第一把刀之前的内容（如 %、程序号）怎么处理。", 504, 262, 212, 32, fontHint, true)

	label("文件夹名：", 28, 294, 66, 20, font, false)
	createControl("EDIT", "{原名}_分割", wsChild|wsVisible|wsTabStop|esAutoHScroll, wsExClientEdge, 96, 291, 250, 24, idFolderEdit, font)
	label("{原名} 会换成源文件名（不带扩展名）。", 354, 294, 362, 20, fontHint, true)

	label("命名模板：", 28, 326, 66, 20, font, false)
	createControl("EDIT", "{序号}_{刀号}_{刀名}", wsChild|wsVisible|wsTabStop|esAutoHScroll, wsExClientEdge, 96, 323, 250, 24, idTemplateEdit, font)
	label("如 001_T20_中刀.NC；可用 {序号} {刀号} {刀名} {原名}，没刀名自动省略。", 354, 326, 362, 20, fontHint, true)

	// 选项
	createControl("BUTTON", "刀具注释归新段，文件名带刀名",
		wsChild|wsVisible|wsTabStop|bsAutoCheckBox, 0, 16, 392, 420, 22, idToolCommentCheck, font)
	sendMsg(controls[idToolCommentCheck], bmSetCheck, 1, 0)
	createControl("BUTTON", "分割后自动校验（拼回对比）",
		wsChild|wsVisible|wsTabStop|bsAutoCheckBox, 0, 444, 392, 320, 22, idVerifyCheck, font)
	sendMsg(controls[idVerifyCheck], bmSetCheck, 1, 0)
	createControl("BUTTON", "分割前清空输出文件夹旧文件",
		wsChild|wsVisible|wsTabStop|bsAutoCheckBox, 0, 16, 416, 420, 22, idClearCheck, font)
	createControl("BUTTON", "另存单刀可上机包装版（默认关）",
		wsChild|wsVisible|wsTabStop|bsAutoCheckBox, 0, 444, 416, 320, 22, idWrapCheck, font)

	// 分段排序/合并入口
	createControl("BUTTON", "分段排序 / 合并…", wsChild|wsVisible|wsTabStop|bsPushButton, 0, 16, 448, 180, 36, idArrangeBtn, font)
	label("打开独立窗口：把 NC 文件拖进左右列表，按刀具分段后拖动排序、左右分配，再保存成新程序。", 208, 456, 556, 20, fontHint, true)

	// 操作区
	createControl("BUTTON", "开始分割", wsChild|wsVisible|wsTabStop|bsDefPushButton, 0, 16, 496, 180, 40, idStartBtn, font)
	createControl("BUTTON", "打开输出文件夹", wsChild|wsVisible|wsTabStop|bsPushButton, 0, 208, 496, 160, 40, idOpenBtn, font)
	enable(controls[idOpenBtn], false)
	label("还没开始。选好文件点「开始分割」就行。", 380, 506, 384, 20, font, false)
	controls[idStatus] = lastLabelHwnd

	createControl("msctls_progress32", "", wsChild|wsVisible, 0, 16, 548, 748, 18, idProgress, font)
	sendMsg(controls[idProgress], pbmSetRange32, 0, 1000)
	sendMsg(controls[idProgress], pbmSetPos, 0, 0)

	createControl("EDIT", "", wsChild|wsVisible|wsVScroll|esMultiLine|esReadOnly|esAutoVScroll|esWantReturn,
		wsExClientEdge, 16, 576, 748, 144, idLogEdit, font)
	appendLog("准备好了。用法：①选 NC 文件（或拖进来） ②确认输出位置 ③点「开始分割」。")
}

var lastLabelHwnd uintptr

func appendLog(s string) {
	hwnd := controls[idLogEdit]
	if hwnd == 0 {
		return
	}
	text := s + "\r\n"
	n := sendMsg(hwnd, 0x000E, 0, 0) // WM_GETTEXTLENGTH
	sendMsg(hwnd, emSetSel, n, n)
	sendMsg(hwnd, emReplaceSel, 0, u16ptr(u16(text)))
	sendMsg(hwnd, emScrollCaret, 0, 0)
}

func queueLog(s string) {
	logMu.Lock()
	logQueue = append(logQueue, s)
	logMu.Unlock()
	procPostMessageW.Call(mainHwnd, wmLog, 0, 0)
}

func setStatus(s string) {
	if h := controls[idStatus]; h != 0 {
		setText(h, s)
	}
}

func wndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) (ret uintptr) {
	defer func() {
		if r := recover(); r != nil {
			ret = 0
		}
	}()
	switch msg {
	case wmCommand:
		id := int(wParam & 0xFFFF)
		code := int(wParam >> 16)
		switch id {
		case idInputBrowse:
			if p := pickFile(); p != "" {
				setInputFile(p)
			}
		case idOutputBrowse:
			if p := pickFolder(); p != "" {
				setText(controls[idOutputEdit], p)
			}
		case idPresetCombo:
			if code == cbnSelChange {
				onPresetChange()
			}
		case idStartBtn:
			startSplit()
		case idArrangeBtn:
			openArrangeWindow()
		case idOpenBtn:
			if lastFolder != "" {
				procShellExecuteW.Call(0, u16ptr(u16("open")), u16ptr(u16(lastFolder)), 0, 0, 1)
			}
		}
		return 0
	case wmDropFiles:
		if running {
			procDragFinish.Call(wParam)
			setStatus("正在分割中，拖入的文件已忽略，等这次分割完成再拖。")
			return 0
		}
		buf := make([]uint16, 1024)
		n, _, _ := procDragQueryFileW.Call(wParam, 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		procDragFinish.Call(wParam)
		if n > 0 {
			setInputFile(syscall.UTF16ToString(buf[:n]))
		}
		return 0
	case wmProgress:
		sendMsg(controls[idProgress], pbmSetPos, wParam, 0)
		return 0
	case wmLog:
		logMu.Lock()
		lines := logQueue
		logQueue = nil
		logMu.Unlock()
		for _, l := range lines {
			appendLog(l)
		}
		return 0
	case wmDone:
		onSplitDone()
		return 0
	case wmCtlColorStatic:
		if hintHwnds[lParam] {
			procSetTextColor.Call(wParam, 0x00707070) // 灰色（BGR）
			procSetBkMode.Call(wParam, 1)             // TRANSPARENT
			brush, _, _ := procGetSysColorBrush.Call(5)
			return brush
		}
	case wmClose:
		if running {
			if msgBox("正在分割中，确定要退出吗？\n退出后这次分割会中断，已写好的分段会留在输出文件夹里，正在写的临时文件（.分割中-*.tmp）也可能残留，可手动删除。",
				"G代码分割工具", mbYesNo|mbIconQuest) != idYes {
				return 0
			}
		}
		procDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		procPostQuitMessage.Call(0)
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return r
}

func onPresetChange() {
	sel := int(sendMsg(controls[idPresetCombo], cbGetCurSel, 0, 0))
	if sel < 0 || sel >= len(presetHints) {
		sel = 0
	}
	setText(controls[idRuleHint], presetHints[sel])
	needCustom := sel == PresetKeyword || sel == PresetRegex
	enable(controls[idCustomEdit], needCustom)
	if sel == PresetKeyword {
		sendMsg(controls[idCustomEdit], emSetCueBanner, 1, u16ptr(u16("填关键词，如 TOOL CALL")))
	} else if sel == PresetRegex {
		sendMsg(controls[idCustomEdit], emSetCueBanner, 1, u16ptr(u16(`填正则，如 (?i)^\s*T\d+\s*M0?6`)))
	}
}

func setInputFile(path string) {
	setText(controls[idInputEdit], path)
	if strings.TrimSpace(getText(controls[idOutputEdit])) == "" {
		setText(controls[idOutputEdit], filepath.Dir(path))
	}
	setStatus("已选文件：" + filepath.Base(path) + "，点「开始分割」。")
	appendLog("已选源文件：" + path)
}

type openFileName struct {
	lStructSize       uint32
	hwndOwner         uintptr
	hInstance         uintptr
	lpstrFilter       *uint16
	lpstrCustomFilter *uint16
	nMaxCustFilter    uint32
	nFilterIndex      uint32
	lpstrFile         *uint16
	nMaxFile          uint32
	lpstrFileTitle    *uint16
	nMaxFileTitle     uint32
	lpstrInitialDir   *uint16
	lpstrTitle        *uint16
	flags             uint32
	nFileOffset       uint16
	nFileExtension    uint16
	lpstrDefExt       *uint16
	lCustData         uintptr
	lpfnHook          uintptr
	lpTemplateName    *uint16
	pvReserved        uintptr
	dwReserved        uint32
	flagsEx           uint32
}

func pickFile() string {
	// 过滤器字符串用 \x00 分隔、双 \x00 结尾，手动转 UTF-16
	filterStr := "NC 程序文件 (*.nc;*.txt;*.tap;*.cnc;*.mpf;*.eia;*.min;*.gcode)\x00" +
		"*.nc;*.txt;*.tap;*.cnc;*.mpf;*.eia;*.min;*.gcode\x00" +
		"所有文件 (*.*)\x00*.*\x00\x00"
	filter := make([]uint16, 0, len(filterStr))
	for _, r := range filterStr {
		filter = append(filter, uint16(r))
	}
	fileBuf := make([]uint16, 1024)
	if cur := strings.TrimSpace(getText(controls[idInputEdit])); cur != "" {
		if u, err := syscall.UTF16FromString(cur); err == nil && len(u) < len(fileBuf) {
			copy(fileBuf, u)
		}
	}
	ofn := openFileName{
		lStructSize:  uint32(unsafe.Sizeof(openFileName{})),
		hwndOwner:    mainHwnd,
		lpstrFilter:  &filter[0],
		nFilterIndex: 1,
		lpstrFile:    &fileBuf[0],
		nMaxFile:     uint32(len(fileBuf)),
		lpstrTitle:   u16("选择 NC 程序文件"),
		flags:        0x00080000 | 0x00001000 | 0x00000008, // OFN_EXPLORER|FILEMUSTEXIST|HIDEREADONLY
	}
	r, _, _ := procGetOpenFileNameW.Call(uintptr(unsafe.Pointer(&ofn)))
	if r == 0 {
		return ""
	}
	return syscall.UTF16ToString(fileBuf)
}

type browseInfo struct {
	hwndOwner      uintptr
	pidlRoot       uintptr
	pszDisplayName *uint16
	lpszTitle      *uint16
	ulFlags        uint32
	lpfn           uintptr
	lParam         uintptr
	iImage         int32
}

func pickFolder() string {
	display := make([]uint16, 260)
	bi := browseInfo{
		hwndOwner:      mainHwnd,
		pszDisplayName: &display[0],
		lpszTitle:      u16("选择输出位置（分段文件放进它下面的新建文件夹）"),
		ulFlags:        0x0001 | 0x0040 | 0x0010, // RETURNONLYFSDIRS|NEWDIALOGSTYLE|EDITBOX
	}
	pidl, _, _ := procSHBrowseForFolderW.Call(uintptr(unsafe.Pointer(&bi)))
	if pidl == 0 {
		return ""
	}
	defer procCoTaskMemFree.Call(pidl)
	pathBuf := make([]uint16, 1024)
	r, _, _ := procSHGetPathFromIDListW.Call(pidl, uintptr(unsafe.Pointer(&pathBuf[0])))
	if r == 0 {
		return ""
	}
	return syscall.UTF16ToString(pathBuf)
}

func setControlsEnabled(on bool) {
	for _, id := range []int{idInputEdit, idInputBrowse, idOutputEdit, idOutputBrowse,
		idPresetCombo, idHeaderCombo, idFolderEdit, idTemplateEdit,
		idClearCheck, idVerifyCheck, idToolCommentCheck, idWrapCheck, idArrangeBtn, idStartBtn} {
		enable(controls[id], on)
	}
	if on {
		onPresetChange() // 恢复自定义框的可用状态
	} else {
		enable(controls[idCustomEdit], false)
		enable(controls[idOpenBtn], false)
	}
}

func startSplit() {
	if running {
		return
	}
	input := strings.TrimSpace(getText(controls[idInputEdit]))
	output := strings.TrimSpace(getText(controls[idOutputEdit]))
	preset := int(sendMsg(controls[idPresetCombo], cbGetCurSel, 0, 0))
	header := int(sendMsg(controls[idHeaderCombo], cbGetCurSel, 0, 0))
	if preset < 0 {
		preset = 0
	}
	if header < 0 {
		header = 0
	}
	opts := Options{
		InputPath:    input,
		OutputDir:    output,
		FolderName:   strings.TrimSpace(getText(controls[idFolderEdit])),
		Preset:       preset,
		Custom:       strings.TrimSpace(getText(controls[idCustomEdit])),
		HeaderMode:   header,
		NameTemplate: strings.TrimSpace(getText(controls[idTemplateEdit])),
		ToolComment:  sendMsg(controls[idToolCommentCheck], bmGetCheck, 0, 0) == 1,
		ClearFolder:  sendMsg(controls[idClearCheck], bmGetCheck, 0, 0) == 1,
		Verify:       sendMsg(controls[idVerifyCheck], bmGetCheck, 0, 0) == 1,
		WrapSafe:     sendMsg(controls[idWrapCheck], bmGetCheck, 0, 0) == 1,
		Log:          queueLog,
	}
	// 先做最基本的检查，缺什么直接弹窗说清，不让用户猜
	if input == "" {
		msgBox("还没有选择 NC 文件。\n点「浏览」选一个，或把文件拖进窗口。", "还差一步", mbOK|mbIconWarning)
		return
	}
	if output == "" {
		msgBox("还没有选择输出位置。\n点输出位置右边的「浏览」选一个文件夹。", "还差一步", mbOK|mbIconWarning)
		return
	}
	if (preset == PresetKeyword || preset == PresetRegex) && opts.Custom == "" {
		what := "关键词"
		if preset == PresetRegex {
			what = "正则表达式"
		}
		msgBox("你选了自定义规则，但"+what+"还没填。\n在分段规则右边的框里填上再开始。", "还差一步", mbOK|mbIconWarning)
		return
	}
	if ResolveFolderName(opts.FolderName, input) == "" {
		msgBox("输出文件夹名是空的或全是不能用的符号，请换个名字（默认 {原名}_分割）。", "还差一步", mbOK|mbIconWarning)
		return
	}
	if opts.WrapSafe {
		if msgBox("已勾选单刀可上机包装版。每段会另存到输出旁的「原名_可上机」文件夹，插入内容：\n\n"+
			"开头：% / O9xxx 程序号 / 原程序头（去 % 和 O 号）/ 段首没换刀时补 T刀号 M06 / 换刀后补 G43 H刀补\n"+
			"结尾：M05 / G91 G28 Z0 / G90 / M30 / %\n\n"+
			"程序头提取不到坐标系等模态的段不会生成包装版。程序号可能与机床已有程序重号。\n"+
			"上机前必须核对并空运行。确定继续吗？", "包装版确认", mbYesNo|mbIconQuest) != idYes {
			return
		}
	}
	// 输出文件夹已存在时，覆盖/清空前明确确认
	outFolder := filepath.Join(output, ResolveFolderName(opts.FolderName, input))
	if st, err := os.Stat(outFolder); err == nil && st.IsDir() {
		var text string
		if opts.ClearFolder {
			text = fmt.Sprintf("输出文件夹已经存在：\n%s\n\n你勾了「清空」，里面已有的文件会被删掉（子文件夹不动）。\n确定继续吗？", outFolder)
		} else {
			text = fmt.Sprintf("输出文件夹已经存在：\n%s\n\n同名的分段文件会被覆盖，其他文件不动。\n确定继续吗？", outFolder)
		}
		if msgBox(text, "确认覆盖", mbYesNo|mbIconQuest) != idYes {
			appendLog("已取消（输出文件夹已存在，你选择了不覆盖）。")
			return
		}
	}

	running = true
	setControlsEnabled(false)
	sendMsg(controls[idProgress], pbmSetPos, 0, 0)
	setStatus("正在分割，请稍等……")
	appendLog("—— 开始分割 ——")

	lastPermille := -1
	opts.Progress = func(done, total int64) {
		if total <= 0 {
			return
		}
		p := int(done * 1000 / total)
		if p != lastPermille {
			lastPermille = p
			procPostMessageW.Call(mainHwnd, wmProgress, uintptr(p), 0)
		}
	}
	go func() {
		res, err := Split(opts)
		doneResult = res
		doneErr = err
		procPostMessageW.Call(mainHwnd, wmDone, 0, 0)
	}()
}

func onSplitDone() {
	running = false
	setControlsEnabled(true)
	if doneErr != nil {
		if doneResult != nil && doneResult.OutFolder != "" {
			lastFolder = doneResult.OutFolder
			enable(controls[idOpenBtn], true)
		}
		setStatus("分割失败，看弹窗和下面的日志。")
		appendLog("失败：" + doneErr.Error())
		msgBox(doneErr.Error(), "分割失败", mbOK|mbIconError)
		return
	}
	res := doneResult
	lastFolder = res.OutFolder
	enable(controls[idOpenBtn], true)
	sendMsg(controls[idProgress], pbmSetPos, 1000, 0)
	setStatus(fmt.Sprintf("完成：%d 把刀，共 %d 个分段文件。", res.ToolCount, len(res.Files)))
	text := fmt.Sprintf("分割完成！\n\n识别到 %d 把刀，共生成 %d 个分段文件。\n位置：%s",
		res.ToolCount, len(res.Files), res.OutFolder)
	if res.Verified {
		text += "\n\n已校验：分段按顺序拼回去与原文件逐字节完全一致。"
	}
	text += "\n\n注意：分段文件不能直接单独上机，缺少程序头、坐标系、刀补与模态状态时可能撞机；单独使用前务必核对补齐。"
	text += "\n\n点「打开输出文件夹」就能看到文件。"
	msgBox(text, "分割完成", mbOK|mbIconInfo)
}

// attachConsole：命令行模式下把输出接到父进程控制台（exe 是图形界面版，默认没控制台）。
func attachConsole() {
	r, _, _ := procAttachConsole.Call(^uintptr(0)) // ATTACH_PARENT_PROCESS = -1
	if r == 0 {
		return
	}
	if f, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0); err == nil {
		os.Stdout = f
		os.Stderr = f
	}
}
