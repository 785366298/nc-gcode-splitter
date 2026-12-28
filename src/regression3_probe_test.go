//go:build probe3

package main

// v1.9.2 验收。只使用合成 NC 和公开业务路径。断言针对安全输出，
// 保留真实失败。含明确不修 3 例的预期失败，默认构建不跑（CI 不红），
// 验收用 go test -tags probe3 -run '^TestProbe3' 跑全套逐名核对。

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	p3Init = "G21 G17 G40 G49 G80\nG90 G54\n"
	p3Head = "%\nO3401 (PLATE)\n" + p3Init
	p3End  = "M30\n%\n"
	p3Tag  = `;TOOL=(?P<tool>[0-9]+)`
	p3Tail = "G80\nM09\nG40 G49\nM05\nG91 G28 Z0\nG90\nM30\n%\n"
)

func p3Items(t *testing.T, data string) []SegmentItem {
	t.Helper()
	return p3Parse(t, data, PresetToolChange)
}

func p3Parse(t *testing.T, data string, preset int) []SegmentItem {
	t.Helper()
	p := writeTemp(t, "part.nc", data)
	t.Cleanup(func() {
		if probeRead(t, p) != data {
			t.Error("保存改动了源 NC")
		}
	})
	return probeParse(t, p, preset, HeaderSeparate)
}

func p3Save(t *testing.T, items []SegmentItem, want string) {
	t.Helper()
	if got := probeSave(t, items); got != want {
		t.Fatalf("保存内容不符，实得 %q，期望 %q", got, want)
	}
}

func p3RejectSave(t *testing.T, items []SegmentItem, reason string) {
	t.Helper()
	dst := writeTemp(t, "result.nc", "previous")
	before := slices.Clone(items)
	err := WriteSegments(items, dst)
	if !slices.Equal(items, before) {
		t.Error("保存改动了调用方的条目顺序")
	}
	got := probeRead(t, dst)
	if err == nil || !strings.Contains(err.Error(), reason) || got != "previous" {
		t.Fatalf("应因 %s 拒绝并保留旧目标，err=%v，目标=%q", reason, err, got)
	}
	t.Log(err)
}

// 每段一个结果，按源顺序。核对磁盘上的原段、切点清单和包装数量，
// 区分明确拒绝、生成失败、错误文件名和部分刀段成功。
type p3Output struct{ nc, refusal string }

func p3Split(t *testing.T, data string, preset int, labels ...string) []p3Output {
	t.Helper()
	p := writeTemp(t, "panel.nc", data)
	dir := filepath.Dir(p)
	opts := Options{InputPath: p, OutputDir: dir, Preset: preset, ToolComment: true, Verify: true, WrapSafe: true}
	if preset == PresetRegex {
		opts.Custom = p3Tag
	}
	var logs []string
	opts.Log = func(s string) { logs = append(logs, s) }
	r, err := Split(opts)
	if err != nil || !r.Verified || r.ToolCount != len(labels) || len(r.Files) != len(labels)+1 {
		t.Fatalf("分割或拼回异常 %+v %v", r, err)
	}
	list := probeRead(t, filepath.Join(dir, "panel_切点清单.txt"))
	if probeRead(t, p) != data || !strings.Contains(list, fmt.Sprintf("%x", sha256.Sum256([]byte(data)))) {
		t.Fatal("输入或清单摘要不符")
	}
	var raw strings.Builder
	for i, f := range r.Files {
		want := "程序头"
		if i > 0 {
			want = labels[i-1]
		}
		b := probeRead(t, filepath.Join(r.OutFolder, f.FileName))
		if f.ToolLabel != want || f.Start != int64(raw.Len()) || f.End-f.Start != int64(len(b)) {
			t.Fatalf("分段 %d 不符 %+v，期望 %s", i, f, want)
		}
		raw.WriteString(b)
	}
	if raw.String() != data {
		t.Fatal("原段拼回不符")
	}

	wd := filepath.Join(dir, "panel_可上机")
	files, err := os.ReadDir(wd)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]p3Output, len(labels))
	count := 0
	for i, f := range r.Files[1:] {
		name := strings.TrimSuffix(f.FileName, ".nc") + "_可上机.nc"
		for _, s := range logs {
			if strings.HasPrefix(s, "包装版 "+name+" 没生成：") {
				out[i].refusal = s
			}
		}
		b, err := os.ReadFile(filepath.Join(wd, name))
		if os.IsNotExist(err) && out[i].refusal != "" {
			continue
		}
		if err != nil || len(b) == 0 || out[i].refusal != "" {
			t.Fatalf("包装输出异常 %s，err=%v，日志=%v", name, err, logs)
		}
		out[i].nc = string(b)
		count++
	}
	if count != len(files) {
		t.Fatalf("多余的包装文件 %v", files)
	}
	return out
}

