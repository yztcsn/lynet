#Requires -RunAsAdministrator
<#
  lynet C++ 一键安装（自动向服务端领取网络密钥，虚拟 IP 由服务端注册时分配）
  用法：右键 install.bat 以管理员运行；或
        powershell -ExecutionPolicy Bypass -File install.ps1 -Server YOUR_SERVER_IP:7788
#>
param(
    [string]$Server = "YOUR_SERVER_IP:7788",
    [string]$Secret = "",
    [string]$Name = "",
    [string]$Iface = "lynet",
    [int]$UdpPort = 7789,
    [int]$Mtu = 1400,
    [switch]$NoStart
)

$ErrorActionPreference = 'Stop'
# C++ 客户端的 status 输出是 UTF-8，修正控制台编码避免中文乱码
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
$OutputEncoding = [System.Text.Encoding]::UTF8
function Step($m) { Write-Host "[lynet-cpp] $m" -ForegroundColor Green }
function Warn($m) { Write-Host "[lynet-cpp] WARN: $m" -ForegroundColor Yellow }
function Fail($m) { Write-Host "[lynet-cpp] ERROR: $m" -ForegroundColor Red; exit 1 }

$root = Split-Path -Parent $MyInvocation.MyCommand.Path
$srcDir = $root
if (-not (Test-Path (Join-Path $srcDir 'lynet-cpp.exe'))) { $srcDir = Join-Path $root 'dist' }
if (-not (Test-Path (Join-Path $srcDir 'lynet-cpp.exe'))) { Fail "找不到 lynet-cpp.exe（install.ps1 需与 dist 内容放在一起）" }

$installDir = Join-Path $env:ProgramFiles 'lynet-cpp'
$dataBase = $env:ProgramData
if (-not $dataBase) { $dataBase = 'C:\ProgramData' }
$cfgDir = Join-Path $dataBase 'lynet'
$cfg = Join-Path $cfgDir 'lynet.json'
$taskName = 'lynet-cpp'
$exe = Join-Path $installDir 'lynet-cpp.exe'

# 服务器地址只给 IP 时补默认端口
if ($Server -notmatch ':') { $Server = "$Server`:7788" }

# 1) 复制程序与依赖
New-Item -ItemType Directory -Force -Path $installDir, $cfgDir | Out-Null
Stop-Process -Name 'lynet-cpp' -Force -ErrorAction SilentlyContinue | Out-Null
Disable-ScheduledTask -TaskName $taskName -ErrorAction SilentlyContinue | Out-Null
Copy-Item -Path (Join-Path $srcDir '*') -Destination $installDir -Force
Step "程序已安装到 $installDir"

# 快捷命令：安装目录写入系统 PATH，并生成 lynet / lynetc 两个包装脚本。
#    可执行文件本身叫 lynet-cpp.exe，包装脚本让命令行可以直接敲 `lynet status`。
#    不带参数时等价于 `lynet status` 并暂停等待按键——否则从 Win+R / 开始菜单运行时
#    窗口会在输出后立刻关闭，看起来"一闪而过"。
#    lynetc 用于同时装了 Go 版（PATH 里已有 lynet.exe）时明确调用 C++ 客户端。
#    包装脚本里切换控制台代码页到 65001，否则中文输出在 GBK 窗口下是乱码。
$shimBody = @'
@echo off
setlocal enabledelayedexpansion
for /f "tokens=2 delims=:" %%a in ('chcp') do set "_cp=%%a"
chcp 65001 >nul
rem Read-only queries (peers/status/ip/version/help/diag, and no-arg=status) pause
rem on exit, so running them from a shortcut / double-click does not flash away.
rem Action commands (start/stop/restart/run) must not pause.
set "_cmd=%~1"
if "%_cmd%"=="" set "_cmd=status"
set "_pause=0"
for %%c in (status st peers ls ip myip version -v --version help -h --help diag) do (
  if /i "%_cmd%"=="%%c" set "_pause=1"
)
if "%~1"=="" (
  "%~dp0lynet-cpp.exe" status
  echo.
  echo   usage: lynet [run^|start^|stop^|restart^|status^|peers^|ip^|version^|help]
  echo.
) else (
  "%~dp0lynet-cpp.exe" %*
)
set "_rc=!ERRORLEVEL!"
if "%_pause%"=="1" (
  echo.
  pause
)
chcp %_cp% >nul
exit /b %_rc%
'@
$shimBody = $shimBody -replace "`r?`n", "`r`n"
foreach ($n in @('lynet', 'lynetc')) {
    [IO.File]::WriteAllText((Join-Path $installDir "$n.cmd"), $shimBody, (New-Object Text.ASCIIEncoding))
}

