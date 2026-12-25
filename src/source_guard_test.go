package main

import (
	"os"
	"strings"
	"testing"
)

// GUI 消息流 CI 跑不了，用源码守卫防回归：保存完成回调、按键不关窗、保存守卫语义。
func TestGUISourceGuards(t *testing.T) {
	b, err := os.ReadFile("gui_arrange_windows.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	for _, want := range []string{
		"case wmArrangeDone:",
		"arrangeSaving = false",
		"case wmClose:",
		"case wmCtlColorStatic:",
	} {
		if !strings.Contains(src, want) {
			t.Fatalf("gui_arrange_windows.go 缺 %q，保存/关窗流程可能回归", want)
		}
	}
	if strings.Contains(src, "listBoxProcCb = listCallback()") || strings.Contains(src, "codeViewProcCb = codeViewCallback()") {
		t.Fatal("回调自递归死代码回归")
	}
	// savingGuard 必须只在保存中返回 true
	i := strings.Index(src, "func savingGuard() bool {")
	j := strings.Index(src[i:], "\n}\n")
	body := src[i : i+j]
	if !strings.Contains(body, "return arrangeSaving") && strings.Count(body, "return true") != 1 {
		t.Fatalf("savingGuard 语义可疑:\n%s", body)
	}
	// wmKeyDown 分支里不能关窗
	k := strings.Index(src, "case wmKeyDown:")
	if k >= 0 {
		seg := src[k:]
		if end := strings.Index(seg, "case wmArrangeDone:"); end > 0 {
			seg = seg[:end]
		}
		if strings.Contains(seg, "procDestroyWindow") {
			t.Fatal("wmKeyDown 分支里有关窗调用，按任意键会关窗")
		}
	}
}
