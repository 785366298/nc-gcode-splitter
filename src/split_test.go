package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCutListAndBoundaries(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "prog.nc")
	content := "%\nO1000\n(M06 假换刀注释)\nG00 ;M06 也是注释\nT01 M06\nG00 X1\nO2000\nT#100 M06\nG00 X2\nN20T20M6\nG00 X3\nM30\n%\n"
	if err := os.WriteFile(src, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	var logs []string
	res, err := Split(Options{
		InputPath: src, OutputDir: dir, Preset: PresetToolChange,
		HeaderMode: HeaderSeparate, ToolComment: true, Verify: true,
		Log: func(s string) { logs = append(logs, s) },
	})
	if err != nil {
		t.Fatal(err)
	}
	// 注释假换刀、多程序号 O2000 不切；宏刀号 T#100 M06 是真换刀要切：程序头+T01+T#100+T20 共4段
	if len(res.Files) != 4 || res.ToolCount != 3 {
		t.Fatalf("应4段3把刀，得到 %d 段 %d 把刀", len(res.Files), res.ToolCount)
	}
	joined := strings.Join(logs, "\n")
	for _, want := range []string{"切点清单", "换刀行：T01 M06", "换刀行：N20T20M6", "起始第 5 行", "起始第 10 行"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("日志切点清单缺 %q:\n%s", want, joined)
		}
	}
	list, err := os.ReadFile(filepath.Join(dir, "prog_切点清单.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"原文件 SHA-256：", "分段数：4", "T01", "T#100", "T20"} {
		if !strings.Contains(string(list), want) {
			t.Fatalf("清单文件缺 %q:\n%s", want, list)
		}
	}
}

func TestSaveAsPathsNoDoubleSuffix(t *testing.T) {
	items := []SegmentItem{{Label: "T01"}}
	l, r := SaveAsPaths(filepath.Join("x", "原名_左.nc"), items, items)
	if !strings.HasSuffix(l, "原名_左.nc") || !strings.HasSuffix(r, "原名_右.nc") {
		t.Fatalf("不应拼出 _左_左: %s %s", l, r)
	}
}

func TestWrapSafe(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "prog.nc")
	// 程序头用 G55 英制，段尾含 M30 和 %
	content := "%\nO1000\nG90 G55 G17 G40 G49 G80 G20\nT20 M06\nG00 X1\nM30\n%\n"
	os.WriteFile(src, []byte(content), 0o644)
	res, err := Split(Options{InputPath: src, OutputDir: dir, Preset: PresetToolChange, HeaderMode: HeaderSeparate, Verify: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "prog_可上机")); !os.IsNotExist(err) {
		t.Fatal("默认关时不应生成包装版")
	}
	res, err = Split(Options{InputPath: src, OutputDir: dir, Preset: PresetToolChange, HeaderMode: HeaderSeparate, Verify: true, WrapSafe: true})
	if err != nil {
		t.Fatal(err)
	}
	seg, _ := os.ReadFile(filepath.Join(res.OutFolder, "001_T20.nc"))
	if string(seg) != "T20 M06\nG00 X1\nM30\n%\n" {
		t.Fatalf("原分段被改动: %q", seg)
	}
	wrapPath := filepath.Join(dir, "prog_可上机", "001_T20_可上机.nc")
	wrapped, err := os.ReadFile(wrapPath)
	if err != nil {
		t.Fatal(err)
	}
	w := string(wrapped)
	for _, want := range []string{"%\nO9001\n", "G90 G55 G17 G40 G49 G80 G20", "T20 M06\nG43 H20", "M01\n", "G80\nM09\nG40 G49\nM05\nG91 G28 Z0\nG90\nM30\n%\n"} {
		if !strings.Contains(w, want) {
			t.Fatalf("包装版缺 %q:\n%s", want, w)
		}
	}
	if strings.Count(w, "%\n") != 2 || !strings.HasPrefix(w, "%\n") || !strings.HasSuffix(w, "M30\n%\n") {
		t.Fatalf("包装版中间不应有 %% 行:\n%s", w)
	}
	if strings.Contains(w, "G54") {
		t.Fatalf("不应猜 G54:\n%s", w)
	}
	// 同名包装版不覆盖、加后缀
	if _, err := Split(Options{InputPath: src, OutputDir: dir, Preset: PresetToolChange, HeaderMode: HeaderSeparate, WrapSafe: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "prog_可上机", "001_T20_可上机_2.nc")); err != nil {
		t.Fatal("同名包装版应加 _2 后缀", err)
	}
	// 清单记录包装版
	list, _ := os.ReadFile(filepath.Join(dir, "prog_切点清单.txt"))
	if !strings.Contains(string(list), "单刀可上机包装版") {
		t.Fatal("清单应记录包装版")
	}
}

