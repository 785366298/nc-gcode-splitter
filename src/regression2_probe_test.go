//go:build probe2

package main

// v1.9.1 验收。用真实的 Split / ParseSegments / WriteSegments 路径，
// 只在测试临时目录中创建合成数据。反例保留失败断言，不反转为“预期缺陷”。
// probeWrap 等通用助手来自 regression_probe_test.go。
// 含 D 类「接受风险不修」的预期失败用例，默认构建不跑（CI 不红），
// 验收时用 go test -tags probe2 -run '^TestProbe2' 跑全套逐名核对。
import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func p2items(t *testing.T, data string) []SegmentItem {
	t.Helper()
	return probeParse(t, writeTemp(t, "synthetic.nc", data), PresetToolChange, HeaderSeparate)
}

// 指定原因必须匹配，拒绝不能动旧目标。输出只打印短样本。
func p2rejectSave(t *testing.T, items []SegmentItem, reasons ...string) {
	t.Helper()
	dst := writeTemp(t, "out.nc", "previous")
	before := slices.Clone(items)
	err := WriteSegments(items, dst)
	if !slices.Equal(before, items) {
		t.Fatal("changed caller order")
	}
	if err == nil {
		t.Fatalf("expected %v, saved %q", reasons, probeRead(t, dst))
	}
	if probeRead(t, dst) != "previous" {
		t.Fatal("previous target lost")
	}
	for _, reason := range reasons {
		if !strings.Contains(err.Error(), reason) {
			t.Fatalf("wanted %q, got %v", reason, err)
		}
	}
	t.Log(err)
}

func TestProbe2A1(t *testing.T) {
	for _, c := range []struct{ name, head, group string }{
		{"units", "n44g054g090g020 (G21)", "单位"},
		{"distance", "G21G54G90\nN22g91 (G90)", "距离方式"},
		{"offset", "G21 G90\nN1g055 ; G54", "坐标系"},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := p2items(t, probeHead+"N1T7M6\nG0Z20.\n")
			b := p2items(t, c.head+"\nT9 M06\nX9\n")
			p2rejectSave(t, append(a, b...), "程序头模态冲突", c.group, "T07")
		})
	}
	t.Run("extendedP", func(t *testing.T) {
		a := p2items(t, "G21 G90 G54.1 P1\nT7 M6\nG0 X10.\n")
		b := p2items(t, "G21 G90 G54.1 P2\nT8 M6\nG0 X20.\n")
		p2rejectSave(t, append(a, b...), "模态冲突", "坐标系")
	})
	t.Run("idleFirstTool", func(t *testing.T) {
		a := p2items(t, probeHead+"T1M6\nM05\nT2M6\nG0 X10.\n")
		b := p2items(t, "G21 G90 G55\nT3 M6\nG0 X20.\n")
		p2rejectSave(t, append(a, b...), "模态冲突", "坐标系")
	})
	t.Run("interleave", func(t *testing.T) {
		// 原 T03 继承 T01 的 G55。按刀号排序后在 T02 的 G54 下运行。
		a := p2items(t, probeHead+"T1M6\nG55 G0 X1.\nT3M6\nG0 X3.\n")
		b := p2items(t, probeHead+"T2M6\nG54 G0 X2.\n")
		items := append(a, b...)
		SortItemsByTool(items)
		p2rejectSave(t, items, "模态冲突", "坐标系")
	})
	t.Run("resetInMotionBlock", func(t *testing.T) {
		a := p2items(t, probeHead+"T1M6\nG00X1.G54\n")
		b := p2items(t, "G90 G55 G21\nT2M6\ng55G0X2.\n")
		want := probeHead + "G90 G55 G21\nT1M6\nG00X1.G54\nT2M6\ng55G0X2.\nM30\n"
		if got := probeSave(t, append(a, b...)); got != want {
			t.Fatal(got)
		}
	})
}

