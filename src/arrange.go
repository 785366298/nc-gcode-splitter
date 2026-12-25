package main

// 分段排序/合并核心：把 NC 文件按刀具拆成条目，条目可任意排序、左右分配，
// 保存时按条目顺序把原文件的字节区间原样拼成新文件（不改内容、逐字节保真）。

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// SegmentItem 一个刀具分段条目：只记录来源文件和字节区间，不复制内容进内存。
type SegmentItem struct {
	SourcePath string
	SourceSize int64
	Label      string // T20 / 程序头 / 换刀
	Name       string // 刀名，如 中刀（没有则空）
	Start      int64
	End        int64
	Lines      int
}

// Display 条目在列表框里显示的文字。
func (s SegmentItem) Display() string {
	desc := s.Label
	if s.Name != "" {
		desc += " " + s.Name
	}
	return fmt.Sprintf("%s · %d行 · %s", desc, s.Lines, filepath.Base(s.SourcePath))
}

// ParseSegments 把一个 NC 文件按刀具拆成条目列表（规则与主窗口分割一致）。
func ParseSegments(path string, preset int, custom string, toolComment bool, headerMode int) ([]SegmentItem, error) {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("找不到文件：%s", path)
		}
		return nil, fmt.Errorf("打不开文件：%s\n原因：%v", path, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("你拖进来的是文件夹，不是 NC 文件：%s", path)
	}
	if info.Size() == 0 {
		return nil, fmt.Errorf("文件是空的（0 字节）：%s", path)
	}
	m, err := newMatcher(preset, custom, toolComment)
	if err != nil {
		return nil, err
	}
	bounds, totalLines, err := scan(path, m, nil)
	if err != nil {
		return nil, err
	}
	if len(bounds) == 0 {
		return nil, fmt.Errorf("文件 %s 里没有识别到换刀行，拆不出刀具分段。\n可以回主窗口换一种分段规则再拖进来。", filepath.Base(path))
	}
	size := info.Size()
	var items []SegmentItem
	first := bounds[0]
	if first.start > 0 && headerMode == HeaderSeparate {
		items = append(items, SegmentItem{
			SourcePath: path, SourceSize: size, Label: "程序头",
			Start: 0, End: first.start, Lines: first.line - 1,
		})
	}
	for i, b := range bounds {
		end := size
		endLine := totalLines
		if i+1 < len(bounds) {
			end = bounds[i+1].start
			endLine = bounds[i+1].line - 1
		}
		start, startLine := b.start, b.line
		if i == 0 && headerMode == HeaderMerge {
			start, startLine = 0, 1
		}
		items = append(items, SegmentItem{
			SourcePath: path, SourceSize: size, Label: b.label, Name: b.name,
			Start: start, End: end, Lines: endLine - startLine + 1,
		})
	}
	return items, nil
}

// MoveItem 把条目从一侧移到另一侧（或同侧换位置）。
// fromSide/toSide: 0=左 1=右；toIndex 是插入位置（0..len，len 表示放到最后）。
// 返回新的左右列表；参数不合法时原样返回。
func MoveItem(left, right []SegmentItem, fromSide, fromIndex, toSide, toIndex int) ([]SegmentItem, []SegmentItem) {
	sides := [2][]SegmentItem{left, right}
	if fromSide < 0 || fromSide > 1 || toSide < 0 || toSide > 1 {
		return left, right
	}
	src := sides[fromSide]
	if fromIndex < 0 || fromIndex >= len(src) {
		return left, right
	}
	item := src[fromIndex]
	src = append(append([]SegmentItem{}, src[:fromIndex]...), src[fromIndex+1:]...)
	sides[fromSide] = src
	dst := sides[toSide]
	if toIndex < 0 {
		toIndex = 0
	}
	if toIndex > len(dst) {
		toIndex = len(dst)
	}
	dst = append(dst, SegmentItem{})
	copy(dst[toIndex+1:], dst[toIndex:])
	dst[toIndex] = item
	sides[toSide] = dst
	return sides[0], sides[1]
}

