package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const sampleA = "%\nO1\n(中刀 TOOL - 20)\nT20 M06\nG00 X1\nT24 M06\nG00 X2\nM30\n"
const sampleB = "%\nO2\nT01 M06\nG00 X9\nM30\n"

func writeTemp(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestParseSegments(t *testing.T) {
	p := writeTemp(t, "a.nc", sampleA)
	items, err := ParseSegments(p, PresetToolChange, "", true, HeaderSeparate)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 {
		t.Fatalf("条目数=%d 期望3（程序头+T20+T24）", len(items))
	}
	if items[0].Label != "程序头" || items[1].Label != "T20" || items[1].Name != "中刀" || items[2].Label != "T24" {
		t.Fatalf("条目不对: %+v", items)
	}
	// 条目区间拼回 = 原文件
	var buf bytes.Buffer
	data, _ := os.ReadFile(p)
	for _, it := range items {
		buf.Write(data[it.Start:it.End])
	}
	if buf.String() != sampleA {
		t.Fatal("区间拼回与原文件不一致")
	}
}

func TestMoveAndWriteReordered(t *testing.T) {
	pa := writeTemp(t, "a.nc", sampleA)
	pb := writeTemp(t, "b.nc", sampleB)
	left, err := ParseSegments(pa, PresetToolChange, "", true, HeaderSeparate)
	if err != nil {
		t.Fatal(err)
	}
	right, err := ParseSegments(pb, PresetToolChange, "", true, HeaderSeparate)
	if err != nil {
		t.Fatal(err)
	}
	// 把左的 T24（下标2）移到右列表最前面；再把左的程序头移到左最后
	left, right = MoveItem(left, right, 0, 2, 1, 0)
	left, right = MoveItem(left, right, 0, 0, 0, len(left)-1)
	if len(left) != 2 || len(right) != 3 {
		t.Fatalf("移动后数量不对 left=%d right=%d", len(left), len(right))
	}
	out := filepath.Join(t.TempDir(), "out.nc")
	if err := WriteSegments(right, out); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(out)
	want := "%\nO2\nT24 M06\nG00 X2\nM01\nT01 M06\nG00 X9\nM30\n%\n" // 开头保留 %/首个O号，中间剔除，结尾 M30+%
	if string(got) != want {
		t.Fatalf("右列表保存内容不对:\n%q\n期望:\n%q", got, want)
	}
	// 左列表：T20段 + 程序头
	out2 := filepath.Join(t.TempDir(), "out2.nc")
	if err := WriteSegments(left, out2); err != nil {
		t.Fatal(err)
	}
	got2, _ := os.ReadFile(out2)
	want2 := "%\nO1\n(中刀 TOOL - 20)\nT20 M06\nG00 X1\nM30\n%\n" // 开头保留 %/O号，结尾补 M30+%
	if string(got2) != want2 {
		t.Fatalf("左列表保存内容不对:\n%q\n期望:\n%q", got2, want2)
	}
}

func TestWriteRefusesOverwriteSource(t *testing.T) {
	p := writeTemp(t, "a.nc", sampleA)
	items, _ := ParseSegments(p, PresetToolChange, "", true, HeaderSeparate)
	if err := WriteSegments(items, p); err == nil {
		t.Fatal("覆盖原文件应被拒绝")
	}
	data, _ := os.ReadFile(p)
	if string(data) != sampleA {
		t.Fatal("原文件被改动了")
	}
}

func TestDefaultAndSaveAsPaths(t *testing.T) {
	p := writeTemp(t, "零件.NC", sampleA)
	items, _ := ParseSegments(p, PresetToolChange, "", true, HeaderSeparate)
	dir := filepath.Dir(p)
	l, r := DefaultSavePaths(items, nil)
	if l != filepath.Join(dir, "零件_重排.NC") || r != "" {
		t.Fatalf("单侧默认路径不对: %q %q", l, r)
	}
	l, r = DefaultSavePaths(items[:1], items[1:])
	if l != filepath.Join(dir, "零件_左.NC") || r != filepath.Join(dir, "零件_右.NC") {
		t.Fatalf("双侧默认路径不对: %q %q", l, r)
	}
	l, r = SaveAsPaths(filepath.Join(dir, "新程序.nc"), items[:1], items[1:])
	if l != filepath.Join(dir, "新程序_左.nc") || r != filepath.Join(dir, "新程序_右.nc") {
		t.Fatalf("另存为双侧路径不对: %q %q", l, r)
	}
	l, r = SaveAsPaths(filepath.Join(dir, "新程序.nc"), items, nil)
	if l != filepath.Join(dir, "新程序.nc") || r != "" {
		t.Fatalf("另存为单侧路径不对: %q %q", l, r)
	}
}

func TestParseNoToolChange(t *testing.T) {
	p := writeTemp(t, "x.nc", "%\nG00 X0\nM30\n")
	if _, err := ParseSegments(p, PresetToolChange, "", true, HeaderSeparate); err == nil {
		t.Fatal("无换刀行应报错")
	}
}

func TestMoveItemsGroup(t *testing.T) {
	mk := func(label string) SegmentItem { return SegmentItem{Label: label} }
	left := []SegmentItem{mk("T01"), mk("T02"), mk("T03"), mk("T04"), mk("T05")}
	right := []SegmentItem{mk("T06")}
	// 把左的 T02、T04（下标1、3）整组移到右列表最前面
	l, r, start := MoveItems(left, right, 0, []int{3, 1, 1}, 1, 0)
	if start != 0 || len(l) != 3 || len(r) != 3 || r[0].Label != "T02" || r[1].Label != "T04" || r[2].Label != "T06" {
		t.Fatalf("跨栏组移动不对 l=%v r=%v start=%d", l, r, start)
	}
	// 同侧：把 T01、T02 移到最后（插入位置5）
	l2, _, start2 := MoveItems(left, nil, 0, []int{0, 1}, 0, 5)
	if start2 != 3 || l2[0].Label != "T03" || l2[3].Label != "T01" || l2[4].Label != "T02" {
		t.Fatalf("同侧组移动不对 l=%v start=%d", l2, start2)
	}
}

func TestWriteM30Handling(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"中间M30改M01结尾保留", "T01 M06\nG00\nM30\nT02 M06\nG01\nM30\n",
			"T01 M06\nG00\nM01\nT02 M06\nG01\nM30\n"},
		{"结尾没M30自动补", "T01 M06\nG00\nM05\n",
			"T01 M06\nG00\nM05\nM30\n"},
		{"M30后有百分号保留", "T01 M06\nM30\n%\n", "%\nT01 M06\nM30\n%\n"},
		{"没M30且百分号结尾补在百分号前", "T01 M06\nG00\n%\n", "%\nT01 M06\nG00\nM30\n%\n"},
		{"M30后还有代码则改M01并结尾补", "T01 M06\nM30\nG00 X1\n",
			"T01 M06\nM01\nG00 X1\nM30\n"},
		{"注释里的M30不动", "T01 M06\n(M30 注释)\nG00 ;M30\nM30\n",
			"T01 M06\n(M30 注释)\nG00 ;M30\nM30\n"},
		{"小写m30改m01", "T01 M06\nm30\nT02 M06\nm30\n",
			"T01 M06\nm01\nT02 M06\nm30\n"},
		{"末尾无换行补M30", "T01 M06\nG00",
			"T01 M06\nG00\nM30\n"},
		{"CRLF保留", "T01 M06\r\nM30\r\nT02 M06\r\nM30\r\n",
			"T01 M06\r\nM01\r\nT02 M06\r\nM30\r\n"},
	}
	for _, c := range cases {
		p := writeTemp(t, "m.nc", c.in)
		items, err := ParseSegments(p, PresetToolChange, "", true, HeaderSeparate)
		if err != nil {
			t.Fatalf("%s 解析失败: %v", c.name, err)
		}
		out := filepath.Join(t.TempDir(), "out.nc")
		if err := WriteSegments(items, out); err != nil {
			t.Fatalf("%s 保存失败: %v", c.name, err)
		}
		got, _ := os.ReadFile(out)
		if string(got) != c.want {
			t.Fatalf("%s:\n得到 %q\n期望 %q", c.name, got, c.want)
		}
	}
}