func (o p3Output) reject(t *testing.T, reason string) {
	t.Helper()
	if o.nc != "" || !strings.Contains(o.refusal, reason) {
		t.Fatalf("应因 %s 拒绝，日志=%q，包装=%q", reason, o.refusal, o.nc)
	}
	t.Log(o.refusal)
}

func (o p3Output) accept(t *testing.T, seq int, body string) {
	t.Helper()
	if !strings.HasPrefix(o.nc, fmt.Sprintf("%%\nO9%03d\n", seq)) ||
		!strings.HasSuffix(o.nc, body+p3Tail) || strings.Count(o.nc, "%") != 2 ||
		strings.Count(o.nc, "M30") != 1 ||
		strings.Count(strings.ToUpper(o.nc), "G43") != strings.Count(strings.ToUpper(body), "G43") {
		t.Fatalf("包装误拒或正文/收尾不符，日志=%q，包装=%q", o.refusal, o.nc)
	}
}

// 同一份原件用来区分整份升序、移走设置偏置的刀和单刀包装。
// T04 在第二工位加工，T11 沿用 G55。此处没有宏、跳段或外部调用。
const (
	p3First = "T04 M06\nG90 G21 G55\nS3200 M03\nG00 G43 H04 Z60.\nG00 X15. Y8.\nG01 Z-1. F120.\nG00 Z60.\nM05\nG49\n"
	p3Next  = "T11 M06\nS1500 M03\nG00 G43 H11 Z55.\nG00 X15. Y8.\nG98 G81 Z-8. R2. F90.\nG80\nG00 Z55.\nM05\nG49\n"
	p3Job   = p3Head + p3First + p3Next + p3End
)

func TestProbe3M1(t *testing.T) {
	t.Run("singleSourceSort", func(t *testing.T) {
		data := strings.Replace(p3Job, "T11 M06", "T02 M06", 1)
		data = strings.Replace(data, "H11", "H02", 1)
		a := p3Items(t, data)
		p3Save(t, a, data)
		SortItemsByTool(a)
		p3RejectSave(t, a, "坐标系")
	})
	t.Run("moveDependentTool", func(t *testing.T) {
		a := p3Items(t, p3Job)
		b := p3Items(t, "G21 G90 G56\nT8 M6\nG00 X6.\n")
		_, right := MoveItem(a, b, 0, 2, 1, len(b))
		p3RejectSave(t, right, "模态")
	})
	t.Run("moveSetterAway", func(t *testing.T) {
		a := p3Items(t, p3Job)
		p3Save(t, a, p3Job)
		left, right := MoveItem(a, nil, 0, 1, 1, 0)
		if len(right) != 1 || right[0].Label != "T04" || len(left) != 2 || left[1].Label != "T11" {
			t.Fatal("移动条目不符")
		}
		p3RejectSave(t, left, "坐标系")
	})
	t.Run("optionalOffsetSort", func(t *testing.T) {
		// 选跳关闭时，T02 原来继承 G55。升序后变成 G54。
		a := p3Items(t, p3Head+"T9 M06\n/G55\nG0 X20.\nT2 M06\nG0 X30.\n"+p3End)
		SortItemsByTool(a)
		p3RejectSave(t, a, "坐标系")
	})
}