func TestWrapSafeRefusals(t *testing.T) {
	// 程序头无模态：不生成
	dir := t.TempDir()
	src := filepath.Join(dir, "a.nc")
	os.WriteFile(src, []byte("%\nO1000\nT20 M06\nG00\nM30\n"), 0o644)
	if _, err := Split(Options{InputPath: src, OutputDir: dir, Preset: PresetToolChange, WrapSafe: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "a_可上机", "001_T20_可上机.nc")); !os.IsNotExist(err) {
		t.Fatal("程序头无模态不应生成包装版")
	}
	// 只认 M06 规则、段首只有 M06 没刀号：不生成
	dir2 := t.TempDir()
	src2 := filepath.Join(dir2, "b.nc")
	os.WriteFile(src2, []byte("%\nO1000\nG90 G54 G21\nM06\nG00\nM30\n"), 0o644)
	if _, err := Split(Options{InputPath: src2, OutputDir: dir2, Preset: PresetM06Only, WrapSafe: true}); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(filepath.Join(dir2, "b_可上机"))
	if len(entries) != 0 {
		t.Fatal("没刀号不应生成包装版")
	}
	// 段内已有 G43 不重复补；GBK 源文件插入行纯 ASCII
	dir3 := t.TempDir()
	src3 := filepath.Join(dir3, "c.nc")
	gbk := append([]byte("%\nO1000\nG90 G54 G21\nT20 M06\nG43 H20 Z50.\nG00 ("), 0xD6, 0xD0)
	gbk = append(gbk, []byte(")\nM30\n%\n")...)
	os.WriteFile(src3, gbk, 0o644)
	if _, err := Split(Options{InputPath: src3, OutputDir: dir3, Preset: PresetToolChange, WrapSafe: true}); err != nil {
		t.Fatal(err)
	}
	w, _ := os.ReadFile(filepath.Join(dir3, "c_可上机", "001_T20_可上机.nc"))
	if strings.Count(string(w), "G43") != 1 {
		t.Fatalf("已有 G43 不应重复补:\n%s", w)
	}
}

func TestWrapM99Refused(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "sub.nc")
	os.WriteFile(src, []byte("%\nO1\nG90 G54 G17\nT01 M06\nG00 X1\nM99\n%\n"), 0o644)
	var logs []string
	_, err := Split(Options{InputPath: src, OutputDir: dir, Preset: PresetToolChange, HeaderMode: HeaderSeparate, Verify: true, WrapSafe: true,
		Log: func(s string) { logs = append(logs, s) }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "sub_可上机", "001_T01_可上机.nc")); !os.IsNotExist(err) {
		t.Fatal("含 M99 不应生成包装版")
	}
	if !strings.Contains(strings.Join(logs, "\n"), "M99") {
		t.Fatalf("日志应说明 M99 拒绝原因: %v", logs)
	}
}

func TestWrapAuditRefusals(t *testing.T) {
	cases := []struct{ name, content string }{
		{"换刀同块运动", "%\nO1\nG90 G54 G21\nT20 M06 G00 X1\nM30\n%\n"},
		{"错误G43H号", "%\nO1\nG90 G54 G21\nT20 M06\nG00 X1\nG43 H99\nM30\n%\n"},
		{"程序头只有G90", "%\nO1\nG90\nT20 M06\nG00 X1\nM30\n%\n"},
		{"程序头含M30", "%\nO1\nG90 G54 G21\nM30\nT20 M06\nG00 X1\nM30\n%\n"},
	}
	for _, c := range cases {
		dir := t.TempDir()
		src := filepath.Join(dir, "p.nc")
		os.WriteFile(src, []byte(c.content), 0o644)
		_, err := Split(Options{InputPath: src, OutputDir: dir, Preset: PresetToolChange, HeaderMode: HeaderSeparate, Verify: true, WrapSafe: true})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "p_可上机", "001_T20_可上机.nc")); !os.IsNotExist(err) {
			t.Fatalf("%s 不应生成包装版", c.name)
		}
	}
}

func TestM06OnlyStandalone(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "p.nc")
	os.WriteFile(src, []byte("G00 M06 X1\nG00 X2\nM06\nG00 X3\n"), 0o644)
	res, err := Split(Options{InputPath: src, OutputDir: dir, Preset: PresetM06Only, HeaderMode: HeaderSeparate, Verify: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.ToolCount != 1 {
		t.Fatalf("只认M06应只在单独M06行切1段，得到 %d", res.ToolCount)
	}
}