func TestSortHeaderFirst(t *testing.T) {
	items := []SegmentItem{
		{Label: "T20", SourcePath: "a.nc", Start: 100},
		{Label: "程序头", SourcePath: "a.nc", Start: 0},
		{Label: "T01", SourcePath: "a.nc", Start: 50},
	}
	SortItemsByTool(items)
	if items[0].Label != "程序头" || items[1].Label != "T01" || items[2].Label != "T20" {
		t.Fatalf("升序应程序头在最前: %v", []string{items[0].Label, items[1].Label, items[2].Label})
	}
}

func TestWriteM02AndCommentTail(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"结尾M02改M30", "T01 M06\nG00\nM02\n", "T01 M06\nG00\nM30\n"},
		{"结尾M2改M30", "T01 M06\nG00\nM2\n", "T01 M06\nG00\nM30\n"},
		{"中间M02改M01", "T01 M06\nM02\nT02 M06\nM30\n", "T01 M06\nM01\nT02 M06\nM30\n"},
		{"中间M2改M01", "T01 M06\nM2\nT02 M06\nM30\n", "T01 M06\nM01\nT02 M06\nM30\n"},
		{"M30后纯注释行不误判", "T01 M06\nM30\n(程序结束)\n;完\n", "T01 M06\nM30\n(程序结束)\n;完\n"},
		{"M30后注释加百分号", "T01 M06\nM30\n(END)\n%\n", "%\nT01 M06\nM30\n(END)\n%\n"},
	}
	for _, c := range cases {
		p := writeTemp(t, "m.nc", c.in)
		items, err := ParseSegments(p, PresetToolChange, "", true, HeaderSeparate)
		if err != nil {
			t.Fatalf("%s 解析失败: %v", c.name, err)
		}
		out := filepath.Join(t.TempDir(), "out.nc")
		if err := WriteSegments(items, out); err != nil {
			t.Fatalf("%s 保存失败: %v", c.name, err)
		}
		got, _ := os.ReadFile(out)
		if string(got) != c.want {
			t.Fatalf("%s:\n得到 %q\n期望 %q", c.name, got, c.want)
		}
	}
}

