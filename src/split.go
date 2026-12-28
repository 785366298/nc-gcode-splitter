package main

// 分割核心：与界面无关，Windows exe 和 Linux 自测版共用同一份代码。
//
// 原理（保证不重排、不遗漏、逐字节保真）：
//  第一遍只扫描：逐行读原文件（流式，不整文件进内存），只记录每段的
//           起止字节位置和刀号，不改任何内容。识别只看 ASCII 字节，
//           GBK/UTF-8/BOM 注释都不会被转码或破坏。
//  第二遍复制：按记录的位置把原文件的字节区间原样复制到各分段文件
//           （先写临时文件，写完再改名覆盖，避免半成品冒充成品）。
//  可选校验：把所有分段按顺序拼起来与原文件做 SHA-256 对比。

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
)

// 分段规则预设
const (
	PresetToolChange = iota // 默认：T刀号+M06 换刀行（兼容 T01 M06 / T1M6 / 单独 M06 / 纯T行下一行M06）
	PresetToolLine          // 以 T 刀号开头的行分段
	PresetM06Only           // 只认单独的 M06/M6 行
	PresetKeyword           // 自定义关键词（行内包含即分段，不分大小写）
	PresetRegex             // 自定义正则表达式
)

// 程序头（第一把刀之前的内容）处理方式
const (
	HeaderSeparate = iota // 单独一段（默认，不丢内容）
	HeaderMerge           // 并入第一段
)

type Options struct {
	InputPath    string // NC 源文件
	OutputDir    string // 输出位置（父目录），在其下新建文件夹
	FolderName   string // 输出文件夹名，可用 {原名}；空 = {原名}_分割
	Preset       int
	Custom       string // 关键词或正则（Preset 为 Keyword/Regex 时用）
	HeaderMode   int
	NameTemplate string // 可用 {序号} {刀号} {刀名} {原名}（也支持 {n} {tool} {toolname} {name}）；空 = {序号}_{刀号}_{刀名}
	ToolComment  bool   // 换刀行前的刀具注释行归新段，刀名进文件名（{刀名}）
	ClearFolder  bool   // 分割前清空输出文件夹里的旧文件（只删文件，不删子文件夹）
	Verify       bool   // 分割后校验：分段拼回与原文件逐字节对比
	WrapSafe     bool   // 另存单刀可上机包装版（默认关，原分段不动）
	Progress     func(done, total int64)
	Log          func(string)
}

type SegmentInfo struct {
	FileName  string
	ToolLabel string // T01 / 程序头 / 换刀 等
	ToolName  string // 刀具注释里的刀名，如 中刀（没有则空）
	Start     int64
	End       int64
	Lines     int
}

type Result struct {
	OutFolder string
	Files     []SegmentInfo
	ToolCount int // 识别到的刀具段数（不含程序头段）
	Verified  bool
}

func (o *Options) logf(format string, args ...any) {
	if o.Log != nil {
		o.Log(fmt.Sprintf(format, args...))
	}
}
func (o *Options) progress(done, total int64) {
	if o.Progress != nil {
		o.Progress(done, total)
	}
}

// ---- 行识别 ----

var (
	// M06/M6 作为独立代码出现：前面不能是字母（T1M6 里前面是数字，允许），后面不能是数字（排除 M060）
	reM06 = regexp.MustCompile(`(^|[^A-Z])M0?6([^0-9]|$)`)
	// T 刀号：T 后跟数字，前面不能是字母，后面不能是数字或小数点
	reTool = regexp.MustCompile(`(^|[^A-Z])T0*([0-9]{1,6})([^0-9.]|$)`)
	// 纯 T 行：整行只有行号(可选)+T刀号(+D刀补可选)
	rePureTool = regexp.MustCompile(`^(N[0-9]+)?\s*T0*([0-9]{1,6})(\s*D0*[0-9]+)?\s*$`)
	// 以 T 开头的行（行号可选）
	reToolLineStart = regexp.MustCompile(`^(N[0-9]+)?\s*T0*([0-9]{1,6})([^0-9.]|$)`)
	// 纯宏刀号行：整行只有行号(可选)+T#变量号（方括号可有可无）
	rePureMacroTool = regexp.MustCompile(`^(N[0-9]+)?\s*T\s*\[?#([0-9]+)\]?\s*$`)
	// 以宏刀号开头的行（行号可选）
	reMacroToolLineStart = regexp.MustCompile(`^(N[0-9]+)?\s*T\s*\[?#([0-9]+)`)
)

// stripComments 去掉 (注释) 和 ; 注释，只用于识别，不影响输出内容。
// GBK 双字节的第二字节不会是 '(' 或 ';'，UTF-8 续字节都 >=0x80，所以按字节处理安全。
func stripComments(line []byte) []byte {
	out := make([]byte, 0, len(line))
	depth := 0
	for _, c := range line {
		if depth > 0 {
			if c == ')' {
				depth--
			}
			continue
		}
		switch c {
		case '(':
			depth++
		case ';':
			return out
		default:
			out = append(out, c)
		}
	}
	return out
}

// upperASCII 只把 a-z 转大写，其余字节原样（不动 GBK/UTF-8 字节）。
func upperASCII(b []byte) []byte {
	out := make([]byte, len(b))
	for i, c := range b {
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		out[i] = c
	}
	return out
}

func toolLabel(digits string) string {
	n, err := strconv.Atoi(digits)
	if err != nil {
		return "T" + digits
	}
	return fmt.Sprintf("T%02d", n) // T0100 与 T100 是同一把刀，标签按数值归一（S8）
}

// extractTool 从一行（已去注释、已大写）里提取刀号标签，没有返回 ""。
var reMacroTool = regexp.MustCompile(`(^|[^A-Z])T\s*\[?#([0-9]+)`)

func extractTool(upper []byte) string {
	if m := reTool.FindSubmatch(upper); m != nil {
		return toolLabel(string(m[2]))
	}
	if m := reMacroTool.FindSubmatch(upper); m != nil {
		return "T#" + string(m[2]) // 宏刀号，如 T#100
	}
	return ""
}

// ---- NC 块解析（包装安全检查共用，A4/A6/B6） ----
// 把一行去注释、大写后拆成「字母+值」的词，紧凑写法（T7M6X#100）、
// 省零小数（Z-.5）、带符号（Z+1）、宏值（X#100）都能拆开。
// 只用于识别，不改输出内容。
type blockWords struct {
	g         []string // 归一化 G 字，如 "0" "54" "54.1" "90"
	m06       bool
	tool      string // 块内 T 刀号标签，如 T07；没有为空
	toolMacro bool   // 块内是宏刀号 T#变量
	hasH      bool
	h         string // H 后数字原文；宏/缺失时为空
	hMacro    bool
	axis      bool   // 有带值的轴字 X/Y/Z/A/B/C/U/V/W
	zAxis     bool   // 有带值的 Z 字（刀长核对时点用）
	p         string // P 字数字原文（G54.1 P 号用）
	optional  bool   // 选跳块（行首 /），机床选跳开启时整块可能不执行
}

