package main

// Value and output assertions for v1.8.0. A counterexample deliberately fails.
// All NC inputs, including sources changed mid-operation, live in t.TempDir().
import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

const probeHead = "G90 G54 G21\n"

func probeRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func probePut(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func probeParse(t *testing.T, path string, preset, mode int) []SegmentItem {
	t.Helper()
	items, err := ParseSegments(path, preset, "", true, mode)
	if err != nil {
		t.Fatal(err)
	}
	return items
}

func probeSave(t *testing.T, items []SegmentItem) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "saved.nc")
	if err := WriteSegments(items, out); err != nil {
		t.Fatal(err)
	}
	return probeRead(t, out)
}

// Exercise the public path and distinguish refusal from a failed write, an
// unrecognized tool, or a silent change to the unwrapped files.
func probeWrap(t *testing.T, data string, preset int, refusal string) string {
	t.Helper()
	p := writeTemp(t, "job.nc", data)
	dir := filepath.Dir(p)
	var why string
	r, err := Split(Options{InputPath: p, OutputDir: dir, Preset: preset, ToolComment: true, Verify: true, WrapSafe: true,
		Log: func(s string) {
			if strings.Contains(s, "没生成：") {
				why = s
			}
		}})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Verified || r.ToolCount != 1 {
		t.Fatalf("unexpected split: %+v", r)
	}
	var raw string
	for _, f := range r.Files {
		raw += probeRead(t, filepath.Join(r.OutFolder, f.FileName))
	}
	if raw != data || probeRead(t, p) != data {
		t.Fatal("raw bytes changed")
	}
	wdir := filepath.Join(dir, "job_可上机")
	files, err := os.ReadDir(wdir)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		if refusal == "" || !strings.Contains(why, refusal) {
			t.Fatalf("unexpected refusal: %s", why)
		}
		return ""
	}
	if len(files) != 1 {
		t.Fatalf("unexpected wrapper count %d", len(files))
	}
	out := probeRead(t, filepath.Join(wdir, files[0].Name()))
	if refusal != "" {
		t.Fatalf("expected refusal (%s), got wrapper %q", refusal, out)
	}
	return out
}

func TestProbe01Motion(t *testing.T) {
	for _, c := range []struct{ name, block string }{
		{"spaced", "T7 M06 G00 X1"}, {"reversed", "G01 Z-2 T7 M6"},
		{"mixed", "n50t7m6x1"}, {"decimal", "G0 Z-.5 T7 M06"},
		{"compactMacro", "T7M6X#100"}, {"compactPlus", "T7M06Z+1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			probeWrap(t, probeHead+"G00\n"+c.block+"\nM30\n", PresetToolChange, "同块带运动")
		})
	}
	t.Run("comments", func(t *testing.T) {
		w := probeWrap(t, probeHead+"T7 M06 (G00 Z1) ; X1\nG00 X2\n", 0, "")
		if !strings.Contains(w, "; X1\nG43 H07") {
			t.Fatal(w)
		}
	})
}

func TestProbe02Length(t *testing.T) {
	for _, c := range []struct{ name, body, reason string }{
		{"wrong", "G43 H08 Z50", "不一致"},
		{"wrongCompact", "g43h0008", "不一致"},
		{"wrongLater", "G43 H7\nG43 H8", "不一致"},
		{"wrongAfterZ", "G43 Z50 H08", "不一致"},
		{"wrongBeforeG", "H08 G43 Z50", "不一致"},
		{"macroH", "G43 H#100", "没生成"},
		{"missingH", "G43 Z50", "没生成"},
		{"tooLate", "G00 Z5\nG43 H07", "运动在 G43"},
		{"modalMotion", "Z5\nG43 H07", "运动在 G43"},
		{"matching", "g43 (H99) h0007 Z50\nG00 X2", ""},
		{"onlyComment", "(G43 H09)\nG00 Z5 ; G43 H88", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := probeWrap(t, probeHead+"G00\nT7 M06\n"+c.body+"\nM30\n", 0, c.reason)
			if c.reason == "" && strings.Count(strings.ToUpper(probeCode(w)), "G43") != 1 {
				t.Fatal(w)
			}
		})
	}
	t.Run("beforeChange", func(t *testing.T) {
		probeWrap(t, probeHead+"T7\nG43 H7\nM06\nG0 Z5\n", PresetToolLine, "没生成")
	})
}