func TestProbe3S1(t *testing.T) {
	t.Run("extendedSort", func(t *testing.T) {
		a := p3Items(t, "G21 G90 G54.1 P03\nT8M6\nN200G54.1P012G00X8.\nT2M6\nG00 X2.\n")
		SortItemsByTool(a)
		p3RejectSave(t, a, "坐标系")
	})
	t.Run("idleChain", func(t *testing.T) {
		a := p3Items(t, p3Head+"T1M6\nM05\nT2M6\nG04 X0.5\nM01\nT3M6\nG00 G43 Z30. H03\n"+p3End)
		b := p3Items(t, "G21 G90 G59\nT4M6\nG59 G00 X4.\n")
		p3RejectSave(t, append(a, b...), "坐标系")
	})
	t.Run("sameP", func(t *testing.T) {
		ha, hb := "G21 G90 G54.1 P004\n", "G21G90G54.1P4\n"
		a, b := "T8 M06\nG0 X8.\n", "T7 M06\nG0 X7.\n"
		p3Save(t, append(p3Items(t, ha+a), p3Items(t, hb+b)...), ha+hb+a+b+"M30\n")
	})
}

func TestProbe3S6(t *testing.T) {
	const ha, hb = "G21 G90 G54\n", "G21 G90 G56\n"
	const start = "T12 M06\nN20G90G53G0Z0.\nG53 G00 X-120. Y-80.\n"
	const b = "T8 M06\nG56 G00 X8.\n"
	t.Run("twoRetractsReset", func(t *testing.T) {
		a := start + "G54 G00 X12.\n"
		p3Save(t, append(p3Items(t, ha+a), p3Items(t, hb+b)...), ha+hb+a+b+"M30\n")
	})
	t.Run("conflictAfterRetracts", func(t *testing.T) {
		a := start + "G04 P500\nG00 X12.\n"
		p3RejectSave(t, append(p3Items(t, ha+a), p3Items(t, hb+b)...), "坐标系")
	})
	t.Run("distanceAtMachineMove", func(t *testing.T) {
		// A 的 G53 要求绝对方式。B 在头末回参考点，至首刀才恢复 G90。
		a := "T12 M06\nG53 G00 X-120. Y-80.\nG90 G54 G00 X12.\n"
		other := hb + "G91 G28 Z0.\nT8 M06\nG90 G56 G00 X8.\n"
		p3RejectSave(t, append(p3Items(t, ha+a), p3Items(t, other)...), "距离方式")
	})
}

func TestProbe3M2(t *testing.T) {
	for _, c := range []struct{ name, body string }{
		{"numberedSafety", "N20G17G40G049G80\nS2400 M03\nG04 X0.7\nG00 Z12."},
		{"cancelAtApproach", "S1800 M03\nG90 G49 G00 Z10."},
		// 回零、机床退刀都不能证明首个工件 Z 定位时刀长仍然有效。
		{"homeThenSafety", "G91 G28 Z0.\nG90 G17 G40 G49 G80\nS2000 M03\nG00 Z10."},
		{"machineThenSafety", "G90 G53 G00 Z0.\nG40 G49 G80\nG54 G00 Z15."},
	} {
		t.Run(c.name, func(t *testing.T) {
			p3Split(t, p3Head+"T07 M06\n"+c.body+"\n"+p3End, 0, "T07")[0].reject(t, "G49")
		})
	}
	t.Run("noM6AutoPair", func(t *testing.T) {
		p3Split(t, p3Head+";TOOL=7\nG40 G49 G80\nG00 Z8.\n"+p3End, PresetRegex, "T07")[0].reject(t, "G49")
	})
}

func TestProbe3S2(t *testing.T) {
	t.Run("mixedNumbered", func(t *testing.T) {
		data := p3Head + "N10M06T10\nG00 Z50.\nN20 T0007\nN30 M06\nG00 Z40.\n" + p3End
		p3Split(t, data, PresetM06Only, "T07")[0].reject(t, "原程序头里有换刀")
	})
	t.Run("tagLastSelection", func(t *testing.T) {
		data := p3Head + ";TOOL=07\nN20 T0012\nM05\nN25 M06\nG00 Z40.\n" + p3End
		p3Split(t, data, PresetRegex, "T07")[0].reject(t, "不一致")
	})
	t.Run("selectionBeforeTag", func(t *testing.T) {
		// T12 仍在最终包装中，标签不应代替已经执行的选刀。
		data := p3Head + "T12\n;TOOL=07\nM06\nG00 Z40.\n" + p3End
		p3Split(t, data, PresetRegex, "T07")[0].reject(t, "刀号")
	})
	t.Run("preselectedNext", func(t *testing.T) {
		// 预选下一把刀是常规写法。第二段独立包装时实际 T12 已留在第一段。
		data := p3Head + ";TOOL=07\nT07 M06\nT12\nG00 G43 H07 Z60.\nM05\nG49\n;TOOL=12\nM06\nG00 G43 H12 Z50.\n" + p3End
		out := p3Split(t, data, PresetRegex, "T07", "T12")
		if !strings.Contains(out[0].nc, "T07 M06\nT12\nG00 G43 H07") {
			t.Fatal(out[0])
		}
		out[1].reject(t, "刀号")
	})
}