func parseBlock(line []byte) blockWords {
	s := upperASCII(stripComments(bytes.TrimPrefix(line, []byte{0xEF, 0xBB, 0xBF})))
	var w blockWords
	if t := bytes.TrimSpace(s); len(t) > 0 && t[0] == '/' {
		w.optional = true
	}
	for i := 0; i < len(s); {
		c := s[i]
		if c < 'A' || c > 'Z' {
			i++
			continue
		}
		j := i + 1
		if j < len(s) && (s[j] == '+' || s[j] == '-') {
			j++
		}
		for j < len(s) && ((s[j] >= '0' && s[j] <= '9') || s[j] == '.' || s[j] == '#' || s[j] == '[' || s[j] == ']') {
			j++
		}
		val := string(s[i+1 : j])
		i = j
		switch c {
		case 'G':
			if v := normalizeG(val); v != "" {
				w.g = append(w.g, v)
			}
		case 'M':
			if n, err := strconv.Atoi(val); err == nil && n == 6 {
				w.m06 = true
			}
		case 'T':
			if strings.HasPrefix(val, "#") || strings.HasPrefix(val, "[") {
				w.toolMacro = true
			} else if val != "" {
				if _, err := strconv.Atoi(val); err == nil {
					w.tool = toolLabel(val)
				}
			}
		case 'H':
			w.hasH = true
			if strings.Contains(val, "#") {
				w.hMacro = true
			} else {
				w.h = val
			}
		case 'P':
			if w.p == "" {
				w.p = val
			}
		case 'X', 'Y', 'Z', 'A', 'B', 'C', 'U', 'V', 'W':
			if strings.Trim(val, "+-.") != "" {
				w.axis = true
				if c == 'Z' {
					w.zAxis = true
				}
			}
		}
	}
	return w
}

// normalizeG 把 G 字归一化：G00→0、G01→1、G54.1 保持 54.1；非法返回空。
func normalizeG(val string) string {
	if val == "" || strings.ContainsAny(val, "#[]+-") {
		return ""
	}
	intPart, frac, hasFrac := strings.Cut(val, ".")
	if intPart == "" {
		return ""
	}
	n, err := strconv.Atoi(intPart)
	if err != nil {
		return ""
	}
	if hasFrac {
		if frac == "" {
			return strconv.Itoa(n)
		}
		return strconv.Itoa(n) + "." + frac
	}
	return strconv.Itoa(n)
}

func (w blockWords) hasG(code string) bool {
	for _, g := range w.g {
		if g == code {
			return true
		}
	}
	return false
}

// motion 这一块会不会真的动轴：带值轴字、回参考点 G28、
// 固定循环 G73/G74/G76/G81-G89（无轴字也会按上一位置重复钻孔）。
// 单独的 G00/G01/G90/G54 不动轴，不算运动（B6）。
func (w blockWords) motion() bool {
	if w.hasG("4") {
		return false // G04 暂停块的 X/P 是时间地址，不是轴运动（S7）
	}
	if w.axis {
		return true
	}
	for _, g := range w.g {
		switch g {
		case "28", "73", "74", "76", "81", "82", "83", "84", "85", "86", "87", "88", "89":
			return true
		}
	}
	return false
}

// modalState 有效模态（坐标系/单位/距离方式），按执行顺序更新、末态为准（A5）。
type modalState struct {
	offset string // G54-G59，或扩展坐标系如 G54.1（与普通坐标系视为不同）
	unit   string // G20/G21
	dist   string // G90/G91
}

func (ms *modalState) apply(w blockWords) {
	// 选跳块可能不执行，不能拿它保证模态（S3）
	if w.optional {
		return
	}
	for _, g := range w.g {
		switch g {
		case "54", "55", "56", "57", "58", "59":
			ms.offset = "G" + g
		case "20", "21":
			ms.unit = "G" + g
		case "90":
			ms.dist = "G90"
		case "91":
			ms.dist = "G91"
		default:
			// G54.1 这类扩展坐标系：有效坐标系已不是普通 G54，记成它本身
			if strings.HasPrefix(g, "54.") || strings.HasPrefix(g, "55.") || strings.HasPrefix(g, "56.") ||
				strings.HasPrefix(g, "57.") || strings.HasPrefix(g, "58.") || strings.HasPrefix(g, "59.") {
				ms.offset = "G" + g
				if n, err := strconv.Atoi(w.p); err == nil {
					ms.offset += " P" + strconv.Itoa(n) // G54.1 P1 与 P2 是不同坐标系（S1）
				}
			}
			// G90.1/G91.1 是圆心方式，不改变距离方式，不记
		}
	}
}

var reToolComment = regexp.MustCompile(`(?i)TOOL\s*[-:#]?\s*0*[0-9]+`)

// decodeText 把注释字节转成可读文字：先试 UTF-8，不行按 GBK（国内机床常见）。
// 只用于提取刀名进文件名，文件内容本身永远原样复制、不转码。
func decodeText(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	if out, err := simplifiedchinese.GBK.NewDecoder().Bytes(b); err == nil {
		return string(out)
	}
	return string(b)
}

// toolCommentInfo 判断一行是不是纯注释行、是不是刀具说明注释，并提取刀名。
// Mastercam 风格：(中刀 TOOL - 20 DIA. OFF. - 20 LEN. - 20 DIA. - 10.)
// 返回 (是否纯注释行, 是否刀具注释, 刀名)
func toolCommentInfo(line []byte) (bool, bool, string) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 || (trimmed[0] != '(' && trimmed[0] != ';') {
		return false, false, ""
	}
	if len(bytes.TrimSpace(stripComments(line))) != 0 {
		return false, false, "" // 注释后面还有代码，不是纯注释行
	}
	loc := reToolComment.FindIndex(line)
	if loc == nil {
		return true, false, ""
	}
	// 刀名 = 注释开头到 TOOL 之前的文字
	nameBytes := line[:loc[0]]
	nameBytes = bytes.TrimLeft(nameBytes, " \t(;")
	name := strings.TrimSpace(decodeText(nameBytes))
	name = strings.Trim(name, " -:：·")
	if r := []rune(name); len(r) > 30 {
		name = string(r[:30])
	}
	return true, true, sanitizeName(name)
}

type matcher struct {
	preset      int
	keyword     []byte // 大写后的关键词
	regex       *regexp.Regexp
	toolComment bool // 刀具注释行归新段（仅预设规则 0/1/2）
}

func newMatcher(preset int, custom string, toolComment bool) (*matcher, error) {
	if preset < PresetToolChange || preset > PresetRegex {
		return nil, fmt.Errorf("分段规则不对：%d", preset)
	}
	m := &matcher{preset: preset, toolComment: toolComment}
	switch preset {
	case PresetKeyword:
		kw := strings.TrimSpace(custom)
		if kw == "" {
			return nil, fmt.Errorf("你选了「自定义关键词」规则，但关键词是空的，请先填写关键词（例如 TOOL CALL）。")
		}
		m.keyword = upperASCII([]byte(kw))
	case PresetRegex:
		pat := strings.TrimSpace(custom)
		if pat == "" {
			return nil, fmt.Errorf("你选了「自定义正则」规则，但正则表达式是空的，请先填写（例如 (?i)^\\s*T\\d+\\s*M0?6）。")
		}
		re, err := regexp.Compile(pat)
		if err != nil {
			return nil, fmt.Errorf("正则表达式写错了，程序看不懂：%v\n请检查括号、反斜杠是否配对。", err)
		}
		m.regex = re
	}
	return m, nil
}

