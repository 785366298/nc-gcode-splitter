package main

// 分段排序/合并核心：把 NC 文件按刀具拆成条目，条目可任意排序、左右分配，
// 保存时程序头强制最前、其余按条目顺序拼接字节区间；除程序结束处理（中间 M30/M02 改 M01、
// 含 M99/M98/GOTO 拒绝保存、结尾统一 M30）和剔除中间 %/纯 O 程序号行外，其余内容逐字节原样。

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
	"sort"
	"strconv"
	"strings"
)

// SegmentItem 一个刀具分段条目：只记录来源文件和字节区间，不复制内容进内存。
type SegmentItem struct {
	SourcePath string
	SourceSize int64
	SourceHash string // 来源文件 SHA-256，保存时校验防同大小改动
	Label      string // T20 / 程序头 / 换刀
	Name       string // 刀名，如 中刀（没有则空）
	Start      int64
	End        int64
	Lines      int
	HasHeader  bool // 程序头并入模式下含程序头的首段（排序后不能落到运动之后，B5）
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
	if headerMode != HeaderSeparate && headerMode != HeaderMerge {
		return nil, fmt.Errorf("程序头处理方式不对：%d", headerMode)
	}
	m, err := newMatcher(preset, custom, toolComment)
	if err != nil {
		return nil, err
	}
	// 先算哈希再扫描、扫完复算比对：防扫描与哈希之间文件被改，
	// 旧切点配上新内容哈希，之后保存校验反而通过（H5 竞态）。
	hash, err := fileHash(path)
	if err != nil {
		return nil, err
	}
	bounds, totalLines, scannedHash, err := scan(path, m, nil)
	if err != nil {
		return nil, err
	}
	hashAfter, err := fileHash(path)
	if err != nil {
		return nil, err
	}
	// 实际扫到的字节流也要与哈希一致，防扫描中改了又恢复（C1）
	if hashAfter != hash || scannedHash != hash {
		return nil, fmt.Errorf("文件 %s 在读取过程中被改动了，已停止拆分。\n请等文件写完后重新拖入。", filepath.Base(path))
	}
	if len(bounds) == 0 {
		return nil, fmt.Errorf("文件 %s 里没有识别到换刀行，拆不出刀具分段。\n可以回主窗口换一种分段规则再拖进来。", filepath.Base(path))
	}
	size := info.Size()
	var items []SegmentItem
	first := bounds[0]
	if first.start > 0 && headerMode == HeaderSeparate {
		items = append(items, SegmentItem{
			SourcePath: path, SourceSize: size, SourceHash: hash, Label: "程序头",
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
			SourcePath: path, SourceSize: size, SourceHash: hash, Label: b.label, Name: b.name,
			Start: start, End: end, Lines: endLine - startLine + 1,
			HasHeader: i == 0 && headerMode == HeaderMerge && first.start > 0,
		})
	}
	return items, nil
}