func TestWriteAuditFixes(t *testing.T) {
	cases := []struct{ name, in, want string }{

		{"M30同行尾随代码", "T01 M06\nM30 G00 X100\n", "T01 M06\nM01 G00 X100\nM30\n"},
		{"中间百分号O号剔除开头保留", "%\nO1\nT01 M06\nM30\n%\nO2\nT02 M06\nM30\n%\n",
			"%\nO1\nT01 M06\nM01\nT02 M06\nM30\n%\n"},
	}
	for _, c := range cases {
		p := writeTemp(t, "m.nc", c.in)
		items, err := ParseSegments(p, PresetToolChange, "", true, HeaderSeparate)
		if err != nil {
			t.Fatalf("%s 解析失败: %v", c.name, err)
		}
		out := filepath.Join(t.TempDir(), "out.nc")
		if err := WriteSegments(items, out); err != nil {
			t.Fatalf("%s 保存失败: %v", c.name, err)
		}
		got, _ := os.ReadFile(out)
		if string(got) != c.want {
			t.Fatalf("%s:\n得到 %q\n期望 %q", c.name, got, c.want)
		}
	}
	// 段尾无换行重排到中间不粘行
	p := writeTemp(t, "n.nc", "T01 M06\nG00 X1\nT02 M06\nG00 X2")
	items, err := ParseSegments(p, PresetToolChange, "", true, HeaderSeparate)
	if err != nil {
		t.Fatal(err)
	}
	items[0], items[1] = items[1], items[0]
	out := filepath.Join(t.TempDir(), "out.nc")
	if err := WriteSegments(items, out); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(out)
	if string(got) != "T02 M06\nG00 X2\nT01 M06\nG00 X1\nM30\n" {
		t.Fatalf("段间应补换行不粘行: %q", got)
	}
	// 来源同大小改动被哈希检出
	p2 := writeTemp(t, "h.nc", "T01 M06\nG00 X1\nM30\n")
	items2, _ := ParseSegments(p2, PresetToolChange, "", true, HeaderSeparate)
	os.WriteFile(p2, []byte("T01 M06\nG00 X9\nM30\n"), 0o644)
	if err := WriteSegments(items2, filepath.Join(t.TempDir(), "o.nc")); err == nil {
		t.Fatal("同大小改动应被检出拒绝保存")
	}
	// M99 子程序拒绝保存
	pm := writeTemp(t, "sub.nc", "T01 M06\nG00\nM99\n")
	itemsM, _ := ParseSegments(pm, PresetToolChange, "", true, HeaderSeparate)
	if err := WriteSegments(itemsM, filepath.Join(t.TempDir(), "o.nc")); err == nil {
		t.Fatal("含 M99 应拒绝保存并警告")
	}
	// 覆盖检查大小写不敏感
	if err := WriteSegments(items2, strings.ToUpper(p2)); err == nil {
		t.Fatal("大小写不同路径覆盖原文件应被拒绝")
	}
}