// classify 判断一行（原始字节，含换行符）是否为分段点，并给出刀号标签。
// 返回 (是否分段, 刀号标签, 是否纯T行, 纯T行的刀号)
func (m *matcher) classify(line []byte) (bool, string, bool, string) {
	// 快速通道：预设规则下，行里连 M/T 都没有就不可能是换刀行，
	// 大文件里绝大多数加工行直接跳过，扫描快很多。
	if m.preset == PresetToolChange || m.preset == PresetM06Only || m.preset == PresetToolLine {
		if bytes.IndexByte(line, 'M') < 0 && bytes.IndexByte(line, 'm') < 0 &&
			bytes.IndexByte(line, 'T') < 0 && bytes.IndexByte(line, 't') < 0 {
			return false, "", false, ""
		}
	}
	line = bytes.TrimPrefix(line, []byte{0xEF, 0xBB, 0xBF}) // BOM 在 T 行前也要认
	stripped := upperASCII(stripComments(line))
	trimmed := bytes.TrimSpace(stripped)

	switch m.preset {
	case PresetM06Only:
		if pm := rePureTool.FindSubmatch(trimmed); pm != nil {
			return false, "", true, toolLabel(string(pm[2]))
		}
		if pm := rePureMacroTool.FindSubmatch(trimmed); pm != nil {
			return false, "", true, "T#" + string(pm[2])
		}
		if regexp.MustCompile(`^(N[0-9]+\s*)?M0?6\s*$`).Match(trimmed) {
			label := "换刀"
			return true, label, false, ""
		}
	case PresetToolChange:
		if pm := rePureTool.FindSubmatch(trimmed); pm != nil {
			// 纯 T 行先不决定：下一行是 M06 时它属于新段（见扫描逻辑）
			return false, "", true, toolLabel(string(pm[2]))
		}
		if pm := rePureMacroTool.FindSubmatch(trimmed); pm != nil {
			// 纯宏刀号行同理：紧接 M06 时一起归新段（B2），不推算数值刀号
			return false, "", true, "T#" + string(pm[2])
		}
		if reM06.Match(stripped) {
			label := extractTool(stripped)
			if label == "" {
				label = "换刀"
			}
			return true, label, false, ""
		}
	case PresetToolLine:
		if tm := reToolLineStart.FindSubmatch(trimmed); tm != nil {
			return true, toolLabel(string(tm[2])), false, ""
		}
		if tm := reMacroToolLineStart.FindSubmatch(trimmed); tm != nil {
			return true, "T#" + string(tm[2]), false, ""
		}
	case PresetKeyword:
		if bytes.Contains(upperASCII(line), m.keyword) { // 自定义关键词按原文匹配，注释标记也算（用户自定）
			label := extractTool(stripped)
			if label == "" {
				label = "分段"
			}
			return true, label, false, ""
		}
	case PresetRegex:
		if loc := m.regex.FindSubmatchIndex(line); loc != nil { // 自定义正则按原文匹配，支持 ;TOOL=7 这类注释标记
			label := ""
			// 支持命名组 (?P<tool>...) 指定刀号
			for i, name := range m.regex.SubexpNames() {
				if name == "tool" && loc[2*i] >= 0 {
					v := strings.TrimSpace(string(line[loc[2*i]:loc[2*i+1]]))
					if v != "" {
						if _, err := strconv.Atoi(v); err == nil {
							label = toolLabel(v)
						} else {
							label = v
						}
					}
				}
			}
			if label == "" {
				label = extractTool(stripped)
			}
			if label == "" {
				label = "分段"
			}
			return true, label, false, ""
		}
	}
	return false, "", false, ""
}

// ---- 文件名 ----

var illegalNameChars = strings.NewReplacer(
	`\`, "_", "/", "_", ":", "_", "*", "_", "?", "_",
	`"`, "_", "<", "_", ">", "_", "|", "_",
)

func sanitizeName(s string) string {
	s = illegalNameChars.Replace(s)
	s = strings.Trim(s, " .")
	// Windows 设备保留名带扩展名也保留（CON.nc 仍是保留名，B4）：
	// 在首个点之前给基本名加下划线改写，普通文件名不动。
	stem, rest := s, ""
	if dot := strings.Index(s, "."); dot > 0 {
		stem, rest = s[:dot], s[dot:]
	}
	upper := strings.ToUpper(stem)
	if upper == "CON" || upper == "PRN" || upper == "AUX" || upper == "NUL" ||
		(len(upper) == 4 && (strings.HasPrefix(upper, "COM") || strings.HasPrefix(upper, "LPT")) && upper[3] >= '1' && upper[3] <= '9') {
		s = stem + "_" + rest
	}
	return s
}

func baseNameNoExt(path string) string {
	b := filepath.Base(path)
	ext := filepath.Ext(b)
	return strings.TrimSuffix(b, ext)
}

// ResolveFolderName 算出输出文件夹名（界面预览和实际执行共用）。
func ResolveFolderName(folderName, inputPath string) string {
	if strings.TrimSpace(folderName) == "" {
		folderName = "{原名}_分割"
	}
	name := strings.ReplaceAll(folderName, "{原名}", baseNameNoExt(inputPath))
	name = strings.ReplaceAll(name, "{name}", baseNameNoExt(inputPath))
	return sanitizeName(name)
}

// ---- 主流程 ----

type boundary struct {
	start int64 // 段起始字节位置
	label string
	name  string // 刀名（来自刀具注释行）
	line  int    // 起始行号（1 起）
	raw   string // 原始换刀行（切点清单用）
}

