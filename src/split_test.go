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
	content := "%\nO1000\nT20 M06\nG00 X1\nM30\n%\n"
	os.WriteFile(src, []byte(content), 0o644)
	// 默认关：不生成包装版
	res, err := Split(Options{InputPath: src, OutputDir: dir, Preset: PresetToolChange, HeaderMode: HeaderSeparate, Verify: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(res.OutFolder, "001_T20_可上机.nc")); !os.IsNotExist(err) {
		t.Fatal("默认关时不应生成包装版")
	}
	// 勾选：生成包装版，原分段字节不变
	res, err = Split(Options{InputPath: src, OutputDir: dir, Preset: PresetToolChange, HeaderMode: HeaderSeparate, Verify: true, WrapSafe: true})
	if err != nil {
		t.Fatal(err)
	}
	seg, _ := os.ReadFile(filepath.Join(res.OutFolder, "001_T20.nc"))
	if string(seg) != "T20 M06\nG00 X1\nM30\n%\n" {
		t.Fatalf("原分段被改动: %q", seg)
	}
	wrapped, err := os.ReadFile(filepath.Join(res.OutFolder, "001_T20_可上机.nc"))
	if err != nil {
		t.Fatal(err)
	}
	w := string(wrapped)
	for _, want := range []string{"%\nO9001\n", "G90 G54 G17 G40 G49 G80 G21", "G43 H20", "T20 M06", "M01\n", "M05\nG91 G28 Z0\nG90\nM30\n%\n"} {
		if !strings.Contains(w, want) {
			t.Fatalf("包装版缺 %q:\n%s", want, w)
		}
	}
	if strings.Count(w, "M30") != 1 {
		t.Fatalf("包装版应只有一个结尾 M30:\n%s", w)
	}
}