func TestM990NotRefused(t *testing.T) {
	p := writeTemp(t, "m990.nc", "T01 M06\nM990\nM30\n")
	items, err := ParseSegments(p, PresetToolChange, "", true, HeaderSeparate)
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "out.nc")
	if err := WriteSegments(items, out); err != nil {
		t.Fatalf("M990 不应被误判为 M99 拒绝: %v", err)
	}
	got, _ := os.ReadFile(out)
	if string(got) != "T01 M06\nM990\nM30\n" {
		t.Fatalf("M990 应原样保留: %q", got)
	}
}

// C4：程序头被拖到刀段后面，保存时强制移到最前面，模态行不能落到运动之后。
func TestWriteHeaderForcedFirst(t *testing.T) {
	p := writeTemp(t, "h.nc", "%\nO1\nG90 G54 G21\nT20 M06\nG00 X1\nM30\n%\n")
	items, err := ParseSegments(p, PresetToolChange, "", true, HeaderSeparate)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].Label != "程序头" {
		t.Fatalf("条目不对: %+v", items)
	}
	items[0], items[1] = items[1], items[0] // 模拟把程序头拖到刀段后
	out := filepath.Join(t.TempDir(), "out.nc")
	if err := WriteSegments(items, out); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(out)
	want := "%\nO1\nG90 G54 G21\nT20 M06\nG00 X1\nM30\n%\n"
	if string(got) != want {
		t.Fatalf("程序头应强制最前:\n得到 %q\n期望 %q", got, want)
	}
	if items[0].Label != "T20" {
		t.Fatal("WriteSegments 不应改动调用方的条目顺序")
	}
}

// C4：升序时所有程序头都置顶并保持原相对顺序，第二个不再沉底。
func TestSortMultiHeadersFirst(t *testing.T) {
	items := []SegmentItem{
		{Label: "T20", SourcePath: "a.nc", Start: 100},
		{Label: "程序头", SourcePath: "b.nc", Start: 0},
		{Label: "T01", SourcePath: "a.nc", Start: 50},
		{Label: "程序头", SourcePath: "a.nc", Start: 0},
	}
	SortItemsByTool(items)
	got := []string{items[0].SourcePath, items[1].SourcePath, items[2].Label, items[3].Label}
	want := []string{"b.nc", "a.nc", "T01", "T20"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("多程序头升序不对: %v 期望 %v", got, want)
		}
	}
}