// Strip each comment independently when counting actual G43 blocks.
func probeCode(s string) string {
	var b strings.Builder
	for _, line := range strings.Split(s, "\n") {
		b.Write(stripComments([]byte(line)))
		b.WriteByte('\n')
	}
	return b.String()
}

func TestProbe03Modals(t *testing.T) {
	for _, c := range []struct {
		name, head string
		valid      bool
	}{
		{"noOffset", "G21 G90 (G54) ;G59", false},
		{"noUnits", "G54 G90 (G20) ;G21", false},
		{"noAbsolute", "G21 G54 G91 ;G90", false},
		{"longNumbers", "G540 G210 G900", false},
		{"arcCenterOnly", "G21 G54 G90.1", false},
		{"extendedOffset", "G21 G54.1 P1 G90", false},
		{"incrementalLast", "G90 G21 G54\nG91", false},
		{"absoluteLast", "G91 G21 G54\ng90", true},
		{"order", "g20\nG59\nN40g90", true},
		{"compact", "G55g21G90", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			why := "模态不全"
			if c.valid {
				why = ""
			}
			w := probeWrap(t, c.head+"\nT7 M06\nG00 Z5\n", 0, why)
			if c.valid && !strings.Contains(w, c.head+"\nT7 M06") {
				t.Fatal(w)
			}
		})
	}
}

func TestProbe04EarlyEnd(t *testing.T) {
	for _, code := range []string{"M30", "N1m30", "O12 M30 (end)", "M2", "m02", "M99", "G80 (M30) m30"} {
		t.Run(code, func(t *testing.T) {
			probeWrap(t, probeHead+code+"\nT7 M06\nM30\n", 0, "原程序头里有程序结束")
		})
	}
	t.Run("ignored", func(t *testing.T) {
		probeWrap(t, probeHead+"(m30) M300 ; M30\nT7 M06\nM30\n", 0, "")
	})
}

func TestProbe05HeaderOrder(t *testing.T) {
	d := t.TempDir()
	a, b := filepath.Join(d, "a.nc"), filepath.Join(d, "b.nc")
	probePut(t, a, "(A)\n"+probeHead+"T3 M6\nX3\nT1 M6\nX1\n")
	probePut(t, b, "(B)\n"+probeHead+"T2 M6\nX2\n")
	x, y := probeParse(t, a, 0, 0), probeParse(t, b, 0, 0)
	t.Run("separate", func(t *testing.T) {
		mixed := []SegmentItem{x[1], y[0], y[1], x[0], x[2]}
		before := slices.Clone(mixed)
		want := "(B)\n" + probeHead + "(A)\n" + probeHead + "T3 M6\nX3\nT2 M6\nX2\nT1 M6\nX1\nM30\n"
		if got := probeSave(t, mixed); got != want || !slices.Equal(before, mixed) {
			t.Fatalf("save order: %q, list changed=%v", got, !slices.Equal(before, mixed))
		}
		SortItemsByTool(mixed)
		if !slices.Equal(mixed, []SegmentItem{y[0], x[0], x[2], y[1], x[1]}) {
			t.Fatalf("sort order: %+v", mixed)
		}
	})
	t.Run("equalTools", func(t *testing.T) {
		same := probeParse(t, writeTemp(t, "tie.nc", probeHead+"T7 M6\nX1\nT7 M6\nX2\n"), 0, 0)
		same[1], same[2] = same[2], same[1]
		if got := probeSave(t, same); !strings.Contains(got, "X2\nT7 M6\nX1") {
			t.Fatalf("save changed tie order: %q", got)
		}
		SortItemsByTool(same)
		t.Logf("after explicit sort: %q", probeSave(t, same))
	})
	t.Run("mergedHeader", func(t *testing.T) {
		items := probeParse(t, a, 0, HeaderMerge)
		SortItemsByTool(items)
		out := filepath.Join(d, "merge.nc")
		if err := WriteSegments(items, out); err == nil {
			got := probeRead(t, out)
			if strings.Index(got, "X1") < strings.Index(got, probeHead) || !strings.Contains(got, probeHead) {
				t.Fatalf("motion before header: %q", got)
			}
		}
	})
}