// SortItemsByTool 按刀号升序排条目，程序头固定在最前。
func SortItemsByTool(items []SegmentItem) {
	num := func(label string) int {
		if label == "程序头" {
			return -1
		}
		if strings.HasPrefix(label, "T") {
			if n, err := strconv.Atoi(label[1:]); err == nil {
				return n
			}
		}
		return 999999
	}
	sort.SliceStable(items, func(i, j int) bool {
		if num(items[i].Label) != num(items[j].Label) {
			return num(items[i].Label) < num(items[j].Label)
		}
		if items[i].SourcePath != items[j].SourcePath {
			return items[i].SourcePath < items[j].SourcePath
		}
		return items[i].Start < items[j].Start
	})
}

type progEnd struct {
	pos int
	len int
}

// findProgramEnd 找一行里真正的程序结束代码位置（M30/M02/M2，注释里的不算）（注释里的不算，M300 这种不算）。
// 返回每个 M30 的 'M' 所在字节下标。
func findProgramEnd(line []byte) []progEnd {
	var pos []progEnd
	depth := 0
	for i := 0; i < len(line); i++ {
		c := line[i]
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
			return pos
		case 'M', 'm':
			if i == 0 || !isLetter(line[i-1]) {
				if i+2 < len(line) && ((line[i+1] == '3' && line[i+2] == '0') || (line[i+1] == '0' && line[i+2] == '2')) &&
					(i+3 >= len(line) || line[i+3] < '0' || line[i+3] > '9') {
					pos = append(pos, progEnd{i, 3})
					i += 2
					continue
				}
				if i+1 < len(line) && line[i+1] == '2' &&
					(i+2 >= len(line) || line[i+2] < '0' || line[i+2] > '9') {
					pos = append(pos, progEnd{i, 2})
					i++
				}
			}
		}
	}
	return pos
}

// isCodeLine 去掉注释后还有没有实际代码（纯注释/空行/% 不算代码）。
func isCodeLine(line []byte) bool {
	depth := 0
	for i := 0; i < len(line); i++ {
		c := line[i]
		if depth > 0 {
			if c == ')' {
				depth--
			}
			continue
		}
		switch {
		case c == '(':
			depth++
		case c == ';':
			return false
		case c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '%':
		default:
			return true
		}
	}
	return false
}