func Split(opts Options) (*Result, error) {
	// 基本检查
	if strings.TrimSpace(opts.InputPath) == "" {
		return nil, fmt.Errorf("还没有选择 NC 文件，请先点「浏览」选一个文件（或把文件拖进窗口）。")
	}
	if strings.TrimSpace(opts.OutputDir) == "" {
		return nil, fmt.Errorf("还没有选择输出位置，请先选一个文件夹，分段文件会放进它下面的新建文件夹里。")
	}
	info, err := os.Stat(opts.InputPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("找不到源文件：%s\n请确认文件还在、路径没写错。", opts.InputPath)
		}
		return nil, fmt.Errorf("打不开源文件：%s\n原因：%v", opts.InputPath, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("你选的是一个文件夹，不是 NC 文件：%s", opts.InputPath)
	}
	if info.Size() == 0 {
		return nil, fmt.Errorf("源文件是空的（0 字节），没什么可分割的：%s", opts.InputPath)
	}
	m, err := newMatcher(opts.Preset, opts.Custom, opts.ToolComment)
	if err != nil {
		return nil, err
	}

	folderName := ResolveFolderName(opts.FolderName, opts.InputPath)
	if folderName == "" {
		return nil, fmt.Errorf("输出文件夹名是空的或全是不能用的符号，请换个名字（默认 {原名}_分割）。")
	}
	outFolder := filepath.Join(opts.OutputDir, folderName)

	// 防止清空选项误删源文件
	absInput, _ := filepath.Abs(opts.InputPath)
	absOut, _ := filepath.Abs(outFolder)
	if opts.ClearFolder && strings.EqualFold(filepath.Dir(absInput), absOut) {
		return nil, fmt.Errorf("源文件就在输出文件夹里，又勾了「清空输出文件夹」，这样会把源文件删掉，已停止。\n请换一个输出位置，或取消勾选清空。")
	}

	size := info.Size()
	totalWork := size * 2 // 扫描一遍 + 复制一遍
	if opts.Verify {
		totalWork += size * 2 // 校验要再读原文件和全部分段
	}
	var doneWork int64
	report := func() { opts.progress(doneWork, totalWork) }

	// ---------- 第一遍：扫描，记录分段位置 ----------
	opts.logf("正在扫描源文件（%s，%.2f MB）……", filepath.Base(opts.InputPath), float64(size)/1024/1024)
	scanHash, herr := fileHash(opts.InputPath)
	if herr != nil {
		return nil, herr
	}
	bounds, totalLines, scannedHash, err := scan(opts.InputPath, m, func(read int64) {
		doneWork = read
		report()
	})
	if err != nil {
		return nil, err
	}
	opts.logf("扫描完成：共 %d 行，识别到 %d 把刀。", totalLines, len(bounds))
	// 扫描期间源文件被改（包括改了又恢复）就停止：切点必须对应同一份输入（A7/C1）
	if st, serr := os.Stat(opts.InputPath); serr != nil || st.Size() != size {
		return nil, fmt.Errorf("源文件在扫描过程中被改动了（大小变了），已停止，请重新分割。")
	}
	if scannedHash != scanHash {
		return nil, fmt.Errorf("源文件在扫描过程中被改动了（内容变了），已停止，请重新分割。")
	}
	doneWork = size
	report()

	if len(bounds) == 0 {
		return nil, fmt.Errorf("没有识别到任何换刀行，所以没有生成分段文件（原文件没动）。\n" +
			"可能原因：这个程序的换刀写法和当前规则不一样。\n" +
			"可以换一种分段规则试试，或用「自定义关键词 / 正则」按你机床的换刀行写法来分。")
	}
	// 组装分段区间
	type seg struct {
		start, end int64
		label      string
		name       string
		seq        int
		lines      int
		startLine  int
		raw        string
		rawStart   int64 // 换刀行起始（程序头并入时与 start 不同）
	}
	var segs []seg
	first := bounds[0]
	if first.start > 0 && opts.HeaderMode == HeaderSeparate {
		segs = append(segs, seg{start: 0, end: first.start, label: "程序头", seq: 0, lines: first.line - 1, startLine: 1})
	}
	for i, b := range bounds {
		end := size
		endLine := totalLines
		if i+1 < len(bounds) {
			end = bounds[i+1].start
			endLine = bounds[i+1].line - 1
		}
		start := b.start
		startLine := b.line
		if i == 0 && opts.HeaderMode == HeaderMerge {
			start = 0
			startLine = 1
		}
		segs = append(segs, seg{start: start, end: end, label: b.label, name: b.name, seq: i + 1, lines: endLine - startLine + 1, startLine: startLine, raw: b.raw, rawStart: b.start})
	}

	// 生成文件名（重名自动加 _2、_3，不会互相覆盖丢段）
	template := strings.TrimSpace(opts.NameTemplate)
	if template == "" {
		template = "{序号}_{刀号}_{刀名}"
	}
	ext := filepath.Ext(opts.InputPath)
	if ext == "" {
		ext = ".nc"
	}
	width := 3
	if d := len(strconv.Itoa(len(bounds))); d > width {
		width = d
	}
	used := map[string]bool{}
	names := make([]string, len(segs))
	for i, s := range segs {
		name := template
		seqStr := fmt.Sprintf("%0*d", width, s.seq)
		name = strings.ReplaceAll(name, "{序号}", seqStr)
		name = strings.ReplaceAll(name, "{n}", seqStr)
		name = strings.ReplaceAll(name, "{刀号}", s.label)
		name = strings.ReplaceAll(name, "{tool}", s.label)
		if s.name == "" {
			// 没刀名时把占位符连同相邻下划线一起去掉，不留 001_T01_.NC 这种尾巴
			name = strings.ReplaceAll(name, "_{刀名}", "")
			name = strings.ReplaceAll(name, "{刀名}_", "")
			name = strings.ReplaceAll(name, "_{toolname}", "")
			name = strings.ReplaceAll(name, "{toolname}_", "")
		}
		name = strings.ReplaceAll(name, "{刀名}", s.name)
		name = strings.ReplaceAll(name, "{toolname}", s.name)
		name = strings.ReplaceAll(name, "{原名}", baseNameNoExt(opts.InputPath))
		name = strings.ReplaceAll(name, "{name}", baseNameNoExt(opts.InputPath))
		name = sanitizeName(name)
		if name == "" {
			name = seqStr
		}
		if !strings.Contains(template, ".") {
			name += ext
		}
		// 与源文件同名同位置会覆盖源文件，提前拦住
		if strings.EqualFold(filepath.Join(absOut, name), absInput) {
			return nil, fmt.Errorf("分段文件名 %s 和源文件重名、又在同一位置，继续会覆盖源文件，已停止。\n请改命名模板或换输出位置。", name)
		}
		base := name
		for k := 2; used[strings.ToLower(name)]; k++ {
			e := filepath.Ext(base)
			name = strings.TrimSuffix(base, e) + "_" + strconv.Itoa(k) + e
		}
		used[strings.ToLower(name)] = true
		names[i] = name
	}

	// 去重后的最终路径再查一遍撞源文件（A3）：固定模板去重加的 _2 也可能
	// 正好撞上源文件名，大小写不同在 Windows 下同样会覆盖，必须在写入前拦住。
	if srcInfo, serr := os.Stat(absInput); serr == nil {
		for _, name := range names {
			target := filepath.Join(absOut, name)
			if strings.EqualFold(target, absInput) {
				return nil, fmt.Errorf("分段文件名 %s 和源文件重名、又在同一位置，继续会覆盖源文件，已停止。\n请改命名模板或换输出位置。", name)
			}
			if ti, terr := os.Stat(target); terr == nil && os.SameFile(srcInfo, ti) {
				return nil, fmt.Errorf("分段文件名 %s 和源文件是同一个文件，继续会覆盖源文件，已停止。\n请改命名模板或换输出位置。", name)
			}
		}
	}

	// 切点清单打进日志，生成前可核对每个切点
	opts.logf("切点清单（共 %d 段，含程序头）：", len(segs))
	for i, sg := range segs {
		desc := sg.label
		if sg.name != "" {
			desc += " " + sg.name
		}
		if sg.raw != "" {
			opts.logf("  第 %d 段 %s（%s，%d 行，起始第 %d 行，换刀行：%s）", i+1, names[i], desc, sg.lines, sg.startLine, sg.raw)
		} else {
			opts.logf("  第 %d 段 %s（%s，%d 行，起始第 %d 行）", i+1, names[i], desc, sg.lines, sg.startLine)
		}
	}

	// ---------- 准备输出文件夹 ----------
	if err := os.MkdirAll(outFolder, 0o755); err != nil {
		return nil, fmt.Errorf("建不了输出文件夹：%s\n原因：%v\n请确认输出位置存在、且你有写入权限。", outFolder, err)
	}

	// ---------- 第二遍：按区间原样复制到临时文件 ----------
	// 先把全部分段写成临时文件并核对复制字节流哈希，全部对了才清空旧文件、
	// 改名交付（A7/C3）：中途源文件被改或写入失败时，旧文件还在、半成品不交付。
	src, err := os.Open(opts.InputPath)
	if err != nil {
		return nil, fmt.Errorf("打不开源文件：%v\n（文件可能正被别的程序占用。）", err)
	}
	defer src.Close()
	if st, err := src.Stat(); err != nil || st.Size() != size {
		return nil, fmt.Errorf("源文件在分割过程中被改动了（大小变了），已停止，请重新分割。")
	}
	if h2, herr := fileHash(opts.InputPath); herr != nil || h2 != scanHash {
		return nil, fmt.Errorf("源文件在扫描后被改动了（内容变了），已停止，请重新分割。")
	}

	result := &Result{OutFolder: outFolder, ToolCount: len(bounds)}
	buf := make([]byte, 256*1024)
	copyHash := sha256.New()
	tmpNames := make([]string, len(segs))
	cleanupTmps := func() {
		for _, tn := range tmpNames {
			if tn != "" {
				os.Remove(tn)
			}
		}
	}
	for i, s := range segs {
		tmp, err := os.CreateTemp(outFolder, ".分割中-*.tmp")
		if err != nil {
			cleanupTmps()
			return result, fmt.Errorf("在输出文件夹里建不了文件：%s\n原因：%v\n请确认有写入权限、磁盘没满。", outFolder, err)
		}
		tmpNames[i] = tmp.Name()
		if _, err := src.Seek(s.start, io.SeekStart); err != nil {
			tmp.Close()
			cleanupTmps()
			return result, fmt.Errorf("读取源文件失败：%v", err)
		}
		written, copyErr := copyNProgress(io.MultiWriter(tmp, copyHash), src, s.end-s.start, buf, func(n int64) {
			// 段首尾相接，段起始位置即此前已复制的字节数
			doneWork = size + s.start + n
			report()
		})
		closeErr := tmp.Close()
		if copyErr != nil || closeErr != nil || written != s.end-s.start {
			cleanupTmps()
			e := copyErr
			if e == nil {
				e = closeErr
			}
			return result, fmt.Errorf("写分段文件 %s 时失败：%v\n没写完的临时文件已删除，旧文件没动，不会拿半成品糊弄。", names[i], e)
		}
		desc := s.label
		if s.name != "" {
			desc += " " + s.name
		}
		opts.logf("已生成 %s（%s，%d 行，%.2f KB）", names[i], desc, s.lines, float64(s.end-s.start)/1024)
	}
	// 复制的字节流必须与扫描时同一份输入（A7）：对不上说明复制中源文件被改，
	// 分段新旧混杂，整批不交付。
	if hex.EncodeToString(copyHash.Sum(nil)) != scanHash {
		cleanupTmps()
		return result, fmt.Errorf("源文件在复制过程中被改动了（内容变了），分段可能新旧混杂，已停止且没有交付，请重新分割。")
	}
	doneWork = size * 2
	report()

	// 新分段全部准备好之后才清空旧文件（C3），且不删刚写好的临时文件和源文件
	if opts.ClearFolder {
		entries, err := os.ReadDir(outFolder)
		if err != nil {
			cleanupTmps()
			return result, fmt.Errorf("读不了输出文件夹：%s\n原因：%v", outFolder, err)
		}
		keep := map[string]bool{}
		for _, tn := range tmpNames {
			keep[filepath.Base(tn)] = true
		}
		removed := 0
		for _, e := range entries {
			if e.IsDir() || keep[e.Name()] {
				continue // 只删文件，不删子文件夹和新分段临时文件
			}
			p := filepath.Join(outFolder, e.Name())
			if ap, _ := filepath.Abs(p); strings.EqualFold(ap, absInput) {
				continue
			}
			if err := os.Remove(p); err != nil {
				cleanupTmps()
				return result, fmt.Errorf("清空旧文件失败：%s\n原因：%v\n（文件可能正被别的程序占用，关掉它再试。）", p, err)
			}
			removed++
		}
		if removed > 0 {
			opts.logf("已按你的选择清空输出文件夹里的 %d 个旧文件（子文件夹没动）。", removed)
		}
	}
	for i, s := range segs {
		target := filepath.Join(outFolder, names[i])
		if _, err := os.Stat(target); err == nil {
			opts.logf("覆盖已有文件：%s", names[i])
		}
		if err := os.Rename(tmpNames[i], target); err != nil {
			cleanupTmps()
			return result, fmt.Errorf("把分段文件改名为 %s 时失败：%v\n（同名文件可能正被别的程序占用，关掉它再试。）", names[i], err)
		}
		tmpNames[i] = ""
		result.Files = append(result.Files, SegmentInfo{
			FileName: names[i], ToolLabel: s.label, ToolName: s.name, Start: s.start, End: s.end, Lines: s.lines,
		})
	}

	// ---------- 可选校验：拼回对比 ----------
	if opts.Verify {
		opts.logf("正在校验：把 %d 个分段按顺序拼起来，与原文件逐字节对比……", len(result.Files))
		ok, err := verifyConcat(opts.InputPath, outFolder, result.Files, func(read int64) {
			doneWork = size*2 + read
			report()
		})
		if err != nil {
			return result, fmt.Errorf("分段文件已生成，但校验时读文件失败：%v", err)
		}
		if !ok {
			return result, fmt.Errorf("校验没通过：分段拼回去和原文件不一致！请不要用这批分段文件，把情况告诉我排查。")
		}
		result.Verified = true
		opts.logf("校验通过：分段按顺序拼回去，与原文件逐字节完全一致，没有丢、没有乱序。")
	}
	// 单刀上机安全包装（可选、默认关）：另存到输出文件夹旁的 {原名}_可上机/，
	// 不污染分段文件夹的拼回校验；原分段不动；同名不覆盖、加后缀。
	var wrapList []string
	if opts.WrapSafe {
		wrapDir := filepath.Join(opts.OutputDir, baseNameNoExt(opts.InputPath)+"_可上机")
		headerEnd := bounds[0].start
		// 按原顺序模拟各段入口偏置（前刀留给后刀的坐标系，M3）：
		// 分段文件按顺序拼回即原件，从分段文件读不碰可能已变化的源路径。
		entryOffsets := make([]string, len(segs))
		{
			var ms modalState
			for i := range segs {
				entryOffsets[i] = ms.offset
				if b, err := os.ReadFile(filepath.Join(outFolder, names[i])); err == nil {
					for _, line := range bytes.SplitAfter(b, []byte("\n")) {
						ms.apply(parseBlock(line))
					}
				}
			}
		}
		for i, sg := range segs {
			if sg.label == "程序头" {
				continue
			}
			ext := filepath.Ext(names[i])
			wrapName := strings.TrimSuffix(names[i], ext) + "_可上机" + ext
			if err := os.MkdirAll(wrapDir, 0o755); err != nil {
				opts.logf("包装版文件夹建不了（原分段不受影响）：%v", err)
				break
			}
			outPath := filepath.Join(wrapDir, wrapName)
			for k := 2; ; k++ {
				if _, err := os.Stat(outPath); os.IsNotExist(err) && !strings.EqualFold(outPath, absInput) {
					break
				}
				outPath = filepath.Join(wrapDir, strings.TrimSuffix(wrapName, ext)+"_"+strconv.Itoa(k)+ext)
			}
			// 包装从已校验的分段文件读，不再打开可能已变化的源路径（A7）：
			// 程序头在第一段文件开头，刀段在自己分段文件里（并入模式带偏移）。
			headerFile := filepath.Join(outFolder, names[0])
			bodyFile := filepath.Join(outFolder, names[i])
			generated, reason, err := writeWrappedSegmentFiles(headerFile, 0, headerEnd, bodyFile, sg.rawStart-sg.start, sg.end-sg.start, sg.label, sg.seq, names[i], outPath, entryOffsets[i])
			switch {
			case err != nil:
				opts.logf("包装版 %s 没生成（原分段不受影响）：%v", wrapName, err)
			case !generated:
				opts.logf("包装版 %s 没生成：%s", wrapName, reason)
				wrapList = append(wrapList, wrapName+"（没生成："+reason+"）")
			default:
				opts.logf("已生成包装版 %s（程序号 O9%03d 可能与机床已有程序重号，上机前核对并先空运行）", outPath, sg.seq%1000)
				wrapList = append(wrapList, outPath)
			}
		}
	}

	// 写切点清单文件（不动任何 NC 字节；哈希用扫描时已校验的那份，不重读源文件）
	if err := func() error {
		listPath := filepath.Join(opts.OutputDir, baseNameNoExt(opts.InputPath)+"_切点清单.txt")
		if ap, _ := filepath.Abs(listPath); strings.EqualFold(ap, absInput) {
			return fmt.Errorf("切点清单文件名和源文件重名，为保护源文件没写清单")
		}
		var b strings.Builder
		fmt.Fprintf(&b, "切点清单\n安全提示：分段不能直接单独上机，上机前核对程序头/坐标系/刀补/模态，先空运行确认。\n原文件：%s\n原文件 SHA-256：%s\n总行数：%d\n分段规则：%s\n切点数：%d\n分段数：%d（含程序头）\n\n",
			opts.InputPath, scanHash, totalLines, presetName(opts.Preset), len(bounds), len(segs))
		for i, sg := range segs {
			desc := sg.label
			if sg.name != "" {
				desc += " " + sg.name
			}
			fmt.Fprintf(&b, "第 %d 段 %s（%s，%d 行，起始第 %d 行", i+1, names[i], desc, sg.lines, sg.startLine)
			if sg.raw != "" {
				fmt.Fprintf(&b, "，换刀行：%s", sg.raw)
			}
			b.WriteString("）\n")
		}
		if len(wrapList) > 0 {
			b.WriteString("\n单刀可上机包装版：\n")
			for _, wn := range wrapList {
				b.WriteString("  " + wn + "\n")
			}
		}
		return os.WriteFile(filepath.Join(opts.OutputDir, baseNameNoExt(opts.InputPath)+"_切点清单.txt"), []byte(b.String()), 0o644)
	}(); err != nil {
		opts.logf("切点清单没写成（不影响分段文件）：%v", err)
	} else {
		opts.logf("切点清单已写到输出文件夹旁边：%s", filepath.Join(opts.OutputDir, baseNameNoExt(opts.InputPath)+"_切点清单.txt"))
	}
	doneWork = totalWork
	report()
	return result, nil
}