func TestProbe3S3(t *testing.T) {
	for _, c := range []struct{ name, header, body, reason string }{
		{"numberedTool", "", "/N10 T07 M06\nG00 Z8.", "选跳"},
		{"optionalApproach", "", "T07 M06\n/N20 G00 G43 H07 Z40.\nG01 Z-1. F90.", "选跳"},
		{"onlyHeaderRestore", "G91 G28 Z0.\n/N50 G90\n", "T07 M06\nG00 Z8.", "模态不全"},
		{"onlyBodyRestore", "", "T07 M06\nG91 G28 Z0.\n/N50 G90\nG00 X25. Y10.\nG00 Z8.", "G90"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p3Split(t, p3Head+c.header+c.body+"\n"+p3End, 0, "T07")[0].reject(t, c.reason)
		})
	}
	t.Run("optionalSelection", func(t *testing.T) {
		data := p3Head + ";TOOL=07\n/T07\nM06\nG00 G43 H07 Z50.\n" + p3End
		p3Split(t, data, PresetRegex, "T07")[0].reject(t, "选跳")
	})
}

func TestProbe3S4(t *testing.T) {
	for _, c := range []struct{ name, body, reason string }{
		{"cancelBeforeDrill", "N20 H007 G43\nG40 G49 G80\nG98 G81 X15. Z-6. R2. F90.\nG80", "G49"},
		{"wrongHAtZ", "G43 H07\nG04 P500\nN30 G00 H012 Z25.", "不一致"},
		{"xyThenH", "G43 H07\nG00 X20. Y15.\nH12\nG00 Z8.", "不一致"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p3Split(t, p3Head+"T07 M06\n"+c.body+"\n"+p3End, 0, "T07")[0].reject(t, c.reason)
		})
	}
}

func TestProbe3S5(t *testing.T) {
	for _, c := range []struct{ name, header, body, call string }{
		{"paddedHeader", "N50m098p1200l2\n", "", "M98"},
		{"optionalCall", "", "/N60 M098 P1234\n", "M98"},
		{"headerBranch", "N60 IF [#100 GT 0] GOTO 120\n", "", "GOTO"},
	} {
		t.Run(c.name, func(t *testing.T) {
			data := p3Head + c.header + "T7 M06\n" + c.body + "G00 G43 H07 Z50.\n" + p3End
			p3RejectSave(t, p3Items(t, data), c.call)
			p3Split(t, data, 0, "T07")[0].reject(t, c.call)
		})
	}
	t.Run("notCall", func(t *testing.T) {
		body := "T7 M06\nM980 (M098 P2090)\nG00 G43 H07 Z50. ; GOTO 200\n"
		p3Normal(t, body, 0, "T07")
	})
}

// 普通 LF 单刀，对保存做整文件比较，对包装做从原头初始化到尾部的比较。
func p3Normal(t *testing.T, body string, preset int, label string) {
	t.Helper()
	data := p3Head + body + p3End
	p3Save(t, p3Parse(t, data, preset), data)
	p3Split(t, data, preset, label)[0].accept(t, 1, p3Init+body+"M01\n")
}