func probeEdit(t *testing.T, path string, offset int64, data string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteAt([]byte(data), offset)
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("edit: %v, close: %v", err, closeErr)
	}
}

// Split reports progress at each 2000th line. Change bytes beyond read-ahead
// while scan is still running. No polling or sleeps for the Split probes.
func TestProbe06Scan(t *testing.T) {
	for _, change := range []string{"sameSize", "grow", "stable", "restore"} {
		t.Run(change, func(t *testing.T) {
			data := "T1 M06\n" + strings.Repeat("G01 X1\n", 80000) + "(pause)\n"
			p := writeTemp(t, "scan.nc", data)
			d := filepath.Dir(p)
			offset := int64(len(data) - 8)
			fired := false
			r, err := Split(Options{InputPath: p, OutputDir: d, Verify: true,
				Progress: func(done, total int64) {
					if fired || done <= 0 || done >= int64(len(data)) {
						return
					}
					fired = true
					if change == "grow" {
						probeEdit(t, p, int64(len(data)), "X2\n")
					}
					if change == "sameSize" || change == "restore" {
						probeEdit(t, p, offset, "T09 M06")
					}
				},
				Log: func(s string) {
					if change == "restore" && strings.HasPrefix(s, "扫描完成") {
						probeEdit(t, p, offset, "(pause)")
					}
				}})
			if !fired {
				t.Fatal("scan checkpoint missed")
			}
			switch change {
			case "sameSize", "grow":
				want := "内容变了"
				if change == "grow" {
					want = "大小变了"
				}
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("expected %s, got %v", want, err)
				}
				if files, e := os.ReadDir(filepath.Join(d, "scan_分割")); (e != nil && !os.IsNotExist(e)) || len(files) != 0 {
					t.Fatalf("unexpected output: %v %v", files, e)
				}
			case "stable":
				if err != nil || !r.Verified || r.ToolCount != 1 {
					t.Fatalf("unchanged: %+v %v", r, err)
				}
			case "restore":
				if probeRead(t, p) != data {
					t.Fatal("restore checkpoint missed")
				}
				if err == nil && r.ToolCount != 1 {
					t.Fatalf("restored source has one tool, verified=%t, tools=%d, last=%q", r.Verified, r.ToolCount, probeRead(t, filepath.Join(r.OutFolder, r.Files[len(r.Files)-1].FileName)))
				}
			}
		})
	}
}

func TestProbe07LongLine(t *testing.T) {
	const cap16 = 16 << 20
	for _, n := range []int{65535, 65536, 65537, 65560, 262145, cap16, cap16 + 10} {
		t.Run(fmt.Sprintf("bytes%d", n), func(t *testing.T) {
			head := "T1 M06\n"
			word := "t7 M06"
			data := head + "(" + strings.Repeat("a", n-len(word)-2) + ")" + word // no final newline
			p := writeTemp(t, "long.nc", data)
			r, err := Split(Options{InputPath: p, OutputDir: filepath.Dir(p), Verify: true})
			if err != nil {
				t.Fatal(err)
			}
			if !r.Verified || r.ToolCount != 2 || r.Files[1].Start != int64(len(head)) || r.Files[1].ToolLabel != "T07" || r.Files[1].End != int64(len(data)) {
				t.Fatalf("line=%d, tools=%d, verified=%t", n, r.ToolCount, r.Verified)
			}
		})
	}
	t.Run("suffixBeyondCap", func(t *testing.T) {
		p := writeTemp(t, "long.nc", "T1 M06\n("+strings.Repeat("a", cap16-8)+")T7 M060\n")
		got := probeParse(t, p, 0, 0)
		if len(got) != 1 {
			t.Fatalf("M060 falsely split as M06: %d tools", len(got))
		}
	})
	t.Run("saveCap", func(t *testing.T) {
		p := writeTemp(t, "long.nc", "T1 M6\n;"+strings.Repeat("a", cap16)+"\n")
		err := WriteSegments(probeParse(t, p, 0, 0), filepath.Join(t.TempDir(), "out.nc"))
		if err == nil || !strings.Contains(err.Error(), "超过 16MB") {
			t.Fatalf("save limit: %v", err)
		}
	})
	t.Run("comment", func(t *testing.T) {
		p := writeTemp(t, "long.nc", "T1 M6\n("+strings.Repeat("a", 70000)+"T9 M6)\r\nT2 M6\r\n")
		items := probeParse(t, p, 0, 0)
		if len(items) != 2 || items[0].Lines != 2 || items[1].Label != "T02" {
			t.Fatal(items)
		}
	})
}