func isLetter(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

// forEachItemLine 按条目顺序逐行读来源字节区间（流式，内存只占一行）。
func forEachItemLine(items []SegmentItem, fn func(line []byte, globalLine int64) error) error {
	var globalLine int64
	var curFile *os.File
	var curPath string
	closeCur := func() {
		if curFile != nil {
			curFile.Close()
			curFile = nil
			curPath = ""
		}
	}
	defer closeCur()
	for _, it := range items {
		if it.SourcePath != curPath {
			closeCur()
			f, err := os.Open(it.SourcePath)
			if err != nil {
				return fmt.Errorf("打不开来源文件：%s\n原因：%v", it.SourcePath, err)
			}
			if st, err := f.Stat(); err != nil || st.Size() != it.SourceSize {
				f.Close()
				return fmt.Errorf("来源文件 %s 在拖进来之后被改动了（大小变了），已停止保存。\n请把条目删掉重新拖入该文件。", filepath.Base(it.SourcePath))
			}
			curFile, curPath = f, it.SourcePath
		}
		sr := io.NewSectionReader(curFile, it.Start, it.End-it.Start)
		r := bufio.NewReaderSize(sr, 256*1024)
		for {
			line, err := r.ReadBytes('\n')
			if len(line) > 0 {
				globalLine++
				if ferr := fn(line, globalLine); ferr != nil {
					return ferr
				}
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				return fmt.Errorf("读取来源文件失败：%v", err)
			}
		}
	}
	return nil
}

// WriteSegments 按条目顺序把字节区间拼成一个新文件，并处理 M30：
// 中间所有 M30 改成 M01，只保留结尾的 M30；结尾没有 M30 就补一行
// （有 % 结尾的补在 % 前面）。注释里的 (M30) 不动，其他内容逐字节原样。
// 拒绝覆盖任何条目的来源原文件；先写临时文件，写完校验再改名。
func WriteSegments(items []SegmentItem, outPath string) error {
	if len(items) == 0 {
		return fmt.Errorf("列表是空的，没有可保存的分段。")
	}
	absOut, err := filepath.Abs(outPath)
	if err != nil {
		return fmt.Errorf("输出路径不对：%s", outPath)
	}
	for _, it := range items {
		if absSrc, err := filepath.Abs(it.SourcePath); err == nil && absSrc == absOut {
			return fmt.Errorf("输出文件和原文件是同一个：%s\n为保护原文件已停止，请换个文件名或位置。", outPath)
		}
	}
	dir := filepath.Dir(absOut)
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return fmt.Errorf("输出文件夹不存在：%s", dir)
	}

	// 第一遍：找最后一个 M30 在哪一行、第几个，之后还有没有代码行
	var lastM30Line int64 = -1
	lastM30Ordinal := -1
	codeAfterLastM30 := false
	scanErr := forEachItemLine(items, func(line []byte, globalLine int64) error {
		if pos := findProgramEnd(line); len(pos) > 0 {
			lastM30Line = globalLine
			lastM30Ordinal = len(pos) - 1
			codeAfterLastM30 = false
			return nil
		}
		if isCodeLine(line) && lastM30Line >= 0 {
			codeAfterLastM30 = true
		}
		return nil
	})
	if scanErr != nil {
		return scanErr
	}
	needAppendM30 := lastM30Line < 0 || codeAfterLastM30

	tmp, err := os.CreateTemp(dir, ".保存中-*.tmp")
	if err != nil {
		return fmt.Errorf("在输出文件夹里建不了文件：%s\n原因：%v\n请确认有写入权限、磁盘没满。", dir, err)
	}
	tmpName := tmp.Name()
	fail := func(err error) error {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	w := bufio.NewWriterSize(tmp, 256*1024)
	var written int64
	write := func(b []byte) error {
		n, err := w.Write(b)
		written += int64(n)
		return err
	}
	eol := []byte("\r\n")
	endsWithNewline := true
	var heldPercent [][]byte // 结尾的 % 行先扣住，补 M30 时插到它前面
	flushHeld := func() error {
		for _, h := range heldPercent {
			if err := write(h); err != nil {
				return err
			}
		}
		heldPercent = nil
		return nil
	}
	writeErr := forEachItemLine(items, func(line []byte, globalLine int64) error {
		if bytes.HasSuffix(line, []byte("\r\n")) {
			eol = []byte("\r\n")
		} else if bytes.HasSuffix(line, []byte("\n")) {
			eol = []byte("\n")
		}
		endsWithNewline = bytes.HasSuffix(line, []byte("\n"))
		// 中间 M30 改 M01（同长度替换，其他字节不动）
		out := line
		if pos := findProgramEnd(line); len(pos) > 0 {
			out = append([]byte{}, line...)
			for ord := len(pos) - 1; ord >= 0; ord-- {
				p := pos[ord]
				isFinal := !needAppendM30 && globalLine == lastM30Line && ord == lastM30Ordinal
				repl := "M01"
				if isFinal {
					repl = "M30"
				}
				if out[p.pos] == 'm' {
					repl = strings.ToLower(repl)
				}
				out = append(out[:p.pos], append([]byte(repl), out[p.pos+p.len:]...)...)
			}
		}
		if strings.TrimSpace(string(line)) == "%" {
			heldPercent = append(heldPercent, out)
			return nil
		}
		if err := flushHeld(); err != nil {
			return err
		}
		return write(out)
	})
	if writeErr != nil {
		return fail(fmt.Errorf("写入时失败：%v\n没写完的临时文件已删除，原文件没动。", writeErr))
	}
	if needAppendM30 {
		if !endsWithNewline && written > 0 {
			if err := write(eol); err != nil {
				return fail(err)
			}
		}
		if err := write(append([]byte("M30"), eol...)); err != nil {
			return fail(err)
		}
	}
	if err := flushHeld(); err != nil {
		return fail(err)
	}
	if err := w.Flush(); err != nil {
		return fail(fmt.Errorf("写文件失败：%v", err))
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("写文件失败：%v", err)
	}
	if st, err := os.Stat(tmpName); err != nil || st.Size() != written {
		os.Remove(tmpName)
		return fmt.Errorf("保存校验没通过：写出的大小对不上，已删除半成品，原文件没动。")
	}
	if err := os.Rename(tmpName, absOut); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("把文件改名为 %s 时失败：%v\n（同名文件可能正被别的程序占用，关掉它再试。）", filepath.Base(absOut), err)
	}
	return nil
}

