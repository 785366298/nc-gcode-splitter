#!/usr/bin/env python3
# 自测：用与 exe 相同的分割核心（Linux 版）跑样本，验证分段拼回与原文件逐字节一致。
import hashlib, os, shutil, subprocess, sys, time

HERE = os.path.dirname(os.path.abspath(__file__))
BIN = os.environ.get("NCSPLIT_BIN", "/tmp/ncsplit-test")
WORK = os.path.join(HERE, "work")
results = []

def check(name, ok, detail=""):
    results.append((name, ok, detail))
    print(("PASS " if ok else "FAIL ") + name + ((" | " + detail) if detail else ""))

def sha(b): return hashlib.sha256(b).hexdigest()

def run(args):
    p = subprocess.run([BIN] + args, capture_output=True, text=True)
    return p.returncode, p.stdout + p.stderr

def split_case(name, data: bytes, filename="sample.nc", extra=None, expect_files=None):
    d = os.path.join(WORK, name)
    shutil.rmtree(d, ignore_errors=True)
    os.makedirs(d)
    src = os.path.join(d, filename)
    with open(src, "wb") as f: f.write(data)
    out = os.path.join(d, "out"); os.makedirs(out)
    code, log = run((extra or []) + [src, out])
    if code != 0:
        check(name, False, f"exit={code} log={log.strip()[-300:]}")
        return None
    folders = [f for f in os.listdir(out) if not f.endswith('_切点清单.txt')]
    if len(folders) != 1:
        check(name, False, f"输出文件夹数={folders}")
        return None
    folder = os.path.join(out, folders[0])
    files = sorted(os.listdir(folder))
    concat = b"".join(open(os.path.join(folder, f), "rb").read() for f in files)
    ok = sha(concat) == sha(data)
    detail = f"文件={files} 拼回哈希{'一致' if ok else '不一致!'}"
    if expect_files is not None:
        ok = ok and files == expect_files
        detail += f" 期望={expect_files}"
    check(name, ok, detail)
    return folder, files

shutil.rmtree(WORK, ignore_errors=True)
os.makedirs(WORK)

# 1. 基础：程序头 + 3把刀（T01 M06 / T2M6 / N10 T03 M06带注释），GBK中文注释，CRLF，末尾无换行
lines = [
    "%", "O1234 (测试程序)", "G21 G17 G40 G49 G80",
    "(第一把刀 粗加工)", "T01 M06", "G90 G54 G00 X0 Y0", "G01 Z-5 F200",
    "M05", "T2M6", "G90 G54 G00 X10 Y10", ";这行注释里有 M06 不该切分",
    "N10 T03 M06 (精加工)", "G01 X20 F100", "M30",
]
data = "\r\n".join(lines).encode("gbk")  # 无末尾换行
r = split_case("01_基础GBK_CRLF无末尾换行", data,
               expect_files=["000_程序头.nc", "001_T01.nc", "002_T02.nc", "003_T03.nc"])
if r:
    folder, files = r
    seg2 = open(os.path.join(folder, "002_T02.nc"), "rb").read()
    check("01b_注释里的M06没误切", b"M06" in seg2 and seg2.startswith(b"T2M6"))

# 2. UTF-8 BOM + LF + 纯T行下一行M06 + 单独M06 + 程序头并入第一段
data = b"\xef\xbb\xbf" + (
    "%\nO2000\nT05\nM06\nG00 X1\nM05\nM06\nG00 X2\nM30\n").encode()
r = split_case("02_BOM纯T行_程序头并入", data, filename="bom.txt",
               extra=["-header", "1"],
               expect_files=["001_T05.txt", "002_换刀.txt"])
if r:
    folder, _ = r
    seg1 = open(os.path.join(folder, "001_T05.txt"), "rb").read()
    check("02b_BOM和程序头保留在第一段", seg1.startswith(b"\xef\xbb\xbf%\nO2000\nT05\nM06\n"))

# 3. 小写 t01 m06 + 注释括号里的 (T99 M06) 不切
data = "%\n( T99 M06 注释)\nt01 m06\nG00 X0\nt2 m6\nG00 X1\nM30\n".encode("gbk")
split_case("03_小写与注释假换刀", data,
           expect_files=["000_程序头.nc", "001_T01.nc", "002_T02.nc"])

# 4. 规则1：T行分段（无M06）
data = b"%\nT01\nG00 X0\nT02\nG00 X1\nM30\n"
split_case("04_规则_T行分段", data, extra=["-preset", "1"],
           expect_files=["000_程序头.nc", "001_T01.nc", "002_T02.nc"])

# 5. 规则3：关键词 TOOL CALL（Heidenhain 风格）
data = b"BEGIN PGM 1 MM\nTOOL CALL 1 Z S1000\nL X0 Y0\nTOOL CALL 2 Z S2000\nL X1 Y1\nEND PGM 1 MM\n"
split_case("05_规则_关键词", data, filename="hh.h", extra=["-preset", "3", "-custom", "TOOL CALL"],
           expect_files=["000_程序头.h", "001_分段.h", "002_分段.h"])

# 6. 规则4：正则 + 命名组刀号
data = b"%\n;TOOL=7\nG00 X0\n;TOOL=8\nG00 X1\nM30\n"
split_case("06_规则_正则命名组", data,
           extra=["-preset", "4", "-custom", r";TOOL=(?P<tool>\d+)"],
           expect_files=["000_程序头.nc", "001_T07.nc", "002_T08.nc"])

# 7. 没识别到换刀：应报错且不建输出文件夹
d = os.path.join(WORK, "07_无换刀"); os.makedirs(d)
src = os.path.join(d, "x.nc"); open(src, "wb").write(b"%\nG00 X0\nM30\n")
out = os.path.join(d, "out"); os.makedirs(out)
code, log = run([src, out])
check("07_无换刀报错且不建文件夹", code == 1 and os.listdir(out) == [] and "没有识别到" in log)