func TestProbe08Case(t *testing.T) {
	d := t.TempDir()
	dir := filepath.Join(d, "Job")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "Part.nc")
	data := "T7 M6\nX1\n"
	probePut(t, p, data)
	for _, clear := range []bool{true, false} {
		_, err := Split(Options{InputPath: p, OutputDir: d, FolderName: "jOB", NameTemplate: "pART.NC", ClearFolder: clear})
		want := "会覆盖源文件"
		if clear {
			want = "会把源文件删掉"
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("clear=%t: %v", clear, err)
		}
	}
	err := WriteSegments(probeParse(t, p, 0, 0), filepath.Join(dir, "pART.NC"))
	if err == nil || !strings.Contains(err.Error(), "和原文件是同一个") || probeRead(t, p) != data {
		t.Fatalf("save guard: %v", err)
	}
}

func TestProbe09ONumbers(t *testing.T) {
	for _, c := range []struct {
		line string
		keep bool
	}{
		{"O2 (G00 X7)", false}, {"N10o3 ; G00 X8", false},
		{"N5 o20 (note) G00 X9 ;Y5", true}, {"O21G01Z2", true}, {"O22 (x) M05", true},
	} {
		t.Run(c.line, func(t *testing.T) {
			start := "%\nO1 (job)\nT7 M6\nX5\n"
			end := "Y9\nM30\n%\n"
			p := writeTemp(t, "o.nc", start+c.line+"\n"+end)
			want := start + end
			if c.keep {
				want = start + c.line + "\n" + end
			}
			if got := probeSave(t, probeParse(t, p, 0, 0)); got != want {
				t.Fatalf("saved %q, want %q", got, want)
			}
		})
	}
	t.Run("wrapperCode", func(t *testing.T) {
		w := probeWrap(t, "O1 "+probeHead+"T7 M06\nO2 G00 X1\nM30\n", 0, "")
		if !strings.Contains(w, "O1 "+probeHead) || !strings.Contains(w, "O2 G00 X1\n") {
			t.Fatal(w)
		}
	})
}

// The only concurrent observations here are of regular files. The writer
// has no test hook. Wait for bytes on disk before touching its source.
func TestProbe10HashWindow(t *testing.T) {
	t.Run("duringSave", func(t *testing.T) {
		payload := strings.Repeat("G01 X1 Y1 Z1 F100\n", 160000)
		p := writeTemp(t, "save.nc", "T7 M06\n"+payload)
		d := filepath.Dir(p)
		items := probeParse(t, p, 0, 0)
		dst := filepath.Join(d, "saved.nc")
		probePut(t, dst, "original\n")
		done := make(chan error, 1)
		go func() { done <- WriteSegments(items, dst) }()
		var changed bool
		for !changed {
			select {
			case err := <-done:
				t.Fatalf("missed temp write checkpoint: %v", err)
			default:
			}
			files, err := os.ReadDir(d)
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range files {
				if !strings.HasPrefix(f.Name(), ".保存中-") {
					continue
				}
				if st, err := f.Info(); err == nil && st.Size() > 0 {
					probeEdit(t, p, 1, "8")
					changed = true
				}
			}
			time.Sleep(time.Millisecond)
		}
		err := <-done
		if err == nil || !strings.Contains(err.Error(), "在保存过程中被改动") || probeRead(t, dst) != "original\n" {
			t.Fatalf("save verification: %v", err)
		}
		if files, e := os.ReadDir(d); e != nil || len(files) != 2 {
			t.Fatalf("temp cleanup: %v %v", files, e)
		}
	})
	for _, stage := range []string{"duringCopy", "afterVerify"} {
		t.Run(stage, func(t *testing.T) {
			data := probeHead + "T07 M06\nG00 Z5\n"
			p := writeTemp(t, "job.nc", data)
			dir := filepath.Dir(p)
			changed := false
			r, err := Split(Options{InputPath: p, OutputDir: dir, Verify: true, WrapSafe: true,
				Log: func(s string) {
					if !changed && (stage == "duringCopy" && strings.HasPrefix(s, "已生成 000_") ||
						stage == "afterVerify" && strings.HasPrefix(s, "校验通过")) {
						probeEdit(t, p, int64(len(probeHead)+2), "8")
						changed = true
					}
				}})
			if !changed {
				t.Fatal("missed split checkpoint")
			}
			w := filepath.Join(dir, "job_可上机", "001_T07_可上机.nc")
			if _, e := os.Stat(w); os.IsNotExist(e) {
				return
			}
			if err != nil {
				t.Fatalf("wrapper published despite %v", err)
			}
			out := probeRead(t, w)
			raw := probeRead(t, filepath.Join(r.OutFolder, "001_T07.nc"))
			if !strings.Contains(out, "T07 M06\nG43 H07") || !strings.Contains(raw, "T07 M06") {
				t.Fatalf("verified=%t, raw=%q wrapper=%q", r.Verified, raw, out)
			}
		})
	}
}