func TestProbe3S7(t *testing.T) {
	for _, c := range []struct{ name, line string }{
		{"shortDwell", "N30g4x.5 (SPINDLE)"},
		{"afterStart", "G04 X2.0\nG04 P250"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p3Normal(t, "N10 T07 M06\nS4000 M03\n"+c.line+"\nG00 G43 H07 Z50.\nM05\n", 0, "T07")
		})
	}
	t.Run("realXAfterPause", func(t *testing.T) {
		data := p3Head + "T07 M06\nG04 X1.0\nG00 X10.\nG43 H07 Z50.\n" + p3End
		p3Split(t, data, 0, "T07")[0].reject(t, "运动在 G43")
	})
}

func TestProbe3S8(t *testing.T) {
	t.Run("fixedWidth", func(t *testing.T) {
		p3Normal(t, "N15M06T0123\nN20 H00123 G00 G43 Z50.\n", 0, "T123")
	})
	t.Run("separateFixedWidth", func(t *testing.T) {
		p3Normal(t, "N10 T0205\nN12 M06\nG00 G43 H205 Z40.\n", PresetM06Only, "T205")
	})
	t.Run("wrongPaddedH", func(t *testing.T) {
		data := p3Head + "T0108 M06\nG00 G43 H0109 Z30.\n" + p3End
		p3Split(t, data, 0, "T108")[0].reject(t, "不一致")
	})
}