func TestProbe2A2(t *testing.T) {
	for _, c := range []struct {
		name, data string
		preset     int
		why        string
	}{
		{"laterPaddedM", "n1t07\nn2m06\ng00z20\nn3t8m006\ng00z10", 2, "多次换刀"},
		{"reverseOrder", "T7\nN30M06T8\nG0 Z3.", 1, "不一致"},
		{"headerChange", "T8 M06\nG00 X8.\nT7\nM06\nG00 X7.", 2, "换刀"},
		{"spacedM", "T7\nM06\nG0 Z20.\nT8 M 06\nG0 Z10.", 2, "多次换刀"},
	} {
		t.Run(c.name, func(t *testing.T) { probeWrap(t, probeHead+c.data+"\nM30\n", c.preset, c.why) })
	}
	for _, sel := range []string{"T8", "T#104"} {
		t.Run("regex_"+sel, func(t *testing.T) {
			data := probeHead + ";TOOL=7\n" + sel + "\nM06\nG0Z10.\nM30\n"
			p := writeTemp(t, "job.nc", data)
			dir := filepath.Dir(p)
			var refusal string
			r, err := Split(Options{InputPath: p, OutputDir: dir, Preset: PresetRegex, Custom: ";TOOL=(?P<tool>[0-9]+)", Verify: true, WrapSafe: true,
				Log: func(s string) {
					if strings.Contains(s, "没生成：") {
						refusal = s
					}
				}})
			if err != nil || !r.Verified || r.ToolCount != 1 || r.Files[1].ToolLabel != "T07" {
				t.Fatalf("%+v %v", r, err)
			}
			if !strings.Contains(refusal, "刀号") {
				t.Fatalf("split label T07, selection %s, refusal %q, wrapper %q", sel, refusal, probeRead(t, filepath.Join(dir, "job_可上机", "001_T07_可上机.nc")))
			}
			p2empty(t, filepath.Join(dir, "job_可上机"))
		})
	}
}

func p2empty(t *testing.T, dir string) {
	t.Helper()
	files, err := os.ReadDir(dir)
	if (err != nil && !os.IsNotExist(err)) || len(files) != 0 {
		t.Fatalf("unexpected files %v, err=%v", files, err)
	}
}

func TestProbe2A3(t *testing.T) {
	data := "T1 M6\nX1\nT2 M6\nX2\nT3 M6\nX3\n"
	t.Run("thirdCaseFold", func(t *testing.T) {
		p := writeTemp(t, "Job_3.NC", data)
		d := filepath.Dir(p)
		_, err := Split(Options{InputPath: p, OutputDir: filepath.Dir(d), FolderName: filepath.Base(d), NameTemplate: "jOB.nc"})
		files, e := os.ReadDir(d)
		if err == nil || !strings.Contains(err.Error(), "覆盖源文件") || e != nil || len(files) != 1 || probeRead(t, p) != data {
			t.Fatalf("err=%v dir=%v %v", err, files, e)
		}
	})
	t.Run("linkedFinal", func(t *testing.T) {
		p := writeTemp(t, "job.nc", data)
		d := filepath.Dir(p)
		sub := filepath.Join(d, "out")
		if err := os.Mkdir(sub, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(p, filepath.Join(sub, "piece_2.nc")); err != nil {
			t.Fatal(err)
		}
		_, err := Split(Options{InputPath: p, OutputDir: d, FolderName: "out", NameTemplate: "piece.nc", ClearFolder: true})
		files, e := os.ReadDir(sub)
		if err == nil || !strings.Contains(err.Error(), "同一个文件") || e != nil || len(files) != 1 || probeRead(t, p) != data {
			t.Fatalf("err=%v dir=%v %v", err, files, e)
		}
	})
	t.Run("listAlias", func(t *testing.T) {
		p := writeTemp(t, "job.nc", data)
		d := filepath.Dir(p)
		if err := os.Link(p, filepath.Join(d, "job_切点清单.txt")); err != nil {
			t.Fatal(err)
		}
		r, err := Split(Options{InputPath: p, OutputDir: d, Verify: true})
		if got := probeRead(t, p); got != data {
			t.Fatalf("source replaced: first bytes %.32q, result=%+v err=%v", got, r, err)
		}
	})
	t.Run("clearAlias", func(t *testing.T) {
		d := t.TempDir()
		sub := filepath.Join(d, "parts")
		if err := os.Mkdir(sub, 0700); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(sub, "job.nc")
		probePut(t, p, data)
		if err := os.Symlink(sub, filepath.Join(d, "alias")); err != nil {
			t.Fatal(err)
		}
		_, err := Split(Options{InputPath: p, OutputDir: d, FolderName: "alias", ClearFolder: true, Verify: true})
		if b, e := os.ReadFile(p); e != nil || string(b) != data {
			t.Fatalf("source lost: %v; Split=%v", e, err)
		}
	})
}

func TestProbe2A4(t *testing.T) {
	for _, c := range []struct{ name, body, why string }{
		{"drillWrong", "G43 Z50. H08\nG81 X10. Z-5. R2. F100.\nG80", "不一致"},
		{"numberedMacro", "N5 h[#101] G043 Z25.", "宏变量"},
		{"modalH", "G43 H07\nH08\nG00 Z5.", "没生成"},
		{"cancelled", "G43 H07\nG49\nG00 Z5.", "没生成"},
		{"insertThenCancel", "G90 G17 G40 G49 G80\nG00 Z5.", "没生成"},
		{"spacedG", "G 43 H08 Z50.", "没生成"},
		{"lateCycle", "G81 R2. F80.\nG43 H7", "运动在 G43"},
	} {
		t.Run(c.name, func(t *testing.T) { probeWrap(t, probeHead+"G00\nT7 M6\n"+c.body+"\nM30\n", 0, c.why) })
	}
}

func TestProbe2A5(t *testing.T) {
	for _, c := range []struct {
		name, extra string
		ok          bool
	}{
		{"paddedLast", "n9g091g028z0. (G90)", false},
		{"extendedLast", "N3g054.1p7 ;G54", false},
		{"restored", "N3G54.1P7\nG58 G91 G28 Z0.\nN4G090", true},
		{"macroDistance", "#101=91\nG#101", false},
		{"spacedLast", "N7 G 91", false},
		{"optionalReset", "G91 G28 Z0.\n/G90", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			why := "模态不全"
			if c.ok {
				why = ""
			}
			w := probeWrap(t, probeHead+c.extra+"\nT7M6\nG00 Z5.\n", 0, why)
			if c.ok && !strings.Contains(w, c.extra+"\nT7M6\nG43 H07") {
				t.Fatal(w)
			}
		})
	}
}