// Keep a parser busy with small lines; use a stack snapshot as a checkpoint
// because ParseSegments passes nil to scan. A missed checkpoint is a test
// setup failure, never counted as a successful refusal.
func TestProbe06ParseDuringScan(t *testing.T) {
	p := writeTemp(t, "parse.nc", "T7 M06\n"+strings.Repeat("G01 X1\n", 400000))
	done := make(chan error, 1)
	go func() {
		_, err := ParseSegments(p, 0, "", true, 0)
		done <- err
	}()
	stack := make([]byte, 128<<10)
	for {
		select {
		case err := <-done:
			t.Fatalf("missed scan checkpoint: %v", err)
		default:
		}
		n := runtime.Stack(stack, true)
		if strings.Contains(string(stack[:n]), ".scan(") {
			probeEdit(t, p, 1, "8")
			break
		}
		time.Sleep(time.Millisecond)
	}
	err := <-done
	if err == nil || !strings.Contains(err.Error(), "在读取过程中被改动") {
		t.Fatalf("ParseSegments: %v", err)
	}
}

func TestProbe11M06Only(t *testing.T) {
	data := "G00 M06 X1\nT8 M6\nN3 m06 (T2)\nT7\nN4M6 ; X2\nM06 S1200\n(M06)\nM060\n"
	p := writeTemp(t, "only.nc", data)
	only := probeParse(t, p, PresetM06Only, 0)
	if len(only) != 3 || only[0].Lines != 2 || only[1].Label != "换刀" || only[2].Label != "T07" || only[2].Start != int64(strings.Index(data, "T7\n")) {
		t.Fatal(only)
	}
	def := probeParse(t, p, PresetToolChange, 0)
	if len(def) != 5 || def[0].Start != 0 || def[1].Label != "T08" || def[3].Label != "T07" || def[4].Label != "换刀" {
		t.Fatal(def)
	}
}

func TestProbe12BOMMacro(t *testing.T) {
	const bom = "\uFEFF"
	t.Run("firstTool", func(t *testing.T) {
		data := bom + "N1t7\r\nM06\r\nX1"
		p := writeTemp(t, "bom.nc", data)
		items := probeParse(t, p, 0, 0)
		if len(items) != 1 || items[0].Label != "T07" || items[0].Start != 0 {
			t.Fatal(items)
		}
		r, err := Split(Options{InputPath: p, OutputDir: filepath.Dir(p), Verify: true})
		if err != nil || !r.Verified || probeRead(t, filepath.Join(r.OutFolder, r.Files[0].FileName)) != data {
			t.Fatalf("BOM split: %v", err)
		}
	})
	t.Run("wrapHead", func(t *testing.T) {
		w := probeWrap(t, bom+"%\nO1\n"+probeHead+"T7 M6\nM30\n%\n", 0, "")
		if strings.Contains(w, bom) || strings.Count(w, "%\n") != 2 {
			t.Fatal(w)
		}
	})
	for _, c := range []struct{ name, word, label string }{
		{"macro", "T#100 M06", "T#100"}, {"bracket", "t[#101]m6", "T#101"},
		{"twoLines", "T#102\nM06", "T#102"},
	} {
		t.Run(c.name, func(t *testing.T) {
			data := probeHead + c.word + "\nM30\n"
			items := probeParse(t, writeTemp(t, "macro.nc", data), 0, 0)
			probeWrap(t, data, 0, "没有明确刀号")
			if len(items) != 2 || items[1].Label != c.label || items[1].Start != int64(len(probeHead)) {
				for _, item := range items {
					t.Logf("label=%s start=%d", item.Label, item.Start)
				}
				t.Fatalf("expected %q at byte %d", c.label, len(probeHead))
			}
		})
	}
	t.Run("savePercent", func(t *testing.T) {
		data := bom + "%\nO100\n" + probeHead + "T7 M06\nM30\n%\n"
		got := probeSave(t, probeParse(t, writeTemp(t, "bom.nc", data), 0, 0))
		if strings.TrimPrefix(got, bom) != strings.TrimPrefix(data, bom) {
			t.Fatalf("saved %q", got)
		}
	})
}