# 开始菜单入口：Windows 搜索框输入 lynet 就能直接打开状态窗口。
# 用 .cmd 而不是 .lnk —— 创建 lnk 需要 WScript.Shell COM，部分受限环境会被拦；
# 开始菜单目录下的 .cmd 同样能被搜索命中并直接运行。
try {
    $startMenuDir = Join-Path $env:ProgramData 'Microsoft\Windows\Start Menu\Programs'
    New-Item -ItemType Directory -Force -Path $startMenuDir | Out-Null
    $menuBody = "@echo off`r`nchcp 65001 >nul`r`ntitle lynet`r`n`"$exe`" status`r`necho.`r`npause`r`n"
    [IO.File]::WriteAllText((Join-Path $startMenuDir 'lynet.cmd'), $menuBody, (New-Object Text.UTF8Encoding($false)))
    Step "已在开始菜单创建 lynet 入口（搜索 lynet 即可打开）"
} catch {
    Warn "开始菜单入口创建失败：$($_.Exception.Message)"
}

$machinePath = [Environment]::GetEnvironmentVariable('Path', 'Machine')
if (-not $machinePath) { $machinePath = '' }
$already = $machinePath -split ';' | Where-Object { $_ -and $_.TrimEnd('\') -ieq $installDir.TrimEnd('\') }
if (-not $already) {
    $trimmed = $machinePath.TrimEnd(';')
    $newPath = if ($trimmed) { "$trimmed;$installDir" } else { $installDir }
    [Environment]::SetEnvironmentVariable('Path', $newPath, 'Machine')
    Step "已将 $installDir 加入系统 PATH（新开的命令行窗口生效）"
} else {
    Step "$installDir 已在系统 PATH 中"
}
# 让当前会话立即可用，安装末尾的自检也能走短命令
$env:Path = "$env:Path;$installDir"

# 2) 配置：已有配置保留；新配置自动向服务端 /api/join 领取密钥
if (-not (Test-Path $cfg)) {
    $join = $null
    if (-not $Secret) {
        $joinUrl = "http://$Server/api/join"
        Step "正在从 $joinUrl 自动获取网络配置 ..."
        try {
            $join = Invoke-RestMethod -Uri $joinUrl -TimeoutSec 10 -UseBasicParsing
        } catch {
            Warn "自动获取失败：$($_.Exception.Message)"
        }
        if ($join -and $join.secret) {
            $Secret = $join.secret
            Step "已自动领取网络密钥"
        }
    }
    if (-not $Secret) { $Secret = Read-Host "请输入网络密钥（服务端关闭了 open_join 时需手动输入）" }
    if (-not $Secret) { Fail "没有网络密钥，无法注册到 $Server" }
    if (-not $Name) { $Name = $env:COMPUTERNAME }

    $cfgObj = [ordered]@{
        server       = $Server
        secret       = $Secret
        name         = $Name
        iface        = $Iface
        mtu          = $Mtu
        listen       = $UdpPort
        mode         = 'tun'
        raw_mode     = $true
        fast_mode    = $true
        no_tray      = $true
        socks        = '127.0.0.1:11080'
        control      = '127.0.0.1:11079'
        forwards     = @()
        lan_networks = @()
        blocked_ports = @(9993)
    }
    if ($join -and $join.cidr) { $cfgObj['cidr'] = $join.cidr }
    [IO.File]::WriteAllText($cfg, ($cfgObj | ConvertTo-Json -Depth 6), (New-Object Text.UTF8Encoding($false)))
    Step "配置已写入 $cfg（节点名 $Name，虚拟 IP 将在注册时由服务端分配）"
} else {
    Step "检测到已有配置，保留：$cfg"
}

# 3) 防火墙：先建与网卡无关的规则。
#    关键：虚拟网卡规则的 InterfaceAlias 过滤必须在网卡出现后才能建，
#    全新机器上此时 lynet 还不存在，提前建会静默失败，导致装完 ping 不通对端。
try {
    Remove-NetFirewallRule -DisplayName 'lynet-cpp*' -ErrorAction SilentlyContinue | Out-Null
    New-NetFirewallRule -DisplayName 'lynet-cpp' -Direction Inbound -Program $exe -Action Allow -Profile Any -ErrorAction SilentlyContinue | Out-Null
    New-NetFirewallRule -DisplayName 'lynet-cpp-udp' -Direction Inbound -Protocol UDP -LocalPort $UdpPort -Action Allow -Profile Any -ErrorAction SilentlyContinue | Out-Null
    # ICMPv4 Echo：全新系统默认拦截入站 ping，不显式放行则对端 ping 不通本机
    New-NetFirewallRule -DisplayName 'lynet-cpp-icmp' -Direction Inbound -Protocol ICMPv4 -IcmpType 8 -Action Allow -Profile Any -ErrorAction SilentlyContinue | Out-Null
    Step "防火墙已放行（程序 / UDP $UdpPort / ICMP）"
} catch {
    Warn "防火墙规则设置失败（可稍后手动添加）：$($_.Exception.Message)"
}

# 4) SYSTEM 计划任务：开机自启、崩溃自动重启
$action = New-ScheduledTaskAction -Execute $exe -Argument 'run' -WorkingDirectory $installDir
# 开机触发 + 每 5 分钟无限重复：配合 MultipleInstances IgnoreNew 充当守护。
# 进程意外退出（强杀/崩溃）后下一次重复会重新拉起；进程仍在则忽略，不重复启动。
# 仅靠 RestartCount/RestartInterval 不够：它只在任务以失败退出码结束时生效。
$triggerBoot = New-ScheduledTaskTrigger -AtStartup
$triggerRep  = New-ScheduledTaskTrigger -Once -At (Get-Date).AddSeconds(10) -RepetitionInterval (New-TimeSpan -Minutes 5)
$principal = New-ScheduledTaskPrincipal -UserId 'SYSTEM' -LogonType ServiceAccount -RunLevel Highest
$settings = New-ScheduledTaskSettingsSet -ExecutionTimeLimit 0 -RestartCount 3 -RestartInterval (New-TimeSpan -Minutes 1) -MultipleInstances IgnoreNew
Register-ScheduledTask -TaskName $taskName -Action $action -Trigger @($triggerBoot, $triggerRep) -Principal $principal -Settings $settings -Force | Out-Null
Step "已注册开机自启 + 每 5 分钟守护任务 $taskName（SYSTEM）"

# 5) 启动并验证：必须等到网卡真正出现并配上地址，再补网卡专属防火墙规则
if (-not $NoStart) {
    Start-ScheduledTask -TaskName $taskName

    # 首次运行时 Wintun 要装驱动，网卡可能十几秒后才出现。
    # 关键：Wintun 适配器的 FriendlyName 实际是 "<Iface> Tunnel"，
    # 用 Get-NetAdapter -Name $Iface 精确匹配会找不到，导致网络分类与网卡防火墙规则被跳过，
    # 网卡停留在 Public（入站全拦）——这正是 Windows 节点互相访问不了的原因之一。
    $adapter = $null
    $realIface = $Iface
    for ($i = 0; $i -lt 40; $i++) {
        $adapter = Get-NetAdapter -Name "$Iface*" -ErrorAction SilentlyContinue | Select-Object -First 1
        if ($adapter) { $realIface = $adapter.Name }
        if ($adapter -and $adapter.Status -eq 'Up') { break }
        Start-Sleep -Seconds 1
    }

    if (-not $adapter) {
        Warn "虚拟网卡 $Iface* 未出现（Wintun 驱动可能需要重启，或以管理员手动运行一次 '& '$exe' run'）"
        $realIface = "$Iface Tunnel"
    } else {
        Step "虚拟网卡 $realIface 已就绪"

        # 全新网卡默认被划入 Public（公用网络），入站全拦；改为 Private
        try {
            Set-NetConnectionProfile -InterfaceAlias $realIface -NetworkCategory Private -ErrorAction SilentlyContinue
            Step "已将 $realIface 归类为专用网络（放行内网入站）"
        } catch {
            Warn "设置网络分类失败（可手动在『网络和共享中心』改为专用）：$($_.Exception.Message)"
        }

        # 现在网卡存在了，补上绑定接口的入站放行规则
        try {
            New-NetFirewallRule -DisplayName 'lynet-cpp-tun' -Direction Inbound -InterfaceAlias $realIface -Action Allow -Profile Any -ErrorAction SilentlyContinue | Out-Null
            Step "已放行虚拟网卡 $realIface 的入站流量"
        } catch {
            Warn "虚拟网卡防火墙规则创建失败：$($_.Exception.Message)"
        }
    }

    # 验证网卡实际 IP（不是 status.json 里服务端分配的值）
    Start-Sleep -Seconds 3
    $actualIp = $null
    $addr = Get-NetIPAddress -AddressFamily IPv4 -InterfaceAlias $realIface -ErrorAction SilentlyContinue | Select-Object -First 1
    if ($addr) { $actualIp = $addr.IPAddress }
    & $exe status
    $ip = (& $exe ip 2>$null | Select-Object -First 1)
    if ($actualIp) {
        Step "网卡实际地址：$actualIp"
        if ($ip -and $actualIp -ne $ip.Trim()) {
            Warn "网卡地址 $actualIp 与服务端分配 $($ip.Trim()) 不一致，请检查日志"
        }
    } else {
        Warn "网卡 $Iface 没有 IPv4 地址——这正是无法访问其他客户端的原因，请检查客户端日志"
    }

    # 主动挑一个在线对端 ping，直接验证"能不能访问其他客户端"（防火墙全关时尤其有用）
    # 注意：只能解析 status.json。客户端的 `status` 命令输出是中文文本，
    # 直接交给 ConvertFrom-Json 会抛终止错误（Invalid JSON primitive: 节点名称），
    # 导致整个自检被 catch 跳过——务必不要改回解析 CLI 文本。
    try {
        $statusFile = Join-Path $cfgDir 'status.json'
        $raw = Get-Content $statusFile -Raw -ErrorAction SilentlyContinue
        if (-not $raw) { throw "读不到 $statusFile（客户端可能还没写入状态）" }
        $statusObj = $raw | ConvertFrom-Json
        if ($statusObj.tun_ready -eq $false) {
            Warn "客户端报告『网卡未就绪』——虚拟网络不可用，请检查 Wintun 驱动（首次安装可能需要重启）"
        }
        # 优先挑已直连的对端；没有直连节点时退回任意在线节点
        $peer = $statusObj.peers | Where-Object { $_.online -eq $true -and $_.direct -eq $true } | Select-Object -First 1
        if (-not $peer) { $peer = $statusObj.peers | Where-Object { $_.online -eq $true } | Select-Object -First 1 }
        if ($peer) {
            $peerIp = $peer.ip
            $ping = ping -n 2 -w 1500 $peerIp 2>&1 | Out-String
            if ($ping -match 'TTL=') {
                Step "连通性自检：ping $peerIp 成功（可以访问其他客户端）"
            } else {
                Warn "连通性自检：ping $peerIp 失败！对端地址=$($peer.endpoint)，直连=$($peer.direct)"
                Warn "请把 '& '$exe' status' 与 '& '$exe' peers' 的输出发给维护者"
            }
        } else {
            Warn "连通性自检：status.json 里没有在线对端，请稍后再试"
        }
    } catch {
        Warn "连通性自检跳过：$($_.Exception.Message)"
    }
}

Write-Host ""
Write-Host "  安装目录：$installDir" -ForegroundColor Cyan
Write-Host "  配置文件：$cfg" -ForegroundColor Cyan
Write-Host "  快捷命令：lynet status | peers | ip | restart（已加入 PATH，新开窗口生效）" -ForegroundColor Cyan
Write-Host "  命令别名：lynetc（与 Go 版共存时用于指定 C++ 客户端）" -ForegroundColor Cyan
Write-Host "  卸载：右键 uninstall.bat 以管理员运行（彻底清理加 -RemoveConfig）" -ForegroundColor Cyan
Write-Host ""
Step "安装完成"