func presetName(p int) string {
	switch p {
	case PresetToolChange:
		return "T刀号+M06 换刀行（默认）"
	case PresetToolLine:
		return "以 T 刀号开头的行分段"
	case PresetM06Only:
		return "只认单独 M06/M6 行"
	case PresetKeyword:
		return "自定义关键词"
	case PresetRegex:
		return "自定义正则表达式"
	}
	return "未知规则"
}

var (
	reModalG  = regexp.MustCompile(`(^|[^A-Z])G(54|55|56|57|58|59|20|21|90|91|17|18|19|40|41|42|43|49|80|98|99)([^0-9]|$)`)
	reONumber = regexp.MustCompile(`^(N[0-9]+\s*)?O[0-9]+\s*$`) // 只认纯程序号行，含代码的行不剔除
	reG43     = regexp.MustCompile(`(^|[^A-Z])G43([^0-9]|$)`)
	reToolNum = regexp.MustCompile(`^T([0-9]+)$`)
)

// writeWrappedSegment 生成单刀可上机包装版（程序头和刀段在同一文件里）。
func writeWrappedSegment(srcPath string, headerStart, headerEnd, start, end int64, label string, seq int, segName, outPath string) (bool, string, error) {
	// 入口偏置从完整原件前缀模拟（前刀留给本刀的坐标系，M3）
	entry := ""
	if f, err := os.Open(srcPath); err == nil {
		var ms modalState
		r := bufio.NewReaderSize(io.NewSectionReader(f, 0, start), 256*1024)
		for {
			line, rerr := r.ReadBytes('\n')
			if len(line) > 0 {
				ms.apply(parseBlock(line))
			}
			if rerr != nil {
				break
			}
		}
		f.Close()
		entry = ms.offset
	}
	return writeWrappedSegmentFiles(srcPath, headerStart, headerEnd, srcPath, start, end, label, seq, segName, outPath, entry)
}