func TestProbe13Tail(t *testing.T) {
	for _, eol := range []string{"\n", "\r\n"} {
		t.Run(fmt.Sprintf("EOL%d", len(eol)), func(t *testing.T) {
			data := strings.ReplaceAll(probeHead+"T7 M6\nG81 Z1\nM08\nM30\n%", "\n", eol)
			w := probeWrap(t, data, 0, "")
			tail := strings.Join([]string{"M01", "G80", "M09", "G40 G49", "M05", "G91 G28 Z0", "G90", "M30", "%", ""}, eol)
			if !strings.HasSuffix(w, tail) {
				t.Fatal(w)
			}
		})
	}
}

func TestProbe14SubCalls(t *testing.T) {
	for _, c := range []struct{ line, call string }{
		{"N1m98P123", "M98"}, {"M98 (call) P1", "M98"}, {"O123 M98 P4", "M98"},
		{"IF[#1 EQ 0]gOtO20", "GOTO"}, {"n1GOTO 5", "GOTO"},
		{"(m98) G00 X1 ;goto10", ""}, {"(GOTO 1) ; M98 P1", ""}, {"M980", ""}, {"n1m9800", ""},
	} {
		t.Run(c.line, func(t *testing.T) {
			data := "T7 M6\n" + c.line + "\nM30\n"
			items := probeParse(t, writeTemp(t, "calls.nc", data), 0, 0)
			dst := filepath.Join(t.TempDir(), "out.nc")
			probePut(t, dst, "existing")
			err := WriteSegments(items, dst)
			if c.call != "" {
				if err == nil || !strings.Contains(err.Error(), "有 "+c.call+"（") || probeRead(t, dst) != "existing" {
					t.Fatalf("guard: %v", err)
				}
			} else if err != nil || probeRead(t, dst) != data {
				t.Fatalf("unexpected refusal/change: %v", err)
			}
		})
	}
}

func TestProbe15Sequence(t *testing.T) {
	// Keep 998 unnumbered changes cheap while exercising the actual sequence counter.
	data := probeHead + strings.Repeat("M6\n", 998) + "T7 M06\nT8 M06\nT9 M06\n"
	p := writeTemp(t, "seq.nc", data)
	d := filepath.Dir(p)
	over := 0
	r, err := Split(Options{InputPath: p, OutputDir: d, Verify: true, WrapSafe: true, Log: func(s string) {
		if strings.Contains(s, "段号超过 999") {
			over++
		}
	}})
	if err != nil || !r.Verified || r.ToolCount != 1001 || over != 2 {
		t.Fatalf("sequence error: %v, refused over limit=%d", err, over)
	}
	dir := filepath.Join(d, "seq_可上机")
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 || files[0].Name() != "0999_T07_可上机.nc" {
		t.Fatalf("files %v: %v", files, err)
	}
	if w := probeRead(t, filepath.Join(dir, files[0].Name())); !strings.HasPrefix(w, "%\nO9999\n") {
		t.Fatal(w)
	}
}