func TestProbe2A6(t *testing.T) {
	for _, c := range []struct{ name, block string }{
		{"rotary", "N32a-.25(m6)T7m06"},
		{"expression", "N42T7M6Z[-#101+2.]"},
		{"spacedAxis", "N7 T7 M06 G00 Z -0.5"},
		{"spacedMacro", "X #100 T7M6"},
		{"fullCircle", "T7 M06 G02 I5. J0. F200."},
		{"cycleNoAxis", "T7M6G083R2.Q1.F80."},
	} {
		t.Run(c.name, func(t *testing.T) { probeWrap(t, probeHead+"G17 G00\n"+c.block+"\nM30\n", 0, "同块带运动") })
	}
}

func p2raw(t *testing.T, r *Result) string {
	t.Helper()
	var b strings.Builder
	for _, f := range r.Files {
		b.WriteString(probeRead(t, filepath.Join(r.OutFolder, f.FileName)))
	}
	return b.String()
}

func TestProbe2A7(t *testing.T) {
	for _, c := range []struct {
		name   string
		mode   int
		verify bool
		stage  string
	}{
		{"mergedSource", HeaderMerge, true, "source"},
		{"noVerifySource", HeaderSeparate, false, "source"},
		{"publishedHeader", HeaderSeparate, true, "header"},
		{"publishedBody", HeaderSeparate, true, "body"},
		{"secondExport", HeaderSeparate, true, "export"},
		{"shortRead", HeaderMerge, true, "short"},
	} {
		t.Run(c.name, func(t *testing.T) {
			data := probeHead + "T07\nM06\nG00 Z50.\nG01 Z-3. F80.\nM30\n"
			p := writeTemp(t, "job.nc", data)
			d := filepath.Dir(p)
			raw := filepath.Join(d, "job_分割")
			changed := false
			r, err := Split(Options{InputPath: p, OutputDir: d, Verify: c.verify, HeaderMode: c.mode, WrapSafe: true,
				Log: func(s string) {
					if changed || !(c.verify && strings.HasPrefix(s, "校验通过") || !c.verify && strings.HasPrefix(s, "已生成 001_")) {
						return
					}
					changed = true
					switch c.stage {
					case "source":
						probePut(t, p, strings.Replace(data, "T07", "T08", 1))
					case "header":
						probePut(t, filepath.Join(raw, "000_程序头.nc"), "G90 G55 G21\n")
					case "body":
						probeEdit(t, filepath.Join(raw, "001_T07.nc"), 2, "8")
					case "export":
						// 另一个同名文件按默认模板输出到同一父目录。它只覆盖
						// 000_程序头，001_T08 与第一次的 001_T07 不重名。
						p2 := writeTemp(t, "job.nc", "G90 G55 G21\nT08 M6\nG0 X25.\nM30\n")
						r2, e := Split(Options{InputPath: p2, OutputDir: d, Verify: true})
						if e != nil || !r2.Verified || r2.OutFolder != raw {
							t.Fatalf("second split=%+v %v", r2, e)
						}
					case "short":
						probePut(t, filepath.Join(raw, "001_T07.nc"), probeHead+"T07\nM06\nG00 Z50.\n")
					}
				}})
			if !changed {
				t.Fatal("missed publication checkpoint")
			}
			wpath := filepath.Join(d, "job_可上机", "001_T07_可上机.nc")
			if c.stage != "source" {
				if b, e := os.ReadFile(wpath); e == nil {
					if !strings.Contains(string(b), probeHead+"T07\nM06\nG43 H07") || !strings.Contains(string(b), "G01 Z-3. F80.") {
						t.Fatalf("published a different snapshot, split=%+v err=%v wrapper=%q", r, err, b)
					}
				} else if !os.IsNotExist(e) {
					t.Fatal(e)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			list := probeRead(t, filepath.Join(d, "job_切点清单.txt"))
			w := probeRead(t, wpath)
			if r.Verified != c.verify || p2raw(t, r) != data || !strings.Contains(list, fmt.Sprintf("%x", sha256.Sum256([]byte(data)))) ||
				!strings.Contains(list, "001_T07.nc") || !strings.Contains(w, probeHead+"T07\nM06\nG43 H07") || !strings.Contains(w, "G01 Z-3. F80.") {
				t.Fatalf("inconsistent source snapshot: %+v %q %q", r, list, w)
			}
		})
	}
}

func TestProbe2B1(t *testing.T) {
	const bom = "\ufeff"
	t.Run("twoBOMsCRLF", func(t *testing.T) {
		a := p2items(t, bom+"%\r\nO1 (one)\r\nG90G54G21\r\nT1M6\r\nM02\r\n%\r\n")
		b := p2items(t, bom+"%\r\nO2 (two)\r\nG90G54G21\r\nT2M6\r\nM30\r\n%")
		want := bom + "%\r\nO1 (one)\r\nG90G54G21\r\nG90G54G21\r\nT1M6\r\nM01\r\nT2M6\r\nM30\r\n%\r\n"
		if got := probeSave(t, append(a, b...)); got != want {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("secondStartsO", func(t *testing.T) {
		a := p2items(t, "O1 (first)\n"+probeHead+"T1M6\nG00 X1.\n")
		b := p2items(t, bom+"N4o22 (second)\n"+probeHead+"T2M6\nG00 X2.\n")
		want := bom + "O1 (first)\n" + probeHead + probeHead + "T1M6\nG00 X1.\nT2M6\nG00 X2.\nM30\n"
		if got := probeSave(t, append(a, b...)); got != want {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("toolReordered", func(t *testing.T) {
		items := p2items(t, bom+"T9M6\nX9\nT1M6\nX1\nM02\n")
		SortItemsByTool(items)
		if got := probeSave(t, items); got != bom+"T1M6\nX1\nM01\nT9M6\nX9\nM30\n" {
			t.Fatalf("got %q", got)
		}
	})
}

func TestProbe2B2(t *testing.T) {
	for _, c := range []struct {
		name, line, label string
		preset            int
	}{
		{"onlyM6", "N10t[#104] (T8)", "T#104", 2},
		{"inlineComment", "n5 T (select) #105 ; ignore T8", "T#105", 0},
		{"bracketSpaces", "N9 T[ #106 ]", "T#106", 0},
		{"preselect", "T8\nN10T#107", "T#107", 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			data := probeHead + c.line + "\nN11m6\nG00 X1.\n"
			items := probeParse(t, writeTemp(t, "macro.nc", data), c.preset, 0)
			probeWrap(t, data, c.preset, "没有明确刀号")
			if len(items) != 2 || items[1].Start != int64(len(probeHead)) || items[1].Label != c.label {
				t.Fatalf("expected %s at %d, got %+v", c.label, len(probeHead), items)
			}
			if got := probeSave(t, items[1:]); got != strings.TrimPrefix(data, probeHead)+"M30\n" {
				t.Fatal(got)
			}
		})
	}
}

func TestProbe2B3(t *testing.T) {
	for _, c := range []struct {
		name, line string
		keep       bool
	}{
		{"twoComments", "N021o812 (JOB) (REV2) ; M06", false},
		{"leadingComment", "(JOB) O812 (REV2)", false},
		{"afterN", "N21(tag)o812 ;REV", false},
		{"withCode", "N21o812 (REV2) G00 X9.", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			data := "O10 (MAIN)\n" + probeHead + "T7M06\n" + c.line + "\nM30\n"
			w := probeWrap(t, data, 0, "")
			saved := probeSave(t, p2items(t, data))
			for _, got := range []string{w, saved} {
				if strings.Contains(got, c.line) != c.keep {
					t.Errorf("line %q, keep=%t, output=%q", c.line, c.keep, got)
				}
			}
		})
	}
}

// 只查字符串，不在 Windows 上打开任何设备名。
func TestProbe2B4(t *testing.T) {
	for _, c := range []struct{ name, input, want string }{
		{"multiDot", "cOm4..foo.nc", "cOm4_..foo.nc"},
		{"placeholder", "{原名}.part.tap", "PRN_.part.tap"},
		{"ordinary", "LPT10.a.nc", "LPT10.a.nc"},
		{"superscript", "COM¹.tap", ""},
		{"bareSuperscript", "lpt²", ""},
		{"spaceBeforeDot", "Nul .part.nc", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := ResolveFolderName(c.input, "PRN.nc")
			if c.want != "" {
				if got != c.want {
					t.Fatalf("%q => %q", c.input, got)
				}
				return
			}
			stem, _, _ := strings.Cut(strings.ToUpper(got), ".")
			switch strings.TrimRight(stem, " ") {
			case "COM¹", "LPT²", "NUL":
				t.Fatalf("reserved base unchanged: %q -> %q", c.input, got)
			}
		})
	}
}

func TestProbe2B5(t *testing.T) {
	t.Run("crossSource", func(t *testing.T) {
		a := probeParse(t, writeTemp(t, "a.nc", probeHead+"T1\nM6\nG0X1\n"), 2, HeaderMerge)
		b := probeParse(t, writeTemp(t, "b.nc", probeHead+"T2\nM6\nG0X2\n"), 2, HeaderMerge)
		if !a[0].HasHeader || !b[0].HasHeader {
			t.Fatal("missing header flag")
		}
		p2rejectSave(t, append(a, b...), "含头首段", "b.nc")
	})
	t.Run("moveAcross", func(t *testing.T) {
		a := probeParse(t, writeTemp(t, "a.nc", "\ufeff%\nO4\n"+probeHead+"T4\nX4\nT8\nX8\n"), 1, HeaderMerge)
		_, right, idx := MoveItems(a, []SegmentItem{a[1]}, 0, []int{0}, 1, 1)
		if idx != 1 || !right[1].HasHeader {
			t.Fatal(right)
		}
		p2rejectSave(t, right, "含头首段", "T04")
	})
	t.Run("noHeader", func(t *testing.T) {
		a := probeParse(t, writeTemp(t, "a.nc", "T4M6\nX4\nT1M6\nX1\n"), 0, HeaderMerge)
		SortItemsByTool(a)
		if got := probeSave(t, a); got != "T1M6\nX1\nT4M6\nX4\nM30\n" {
			t.Fatal(got)
		}
	})
}

func TestProbe2B6(t *testing.T) {
	for _, c := range []struct{ name, block, comp string }{
		{"compact", "n15t7m6g054g090", "n20G00Z50.H0007G43"},
		{"reversed", "N10M06 G17 G54 T07 (Z50.)", "N15H07 G00 (G49) G43 Z50."},
		{"leadingZeros", "T0100 M06", "G00 G43 H100 Z50."},
		{"threeDigits", "T100 M06", "G00 G43 H100 Z50."},
		{"spacedH", "T7 M6", "G00 G43 Z50. H 07"},
	} {
		t.Run(c.name, func(t *testing.T) {
			data := probeHead + c.block + "\n" + c.comp + "\nG00 X1.\nM30\n"
			if got := probeSave(t, p2items(t, data)); got != data {
				t.Fatalf("save changed normal input: %q", got)
			}
			w := probeWrap(t, data, 0, "")
			if !strings.Contains(w, c.block+"\n"+c.comp+"\nG00 X1.") || strings.Count(w, "G43") != 1 {
				t.Fatal(w)
			}
		})
	}
}

// 2000 行回调时，目标尚在 256 KiB 预读区之外。让扫描实际看到新字节，
// “扫描完成”回调再复原。日志中的刀数用来区分命中与未命中窗口。
func TestProbe2C1(t *testing.T) {
	for _, c := range []struct {
		name, old, edit, seen string
		preset                int
	}{
		{"dropCutEOF", "N3T3M06", "(pause)", "识别到 1 把刀", 0},
		{"addStandalone", "(99)\r\n", "m06 \r\n", "识别到 2 把刀", 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			prefix := "T1\nM6\n" + strings.Repeat("G01 X10. Y20. F100.\n", 24000)
			data := prefix + c.old
			p := writeTemp(t, "job.nc", data)
			d := filepath.Dir(p)
			edited, restored := false, false
			_, err := Split(Options{InputPath: p, OutputDir: d, Preset: c.preset, Verify: false, HeaderMode: HeaderMerge,
				Progress: func(done, total int64) {
					if !edited && done > 0 && done+256*1024 < int64(len(prefix)) {
						probeEdit(t, p, int64(len(prefix)), c.edit)
						edited = true
					}
				}, Log: func(s string) {
					if strings.HasPrefix(s, "扫描完成") {
						if !strings.Contains(s, c.seen) {
							t.Fatalf("change not consumed: %s", s)
						}
						probeEdit(t, p, int64(len(prefix)), c.old)
						restored = true
					}
				}})
			if !edited || !restored || probeRead(t, p) != data {
				t.Fatal("missed restore checkpoint")
			}
			if err == nil || !strings.Contains(err.Error(), "扫描过程中被改动了（内容变了）") {
				t.Fatalf("scan result: %v", err)
			}
			p2empty(t, filepath.Join(d, "job_分割"))
		})
	}
}

func TestProbe2C2(t *testing.T) {
	const limit = 16 << 20
	for _, c := range []struct {
		name string
		size int
		end  string
	}{
		{"exactCRLF", limit, "\r\n"},
		{"oneOverLF", limit + 1, "\n"},
		{"overCRLF", limit + 2, "\r\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			const first = "T1M06\n"
			tail := ")N6t12m06" + c.end
			data := first + "(" + strings.Repeat("x", c.size-1-len(tail)) + tail
			p := writeTemp(t, "long.nc", data)
			d := filepath.Dir(p)
			r, err := Split(Options{InputPath: p, OutputDir: d, Verify: true, ToolComment: true})
			if err != nil || !r.Verified || r.ToolCount != 2 || r.Files[1].Start != int64(len(first)) || r.Files[1].ToolLabel != "T12" {
				t.Fatalf("split: %+v %v", r, err)
			}
			items := probeParse(t, p, 0, 0)
			if len(items) != 2 || items[1].Label != "T12" || items[1].End != int64(len(data)) {
				t.Fatal(items)
			}
			dst := filepath.Join(d, "out.nc")
			probePut(t, dst, "old")
			err = WriteSegments(items, dst)
			if err != nil {
				if probeRead(t, dst) != "old" {
					t.Fatal("rejected after overwriting target")
				}
				t.Fatalf("line=%d split and parse accepted T12, save rejected: %v", c.size, err)
			}
			if probeRead(t, dst) != data+"M30"+c.end {
				t.Fatal("long line not conserved")
			}
		})
	}
}

func TestProbe2C3(t *testing.T) {
	for _, stage := range []string{"midCopy", "beforeClear", "blockedRename", "success"} {
		t.Run(stage, func(t *testing.T) {
			data := probeHead + "T07 M6\nG0 X1.\n"
			p := writeTemp(t, "job.nc", data)
			d := filepath.Dir(p)
			sub := filepath.Join(d, "out")
			child := filepath.Join(sub, "archive")
			if stage == "blockedRename" {
				child = filepath.Join(sub, "001_T07.nc")
			}
			if err := os.MkdirAll(child, 0700); err != nil {
				t.Fatal(err)
			}
			backup := filepath.Join(child, "keep.nc")
			old := filepath.Join(sub, "previous.nc")
			probePut(t, backup, "archive")
			probePut(t, old, "previous")
			edited := false
			r, err := Split(Options{InputPath: p, OutputDir: d, FolderName: "out", ClearFolder: true, Verify: true,
				Log: func(s string) {
					if !edited && ((stage == "midCopy" && strings.HasPrefix(s, "已生成 000_")) || (stage == "beforeClear" && strings.HasPrefix(s, "已生成 001_"))) {
						probeEdit(t, p, int64(len(probeHead)+2), "8")
						edited = true
					}
				}})
			if probeRead(t, backup) != "archive" {
				t.Fatal("subdirectory changed")
			}
			files, e := os.ReadDir(sub)
			if e != nil {
				t.Fatal(e)
			}
			for _, f := range files {
				if strings.HasPrefix(f.Name(), ".分割中-") {
					t.Fatalf("temp remains: %s", f.Name())
				}
			}
			if stage == "success" {
				if _, e := os.Stat(old); !os.IsNotExist(e) || err != nil || !r.Verified || len(files) != 3 || p2raw(t, r) != data {
					t.Fatalf("files=%v err=%v stat=%v", files, err, e)
				}
				return
			}
			if stage != "blockedRename" && !edited {
				t.Fatal("missed copy checkpoint")
			}
			want := map[string]string{"midCopy": "复制过程中", "beforeClear": "校验没通过", "blockedRename": "改名"}[stage]
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("expected %s: %v", want, err)
			}
			if b, e := os.ReadFile(old); e != nil || string(b) != "previous" || len(files) != 2 {
				t.Fatalf("old=%q stat=%v files=%v error=%v", b, e, files, err)
			}
		})
	}
}

func TestProbe2Calls(t *testing.T) {
	for _, c := range []struct{ name, line, why string }{
		{"compact", "N3m98P2010L2 (M980)", "段内有 M98"},
		{"conditional", "N10if[#101 EQ 2]gOtO120", "段内有 GOTO"},
		{"commentInCall", "M(job)98P100", "段内有 M98"},
		{"zeroPadded", "N4M098P2010", "段内有 M98"},
		{"space", "N5m 98 P2010", "段内有 M98"},
		{"commentOnly", "(M98 P1) G00 X2. ; GOTO30", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := probeWrap(t, probeHead+"T7M6\n"+c.line+"\nM30\n", 0, c.why)
			if c.why == "" && !strings.Contains(w, c.line+"\n") {
				t.Fatal(w)
			}
		})
	}
}

// 正常后处理样本。逐段比对原字节、包装正文及收尾、重排后的完整文件。
// 两把刀各有自己的初始化与退刀，头中回参考点后恢复 G90。
const p2init = "G21 G17 G40 G49 G80\nG90 G54\nG91 G28 Z0.\nG90\n"
const p2mill = "N10 T12 M06\nS4000 M03\nG00 G43 Z80. H12\nG00 X12. Y10.\nM08\nG01 Z-2. F120.\nG01 X32. F450.\nG00 Z80.\nM09\nM05\nG49\nG91 G28 Z0.\nG90\n"
const p2drill = "N90 T03 M06\nS1800 M03\nG00 G43 H03 Z65.\nG00 X10. Y5.\nM08\nG98 G81 X10. Y5. Z-9. R2. F90.\nX40.\nG80\nG00 Z65.\nM09\nM05\nG49\nG91 G28 Z0.\nG90\n"

func TestProbe2Normal(t *testing.T) {
	for _, c := range []struct {
		name, bom, eol string
		mode, preset   int
	}{
		{"millDrill", "\ufeff", "\r\n", HeaderSeparate, 0},
		{"mergedHead", "", "\n", HeaderMerge, 0},
		{"separateT", "", "\r\n", HeaderSeparate, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			eol := func(s string) string { return strings.ReplaceAll(s, "\n", c.eol) }
			head := c.bom + eol("%\nO1200 (PLATE)\n"+p2init)
			mill, drill := eol(p2mill), eol(p2drill)
			if c.preset == 2 {
				mill = strings.Replace(mill, "T12 M06", "T12"+c.eol+"M06", 1)
				drill = strings.Replace(drill, "T03 M06", "T03"+c.eol+"M06", 1)
			}
			data := head + mill + drill + eol("M30\n%")
			p := writeTemp(t, "plate.nc", data)
			d := filepath.Dir(p)
			var logs []string
			r, err := Split(Options{InputPath: p, OutputDir: d, HeaderMode: c.mode, Preset: c.preset, ToolComment: true, Verify: true, WrapSafe: true, Log: func(s string) { logs = append(logs, s) }})
			if err != nil || !r.Verified || r.ToolCount != 2 || p2raw(t, r) != data || probeRead(t, p) != data {
				t.Fatalf("split=%+v %v", r, err)
			}
			wantRaw := []string{head, mill, drill + eol("M30\n%")}
			if c.mode == HeaderMerge {
				wantRaw = []string{head + mill, wantRaw[2]}
			}
			if len(wantRaw) != len(r.Files) {
				t.Fatal(r.Files)
			}
			for i, f := range r.Files {
				if probeRead(t, filepath.Join(r.OutFolder, f.FileName)) != wantRaw[i] {
					t.Fatalf("wrong cut %d", i)
				}
			}
			wd := filepath.Join(d, "plate_可上机")
			files, err := os.ReadDir(wd)
			if err != nil || len(files) != 2 {
				t.Fatalf("wrappers=%v err=%v logs=%v", files, err, logs)
			}
			for i, body := range []string{mill, drill + eol("M01\n")} {
				w := probeRead(t, filepath.Join(wd, files[i].Name()))
				prefix := eol(fmt.Sprintf("%%\nO900%d\n", i+1))
				tail := eol("G80\nM09\nG40 G49\nM05\nG91 G28 Z0\nG90\nM30\n%\n")
				if !strings.HasPrefix(w, prefix) || !strings.HasSuffix(w, eol(p2init)+body+tail) || strings.Count(w, "%") != 2 || strings.Count(w, "M06") != 1 || strings.Count(w, "G43") != 1 || strings.Count(w, "M30") != 1 || strings.Contains(w, "O1200") || strings.Contains(w, "\ufeff") {
					t.Fatalf("wrapper %d %q", i, w)
				}
			}
			items := probeParse(t, p, c.preset, c.mode)
			want := data + c.eol
			if c.mode == HeaderSeparate {
				SortItemsByTool(items)
				want = head + drill + eol("M01\n") + mill + eol("M30\n%\n")
			}
			if got := probeSave(t, items); got != want || probeRead(t, p) != data {
				t.Fatalf("got %q want %q", got, want)
			}
		})
	}
	t.Run("sameOffsetMerge", func(t *testing.T) {
		a := "%\nO1200 (PLATE)\n" + p2init + p2mill + "M02\n%\n"
		b := "%\nO1201 (HOLES)\n" + p2init + p2drill + "M30\n%\n"
		x, y := p2items(t, a), p2items(t, b)
		items := append(slices.Clone(x), y...)
		want := "%\nO1200 (PLATE)\n" + p2init + p2init + p2mill + "M01\n" + p2drill + "M30\n%\n"
		if got := probeSave(t, items); got != want {
			t.Fatalf("got %q", got)
		}
		SortItemsByTool(items)
		want = "%\nO1200 (PLATE)\n" + p2init + p2init + p2drill + "M01\n" + p2mill + "M30\n%\n"
		if got := probeSave(t, items); got != want || probeRead(t, x[0].SourcePath) != a || probeRead(t, y[0].SourcePath) != b {
			t.Fatalf("sorted %q", got)
		}
	})
}