// H4：O 号后带代码的行整行保留，不剔除、不提升到开头；纯 O 号带注释仍按程序号行处理。
func TestWriteONumberWithCodeKept(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"中间O号带代码保留", "%\nO1\nT01 M06\nM30\nO200 G00 X99\nT02 M06\nM30\n%\n",
			"%\nO1\nT01 M06\nM01\nO200 G00 X99\nT02 M06\nM30\n%\n"},
		{"首个O号带代码不提升不丢", "O200 G00 X99\nT01 M06\nM30\n",
			"O200 G00 X99\nT01 M06\nM30\n"},
		{"纯O号带注释仍保留在开头", "%\nO1 (PROG)\nT01 M06\nM30\n%\n",
			"%\nO1 (PROG)\nT01 M06\nM30\n%\n"},
		{"纯O号带分号注释", "%\nO1 ;PROG\nT01 M06\nM30\n%\n",
			"%\nO1 ;PROG\nT01 M06\nM30\n%\n"},
	}
	for _, c := range cases {
		p := writeTemp(t, "o.nc", c.in)
		items, err := ParseSegments(p, PresetToolChange, "", true, HeaderSeparate)
		if err != nil {
			t.Fatalf("%s 解析失败: %v", c.name, err)
		}
		out := filepath.Join(t.TempDir(), "out.nc")
		if err := WriteSegments(items, out); err != nil {
			t.Fatalf("%s 保存失败: %v", c.name, err)
		}
		got, _ := os.ReadFile(out)
		if string(got) != c.want {
			t.Fatalf("%s:\n得到 %q\n期望 %q", c.name, got, c.want)
		}
	}
}

// M4：含 M98/GOTO 拒绝保存；注释里的不拒绝；M980 不误判。
func TestWriteSubCallRefused(t *testing.T) {
	for _, in := range []string{
		"T01 M06\nM98 P9000\nM30\n",
		"T01 M06\nGOTO10\nN10 G00 X1\nM30\n",
		"T01 M06\ngoto 10\nM30\n",
	} {
		p := writeTemp(t, "s.nc", in)
		items, err := ParseSegments(p, PresetToolChange, "", true, HeaderSeparate)
		if err != nil {
			t.Fatal(err)
		}
		if err := WriteSegments(items, filepath.Join(t.TempDir(), "o.nc")); err == nil {
			t.Fatalf("含子程序调用/跳转应拒绝保存: %q", in)
		}
	}
	for _, in := range []string{
		"T01 M06\n(M98 P9000 注释)\nG00 X1 ;GOTO10\nM30\n",
		"T01 M06\nM980\nM30\n",
	} {
		p := writeTemp(t, "s.nc", in)
		items, err := ParseSegments(p, PresetToolChange, "", true, HeaderSeparate)
		if err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(t.TempDir(), "o.nc")
		if err := WriteSegments(items, out); err != nil {
			t.Fatalf("注释里的 M98/GOTO 或 M980 不应拒绝: %q 原因 %v", in, err)
		}
	}
}

// H5：来源复验——文件没改通过，同大小改动检出。
func TestVerifySourcesUnchanged(t *testing.T) {
	p := writeTemp(t, "v.nc", "T01 M06\nG00 X1\nM30\n")
	items, err := ParseSegments(p, PresetToolChange, "", true, HeaderSeparate)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifySourcesUnchanged(items); err != nil {
		t.Fatalf("文件没改应通过复验: %v", err)
	}
	os.WriteFile(p, []byte("T01 M06\nG00 X9\nM30\n"), 0o644)
	if err := verifySourcesUnchanged(items); err == nil {
		t.Fatal("同大小改动应被来源复验检出")
	}
}