// Windows device names remain reserved even when an extension is present.
// Inspect strings only. Never try opening a device to check the rule.
func TestProbe16Reserved(t *testing.T) {
	for _, name := range []string{"CON", "aux", "PrN", "COM9", "lPt1", "CON.nc", "nUl.NC", "Com1.a.nc", "LPT9.tap", "AUX.t", "CONTOUR.nc", "COM10.nc"} {
		t.Run(name, func(t *testing.T) {
			got := ResolveFolderName(name, "job.nc")
			stem, _, _ := strings.Cut(strings.ToUpper(got), ".")
			switch stem {
			case "CON", "PRN", "AUX", "NUL", "COM1", "COM9", "LPT1", "LPT9":
				t.Fatalf("%q -> %q still reserved (stem=%s)", name, got, stem)
			}
			if (name == "CONTOUR.nc" || name == "COM10.nc") && name != got {
				t.Fatal(got)
			}
		})
	}
}

func TestProbeNewNonMotion(t *testing.T) {
	for _, block := range []string{"G90 T7 M06", "T7 M06 G90", "T7 M06 G54"} {
		t.Run(block, func(t *testing.T) {
			w := probeWrap(t, probeHead+block+"\nG00 X2\n", 0, "")
			if !strings.Contains(w, block+"\nG43 H07") {
				t.Fatal(w)
			}
		})
	}
}

func TestProbeNewMatchingH(t *testing.T) {
	for _, block := range []string{"G43 H07 Z50", "G43 Z50 H07", "H07 G43 Z50"} {
		t.Run(block, func(t *testing.T) {
			w := probeWrap(t, probeHead+"T7 M06\n"+block+"\nG00 X1\n", 0, "")
			if strings.Count(w, "G43") != 1 {
				t.Fatal(w)
			}
		})
	}
}

func TestProbeNewModalConflict(t *testing.T) {
	// Both programs set their own offsets before their first tool. A save
	// without a user reorder must not silently change the first tool's offset.
	a := probeParse(t, writeTemp(t, "a.nc", probeHead+"T1 M06\nG00 X1\nM30\n"), 0, 0)
	b := probeParse(t, writeTemp(t, "b.nc", "G90 G55 G21\nT2 M06\nG00 X2\nM30\n"), 0, 0)
	out := filepath.Join(t.TempDir(), "out.nc")
	if err := WriteSegments(append(a, b...), out); err != nil {
		t.Log(err)
		return
	}
	got := probeRead(t, out)
	before, _, ok := strings.Cut(got, "G00 X1")
	if !ok || !strings.Contains(before, "G54") || strings.LastIndex(before, "G54") < strings.LastIndex(before, "G55") {
		t.Fatalf("first motion no longer under G54: %q", got)
	}
}

func TestProbeNewMixedTools(t *testing.T) {
	data := probeHead + "T7\nM06\nG00 Z1\nT8 M06\nG00 Z2\nM30\n"
	probeWrap(t, data, PresetM06Only, "没生成")
}

func TestProbeNewAnnotatedO(t *testing.T) {
	for _, line := range []string{"O11", "O11 (job)", "O11 ;job"} {
		t.Run(line, func(t *testing.T) {
			w := probeWrap(t, line+"\n"+probeHead+"T7 M06\nM30\n", 0, "")
			if strings.Contains(w, "\nO11") {
				t.Fatalf("second program number: %q", w)
			}
		})
	}
}

func TestProbeNewClearBeforeCheck(t *testing.T) {
	p := writeTemp(t, "job.nc", "T7 M6\n"+strings.Repeat("X1\n", 4000))
	d := filepath.Dir(p)
	dir := filepath.Join(d, "old")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dir, "previous.nc")
	probePut(t, old, "T1 M6\nM30\n")
	edited := false
	_, err := Split(Options{InputPath: p, OutputDir: d, FolderName: "old", ClearFolder: true, Verify: true,
		Progress: func(done, total int64) {
			if !edited && done > 0 {
				probeEdit(t, p, 1, "8")
				edited = true
			}
		}})
	if err == nil || !strings.Contains(err.Error(), "内容变了") {
		t.Fatalf("guard not hit: %v", err)
	}
	if _, e := os.Stat(old); os.IsNotExist(e) {
		t.Fatalf("old file already removed before refusal: %v", err)
	} else if e != nil {
		t.Fatal(e)
	}
}