// writeWrappedSegmentFiles 同上，但程序头和刀段分别从两个文件读
// （分割时从已校验的分段文件读，绑定同一份输入，A7）。
// 安全原则：不猜模态——带上原程序头内容（去 %/O 号/BOM），程序头末态
// 坐标系/单位/G90 不全就不生成；段内多次换刀、换刀刀号对不上、错误/宏/缺失
// H 号、换刀同块运动、运动在换刀或 G43 之前，一律拒绝而不是猜（A2/A4/A5/A6）。
// 段内 % 行和纯 O 程序号行（含注释的 O 号行）剔除，全文件只有头尾两个 %；
// G43 缺失时补在换刀行之后；段首没换刀指令就补 T<刀号> M06；没刀号不生成。
// 插入行全 ASCII，避免 GBK 源文件乱码。只写新文件，不动原分段。
func writeWrappedSegmentFiles(headerPath string, headerStart, headerEnd int64, bodyPath string, start, end int64, label string, seq int, segName, outPath string, entryOffset string) (bool, string, error) {
	m := reToolNum.FindStringSubmatch(label)
	if m == nil {
		return false, "这一段没有明确刀号（" + label + "），为安全不生成包装版", nil
	}
	toolDigits := m[1]
	toolNum, _ := strconv.Atoi(toolDigits)

	readLines := func(path string, a, b int64) ([][]byte, error) {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		var lines [][]byte
		r := bufio.NewReaderSize(io.NewSectionReader(f, a, b-a), 256*1024)
		for {
			line, rerr := r.ReadBytes('\n')
			if len(line) > 0 {
				lines = append(lines, line)
			}
			if rerr == io.EOF {
				return lines, nil
			}
			if rerr != nil {
				return nil, rerr
			}
		}
	}
	// checkG43 校验一块里的 G43/H 对应关系，返回拒绝理由（空=通过）
	checkG43 := func(w blockWords) string {
		if !w.hasG("43") {
			return ""
		}
		if !w.hasH {
			return "段内 G43 没有 H 刀补号，无法确认刀长补偿挂的是哪把刀，不生成，请手工核对"
		}
		if w.hMacro {
			return "段内 G43 的 H 是宏变量，无法确认刀补号与刀号 T" + toolDigits + " 一致，不生成，请手工核对"
		}
		hn, err := strconv.Atoi(w.h)
		if err != nil {
			return "段内 G43 的 H 号看不懂（H" + w.h + "），无法确认刀补，不生成，请手工核对"
		}
		if hn != toolNum {
			return "段内已有 G43 H" + w.h + "，与刀号 T" + toolDigits + " 不一致，不生成，请手工核对刀补号"
		}
		return ""
	}

	headerLines, err := readLines(headerPath, headerStart, headerEnd)
	if err != nil {
		return false, "", err
	}
	// 程序头去 BOM/%/O 号，按执行顺序跟踪模态末态（A5）
	var keptHeader [][]byte
	var modal modalState
	headerTool, headerToolMacro, headerToolOptional := "", false, false
	for i, line := range headerLines {
		if i == 0 {
			line = bytes.TrimPrefix(line, []byte{0xEF, 0xBB, 0xBF})
		}
		if isPercentOrONumber(line) {
			continue
		}
		w := parseBlock(line)
		modal.apply(w)
		if w.tool != "" || w.toolMacro {
			headerTool, headerToolMacro, headerToolOptional = w.tool, w.toolMacro, w.optional
		}
		if w.m06 {
			return false, "原程序头里有换刀（M06），包装后会先换成别的刀再运动，刀号与刀补无法确认，不生成，请手工核对分段规则", nil
		}
		if call := findSubCall(line); call != "" {
			return false, "原程序头里有 " + call + "（子程序调用/程序跳转），包装版里没有它调用的子程序，不生成包装版，请先展开子程序", nil
		}
		if reason := checkG43(w); reason != "" {
			return false, "原程序头里" + reason, nil
		}
		if len(findProgramEnd(line)) > 0 {
			return false, "原程序头里有程序结束代码（M30/M02/M99），包装后会在刀段前结束，不生成，请手工核对程序头", nil
		}
		keptHeader = append(keptHeader, line)
	}
	if modal.offset == "" || strings.Contains(modal.offset, ".") || modal.unit == "" || modal.dist != "G90" {
		return false, "原程序头模态不全（需要坐标系 G54-G59、单位 G20/G21、绝对坐标 G90 三样都有且程序头末尾仍有效），不猜、不生成，请手工补程序头", nil
	}
	bodyLines, err := readLines(bodyPath, start, end)
	if err != nil {
		return false, "", err
	}
	if seq > 999 {
		return false, "段号超过 999，包装程序号 O9xxx 会与前面重号，不生成，请分批处理", nil
	}
	// M3：本刀实际继承的偏置与复制的程序头不一致、且本刀首次运动前
	// 没自己重设偏置时，包装会用错坐标系，只拒绝这一份并点明差异。
	if entryOffset != "" && entryOffset != modal.offset {
		selfSet := false
		for _, line := range bodyLines {
			w := parseBlock(line)
			var ms modalState
			ms.apply(w)
			if ms.offset != "" {
				selfSet = true
				break
			}
			if w.motion() {
				break
			}
		}
		if !selfSet {
			return false, "这一刀在原程序里继承的是坐标系 " + entryOffset + "（前刀留下的），包装复制的程序头是 " + modal.offset + "，本刀又没自己重设坐标系，包装后会用错工位，不生成这一份，请在该刀运动前手工重设坐标系后重新分割", nil
		}
	}
	// 预扫：段内有没有换刀、有没有 G43、M99/M98/GOTO
	hasToolChange, bodyHasG43 := false, false
	for _, line := range bodyLines {
		w := parseBlock(line)
		if w.m06 {
			hasToolChange = true
		}
		if w.hasG("43") {
			bodyHasG43 = true
		}
		for _, p := range findProgramEnd(line) {
			if n, err := strconv.Atoi(string(line[p.pos+1 : p.pos+p.len])); err == nil && n == 99 { // M99/M099
				return false, "段内有 M99（子程序返回），改成 M01 会让子程序体顺延执行，不生成包装版", nil
			}
		}
		if call := findSubCall(line); call != "" {
			return false, "段内有 " + call + "（子程序调用/程序跳转），包装版里没有它调用的子程序，不生成包装版，请先展开子程序", nil
		}
	}
	// 顺序检查：换刀次数/刀号（含分行 T）、同块运动、G43 对应、
	// 首次定位前刀长补偿是否仍有效（A2/A4/A6/B6/M2/S2/S3/S4）
	changes := 0
	seenChange := false
	compEffective := false    // 当前刀长补偿是否挂着本把刀
	compVerified := false     // 首个定位已确认补偿有效（之后退刀 G49 不再拦）
	pendingTool := headerTool // 分行选刀：M06 前最近的 T 字（含程序头里的预选）
	pendingMacro := headerToolMacro
	pendingOptional := headerToolOptional
	distState := modal.dist // 正文距离方式跟踪（选跳恢复 G90 不算数，S3）
	optionalRestore := false
	if !hasToolChange && !bodyHasG43 {
		compEffective = true // 包装会在段首补换刀+G43
	}
	for _, line := range bodyLines {
		w := parseBlock(line)
		if w.tool != "" || w.toolMacro {
			pendingTool, pendingMacro, pendingOptional = w.tool, w.toolMacro, w.optional
		}
		if w.hasG("91") && !w.optional {
			distState = "G91"
		}
		if w.hasG("90") {
			if w.optional {
				if distState == "G91" {
					optionalRestore = true
				}
			} else {
				distState = "G90"
				optionalRestore = false
			}
		}
		if w.m06 {
			if w.optional {
				return false, "换刀行是选跳块（行首 /），机床选跳开启时会跳过换刀，后续运动用的刀无法确认，不生成包装版", nil
			}
			changes++
			if changes > 1 {
				return false, "段内有多次换刀，不是单刀段，第二次换刀后刀长补偿无法确认，不生成包装版，请换分段规则重新分割", nil
			}
			if pendingOptional {
				return false, "选刀行是选跳块（行首 /），机床选跳开启时会跳过选刀，实际刀号无法确认，不生成包装版", nil
			}
			if pendingMacro {
				return false, "换刀刀号是宏刀号，无法确认与段刀号 T" + toolDigits + " 一致，不生成包装版", nil
			}
			if pendingTool == "" {
				return false, "换刀行前没有选刀 T 字（预选留在上一段），独立包装时实际刀号无法确认，不生成包装版", nil
			}
			if pendingTool != "" && pendingTool != label {
				return false, "换刀刀号 " + pendingTool + " 与段刀号 " + label + " 不一致，不生成包装版，请核对分段", nil
			}
			if w.motion() {
				return false, "换刀行同块带运动指令，运动会在刀长补偿之前执行，不生成，请手工拆行核对", nil
			}
			seenChange = true
			compEffective = !bodyHasG43 // 无 G43 时包装在换刀行后自动补
		}
		if w.hasG("43") {
			if w.optional {
				return false, "G43 刀长补偿行是选跳块（行首 /），机床选跳开启时会跳过补偿，后续定位刀长无法确认，不生成包装版", nil
			}
			if reason := checkG43(w); reason != "" {
				return false, reason, nil
			}
			if hasToolChange && !seenChange {
				return false, "段内 G43 在换刀之前，补偿挂的是上一把刀，换刀后运动的刀长无法确认，不生成，请手工核对顺序", nil
			}
			compEffective = true
		}
		if w.hasG("49") && !w.hasG("43") {
			compEffective = false // G49 取消刀长补偿（M2/S4）
		}
		if w.hasH && !w.hasG("43") && compEffective && !compVerified {
			// 独立 H 字改号：补偿挂的已不是本把刀（S4）
			if w.hMacro {
				return false, "段内独立 H 是宏变量，刀长补偿无法确认，不生成，请手工核对", nil
			}
			if hn, err := strconv.Atoi(w.h); err != nil || hn != toolNum {
				return false, "段内 G43 之后又单独写了 H" + w.h + "，与刀号 T" + toolDigits + " 不一致，刀长补偿无法确认，不生成，请手工核对", nil
			}
		}
		if w.motion() {
			if hasToolChange && !seenChange {
				return false, "段内运动在换刀之前，用的还是上一把刀，不生成包装版，请核对分段", nil
			}
			// 回零 G28 / 机床坐标 G53 不依赖刀长和工件偏置，不能提前结束核对（M2）
			workpiece := !w.hasG("28") && !w.hasG("53")
			if workpiece && optionalRestore && distState == "G91" {
				return false, "段内恢复 G90 的行是选跳块（行首 /），机床选跳开启时定位仍按 G91 增量执行，无法确认，不生成包装版", nil
			}
			if workpiece && !compVerified {
				if !compEffective {
					return false, "段内运动在 G43 刀长补偿生效之前（没挂，或挂上后被 G49 取消/改号），不生成，请手工核对顺序", nil
				}
				// 核对延续到首次需要刀长的工件 Z 定位或钻孔循环（M2/S4）
				if w.zAxis || w.hasG("73") || w.hasG("74") || w.hasG("76") ||
					w.hasG("81") || w.hasG("82") || w.hasG("83") || w.hasG("84") ||
					w.hasG("85") || w.hasG("86") || w.hasG("87") || w.hasG("88") || w.hasG("89") {
					compVerified = true
				}
			}
		}
	}
	eol := "\r\n"
	for _, line := range bodyLines {
		if bytes.HasSuffix(line, []byte("\n")) {
			if !bytes.HasSuffix(line, []byte("\r\n")) {
				eol = "\n"
			}
			break
		}
	}

	tmp, err := os.CreateTemp(filepath.Dir(outPath), ".包装中-*.tmp")
	if err != nil {
		return false, "", err
	}
	tmpName := tmp.Name()
	fail := func(err error) (bool, string, error) { tmp.Close(); os.Remove(tmpName); return false, "", err }
	w := bufio.NewWriterSize(tmp, 256*1024)
	writeLine := func(s string) error {
		_, err := w.WriteString(s + eol)
		return err
	}
	writeRaw := func(line []byte) error {
		if _, err := w.Write(line); err != nil {
			return err
		}
		if !bytes.HasSuffix(line, []byte("\n")) {
			return writeLine("")
		}
		return nil
	}
	for _, h := range []string{
		"%",
		fmt.Sprintf("O9%03d", seq%1000),
		fmt.Sprintf("(WRAPPED SINGLE TOOL - %s)", segName),
		"(CHECK: PROG NO / WORK OFFSET / TOOL LENGTH / MODAL - DRY RUN FIRST)",
	} {
		if err := writeLine(h); err != nil {
			return fail(err)
		}
	}
	for _, line := range keptHeader {
		if err := writeRaw(line); err != nil {
			return fail(err)
		}
	}
	if !hasToolChange {
		if err := writeLine("T" + toolDigits + " M06"); err != nil {
			return fail(err)
		}
		if !bodyHasG43 {
			if err := writeLine("G43 H" + toolDigits + " (CHECK TOOL LENGTH OFFSET)"); err != nil {
				return fail(err)
			}
		}
	}
	g43Inserted := bodyHasG43 || !hasToolChange
	for _, line := range bodyLines {
		if isPercentOrONumber(line) {
			continue // 段内 % / O 号剔除，全文件只有头尾两个 %
		}
		out := line
		if pos := findProgramEnd(line); len(pos) > 0 {
			out = append([]byte{}, line...)
			for ord := len(pos) - 1; ord >= 0; ord-- {
				p := pos[ord]
				repl := "M01"
				if out[p.pos] == 'm' {
					repl = "m01"
				}
				out = append(out[:p.pos], append([]byte(repl), out[p.pos+p.len:]...)...)
			}
		}
		if err := writeRaw(out); err != nil {
			return fail(err)
		}
		if !g43Inserted && parseBlock(line).m06 {
			// G43 补在换刀行之后，刀长补偿挂本把刀
			if err := writeLine("G43 H" + toolDigits + " (CHECK TOOL LENGTH OFFSET)"); err != nil {
				return fail(err)
			}
			g43Inserted = true
		}
	}
	for _, f := range []string{"G80", "M09", "G40 G49", "M05", "G91 G28 Z0", "G90", "M30", "%"} {
		if err := writeLine(f); err != nil {
			return fail(err)
		}
	}
	if err := w.Flush(); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return false, "", err
	}
	if err := os.Rename(tmpName, outPath); err != nil {
		os.Remove(tmpName)
		return false, "", err
	}
	return true, "", nil
}