func TestProbe2Compatibility(t *testing.T) {
	// 先验证原分段和保存，最后单独判断包装是否放行。
	for _, c := range []struct{ name, pre string }{
		{"dwell", "G04 X1.0"},
		{"dwellP", "G04 P1000"},
		{"xyBeforeG43", "G00 G90 G54 X10. Y20."},
	} {
		t.Run(c.name, func(t *testing.T) {
			data := "%\nO44\n" + p2init + "T7 M06\nS2500 M03\n" + c.pre + "\nG00 G43 Z50. H07\nG81 X10. Y20. Z-6. R2. F100.\nG80\nM05\nM30\n%\n"
			if got := probeSave(t, p2items(t, data)); got != data {
				t.Fatal(got)
			}
			w := probeWrap(t, data, 0, "")
			if !strings.Contains(w, c.pre+"\nG00 G43 Z50. H07\nG81") || strings.Count(w, "G43") != 1 {
				t.Fatal(w)
			}
		})
	}
	t.Run("machineRetract", func(t *testing.T) {
		// G53 使用机床坐标，首个工件坐标运动前各自明确设回 G54/G55。
		a := p2items(t, probeHead+"T7 M06\nG90 G53 G00 Z0.\nG54 G00 X12.\n")
		b := p2items(t, "G21 G90 G55\nT8 M06\nG55 G00 X13.\n")
		got := probeSave(t, append(a, b...))
		if !strings.Contains(got, "G90 G53 G00 Z0.\nG54 G00 X12.\nT8 M06\nG55 G00 X13.") {
			t.Fatal(got)
		}
	})
}