func TestProbeNewDedupOverwrite(t *testing.T) {
	for _, template := range []string{"part.nc", "PART.NC"} {
		t.Run(template, func(t *testing.T) {
			d := t.TempDir()
			dir := filepath.Join(d, "parts")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			p := filepath.Join(dir, "part_2.nc")
			data := "T1 M6\nX1\nT2 M6\nX2\n"
			probePut(t, p, data)
			r, err := Split(Options{InputPath: p, OutputDir: d, FolderName: "parts", NameTemplate: template, Verify: true})
			if got := probeRead(t, p); got != data {
				t.Fatalf("source overwritten: %q, Split returned %v", got, err)
			}
			if err == nil {
				for _, f := range r.Files {
					if strings.EqualFold(filepath.Join(r.OutFolder, f.FileName), p) {
						t.Fatalf("generated name %q collides with %q under EqualFold", f.FileName, filepath.Base(p))
					}
				}
			}
		})
	}
}

func TestProbeNewNamedParameter(t *testing.T) {
	// 目标 Fanuc 方言不支持 #<name> 命名参数，含 goto/m98 字样的命名参数
	// 会被 M98/GOTO 守卫拒绝保存，这是故意不放松守卫（回归报告新8 已排除）。
	// 用例保留作记录，明确 Skip 而不是删掉凑绿。
	t.Skip("目标方言不支持命名参数，守卫不放松，见回归验证报告新8")
	// Only relevant on dialects supporting #<name> parameters.
	for _, line := range []string{"#<counter> = 1", "#<goto_count> = 1", "#<m98_count> = 1"} {
		t.Run(line, func(t *testing.T) {
			data := "T7 M6\n" + line + "\nM30\n"
			items := probeParse(t, writeTemp(t, "named.nc", data), 0, 0)
			if got := probeSave(t, items); got != data {
				t.Fatal(got)
			}
		})
	}
}

// Run with -run '^$' -bench BenchmarkProbeHashCost -benchtime=1x -count=5.
// The one/two hash cases isolate the extra read using the same matcher and
// input. Neither is a measurement of an earlier release.
func BenchmarkProbeHashCost(b *testing.B) {
	d := b.TempDir()
	p := filepath.Join(d, "perf.nc")
	data := probeHead + "T7 M06\n" + strings.Repeat("G01 X123.456 Y-78.900 Z-12.345 F1500\n", 200000) + "M30\n"
	if err := os.WriteFile(p, []byte(data), 0600); err != nil {
		b.Fatal(err)
	}
	m, err := newMatcher(PresetToolChange, "", true)
	if err != nil {
		b.Fatal(err)
	}
	items, err := ParseSegments(p, 0, "", true, 0)
	if err != nil || len(items) != 2 {
		b.Fatalf("setup: %v", err)
	}
	check := func(b *testing.B) {
		b.Helper()
		if got, e := fileHash(p); e != nil || got != items[0].SourceHash {
			b.Fatalf("stable source: %v", e)
		}
	}
	for _, op := range []string{"hash", "scan1hash", "scan2hash", "parse", "save", "splitVerify"} {
		b.Run(op, func(b *testing.B) {
			b.SetBytes(int64(len(data)))
			b.ReportMetric(float64(len(data)), "input-bytes")
			for i := 0; i < b.N; i++ {
				switch op {
				case "hash":
					check(b)
				case "scan1hash", "scan2hash":
					check(b)
					if cuts, _, _, e := scan(p, m, nil); e != nil || len(cuts) != 1 {
						b.Fatalf("scan: %v", e)
					}
					if op == "scan2hash" {
						check(b)
					}
				case "parse":
					if parsed, e := ParseSegments(p, 0, "", true, 0); e != nil || !slices.Equal(parsed, items) {
						b.Fatalf("parse: %v", e)
					}
				case "save":
					if e := WriteSegments(items, filepath.Join(d, "saved.nc")); e != nil {
						b.Fatal(e)
					}
				case "splitVerify":
					if r, e := Split(Options{InputPath: p, OutputDir: d, ToolComment: true, Verify: true}); e != nil || !r.Verified || r.ToolCount != 1 {
						b.Fatalf("split: %v", e)
					}
				}
			}
		})
	}
}
