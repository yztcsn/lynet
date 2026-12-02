# 构建 lynet 客户端与服务端发布包
$ErrorActionPreference = "Stop"
$root = Split-Path -Parent $MyInvocation.MyCommand.Path
Set-Location $root

$ldflags = "-s -w"
$dist = Join-Path $root "dist"
$linux = Join-Path $dist "linux"
$win = Join-Path $dist "windows"
$winh = Join-Path $dist "windows-headless"
New-Item -ItemType Directory -Force -Path $linux, $win, $winh | Out-Null

Write-Host "构建 Linux amd64 ..."
$env:GOOS = "linux"; $env:GOARCH = "amd64"; $env:CGO_ENABLED = "0"
go build -trimpath -ldflags $ldflags -o "$linux\lynet-linux-amd64" .\cmd\lynet
go build -trimpath -ldflags $ldflags -o "$linux\lynet-server-linux-amd64" .\cmd\lynet-server

Write-Host "构建 Linux arm64 ..."
$env:GOARCH = "arm64"
go build -trimpath -ldflags $ldflags -o "$linux\lynet-linux-arm64" .\cmd\lynet
go build -trimpath -ldflags $ldflags -o "$linux\lynet-server-linux-arm64" .\cmd\lynet-server

Write-Host "构建 Windows amd64 ..."
$env:GOOS = "windows"; $env:GOARCH = "amd64"; $env:CGO_ENABLED = "0"
go build -trimpath -ldflags $ldflags -o "$win\lynet.exe" .\cmd\lynet

Copy-Item "deploy\install.sh" $linux -Force
Copy-Item "deploy\uninstall.sh" $linux -Force
Copy-Item "deploy\windows\*" $win -Force
Copy-Item "third_party\wintun\bin\amd64\wintun.dll" $win -Force
Copy-Item "$win\lynet.exe", "$win\wintun.dll" $winh -Force
Copy-Item "deploy\windows-headless\*" $winh -Force
$readme = @(
  "lynet 1.0.0 - 自建异地虚拟局域网",
  "",
  "服务端（Linux 公网服务器，root 执行）:",
  "  bash install.sh server              # 自动生成网络密钥",
  "  bash install.sh server -k <密钥>    # 指定网络密钥",
  "  bash uninstall.sh                   # 卸载",
  "",
  "Linux 客户端:",
  "  bash install.sh client -s <服务器IP:7788> -k <密钥> -n <节点名>",
  "  lynet start | lynet stop | lynet restart | lynet status | lynet peers",
  "",
  "",
  "服务端 Web 管理: http://<服务器IP>:19999  （首次打开时创建管理员账户）",
  "  可重命名节点、重新分配虚拟 IP、禁用/删除节点。数据只做信令与地址交换，不转发流量。",
  "",
  "Windows 客户端:",
  "  右键 install.bat 以管理员身份运行，按提示输入服务器地址与密钥；",
  "  windows 版常驻托盘（开机登录自启，无窗口）；windows-headless 版无托盘无界面，以 SYSTEM 计划任务开机自启。",
  "  命令行：lynet start | stop | restart | status | peers | ip",
  "  直接输入 lynet 可进入 CLI 交互界面。",
  "  默认使用 wintun 虚拟网卡（网卡名 lynet），装完即可直接 ping/ssh 10.88.x.y，无需代理。",
  "",
  "默认参数（可用 lynet.json 修改）:",
  "  fast_mode = true   载荷不加密，仅对 20 字节报文头做掩码隐藏 + AES-GCM 认证；双方都声明支持才启用，",
  "                     与旧版节点混跑时自动退回全加密。设为 false 恢复全程加密。",
  "  blocked_ports      默认 [9993]，阻止底层 ZeroTier 流量经 lynet 隧道形成环路；写 [] 关闭。",
  "  raw_mode = true    双方协商后使用 24 字节明文头，完全放弃加密/认证；写 false 恢复加密。",
  "  纯 P2P：服务端不转发任何数据，打洞失败即不通，不存在中继模式。",
  "",
  "Linux 客户端命令: lynet start | stop | restart | status | peers | ip  （systemd 开机自启，TUN 模式 lynet0）"
)
Set-Content -Path "$dist\README.txt" -Value $readme -Encoding UTF8

Write-Host "打包 zip ..."
Remove-Item "$dist\lynet-linux-amd64.zip", "$dist\lynet-windows-amd64.zip", "$dist\lynet-linux-arm64.zip" -ErrorAction SilentlyContinue
Compress-Archive -Path "$linux\*" -DestinationPath "$dist\lynet-linux-amd64.zip" -Force
Compress-Archive -Path "$win\*" -DestinationPath "$dist\lynet-windows-amd64.zip" -Force
Compress-Archive -Path "$winh\*" -DestinationPath "$dist\lynet-windows-headless-amd64.zip" -Force

# 每次构建都把最终二进制同步保存到本地 build 目录，避免只留在 dist 里找不到。
$build = Join-Path $root "build"
New-Item -ItemType Directory -Force -Path $build | Out-Null
Copy-Item "$linux\lynet-linux-amd64", "$linux\lynet-linux-arm64", "$linux\lynet-server-linux-amd64", "$linux\lynet-server-linux-arm64" $build -Force
Copy-Item "$win\lynet.exe" "$build\lynet.exe" -Force
$env:GOOS = "windows"; $env:GOARCH = "amd64"; $env:CGO_ENABLED = "0"
go build -trimpath -ldflags $ldflags -o "$build\lynet-server.exe" .\cmd\lynet-server

Get-ChildItem $dist | Select-Object Name, Length | Format-Table -AutoSize
Write-Host "完成: $dist （二进制同时保存在 $build）"