func TestProbe2New(t *testing.T) {
	for _, c := range []struct{ name, header string }{
		{"headerCall", "M98 P8123"},
		{"headerJump", "IF[#100EQ0]GOTO500"},
	} {
		t.Run(c.name, func(t *testing.T) {
			probeWrap(t, probeHead+c.header+"\nT7M6\nG00 Z5.\nM30\n", 0, "没生成")
		})
	}
	t.Run("optionalTool", func(t *testing.T) {
		probeWrap(t, probeHead+"/T7 M06\nG00 Z5.\nM30\n", 0, "没生成")
	})
	t.Run("optionalComp", func(t *testing.T) {
		probeWrap(t, probeHead+"T7 M06\n/G43 H07\nG00 Z5.\nM30\n", 0, "没生成")
	})
	t.Run("commentHeaderBOM", func(t *testing.T) {
		items := p2items(t, "\ufeff(NOTES ONLY)\nT7 M6\nM30\n")
		p2rejectSave(t, items[:1], "没有实际代码")
	})
	t.Run("commentHeaderPlain", func(t *testing.T) {
		items := p2items(t, "(NOTES ONLY)\nT7 M6\nM30\n")
		p2rejectSave(t, items[:1], "没有实际代码")
	})
	t.Run("missingHeader", func(t *testing.T) {
		a := p2items(t, probeHead+"T1 M6\nG0 X10.\n")
		b := p2items(t, "G21 G90 G55\nT2 M6\nG0 X20.\n")
		// 同一栏只放入 A 的刀段和完整的 B，A 的头在另一栏。
		p2rejectSave(t, append(a[1:], b...), "模态")
	})
}