func fileHash(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("打不开文件：%s\n原因：%v", path, err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("读取文件失败：%s\n原因：%v", path, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// MoveItem 把条目从一侧移到另一侧（或同侧换位置）。
// fromSide/toSide: 0=左 1=右；toIndex 是插入位置（0..len，len 表示放到最后）。
// 返回新的左右列表；参数不合法时原样返回。
func MoveItem(left, right []SegmentItem, fromSide, fromIndex, toSide, toIndex int) ([]SegmentItem, []SegmentItem) {
	// 与 MoveItems 统一语义：toIndex 按移除前的目标列表算
	l, r, _ := MoveItems(left, right, fromSide, []int{fromIndex}, toSide, toIndex)
	return l, r
}

// SortItemsByTool 按刀号升序排条目，所有程序头固定在最前（保持原相对顺序），
// 不能让第二个程序头的模态行落到运动之后（C4）。
func SortItemsByTool(items []SegmentItem) {
	num := func(label string) int {
		if label == "程序头" {
			return -1
		}
		if strings.HasPrefix(label, "T#") {
			if n, err := strconv.Atoi(label[2:]); err == nil {
				return n
			}
		}
		if strings.HasPrefix(label, "T") {
			if n, err := strconv.Atoi(label[1:]); err == nil {
				return n
			}
		}
		return 999999
	}
	// 先给每个条目定号，再稳定排序
	nums := make([]int, len(items))
	for i, it := range items {
		nums[i] = num(it.Label)
	}
	type tagged struct {
		it  SegmentItem
		num int
	}
	tags := make([]tagged, len(items))
	for i, it := range items {
		tags[i] = tagged{it, nums[i]}
	}
	sort.SliceStable(tags, func(i, j int) bool {
		if tags[i].num != tags[j].num {
			return tags[i].num < tags[j].num
		}
		a, b := tags[i].it, tags[j].it
		if a.Label == "程序头" && b.Label == "程序头" {
			return false // 程序头之间保持原相对顺序，不按来源/位置重排
		}
		if a.SourcePath != b.SourcePath {
			return a.SourcePath < b.SourcePath
		}
		return a.Start < b.Start
	})
	for i, tg := range tags {
		items[i] = tg.it
	}
}

type progEnd struct {
	pos int
	len int
}

// findProgramEnd 找一行里真正的程序结束代码位置（M30/M02/M2/M99，注释里的不算，M300 这种不算）。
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
				// 完整 M 字数值判定：M2/M02/M30/M99/M099 都是结束码，M990 不是
				j := i + 1
				for j < len(line) && line[j] >= '0' && line[j] <= '9' {
					j++
				}
				if j > i+1 {
					if n, err := strconv.Atoi(string(line[i+1 : j])); err == nil && (n == 2 || n == 30 || n == 99) {
						pos = append(pos, progEnd{i, j - i})
						i = j - 1
						continue
					}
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

// forEachItemLine 按条目顺序逐行读来源字节区间（流式）。
// 打开来源时校验大小和 SHA-256（同大小改动也能测出）；区间非法直接报错。
func forEachItemLine(items []SegmentItem, fn func(line []byte, globalLine int64, itemIndex int) error) error {
	var globalLine int64
	var curFile *os.File
	var curPath string
	verified := map[string]bool{}
	closeCur := func() {
		if curFile != nil {
			curFile.Close()
			curFile = nil
			curPath = ""
		}
	}
	defer closeCur()
	for idx, it := range items {
		if it.Start < 0 || it.End < it.Start || it.End > it.SourceSize {
			return fmt.Errorf("条目「%s」的区间不对（%d-%d），已停止保存，请重新拖入文件。", it.Label, it.Start, it.End)
		}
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
			if it.SourceHash != "" && !verified[it.SourcePath+"\x00"+it.SourceHash] {
				h := sha256.New()
				if _, err := io.Copy(h, f); err != nil {
					f.Close()
					return fmt.Errorf("读取来源文件失败：%v", err)
				}
				if hex.EncodeToString(h.Sum(nil)) != it.SourceHash {
					f.Close()
					return fmt.Errorf("来源文件 %s 在拖进来之后被改动了（内容变了），已停止保存。\n请把条目删掉重新拖入该文件。", filepath.Base(it.SourcePath))
				}
				verified[it.SourcePath+"\x00"+it.SourceHash] = true
			}
			curFile, curPath = f, it.SourcePath
		}
		sr := io.NewSectionReader(curFile, it.Start, it.End-it.Start)
		r := bufio.NewReaderSize(sr, 256*1024)
		for {
			line, err := r.ReadBytes('\n')
			if len(line) > 16*1024*1024 {
				return fmt.Errorf("来源文件 %s 有一行超过 16MB，不像正常 NC 程序，已停止保存。", filepath.Base(it.SourcePath))
			}
			if len(line) > 0 {
				globalLine++
				if ferr := fn(line, globalLine, idx); ferr != nil {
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

var reONumberPrefix = regexp.MustCompile(`^(N[0-9]+\s*)?O[0-9]+`)

// isPercentOrONumber 只认 % 行和纯 O 程序号行（O 号后只允许注释/空白）。
// O200 G00 X99 这种 O 号后带代码的行不算：整行原样保留，
// 不能剔除丢代码、也不能当首个 O 号提升到文件开头改顺序（H4）。
func isPercentOrONumber(line []byte) bool {
	// 来源开头的 BOM 不影响识别（B1）：BOM+% / BOM+O号 仍是 %/O 号行
	line = bytes.TrimPrefix(line, []byte{0xEF, 0xBB, 0xBF})
	trimmed := strings.TrimSpace(string(line))
	if trimmed == "%" {
		return true
	}
	loc := reONumberPrefix.FindIndex(upperASCII([]byte(trimmed)))
	if loc == nil {
		return false
	}
	rest := stripComments([]byte(trimmed[loc[1]:]))
	return len(bytes.TrimSpace(rest)) == 0
}

// findSubCall 找一行里的子程序调用 M98 / 跳转 GOTO（注释里的不算，M980 不算）。
// 返回找到的代码名，没找到返回空。重排后调用/跳转目标可能失效（M4）。
func findSubCall(line []byte) string {
	code := upperASCII(stripComments(line))
	for i := 0; i < len(code); i++ {
		if i > 0 && isLetter(code[i-1]) {
			continue // 前面是字母的是别的词（如宏变量名），不算独立代码
		}
		if code[i] == 'M' {
			// M98 / M098（固定三位 M 字）都是子程序调用，M980 不是（S5）
			j := i + 1
			for j < len(code) && code[j] >= '0' && code[j] <= '9' {
				j++
			}
			if j > i+1 {
				if n, err := strconv.Atoi(string(code[i+1 : j])); err == nil && n == 98 {
					return "M98"
				}
			}
		}
		if bytes.HasPrefix(code[i:], []byte("GOTO")) {
			return "GOTO"
		}
	}
	return ""
}

// verifySourcesUnchanged 复算每个来源文件的哈希与条目记录比对，
// 防保存写入期间源文件被同大小改动、写出的内容新旧混杂（H5）。
func verifySourcesUnchanged(items []SegmentItem) error {
	seen := map[string]bool{}
	for _, it := range items {
		if it.SourceHash == "" || seen[it.SourcePath+"\x00"+it.SourceHash] {
			continue
		}
		seen[it.SourcePath+"\x00"+it.SourceHash] = true
		h, err := fileHash(it.SourcePath)
		if err != nil {
			return err
		}
		if h != it.SourceHash {
			return fmt.Errorf("来源文件 %s 在保存过程中被改动了，已停止保存，没写完的临时文件已删除。\n请把条目删掉重新拖入该文件。", filepath.Base(it.SourcePath))
		}
	}
	return nil
}

// checkModalConflict 模态继承检查（A1/M1/S1/S6）。
// 先按各来源原顺序模拟，记录每个刀段入口实际继承的模态（坐标系含
// G54.1 P 号、单位、距离方式）；再按保存顺序模拟有效模态，刀段首个
// 依赖工件坐标的运动时，若它没在运动前自己重设某组模态、而当前有效值
// 与入口继承值不一致（升序/跨栏/异源头置顶带偏），拒绝保存。
// G53 机床坐标块不依赖工件偏置，跳过该块继续查下一个运动（S6）。
// 来源程序头不在保存列表里、而列表里又有别的程序头时，入口模态无法
// 确定，刀段又没自重设的同样拒绝（missingHeader）。
func checkModalConflict(items []SegmentItem) error {
	key := func(it SegmentItem) string { return it.SourcePath + "\x00" + it.SourceHash }
	// 第一遍：按来源原顺序（Start 升序）算每个条目的入口模态
	type entryInfo struct {
		modal   modalState
		unknown bool // 来源程序头不在列表里，入口模态无从确定
	}
	entries := make([]entryInfo, len(items))
	bySource := map[string][]int{}
	for i, it := range items {
		bySource[key(it)] = append(bySource[key(it)], i)
	}
	// 先收集每条目的行块，避免反复读文件
	blocks := make([][]blockWords, len(items))
	err := forEachItemLine(items, func(line []byte, _ int64, itemIndex int) error {
		blocks[itemIndex] = append(blocks[itemIndex], parseBlock(line))
		return nil
	})
	if err != nil {
		return err
	}
	anyHeader := false
	for _, idxs := range bySource {
		sort.Slice(idxs, func(a, b int) bool { return items[idxs[a]].Start < items[idxs[b]].Start })
		// 入口模态从完整原件前缀模拟：移走设偏置的前刀后，后刀入口
		// 仍是真值，不会因前序条目不在列表里而算错（M1）。
		prefixModal := map[int64]modalState{}
		src := items[idxs[0]]
		if src.SourceHash != "" {
			if b, err := os.ReadFile(src.SourcePath); err == nil {
				h := sha256.Sum256(b)
				if hex.EncodeToString(h[:]) == src.SourceHash {
					var ms modalState
					off := int64(0)
					for _, line := range bytes.SplitAfter(b, []byte("\n")) {
						prefixModal[off] = ms
						ms.apply(parseBlock(line))
						off += int64(len(line))
					}
					prefixModal[off] = ms
				}
			}
		}
		var cur modalState
		seenHeader := false
		for _, idx := range idxs {
			it := items[idx]
			if it.Label == "程序头" || it.HasHeader {
				seenHeader = true
				anyHeader = true
			}
			if pm, ok := prefixModal[it.Start]; ok {
				entries[idx] = entryInfo{modal: pm}
			} else {
				entries[idx] = entryInfo{modal: cur, unknown: !seenHeader && !it.HasHeader}
			}
			for _, w := range blocks[idx] {
				cur.apply(w)
			}
		}
	}
	// 第二遍：按保存顺序模拟，刀段首个依赖运动时核对入口模态
	var cur modalState
	for idx, it := range items {
		var itemSet modalState
		checked := it.Label == "程序头" || it.HasHeader
		for _, w := range blocks[idx] {
			cur.apply(w)
			itemSet.apply(w)
			if checked || !w.motion() {
				continue
			}
			if w.hasG("53") {
				// G53 机床坐标运动只免工件偏置比较，距离方式/单位仍要核对（S6）
				entry := entries[idx]
				if !entry.unknown {
					for _, g := range []struct{ name, want, got, self string }{
						{"单位", entry.modal.unit, cur.unit, itemSet.unit},
						{"距离方式", entry.modal.dist, cur.dist, itemSet.dist},
					} {
						if g.want != "" && g.self == "" && g.got != "" && g.got != g.want {
							return fmt.Errorf("程序头模态冲突：%s 的刀段 %s 原本在%s %s 下加工，但按现在的顺序保存后它机床坐标运动前有效%s变成了 %s，有撞机风险，已停止保存。\n请恢复原顺序，或在该刀段运动前手工重设%s后重新拖入。", filepath.Base(it.SourcePath), it.Label, g.name, g.want, g.name, g.got, g.name)
						}
					}
				}
				continue
			}
			checked = true
			entry := entries[idx]
			if entry.unknown {
				// 只有别的程序头真的设了模态、而本段没自重设时才可能被带偏；
				// 全程没人设模态的旧程序保持原行为不误拦。
				biased := (cur.offset != "" && itemSet.offset == "") ||
					(cur.unit != "" && itemSet.unit == "") ||
					(cur.dist != "" && itemSet.dist == "")
				if anyHeader && biased {
					return fmt.Errorf("模态无法确定：%s 的刀段 %s 的原程序头不在保存列表里，它原本继承的坐标系/单位/距离方式无从确认，而保存文件里有别的程序头，首次运动可能用错模态，有撞机风险，已停止保存。\n请把它的原程序头一起放进同一栏，或在该刀段运动前手工重设模态后重新拖入。", filepath.Base(it.SourcePath), it.Label)
				}
				continue
			}
			for _, g := range []struct{ name, want, got, self string }{
				{"坐标系", entry.modal.offset, cur.offset, itemSet.offset},
				{"单位", entry.modal.unit, cur.unit, itemSet.unit},
				{"距离方式", entry.modal.dist, cur.dist, itemSet.dist},
			} {
				if g.want != "" && g.self == "" && g.got != "" && g.got != g.want {
					return fmt.Errorf("程序头模态冲突：%s 的刀段 %s 原本在%s %s 下加工，但按现在的顺序保存后它首次运动前有效%s变成了 %s，有撞机风险，已停止保存。\n请恢复原顺序，或在该刀段运动前手工重设%s后重新拖入。", filepath.Base(it.SourcePath), it.Label, g.name, g.want, g.name, g.got, g.name)
				}
			}
		}
	}
	return nil
}

// WriteSegments 按条目顺序拼接字节区间成新文件，并做程序结束处理：
// 程序头条目强制稳定移到最前面（模态行不能落到运动之后，C4）；
// 中间所有 M30/M02/M2 改 M01（含 M99/M98/GOTO 拒绝保存），结尾统一 M30（原文件有 % 的结尾补 %）；
// 段内 % 行和纯 O 程序号行剔除（机床读到中间 % 会提前结束；O 号带代码的行整行保留）；
// 段间缺换行自动补，中间 BOM 剔除；注释里的程序结束不动。
// 拒绝覆盖来源原文件（大小写不敏感+SameFile）；先写临时文件校验再改名。
func WriteSegments(items []SegmentItem, outPath string) error {
	if len(items) == 0 {
		return fmt.Errorf("列表是空的，没有可保存的分段。")
	}
	// 程序头强制最前（稳定，保持程序头之间和其余条目之间的原相对顺序），不改调用方的列表
	ordered := make([]SegmentItem, 0, len(items))
	for _, it := range items {
		if it.Label == "程序头" {
			ordered = append(ordered, it)
		}
	}
	for _, it := range items {
		if it.Label != "程序头" {
			ordered = append(ordered, it)
		}
	}
	items = ordered
	// B5：程序头并入第一段时，含头的首段若排在别的刀段之后，初始化会落在
	// 运动之后，明确拒绝保存（不自动拆头、不猜）。
	seenTool := false
	for _, it := range items {
		if it.Label == "程序头" {
			continue
		}
		if it.HasHeader && seenTool {
			return fmt.Errorf("有一段是「程序头并入第一段」的含头首段（%s %s），现在排在别的刀段后面，保存后程序头初始化会落在运动之后，有撞机风险，已停止保存。\n请把它移到最前面，或改用「程序头单独一段」重新拖入。", it.Label, filepath.Base(it.SourcePath))
		}
		seenTool = true
	}
	// A1：多来源合并时程序头全置顶可能让首刀用上另一来源的坐标系/单位/距离方式。
	// 按保存顺序模拟有效模态：刀段首次运动前若没自己重设、且与它来源程序头
	// 末态不一致，明确拒绝；同模态合并和刀段自带重设的不受影响。
	if err := checkModalConflict(items); err != nil {
		return err
	}
	absOut, err := filepath.Abs(outPath)
	if err != nil {
		return fmt.Errorf("输出路径不对：%s", outPath)
	}
	outInfo, outStatErr := os.Stat(absOut)
	for _, it := range items {
		absSrc, err := filepath.Abs(it.SourcePath)
		if err == nil && strings.EqualFold(absSrc, absOut) {
			return fmt.Errorf("输出文件和原文件是同一个：%s\n为保护原文件已停止，请换个文件名或位置。", outPath)
		}
		if outStatErr == nil {
			if srcInfo, err := os.Stat(it.SourcePath); err == nil && os.SameFile(srcInfo, outInfo) {
				return fmt.Errorf("输出文件和原文件是同一个：%s\n为保护原文件已停止，请换个文件名或位置。", outPath)
			}
		}
	}
	dir := filepath.Dir(absOut)
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return fmt.Errorf("输出文件夹不存在：%s", dir)
	}

	// 第一遍：找最后一个程序结束位置，之后/同行之后还有没有代码，有没有 %、有没有代码行
	var lastEndLine int64 = -1
	lastEndOrdinal := -1
	codeAfter := false
	sawPercent := false
	sawBOM := false
	sawCode := false
	sawM99 := false
	sawSubCall := ""
	firstONumber := ""
	detectedEol := []byte("\r\n")
	scanErr := forEachItemLine(items, func(line []byte, globalLine int64, _ int) error {
		if bytes.HasSuffix(line, []byte("\n")) && !bytes.HasSuffix(line, []byte("\r\n")) {
			detectedEol = []byte("\n")
		}
		if bytes.HasPrefix(line, []byte{0xEF, 0xBB, 0xBF}) {
			sawBOM = true
		}
		if strings.TrimSpace(string(bytes.TrimPrefix(line, []byte{0xEF, 0xBB, 0xBF}))) == "%" {
			sawPercent = true
		}
		if sawSubCall == "" {
			sawSubCall = findSubCall(line)
		}
		if isPercentOrONumber(line) {
			trimmed := strings.TrimSpace(string(bytes.TrimPrefix(line, []byte{0xEF, 0xBB, 0xBF})))
			if firstONumber == "" && trimmed != "%" {
				firstONumber = trimmed
			}
			return nil
		}
		if isCodeLine(line) {
			sawCode = true
		}
		for _, p := range findProgramEnd(line) {
			if n, err := strconv.Atoi(string(line[p.pos+1 : p.pos+p.len])); err == nil && n == 99 { // M99/M099
				sawM99 = true // 词边界判定，M990/M991 不误判
			}
		}
		if pos := findProgramEnd(line); len(pos) > 0 {
			lastEndLine = globalLine
			lastEndOrdinal = len(pos) - 1
			// 同行程序结束之后还有代码（如 M30 G00 X100）算代码在后
			last := pos[len(pos)-1]
			rest := stripComments(line[last.pos+last.len:])
			codeAfter = len(bytes.TrimSpace(rest)) > 0
			return nil
		}
		if isCodeLine(line) && lastEndLine >= 0 {
			codeAfter = true
		}
		return nil
	})
	if scanErr != nil {
		return scanErr
	}
	if sawM99 {
		return fmt.Errorf("选中的分段里有 M99（子程序返回）。M99 改成 M01 会让子程序体顺延执行，有撞机风险，已停止保存。\n请确认这是主程序，或把 M99 段单独处理后再保存。")
	}
	if sawSubCall != "" {
		return fmt.Errorf("选中的分段里有 %s（子程序调用/程序跳转）。分段重排、合并后调用和跳转的目标可能失效，有撞机风险，已停止保存。\n请先把子程序展开成普通代码，或单独处理这段后再保存。", sawSubCall)
	}
	if !sawCode {
		return fmt.Errorf("选中的分段里没有实际代码（只有 %% 或空行），没有保存。")
	}
	needAppendM30 := lastEndLine < 0 || codeAfter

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
	eol := detectedEol
	endsWithNewline := true
	prevItem := -1
	headerWritten := false
	writeHeader := func() error {
		if headerWritten {
			return nil
		}
		headerWritten = true
		if sawBOM {
			if err := write([]byte{0xEF, 0xBB, 0xBF}); err != nil {
				return err
			}
		}
		if sawPercent {
			if err := write(append([]byte("%"), eol...)); err != nil {
				return err
			}
		}
		if firstONumber != "" {
			if err := write(append([]byte(firstONumber), eol...)); err != nil {
				return err
			}
		}
		return nil
	}
	writeErr := forEachItemLine(items, func(line []byte, globalLine int64, itemIndex int) error {
		if isPercentOrONumber(line) {
			return nil // 中间 %/O 号剔除（开头已补回首个）
		}
		if err := writeHeader(); err != nil {
			return err
		}
		if bytes.HasSuffix(line, []byte("\r\n")) {
			eol = []byte("\r\n")
		} else if bytes.HasSuffix(line, []byte("\n")) {
			eol = []byte("\n")
		}
		// 段间补换行，防上一段末行无换行与本段首行粘连
		if itemIndex != prevItem {
			if prevItem >= 0 && !endsWithNewline && written > 0 {
				if err := write(eol); err != nil {
					return err
				}
				endsWithNewline = true
			}
			prevItem = itemIndex
		}
		// BOM 只在文件最开头保留一次（writeHeader 已写），行内的都剔除（B1）
		out := bytes.TrimPrefix(line, []byte{0xEF, 0xBB, 0xBF})
		if pos := findProgramEnd(out); len(pos) > 0 {
			buf := append([]byte{}, out...)
			for ord := len(pos) - 1; ord >= 0; ord-- {
				p := pos[ord]
				isFinal := !needAppendM30 && globalLine == lastEndLine && ord == lastEndOrdinal
				repl := "M01"
				if isFinal {
					repl = "M30"
				}
				if buf[p.pos] == 'm' {
					repl = strings.ToLower(repl)
				}
				buf = append(buf[:p.pos], append([]byte(repl), buf[p.pos+p.len:]...)...)
			}
			out = buf
		}
		endsWithNewline = bytes.HasSuffix(out, []byte("\n"))
		return write(out)
	})
	if writeErr != nil {
		return fail(fmt.Errorf("写入时失败：%v\n没写完的临时文件已删除，原文件没动。", writeErr))
	}
	if !endsWithNewline && written > 0 {
		if err := write(eol); err != nil {
			return fail(err)
		}
	}
	if needAppendM30 {
		if err := write(append([]byte("M30"), eol...)); err != nil {
			return fail(err)
		}
	}
	if sawPercent {
		if err := write(append([]byte("%"), eol...)); err != nil {
			return fail(err)
		}
	}
	if err := w.Flush(); err != nil {
		return fail(fmt.Errorf("写文件失败：%v", err))
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("写文件失败：%v", err)
	}
	// 写完再验一遍来源哈希：写入期间源文件被改就删临时文件、不交付新旧混杂的内容
	if err := verifySourcesUnchanged(items); err != nil {
		os.Remove(tmpName)
		return err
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
		if ext == "" {
			ext = ".nc"
		}
		stem := strings.TrimSuffix(chosen, filepath.Ext(chosen))
		stem = strings.TrimSuffix(strings.TrimSuffix(stem, "_左"), "_右")
		if filepath.Base(stem) == "" || filepath.Base(stem) == "." {
			stem = filepath.Join(filepath.Dir(stem), "新程序")
		}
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