// displayLine 把一行原文转成可读文本（切点清单用，GBK 自动解码，截断长行）。
func displayLine(line []byte) string {
	t := strings.TrimSpace(decodeText(line))
	if r := []rune(t); len(r) > 120 {
		t = string(r[:120]) + "…"
	}
	return t
}

// scan 第一遍扫描：返回分段点列表、总行数和实际扫到的字节流 SHA-256。
// 流式逐行读，内存只占一行（超长行整行识别，不截断，C2）；
// 字节流哈希与扫描前哈希比对，能发现扫描中改了又恢复的情形（C1）。
func scan(path string, m *matcher, onRead func(int64)) ([]boundary, int, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, "", fmt.Errorf("打不开源文件：%v\n（文件可能正被别的程序占用。）", err)
	}
	defer f.Close()
	streamHash := sha256.New()

	r := bufio.NewReaderSize(f, 256*1024)
	var bounds []boundary
	var offset int64 // 当前行起始位置
	lineNo := 0

	// 纯 T 行待定：下一行是 M06 时，纯 T 行归新段；否则归当前段。
	pendingStart := int64(-1)
	pendingLine := 0
	pendingLabel := ""

	// 刀具注释块待定：换刀行前连续的注释行里只要有一行是刀具说明
	// （如 (中刀 TOOL - 20 ...)），整块注释归新段，刀名进文件名；
	// 后面跟的不是换刀行，就还是归当前段，什么都不挪。
	commentStart := int64(-1)
	commentLine := 0
	commentName := ""
	commentHasTool := false
	resetComment := func() {
		commentStart = -1
		commentName = ""
		commentHasTool = false
	}

	var lineBuf []byte
	var lineLen int64

	flushLine := func() {
		lineNo++
		isSplit, label, isPure, pureLabel := m.classify(lineBuf)
		// 刀具注释块跟踪（仅预设规则且开启时）
		isComment := false
		if m.toolComment && m.preset <= PresetM06Only && !isSplit && !isPure {
			var isToolC bool
			var cName string
			isComment, isToolC, cName = toolCommentInfo(lineBuf)
			if isComment {
				if commentStart < 0 {
					commentStart = offset
					commentLine = lineNo
				}
				if isToolC {
					commentHasTool = true
					if cName != "" {
						commentName = cName
					}
				}
			}
		}
		if (m.preset == PresetToolChange || m.preset == PresetM06Only) && isPure {
			if pendingStart < 0 {
				pendingStart = offset
				pendingLine = lineNo
			}
			pendingLabel = pureLabel // 连续多个纯T行，以最后一个刀号为准
			// 纯 T 行不打断前面的刀具注释块（注释+T行+M06 都归新段）
		} else if isSplit {
			start, startLine := offset, lineNo
			name := ""
			if commentHasTool && commentStart >= 0 && commentStart < start {
				start, startLine = commentStart, commentLine
				name = commentName
			}
			if (m.preset == PresetToolChange || m.preset == PresetM06Only) && pendingStart >= 0 {
				if pendingStart < start {
					start, startLine = pendingStart, pendingLine
				}
				if label == "换刀" && pendingLabel != "" {
					label = pendingLabel
				}
			}
			bounds = append(bounds, boundary{start: start, label: label, name: name, line: startLine, raw: displayLine(lineBuf)})
			pendingStart = -1
			pendingLabel = ""
			resetComment()
		} else if !isComment {
			pendingStart = -1
			pendingLabel = ""
			resetComment()
		}
		offset += lineLen
		lineBuf = lineBuf[:0]
		lineLen = 0
		if onRead != nil && lineNo%2000 == 0 {
			onRead(offset)
		}
	}

	for {
		frag, err := r.ReadSlice('\n')
		if len(frag) > 0 {
			lineLen += int64(len(frag))
			streamHash.Write(frag)
			lineBuf = append(lineBuf, frag...) // 整行识别，不截断（C2）
		}
		switch err {
		case nil: // 读到完整一行（含 \n）
			flushLine()
		case bufio.ErrBufferFull: // 一行太长，继续读同一行
			continue
		case io.EOF:
			if lineLen > 0 { // 最后一行没有换行符，也算一行、原样保留
				flushLine()
			}
			if onRead != nil {
				onRead(offset)
			}
			return bounds, lineNo, hex.EncodeToString(streamHash.Sum(nil)), nil
		default:
			return nil, 0, "", fmt.Errorf("读取源文件时出错：%v", err)
		}
	}
}

