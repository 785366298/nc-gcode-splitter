#!/bin/bash
# 本地重新编译 Windows exe（Linux/macOS 交叉编译）。产物在仓库根目录。
set -e
cd "$(dirname "$0")"
python3 make_icon.py
go run github.com/akavel/rsrc@latest -manifest app.manifest -ico app.ico -o rsrc_windows_amd64.syso
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -H windowsgui" -o ../G代码分割工具.exe .
echo "已生成 ../G代码分割工具.exe"
