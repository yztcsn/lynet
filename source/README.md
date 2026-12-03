# lynet 源码 / Source code / Исходный код

本目录包含 lynet 的完整源码。**出于安全考虑，已移除原作者公网服务器 IP 与默认网络密钥**，所有需要填写服务器地址的地方统一使用占位符 `YOUR_SERVER_IP`（Windows 安装包中对应 `SERVER=你的服务器IP:7788`）。源码不含任何编译产物或私有数据。

This directory contains the complete lynet source code. **The author's public server IP and default network secret have been removed for security**; every place that needs a server address uses the placeholder `YOUR_SERVER_IP` (in Windows installers: `SERVER=your-server-ip:7788`). No binaries or private data are included.

В этой папке находятся полные исходники lynet. **Публичный IP-адрес сервера автора и стандартный ключ сети удалены из соображений безопасности**; все места, где нужен адрес сервера, используют заполнитель `YOUR_SERVER_IP` (в установщиках Windows: `SERVER=IP-вашего-сервера:7788`). Бинарных файлов и приватных данных нет.

## 目录结构 / Layout / Структура

| 路径 | 内容 |
| --- | --- |
| `go/` | Go 版服务端与客户端完整源码（cmd、internal、deploy、build.ps1、go.mod） |
| `cpp/` | C++ 版 Windows 客户端源码（src、安装/卸载脚本、build.bat） |
| `android/` | Android 客户端完整源码（VpnService、协议、加密、UI、Gradle 工程） |

- **Go 服务端**：`go/cmd/lynet-server/`；**Go 客户端**：`go/cmd/lynet/` 与 `go/internal/`。
- **C++ 客户端**：`cpp/src/main.cpp` 等。

## 编译 / Build / Сборка

### Go（需要 Go 1.21+）

```bash
cd go
go build -trimpath -ldflags "-s -w" -o lynet-server ./cmd/lynet-server
go build -trimpath -ldflags "-s -w" -o lynet ./cmd/lynet
```

Windows 下可直接运行 `build.ps1`（自动交叉编译 Linux amd64/arm64 与 Windows amd64，并使用 `-s -w` 减小体积）。
On Windows run `build.ps1` (cross-compiles Linux amd64/arm64 and Windows amd64 with `-s -w`).
В Windows запустите `build.ps1` (кросс-компиляция Linux amd64/arm64 и Windows amd64 с `-s -w`).

### C++（Windows，MinGW-w64）

`cpp/build.bat` 会检测 MinGW64 并编译 `main.cpp / crypto.cpp / stream.cpp / proxy.cpp / ctl.cpp`。
编译前请准备：

- MinGW-w64（g++ 支持 C++17）
- `libsodium.dll`、`vcruntime140.dll`（放在 `cpp/` 根目录，构建脚本会嵌入 EXE）
- `wintun.dll`（Windows 虚拟网卡驱动，随发布包提供）
- 源码中 `src/main.cpp` 的默认 server 是占位符，请把 `YOUR_SERVER_IP:7788` 改成你的服务端地址，或由安装脚本写入 `lynet.json`

## 部署 / Deploy / Развёртывание

编译完成后，推荐直接使用本仓库 Release 中的一键安装包：服务端 `bash install.sh server`，客户端把 `install.bat` 中的 `SERVER` 改成你的服务器 IP 后双击安装。
After building, the one-click installers from the Releases page are recommended: `bash install.sh server` on the server, and edit `SERVER` in the client `install.bat` before double-clicking.
После сборки рекомендуется использовать установщики из раздела Releases: `bash install.sh server` на сервере и правка `SERVER` в `install.bat` клиента перед запуском.