func copyNProgress(dst io.Writer, src io.Reader, n int64, buf []byte, onWritten func(int64)) (int64, error) {
	var written int64
	for written < n {
		want := int64(len(buf))
		if remain := n - written; remain < want {
			want = remain
		}
		nr, rerr := src.Read(buf[:want])
		if nr > 0 {
			nw, werr := dst.Write(buf[:nr])
			written += int64(nw)
			if onWritten != nil {
				onWritten(written)
			}
			if werr != nil {
				return written, werr
			}
			if nw != nr {
				return written, io.ErrShortWrite
			}
		}
		if rerr != nil {
			if rerr == io.EOF && written == n {
				return written, nil
			}
			return written, rerr
		}
	}
	return written, nil
}

// verifyConcat 对比原文件哈希 与 分段依次拼接的哈希。
func verifyConcat(inputPath, outFolder string, files []SegmentInfo, onRead func(int64)) (bool, error) {
	var read int64
	hashFile := func(path string, h io.Writer) error {
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		buf := make([]byte, 256*1024)
		for {
			n, err := f.Read(buf)
			if n > 0 {
				h.Write(buf[:n])
				read += int64(n)
				if onRead != nil {
					onRead(read)
				}
			}
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
		}
	}
	h1 := sha256.New()
	if err := hashFile(inputPath, h1); err != nil {
		return false, err
	}
	h2 := sha256.New()
	for _, fi := range files {
		if err := hashFile(filepath.Join(outFolder, fi.FileName), h2); err != nil {
			return false, err
		}
	}
	return bytes.Equal(h1.Sum(nil), h2.Sum(nil)), nil
}
