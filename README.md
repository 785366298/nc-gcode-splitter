# CNC G代码分割工具

把 CNC 数控加工的 NC 程序按刀具分段切分：按原始顺序从上到下切，
不重排、不遗漏、不增删内容，编码（GBK / UTF-8 / BOM）和换行（CRLF / LF）逐字节原样保留。

Windows 单文件 exe，免安装、不用装运行库，双击就能用。

## 用法（三步）

1. 双击打开 exe，点「浏览」选 NC 文件（也可以把文件直接拖进窗口），输出位置会自动填源文件所在文件夹。
2. 参数一般不用改。
3. 点「开始分割」，分段放进新建的「原文件名_分割」文件夹，
   如 `000_程序头.NC`、`001_T20_中刀.NC`、`002_T24_中心钻.NC`。
   分割后自动校验：分段按顺序拼回去与原文件逐字节一致才报成功。原文件不动。

详细说明见 [docs/使用说明.md](docs/使用说明.md)，可先拿 [示例程序.nc](示例程序.nc) 试。

## 分段排序 / 合并（v1.5.0）

主窗口点「分段排序 / 合并…」打开独立窗口：左右两个列表框，把 NC 文件拖进任一列表，
按刀具拆成条目展示；条目可在同侧上下拖动排序、左右互相拖动。
「保存」按左右分配各拼成一个新文件（原名_左 / 原名_右，单侧为原名_重排），不覆盖原文件；
「另存为」自选路径和文件名（双侧自动加 _左/_右）。内容逐字节原样拼接。

## 默认分段规则

- 认换刀行：`T01 M06`、`T1M6`、`N20T20M6`、`N10 T03 M06`、单独 `M06`、小写、
  纯 T 行下一行 M06；注释里的 `(M06)`、`;M06` 不误切。
- 换刀行前的刀具说明注释（如 `(中刀 TOOL - 20 ...)`）归新段，刀名进文件名（可关）。
- 第一把刀之前的程序头默认单独一段（可改并入第一段）。
- 规则可换：T 行分段、只认 M06、自定义关键词、自定义正则；
  文件夹名、命名模板（`{序号}_{刀号}_{刀名}`）可改。
- 输出文件夹已存在时弹窗确认，默认只覆盖同名文件；勾选才清空旧文件。
- 大文件流式处理（59MB 约 0.4 秒），界面有进度条不假死。
- 也支持命令行模式：`G代码分割工具.exe [选项] <NC文件> <输出位置>`，不带参数双击是图形界面。

## 下载 exe

到本仓库的 Releases 页面下载 `nc-gcode-splitter.exe`（下载后可改名为 G代码分割工具.exe）（Windows 64 位）。

## 从源码编译

需要 Go。源码在 `src/`，分割核心 `split.go` 与界面无关，Windows/Linux 共用。

```bash
cd src
# 生成图标和界面样式资源（Windows 版需要）
python3 make_icon.py
go run github.com/akavel/rsrc@latest -manifest app.manifest -ico app.ico -o rsrc_windows_amd64.syso
# 交叉编译 Windows exe
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -H windowsgui" -o ../G代码分割工具.exe .
```

自测（Linux/macOS/Windows 均可跑核心逻辑）：

```bash
cd src && go build -o /tmp/ncsplit-test . && cd .. && python3 tests/run_tests.py
```

19 项自测，每项验证分段拼回与原文件哈希一致，报告见
[tests/测试报告.md](tests/测试报告.md)。GitHub Actions 会在每次推送时自动跑自测并编译 exe，
打 `v*` 标签时自动发布 Release。

## 同类工具调研

见 [docs/GitHub同类工具调研.md](docs/GitHub同类工具调研.md)。