func TestProbe3Normal(t *testing.T) {
	// 每刀独立初始化。两条加工路径只为比对文件，不模拟加工工序可交换性。
	const home = "G91 G28 Z0.\nG90\n"
	const mill = "(FACE TOOL - 18)\nN100 T18 M06\nG90 G21 G17 G40 G49 G80 G54\nS3600 M03\nG04 X0.8\nG00 G43 H18 Z75.\nG00 X-5. Y12.\nM08\nG01 Z-1. F110.\nX45. F480.\nG00 Z75.\nM09\nM05\nG49\n" + home + "/M01\n"
	const drill = "N200 T03 M06\nG90 G21 G17 G40 G49 G80 G54\nS1600 M03\nG04 P500\nG00 G43 H03 Z65.\nG00 X12. Y10.\nM08\nG98 G83 Z-16. R3. Q4. F90.\nX32.\nG80\nG00 Z65.\nM09\nM05\nG49\nG90 G53 G00 Z0.\n"
	const head = p3Head + home
	const data = head + mill + drill + p3End
	t.Run("millPeckSort", func(t *testing.T) {
		out := p3Split(t, data, 0, "T18", "T03")
		out[0].accept(t, 1, p3Init+home+mill)
		out[1].accept(t, 2, p3Init+home+drill+"M01\n")
		a := p3Items(t, data)
		p3Save(t, a, data)
		SortItemsByTool(a)
		p3Save(t, a, head+drill+"M01\n"+mill+p3End)
	})
	t.Run("autoHAndFinalCancel", func(t *testing.T) {
		const body = "T09 M06\nS2000 M03\nG04 X1.0\nG00 Z50.\nG00 X12. Y20.\nG01 Z-2. F90.\nG00 Z60.\nM05\nG49\n" + home
		const inserted = "G43 H09 (CHECK TOOL LENGTH OFFSET)\n"
		p3Split(t, p3Head+body+p3End, 0, "T09")[0].accept(t, 1, p3Init+strings.Replace(body, "S2000", inserted+"S2000", 1)+"M01\n")
		p3Save(t, p3Items(t, p3Head+body+p3End), p3Head+body+p3End)
	})
	t.Run("explicitReapply", func(t *testing.T) {
		p3Normal(t, "T18 M06\nG43 H18\nG40 G49 G80\nG00 G43 H18 Z60.\nG00 X10.\nM05\nG49\n", 0, "T18")
	})
	t.Run("sameOffsetMerge", func(t *testing.T) {
		a := p3Items(t, p3Head+mill+"M02\n%\n")
		b := p3Items(t, "%\nO3402\n"+p3Init+drill+p3End)
		combined := append(a, b...)
		p3Save(t, combined, p3Head+p3Init+mill+"M01\n"+drill+p3End)
		SortItemsByTool(combined)
		p3Save(t, combined, p3Head+p3Init+drill+"M01\n"+mill+p3End)
	})
	t.Run("differentOffsetMerge", func(t *testing.T) {
		otherHead := strings.Replace(p3Init, "G54", "G57", 1)
		otherDrill := strings.Replace(drill, "G54", "G57", 1)
		a := p3Items(t, p3Head+mill+p3End)
		b := p3Items(t, "%\nO3402\n"+otherHead+otherDrill+p3End)
		combined := append(a, b...)
		p3Save(t, combined, p3Head+otherHead+mill+"M01\n"+otherDrill+p3End)
		SortItemsByTool(combined)
		p3Save(t, combined, p3Head+otherHead+otherDrill+"M01\n"+mill+p3End)
	})
	t.Run("moveIndependent", func(t *testing.T) {
		bhead := "%\nO3403\nG90 G21 G58\n"
		const other = "T09 M06\nG58 G00 G43 H09 Z60.\nG00 X25.\nG53 G00 Z0.\nM05\n"
		a, b := p3Items(t, data), p3Items(t, bhead+other+p3End)
		left, right := MoveItem(a, b, 0, 1, 1, len(b))
		p3Save(t, left, head+drill+p3End)
		p3Save(t, right, bhead+other+"M01\n"+mill+p3End)
	})
	t.Run("moveGroupWithHead", func(t *testing.T) {
		a, b := p3Items(t, data), p3Items(t, p3Head+p3First+p3End)
		left, right, _ := MoveItems(a, b, 0, []int{0, 1, 2}, 1, 0)
		if len(left) != 0 {
			t.Fatal(left)
		}
		p3Save(t, right, head+p3Init+mill+drill+"M01\n"+p3First+p3End)
	})
	t.Run("moveSameUnit", func(t *testing.T) {
		// 唯一依赖是 G21。来自两份可读原件的头均为 G21，刀段内不切单位。
		const a = "T18 M06\nG90 G54 G00 G43 H18 Z60.\nG00 X8.\nM05\nG49\n"
		const b = "T03 M06\nG90 G54 G00 G43 H03 Z60.\nG00 X5.\nM05\nG49\n"
		left, right := MoveItem(p3Items(t, p3Head+a+b+p3End), p3Items(t, p3Head+b+p3End), 0, 1, 1, 1)
		p3Save(t, left, p3Head+b+p3End)
		p3Save(t, right, p3Head+a+b+p3End)
	})
	t.Run("homeBeforeOffset", func(t *testing.T) {
		// G91 G28 Z0. 到中间点的增量为零，随后回机床参考点。
		// 两程序单位相同，第一处工件定位前均恢复 G90 并显式选偏置。
		const ha, hb = "G21 G90 G54\n", "G21 G90 G55\n"
		const a = "T18 M06\nG91 G28 Z0.\nG90 G54 G00 G43 H18 Z65.\nG00 X12.\n"
		const b = "T03 M06\nG90 G55 G00 G43 H03 Z75.\nG00 X32.\n"
		p3Save(t, append(p3Items(t, ha+a), p3Items(t, hb+b)...), ha+hb+a+b+"M30\n")
	})
}

func TestProbe3Related(t *testing.T) {
	t.Run("wrappedInheritedOffset", func(t *testing.T) {
		out := p3Split(t, p3Job, 0, "T04", "T11")
		out[0].accept(t, 1, p3Init+p3First)
		// 正常合成样本没有注释内偏置。允许拒绝，或实际保留 T11 的 G55。
		if out[1].nc == "" {
			out[1].reject(t, "坐标")
			return
		}
		before, _, ok := strings.Cut(out[1].nc, "G00 G43 H11 Z55.")
		if !ok || strings.LastIndex(before, "G55") <= strings.LastIndex(before, "G54") {
			t.Fatalf("原 T11 继承 G55，实得包装 %q", out[1].nc)
		}
	})
	t.Run("paddedReturn", func(t *testing.T) {
		// 只在接受三位 M 字且 M099 等价 M99 的方言上有意义。
		data := p3Head + "T07 M06\nG00 G43 H07 Z50.\nG00 X8.\nM05\nM099\n%\n"
		t.Run("save", func(t *testing.T) { p3RejectSave(t, p3Items(t, data), "M99") })
		t.Run("wrap", func(t *testing.T) { p3Split(t, data, 0, "T07")[0].reject(t, "M99") })
	})
}
