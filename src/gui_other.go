//go:build !windows

package main

import (
	"fmt"
	"os"
)

// 非 Windows 只用于在本机跑同一份分割核心做自测，图形界面在 gui_windows.go。
func runGUI() {
	fmt.Fprintln(os.Stderr, "这是自测版，没有图形界面。请带参数用命令行模式，或用 Windows 版 exe。")
	os.Exit(2)
}

func attachConsole() {}
