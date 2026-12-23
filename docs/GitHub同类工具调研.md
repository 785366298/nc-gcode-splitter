# GitHub 同类工具调研（2026-12-23）

结论：有同类，但没有一个和本工具完全重合——中文界面 Windows 单文件 exe、
按刀具分段、逐字节保真不改内容、可改分段规则、分割后校验拼回一致，这个组合没找到现成的。

## 最接近的

1. **Fenrus GcodeSplit**（GitHub Pages 网页工具）
   https://fenrus75.github.io/FenrusCNCtools/javascript/gcodesplit.html
   - 按刀具/刀路把 gcode 切成一刀一个文件，浏览器本地运行不上传。
   - 局限：英文网页、为 Carbide Create / Shapeoko 的 Advanced V-Carve 场景做的，
     认的是它那套刀路标记；有论坛反馈新版 Carbide Motion 导出的文件它认不出来；
     不是 exe，规则不能改，编码/换行保真和校验没提。

2. **GCodeClean**（GitHub: md8n/GCodeClean，后续 aersida/GCodeClean）
   https://github.com/md8n/GCodeClean
   - 命令行工具，有 Windows 版；clean/split/merge 三个命令，
     split 把文件切成一条条切削路径的小文件，merge 还能重排顺序减空走。
   - 局限：英文命令行、面向 Maslow/GRBL 爱好者机；它会改写优化 G 代码
     （删冗余行、改圆弧等），不是原样切分；split 要先 clean 注入标记注释；
     早期只支持单刀。适合想优化刀路的人，不适合「原样按刀分段」。

3. **spresse1/gcode-splitter**（GitHub）
   https://github.com/spresse1/gcode-splitter
   - Python 小脚本，把 gcode 切成几部分。
   - 局限：3D 打印场景（按层高切、换料/断电续打），不是 CNC 按刀具切，要装 Python 跑脚本。

## 相关但不是一回事

- **OpenSpindle**（github.com/didlawowo/openspindle）：Makera Z1 专用桌面软件，
  能把 NC 按刀具/刀路拆成工序，但绑定那台机器，还是 Alpha 版。
- **FreazyKam / Carvepath 等 CAM**：导出时可「一次换刀一个文件」，
  但那是生成 G 代码时分，不是拿现成 NC 文件来切。
- **按时长分割的网页工具**（kglwoodshop.hu）：按加工分钟数切段，
  每段自动加抬刀/回原点/程序头尾——会改内容，和「不增不删」相反；
  不过「每段加安全头尾」这个思路以后可做成可选功能。
- 中文关键词（NC文件分割/G代码分割/数控程序分割）没搜到成型的开源工具。

## 本工具的差异点（对照下来）

- 中文界面、Windows 单文件 exe 免安装、拖拽选文件；
- 默认认 T刀号+M06 等多种换刀写法，注释里的 M06 不误切，规则可换/自定义关键词/正则；
- 逐字节保真（GBK/UTF-8/BOM、换行、末尾无换行），不重排不增删；
- 程序头单独一段或并入第一段可选；命名模板、输出文件夹、覆盖确认；
- 分割后自动校验拼回与原文件一致；大文件流式处理带进度。