// DefaultSavePaths 「保存」的默认输出路径：
// 只有一侧有条目 → 原名_重排；两侧都有 → 原名_左 / 原名_右。
// 放在第一个来源文件所在文件夹；绝不与任何来源原文件重名（重名自动加 _新）。
func DefaultSavePaths(left, right []SegmentItem) (leftPath, rightPath string) {
	all := append(append([]SegmentItem{}, left...), right...)
	if len(all) == 0 {
		return "", ""
	}
	first := all[0].SourcePath
	dir := filepath.Dir(first)
	base := baseNameNoExt(first)
	ext := filepath.Ext(first)
	if ext == "" {
		ext = ".nc"
	}
	// 多个来源文件时叫「合并」，免得误会只来自一个文件
	multi := false
	for _, it := range all {
		if it.SourcePath != first {
			multi = true
			break
		}
	}
	if multi {
		base = "合并"
	}
	sources := map[string]bool{}
	for _, it := range all {
		if abs, err := filepath.Abs(it.SourcePath); err == nil {
			sources[strings.ToLower(abs)] = true
		}
	}
	avoid := func(p string) string {
		for {
			abs, _ := filepath.Abs(p)
			if !sources[strings.ToLower(abs)] {
				return p
			}
			e := filepath.Ext(p)
			p = strings.TrimSuffix(p, e) + "_新" + e
		}
	}
	switch {
	case len(left) > 0 && len(right) > 0:
		return avoid(filepath.Join(dir, base+"_左"+ext)), avoid(filepath.Join(dir, base+"_右"+ext))
	case len(left) > 0:
		return avoid(filepath.Join(dir, base+"_重排"+ext)), ""
	default:
		return "", avoid(filepath.Join(dir, base+"_重排"+ext))
	}
}

// SaveAsPaths 「另存为」：用户选定路径后算出实际输出路径。
// 只有一侧有条目 → 就用选定的文件名；两侧都有 → 在选定名后加 _左/_右。
func SaveAsPaths(chosen string, left, right []SegmentItem) (leftPath, rightPath string) {
	if len(left) > 0 && len(right) > 0 {
		ext := filepath.Ext(chosen)
		stem := strings.TrimSuffix(chosen, ext)
		stem = strings.TrimSuffix(strings.TrimSuffix(stem, "_左"), "_右")
		return stem + "_左" + ext, stem + "_右" + ext
	}
	if len(left) > 0 {
		return chosen, ""
	}
	return "", chosen
}

// MoveItems 把一组条目（下标可乱序、重复，内部去重排序）整体移到目标位置，
// 组内相对顺序保持不变。toIndex 是插入位置（按移除前的目标列表算，0..len）。
// 返回新左右列表和这组条目移动后的起始下标（-1 表示没移动）。
func MoveItems(left, right []SegmentItem, fromSide int, indexes []int, toSide, toIndex int) ([]SegmentItem, []SegmentItem, int) {
	sides := [2][]SegmentItem{left, right}
	if fromSide < 0 || fromSide > 1 || toSide < 0 || toSide > 1 || len(indexes) == 0 {
		return left, right, -1
	}
	seen := map[int]bool{}
	var idx []int
	for _, i := range indexes {
		if i >= 0 && i < len(sides[fromSide]) && !seen[i] {
			seen[i] = true
			idx = append(idx, i)
		}
	}
	if len(idx) == 0 {
		return left, right, -1
	}
	sortInts(idx)
	var group []SegmentItem
	var rest []SegmentItem
	for i, it := range sides[fromSide] {
		if seen[i] {
			group = append(group, it)
		} else {
			rest = append(rest, it)
		}
	}
	// 同侧移动时，插入位置要扣掉组内在插入点之前的条目数
	adj := toIndex
	if toSide == fromSide {
		before := 0
		for _, i := range idx {
			if i < toIndex {
				before++
			}
		}
		adj = toIndex - before
	}
	sides[fromSide] = rest
	dst := sides[toSide]
	if adj < 0 {
		adj = 0
	}
	if adj > len(dst) {
		adj = len(dst)
	}
	merged := make([]SegmentItem, 0, len(dst)+len(group))
	merged = append(merged, dst[:adj]...)
	merged = append(merged, group...)
	merged = append(merged, dst[adj:]...)
	sides[toSide] = merged
	return sides[0], sides[1], adj
}

func sortInts(a []int) {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && a[j] < a[j-1]; j-- {
			a[j], a[j-1] = a[j-1], a[j]
		}
	}
}
