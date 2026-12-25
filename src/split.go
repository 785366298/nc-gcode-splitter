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
	if n < 100 {
		return fmt.Sprintf("T%02d", n)
	}
	return "T" + digits
}

// extractTool 从一行（已去注释、已大写）里提取刀号标签，没有返回 ""。
var reMacroTool = regexp.MustCompile(`(^|[^A-Z])T#([0-9]+)`)

func extractTool(upper []byte) string {
	if m := reTool.FindSubmatch(upper); m != nil {
		return toolLabel(string(m[2]))
	}
	if m := reMacroTool.FindSubmatch(upper); m != nil {
		return "T#" + string(m[2]) // 宏刀号，如 T#100
	}
	return ""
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
	stripped := upperASCII(stripComments(line))
	trimmed := bytes.TrimSpace(stripped)

	switch m.preset {
	case PresetToolChange, PresetM06Only:
		if pm := rePureTool.FindSubmatch(trimmed); pm != nil {
			// 纯 T 行先不决定：下一行是 M06 时它属于新段（见扫描逻辑）
			return false, "", true, toolLabel(string(pm[2]))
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
	upper := strings.ToUpper(s)
	if upper == "CON" || upper == "PRN" || upper == "AUX" || upper == "NUL" ||
		(len(upper) == 4 && (strings.HasPrefix(upper, "COM") || strings.HasPrefix(upper, "LPT")) && upper[3] >= '1' && upper[3] <= '9') {
		s += "_"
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
	if opts.ClearFolder && filepath.Dir(absInput) == absOut {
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
	bounds, totalLines, err := scan(opts.InputPath, m, func(read int64) {
		doneWork = read
		report()
	})
	if err != nil {
		return nil, err
	}
	doneWork = size
	report()

	if len(bounds) == 0 {
		return nil, fmt.Errorf("没有识别到任何换刀行，所以没有生成分段文件（原文件没动）。\n" +
			"可能原因：这个程序的换刀写法和当前规则不一样。\n" +
			"可以换一种分段规则试试，或用「自定义关键词 / 正则」按你机床的换刀行写法来分。")
	}
	opts.logf("扫描完成：共 %d 行，识别到 %d 把刀。", totalLines, len(bounds))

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
		if filepath.Join(absOut, name) == absInput {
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
	if opts.ClearFolder {
		entries, err := os.ReadDir(outFolder)
		if err != nil {
			return nil, fmt.Errorf("读不了输出文件夹：%s\n原因：%v", outFolder, err)
		}
		removed := 0
		for _, e := range entries {
			if e.IsDir() {
				continue // 只删文件，不删子文件夹
			}
			p := filepath.Join(outFolder, e.Name())
			if ap, _ := filepath.Abs(p); ap == absInput {
				continue
			}
			if err := os.Remove(p); err != nil {
				return nil, fmt.Errorf("清空旧文件失败：%s\n原因：%v\n（文件可能正被别的程序占用，关掉它再试。）", p, err)
			}
			removed++
		}
		if removed > 0 {
			opts.logf("已按你的选择清空输出文件夹里的 %d 个旧文件（子文件夹没动）。", removed)
		}
	}

	// ---------- 第二遍：按区间原样复制 ----------
	src, err := os.Open(opts.InputPath)
	if err != nil {
		return nil, fmt.Errorf("打不开源文件：%v\n（文件可能正被别的程序占用。）", err)
	}
	defer src.Close()
	if st, err := src.Stat(); err != nil || st.Size() != size {
		return nil, fmt.Errorf("源文件在分割过程中被改动了（大小变了），已停止，请重新分割。")
	}

	result := &Result{OutFolder: outFolder, ToolCount: len(bounds)}
	buf := make([]byte, 256*1024)
	for i, s := range segs {
		target := filepath.Join(outFolder, names[i])
		if _, err := os.Stat(target); err == nil {
			opts.logf("覆盖已有文件：%s", names[i])
		}
		tmp, err := os.CreateTemp(outFolder, ".分割中-*.tmp")
		if err != nil {
			return result, fmt.Errorf("在输出文件夹里建不了文件：%s\n原因：%v\n请确认有写入权限、磁盘没满。", outFolder, err)
		}
		tmpName := tmp.Name()
		if _, err := src.Seek(s.start, io.SeekStart); err != nil {
			tmp.Close()
			os.Remove(tmpName)
			return result, fmt.Errorf("读取源文件失败：%v", err)
		}
		written, copyErr := copyNProgress(tmp, src, s.end-s.start, buf, func(n int64) {
			// 段首尾相接，段起始位置即此前已复制的字节数
			doneWork = size + s.start + n
			report()
		})
		closeErr := tmp.Close()
		if copyErr != nil || closeErr != nil || written != s.end-s.start {
			os.Remove(tmpName)
			e := copyErr
			if e == nil {
				e = closeErr
			}
			return result, fmt.Errorf("写分段文件 %s 时失败：%v\n已写好的 %d 个分段在输出文件夹里，这个没写完的已删除，不会拿半成品糊弄。", names[i], e, len(result.Files))
		}
		if err := os.Rename(tmpName, target); err != nil {
			os.Remove(tmpName)
			return result, fmt.Errorf("把分段文件改名为 %s 时失败：%v\n（同名文件可能正被别的程序占用，关掉它再试。）", names[i], err)
		}
		result.Files = append(result.Files, SegmentInfo{
			FileName: names[i], ToolLabel: s.label, ToolName: s.name, Start: s.start, End: s.end, Lines: s.lines,
		})
		desc := s.label
		if s.name != "" {
			desc += " " + s.name
		}
		opts.logf("已生成 %s（%s，%d 行，%.2f KB）", names[i], desc, s.lines, float64(s.end-s.start)/1024)
	}
	doneWork = size * 2
	report()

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
				if _, err := os.Stat(outPath); os.IsNotExist(err) {
					break
				}
				outPath = filepath.Join(wrapDir, strings.TrimSuffix(wrapName, ext)+"_"+strconv.Itoa(k)+ext)
			}
			generated, reason, err := writeWrappedSegment(opts.InputPath, 0, headerEnd, sg.rawStart, sg.end, sg.label, sg.seq, names[i], outPath)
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

	// 写切点清单文件（不动任何 NC 字节）
	if err := func() error {
		h := sha256.New()
		f, err := os.Open(opts.InputPath)
		if err != nil {
			return err
		}
		if _, err := io.Copy(h, f); err != nil {
			f.Close()
			return err
		}
		f.Close()
		var b strings.Builder
		fmt.Fprintf(&b, "切点清单\n安全提示：分段不能直接单独上机，上机前核对程序头/坐标系/刀补/模态，先空运行确认。\n原文件：%s\n原文件 SHA-256：%x\n总行数：%d\n分段规则：%s\n切点数：%d\n分段数：%d（含程序头）\n\n",
			opts.InputPath, h.Sum(nil), totalLines, presetName(opts.Preset), len(bounds), len(segs))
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
	reONumber = regexp.MustCompile(`^(N[0-9]+\s*)?O[0-9]+([^0-9]|$)`)
	reG43     = regexp.MustCompile(`(^|[^A-Z])G43([^0-9]|$)`)
	reToolNum = regexp.MustCompile(`^T([0-9]+)$`)
)

// writeWrappedSegment 生成单刀可上机包装版。安全原则：不猜模态——
// 带上原程序头内容（去 %/O 号/BOM），程序头提取不到模态就不生成；
// 段内 % 行和 O 程序号行剔除，全文件只有头尾两个 %；
// G43 补在换刀行之后（段内已有 G43 不重复补）；段首没换刀指令就补 T<刀号> M06；
// 没刀号不生成。插入行全 ASCII，避免 GBK 源文件乱码。只写新文件，不动原分段。
func writeWrappedSegment(srcPath string, headerStart, headerEnd, start, end int64, label string, seq int, segName, outPath string) (bool, string, error) {
	m := reToolNum.FindStringSubmatch(label)
	if m == nil {
		return false, "这一段没有明确刀号（" + label + "），为安全不生成包装版", nil
	}
	toolDigits := m[1]
	src, err := os.Open(srcPath)
	if err != nil {
		return false, "", err
	}
	defer src.Close()

	readLines := func(a, b int64) ([][]byte, error) {
		var lines [][]byte
		r := bufio.NewReaderSize(io.NewSectionReader(src, a, b-a), 256*1024)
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
	headerLines, err := readLines(headerStart, headerEnd)
	if err != nil {
		return false, "", err
	}
	// 程序头去 BOM/%/O 号，并检查有没有实际模态
	var keptHeader [][]byte
	hasModal := false
	for i, line := range headerLines {
		if i == 0 {
			line = bytes.TrimPrefix(line, []byte{0xEF, 0xBB, 0xBF})
		}
		trimmed := strings.TrimSpace(string(line))
		if trimmed == "%" || reONumber.MatchString(strings.ToUpper(trimmed)) {
			continue
		}
		if reModalG.Match(upperASCII(stripComments(line))) {
			hasModal = true
		}
		keptHeader = append(keptHeader, line)
	}
	if !hasModal {
		return false, "原程序头里提取不到坐标系等模态（G54/G55/G20/G21 等），不猜、不生成，请手工补程序头", nil
	}
	bodyLines, err := readLines(start, end)
	if err != nil {
		return false, "", err
	}
	hasG43, hasToolChange := false, false
	for _, line := range bodyLines {
		upper := upperASCII(stripComments(line))
		if reG43.Match(upper) {
			hasG43 = true
		}
		if reM06.Match(upper) {
			hasToolChange = true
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
		if !hasG43 {
			if err := writeLine("G43 H" + toolDigits + " (CHECK TOOL LENGTH OFFSET)"); err != nil {
				return fail(err)
			}
		}
	}
	for _, line := range bodyLines {
		for _, p := range findProgramEnd(line) {
			if strings.EqualFold(string(line[p.pos:p.pos+p.len]), "M99") {
				tmp.Close()
				os.Remove(tmpName)
				return false, "段内有 M99（子程序返回），改成 M01 会让子程序体顺延执行，不生成包装版", nil
			}
		}
	}
	g43Inserted := hasG43 || !hasToolChange
	for _, line := range bodyLines {
		trimmed := strings.TrimSpace(string(line))
		if trimmed == "%" || reONumber.MatchString(strings.ToUpper(trimmed)) {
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
		if !g43Inserted && reM06.Match(upperASCII(stripComments(line))) {
			// G43 补在换刀行之后，刀长补偿挂本把刀
			if err := writeLine("G43 H" + toolDigits + " (CHECK TOOL LENGTH OFFSET)"); err != nil {
				return fail(err)
			}
			g43Inserted = true
		}
	}
	for _, f := range []string{"G40 G49", "M05", "G91 G28 Z0", "G90", "M30", "%"} {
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

// scan 第一遍扫描：返回分段点列表和总行数。流式逐行读，内存只占一行。
func scan(path string, m *matcher, onRead func(int64)) ([]boundary, int, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, fmt.Errorf("打不开源文件：%v\n（文件可能正被别的程序占用。）", err)
	}
	defer f.Close()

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

	const detectCap = 64 * 1024 // 超过这个长度的行不可能是换刀行，不再攒内容识别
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
			if len(lineBuf) < detectCap {
				room := detectCap - len(lineBuf)
				if len(frag) <= room {
					lineBuf = append(lineBuf, frag...)
				} else {
					lineBuf = append(lineBuf, frag[:room]...)
				}
			}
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
			return bounds, lineNo, nil
		default:
			return nil, 0, fmt.Errorf("读取源文件时出错：%v", err)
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