# 8. 空文件 / 文件不存在 / 正则写错
d = os.path.join(WORK, "08_错误处理"); os.makedirs(d)
empty = os.path.join(d, "empty.nc"); open(empty, "wb").close()
c1, l1 = run([empty, d])
c2, l2 = run([os.path.join(d, "不存在.nc"), d])
good = os.path.join(d, "g.nc"); open(good, "wb").write(b"T01 M06\nG00\n")
c3, l3 = run(["-preset", "4", "-custom", "([", good, d])
check("08_错误处理大白话", c1 == 1 and "空的" in l1 and c2 == 1 and "找不到" in l2 and c3 == 1 and "正则" in l3)

# 9. 覆盖同名 + 无关文件保留；清空选项删旧文件但留子文件夹
data = b"T01 M06\nG00 X0\nT02 M06\nG00 X1\n"
r = split_case("09_覆盖测试准备", data, expect_files=["001_T01.nc", "002_T02.nc"])
if r:
    folder, _ = r
    keep = os.path.join(folder, "别删我.txt"); open(keep, "w").write("keep")
    sub = os.path.join(folder, "子文件夹"); os.makedirs(sub)
    src = os.path.join(WORK, "09_覆盖测试准备", "sample.nc")
    out = os.path.join(WORK, "09_覆盖测试准备", "out")
    code, log = run([src, out])  # 默认：覆盖同名，无关保留
    check("09a_默认只覆盖同名", code == 0 and os.path.exists(keep) and "覆盖已有文件" in log)
    code, log = run(["-clear", src, out])
    check("09b_清空删旧文件留子文件夹", code == 0 and not os.path.exists(keep) and os.path.isdir(sub))

# 10. 同一把刀重复用 + 命名模板无序号：自动加 _2 不丢段
data = b"T01 M06\nG00 X0\nT01 M06\nG00 X1\n"
split_case("10_重名自动加后缀", data, extra=["-template", "{刀号}"],
           expect_files=["T01.nc", "T01_2.nc"])

# 11. 大文件约 60MB：20把刀，流式处理计时 + 哈希
d = os.path.join(WORK, "11_大文件"); os.makedirs(d)
src = os.path.join(d, "big.nc")
t0 = time.time()
with open(src, "wb") as f:
    f.write(b"%\nO9999 (BIG)\n")
    for tool in range(1, 21):
        f.write(f"T{tool:02d} M06\n".encode())
        chunk = b"G01 X123.456 Y-78.900 Z-12.345 F1500\n" * 2000
        for _ in range(42):  # 每把刀约 3MB
            f.write(chunk)
    f.write(b"M30\n")
size = os.path.getsize(src)
out = os.path.join(d, "out"); os.makedirs(out)
t0 = time.time()
code, log = run([src, out])
elapsed = time.time() - t0
folder = os.path.join(out, [f for f in os.listdir(out) if not f.endswith('_切点清单.txt')][0]) if code == 0 else None
files = sorted(os.listdir(folder)) if folder else []
h = hashlib.sha256()
for fn in files:
    with open(os.path.join(folder, fn), "rb") as f:
        for blk in iter(lambda: f.read(1 << 20), b""): h.update(blk)
orig = hashlib.sha256()
with open(src, "rb") as f:
    for blk in iter(lambda: f.read(1 << 20), b""): orig.update(blk)
check("11_大文件60MB", code == 0 and len(files) == 21 and h.hexdigest() == orig.hexdigest(),
      f"源文件{size/1024/1024:.1f}MB 分段{len(files)}个 耗时{elapsed:.2f}s 哈希{'一致' if h.hexdigest()==orig.hexdigest() else '不一致'}")
os.remove(src)  # 大样本不留着占地方，脚本可重新生成
if folder: shutil.rmtree(folder)


# 12. 刀具注释行归新段 + 文件名带刀名（GBK，Mastercam 风格）
lines = ["%", "O1", "(中刀 TOOL - 20 DIA. OFF. - 20 LEN. - 20 DIA. - 10.)",
         "N20T20M6", "G00 X0", "M01",
         "(中心钻 TOOL - 24 DIA. OFF. - 24 LEN. - 24 DIA. - 4.)",
         "N24T24M6", "G00 X1", "M30"]
data = ("\r\n".join(lines) + "\r\n").encode("gbk")
r = split_case("12_刀具注释归新段带刀名", data,
               expect_files=["000_程序头.nc", "001_T20_中刀.nc", "002_T24_中心钻.nc"])
if r:
    folder, _ = r
    seg1 = open(os.path.join(folder, "001_T20_中刀.nc"), "rb").read()
    head = open(os.path.join(folder, "000_程序头.nc"), "rb").read()
    check("12b_注释在新段首行不在程序头", seg1.startswith("(中刀".encode("gbk")) and b"TOOL" not in head)
# 关掉该选项时回到旧行为
split_case("12c_关选项注释归上一段", data, extra=["-toolcomment=false"],
           expect_files=["000_程序头.nc", "001_T20.nc", "002_T24.nc"])

# 13. 刀具注释后面不是换刀行：不挪位置
data = ("(中刀 TOOL - 20)\nG00 X0\nT01 M06\nG00 X1\n").encode("gbk")
split_case("13_注释后非换刀不挪", data,
           expect_files=["000_程序头.nc", "001_T01.nc"])

passed = sum(1 for _, ok, _ in results if ok)
print(f"\n共 {len(results)} 项，通过 {passed} 项")
sys.exit(0 if passed == len(results) else 1)
