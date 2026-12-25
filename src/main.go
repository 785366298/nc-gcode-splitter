package main

import (
	"flag"
	"fmt"
	"os"
)

func main() {
	// 带参数运行 = 命令行模式（批量/自测用）；不带参数 = 打开图形界面
	if len(os.Args) > 1 {
		os.Exit(runCLI(os.Args[1:]))
	}
	runGUI()
}

func runCLI(args []string) int {
	attachConsole() // Windows 下把输出接到调用它的命令行窗口（图形界面版默认没控制台）
	fs := flag.NewFlagSet("nc-split", flag.ContinueOnError)
	preset := fs.Int("preset", PresetToolChange, "分段规则: 0=T刀号+M06(默认) 1=T行 2=只认M06 3=关键词 4=正则")
	custom := fs.String("custom", "", "关键词或正则（preset=3/4 时用）")
	header := fs.Int("header", HeaderSeparate, "程序头处理: 0=单独一段(默认) 1=并入第一段")
	template := fs.String("template", "{序号}_{刀号}_{刀名}", "命名模板，可用 {序号} {刀号} {刀名} {原名}")
	folder := fs.String("folder", "{原名}_分割", "输出文件夹名，可用 {原名}")
	toolComment := fs.Bool("toolcomment", true, "换刀行前的刀具注释行归新段，刀名进文件名")
	clearFolder := fs.Bool("clear", false, "分割前清空输出文件夹里的旧文件")
	verify := fs.Bool("verify", true, "分割后校验拼回一致")
	wrap := fs.Bool("wrap", false, "另存单刀可上机包装版（默认关）")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "用法: G代码分割工具.exe [选项] <NC文件> <输出位置>")
		fmt.Fprintln(os.Stderr, "不带参数直接双击 = 打开图形界面。选项:")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if *preset < PresetToolChange || *preset > PresetRegex {
		fmt.Fprintln(os.Stderr, "失败: -preset 只能是 0 到 4（0=T刀号+M06 1=T行 2=只认M06 3=关键词 4=正则）")
		return 2
	}
	if *header != HeaderSeparate && *header != HeaderMerge {
		fmt.Fprintln(os.Stderr, "失败: -header 只能是 0（单独一段）或 1（并入第一段）")
		return 2
	}
	if *wrap {
		fmt.Fprintln(os.Stderr, "警告: 已开启单刀可上机包装版。包装版带原程序头、补程序号/O9xxx、换刀后补 G43 刀补，程序号可能与机床已有程序重号，刀补号按刀号假设。上机前必须逐个核对并空运行，确认无误再加工！")
	}
	if fs.NArg() != 2 {
		fs.Usage()
		return 2
	}
	opts := Options{
		InputPath:    fs.Arg(0),
		OutputDir:    fs.Arg(1),
		FolderName:   *folder,
		Preset:       *preset,
		Custom:       *custom,
		HeaderMode:   *header,
		NameTemplate: *template,
		ToolComment:  *toolComment,
		ClearFolder:  *clearFolder,
		Verify:       *verify,
		WrapSafe:     *wrap,
		Log:          func(s string) { fmt.Println(s) },
	}
	res, err := Split(opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, "失败:", err)
		return 1
	}
	fmt.Printf("完成: %d 把刀，共生成 %d 个分段文件，位置 %s\n", res.ToolCount, len(res.Files), res.OutFolder)
	return 0
}
