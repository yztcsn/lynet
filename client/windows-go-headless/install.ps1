# Eset Update Network Windows headless client installer (run install.bat as Administrator)
# 全程无界面、无托盘、无需交互：以 SYSTEM 计划任务开机自启，节点名自动取计算机名。
param(
    [string]$Server = "47.108.48.69:7788",
    [string]$Secret = "",
    [int]$UdpPort = 7789,
    [switch]$NoStart,
    [switch]$KeepIdentity
)

$ErrorActionPreference = "Stop"
$InstallDir = Join-Path $env:ProgramFiles "Eset Update Network"
$DataDir = Join-Path $env:ProgramData "Eset Update Network"
$Exe = Join-Path $InstallDir "Eset Update Network.exe"
$Cfg = Join-Path $DataDir "Eset Update Network.json"
$TaskName = "Eset Update Network"

function Step($m) { Write-Host "[Eset Update Network] $m" -ForegroundColor Green }
function Fail($m) { Write-Host "[Eset Update Network] ERROR: $m" -ForegroundColor Red; exit 1 }
function Invoke-Native($exe, [string[]]$args2) {
    $ErrorActionPreference = "Continue"
    & $exe @args2 2>&1 | Out-Null
}

$id = [Security.Principal.WindowsIdentity]::GetCurrent()
$principal = New-Object Security.Principal.WindowsPrincipal($id)
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    Fail "Administrator privileges required. Right-click install.bat and Run as administrator."
}

$srcExe = Join-Path $PSScriptRoot "Eset Update Network.exe"
if (-not (Test-Path $srcExe)) { $srcExe = Join-Path (Split-Path $PSScriptRoot -Parent) "Eset Update Network.exe" }
if (-not (Test-Path $srcExe)) { Fail "Eset Update Network.exe not found next to install.bat" }
$srcDll = Join-Path $PSScriptRoot "wintun.dll"
if (-not (Test-Path $srcDll)) { $srcDll = Join-Path (Split-Path $PSScriptRoot -Parent) "wintun.dll" }

New-Item -ItemType Directory -Force -Path $InstallDir, $DataDir | Out-Null
Step "Installing to $InstallDir"
Stop-Process -Name Eset Update Network -Force -ErrorAction SilentlyContinue
Invoke-Native schtasks @("/End", "/TN", $TaskName)
Invoke-Native schtasks @("/Delete", "/TN", $TaskName, "/F")
Remove-ItemProperty -Path "HKCU:\Software\Microsoft\Windows\CurrentVersion\Run" -Name "Eset Update Network" -ErrorAction SilentlyContinue
Start-Sleep -Milliseconds 500
Copy-Item $srcExe $Exe -Force
if (Test-Path $srcDll) { Copy-Item $srcDll (Join-Path $InstallDir "wintun.dll") -Force }
else { Write-Host "[Eset Update Network] WARNING: wintun.dll missing, TUN will not work" -ForegroundColor Yellow }

# 网络密钥不内置在安装包里：优先走 /api/join 自动领取，失败则要求显式传入。
if (-not $Secret) {
    $joinUrl = "http://$Server/api/join"
    Step "Fetching network config from $joinUrl ..."
    try {
        $join = Invoke-RestMethod -Uri $joinUrl -TimeoutSec 10 -UseBasicParsing
    } catch {
        Write-Host "[Eset Update Network] WARN: auto-fetch failed: $($_.Exception.Message)" -ForegroundColor Yellow
    }
    if ($join -and $join.secret) {
        $Secret = $join.secret
        Step "Network secret auto-obtained"
    }
}
if (-not $Secret) { Fail "No network secret: server did not return one; supply -Secret <网络密钥>" }

# config: 默认保留现有配置（cidr / forwards / lan_networks 等），仅覆盖必要字段。
$hadCfg = Test-Path $Cfg
$idFile = Join-Path $DataDir "identity.json"
# -KeepIdentity：明确保留旧节点身份；全新安装（-KeepIdentity 未指定且无旧配置）不复用残留身份。
if (-not $KeepIdentity -and -not $hadCfg -and (Test-Path $idFile)) { Remove-Item $idFile -Force }
$oldCfg = $null
if ($hadCfg) {
    try { $oldCfg = Get-Content -LiteralPath $Cfg -Raw -Encoding UTF8 | ConvertFrom-Json }
    catch {
        Write-Host "[Eset Update Network] WARN: 旧配置解析失败，将重新生成: $($_.Exception.Message)" -ForegroundColor Yellow
        $oldCfg = $null
    }
}
if ($oldCfg) {
    $oldCfg.server = $Server
    $oldCfg.secret = $Secret
    $oldCfg.name = $env:COMPUTERNAME
    $oldCfg.mode = "tun"
    $oldCfg.iface = "Eset Update Network"
    $oldCfg.listen = [int]$UdpPort
    $oldCfg.no_tray = $true
    # 必须写无 BOM 的 UTF-8：Go 的 encoding/json 不接受文件开头的 BOM。
    $json = $oldCfg | ConvertTo-Json -Depth 20
    [System.IO.File]::WriteAllText($Cfg, $json, (New-Object System.Text.UTF8Encoding($false)))
    Step "Config upgraded in place (cidr/forwards preserved): node name = $env:COMPUTERNAME"
} else {
    Invoke-Native $Exe @("-config", $Cfg, "init", "-server", $Server, "-secret", $Secret,
                         "-name", $env:COMPUTERNAME, "-mode", "tun", "-iface", "Eset Update Network",
                         "-notray", "-listen", "$UdpPort")
}
if (-not (Test-Path $Cfg)) { Fail "Failed to write config to $Cfg" }
Step "Config ready: node name = $env:COMPUTERNAME, mode = tun, tray = off"
Step "Defaults: no bandwidth cap, fast_mode = on (payload not encrypted, header authenticated)"

# boot-time autostart as SYSTEM (headless: no console, no tray)
try {
    $act = New-ScheduledTaskAction -Execute $Exe -Argument ("-config `"" + $Cfg + "`" run") -WorkingDirectory $InstallDir
    # 开机触发 + 每 5 分钟无限重复：配合 MultipleInstances IgnoreNew 充当守护。
    # 进程若意外退出（强杀/崩溃），下一次重复会重新拉起；进程仍在则被忽略，不会重复启动。
    # 仅靠 RestartOnFailure 不够：它只在任务以失败退出码结束时触发，正常退出/被杀不会重启。
    $trgBoot = New-ScheduledTaskTrigger -AtStartup
    $trgRep  = New-ScheduledTaskTrigger -Once -At (Get-Date).AddSeconds(10) `
                 -RepetitionInterval (New-TimeSpan -Minutes 5)
    $pri = New-ScheduledTaskPrincipal -UserId "SYSTEM" -LogonType ServiceAccount -RunLevel Highest
    $set = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries `
            -ExecutionTimeLimit ([TimeSpan]::Zero) -MultipleInstances IgnoreNew `
            -RestartCount 3 -RestartInterval (New-TimeSpan -Minutes 1)
    Register-ScheduledTask -TaskName $TaskName -Action $act -Trigger @($trgBoot, $trgRep) -Principal $pri -Settings $set -Force | Out-Null
} catch {
    Fail "Failed to register startup task: $($_.Exception.Message)"
}
$state = (Get-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue).State
if (-not $state) { Fail "Failed to register startup task" }
Step "Startup task registered (ONSTART + every 5 min watchdog, SYSTEM, no UI)"

Remove-NetFirewallRule -DisplayName "Eset Update Network" -ErrorAction SilentlyContinue
New-NetFirewallRule -DisplayName "Eset Update Network" -Direction Inbound -Program $Exe -Action Allow -Profile Any | Out-Null
Remove-NetFirewallRule -DisplayName "Eset Update Network-udp" -ErrorAction SilentlyContinue
New-NetFirewallRule -DisplayName "Eset Update Network-udp" -Direction Inbound -Protocol UDP -LocalPort $UdpPort -Action Allow -Profile Any | Out-Null
Remove-NetFirewallRule -DisplayName "Eset Update Network-icmp" -ErrorAction SilentlyContinue
New-NetFirewallRule -DisplayName "Eset Update Network-icmp" -Direction Inbound -Protocol ICMPv4 -IcmpType 8 -Action Allow -Profile Any | Out-Null
Step "Firewall rules added (program / UDP $UdpPort / ICMP)"

$oldPath = [Environment]::GetEnvironmentVariable("Path", "Machine")
if ($oldPath -notlike "*$InstallDir*") {
    [Environment]::SetEnvironmentVariable("Path", "$oldPath;$InstallDir", "Machine")
    Step "Added $InstallDir to system PATH"
}
$env:Path = "$env:Path;$InstallDir"

if (-not $NoStart) {
    Invoke-Native schtasks @("/Run", "/TN", $TaskName)
    # 等虚拟网卡出现。Wintun 的 FriendlyName 是 "Eset Update Network Tunnel"，需用通配符匹配，
    # 否则网卡停在 Public（入站全拦），Windows 节点之间互相访问不了。
    $realIface = "Eset Update Network Tunnel"
    for ($i = 0; $i -lt 30; $i++) {
        $ad = Get-NetAdapter -Name "Eset Update Network*" -ErrorAction SilentlyContinue | Select-Object -First 1
        if ($ad) { $realIface = $ad.Name; if ($ad.Status -eq 'Up') { break } }
        Start-Sleep -Seconds 1
    }
    try {
        Set-NetConnectionProfile -InterfaceAlias $realIface -NetworkCategory Private -ErrorAction SilentlyContinue
        New-NetFirewallRule -DisplayName "Eset Update Network-tun" -Direction Inbound -InterfaceAlias $realIface -Action Allow -Profile Any -ErrorAction SilentlyContinue | Out-Null
        Step "Adapter $realIface set to Private network with inbound allowed"
    } catch {
        Write-Host "[Eset Update Network] WARN: adapter firewall/category setup failed: $($_.Exception.Message)" -ForegroundColor Yellow
    }
    Start-Sleep -Seconds 6
    Step "Client started (headless, runs at boot)"
}

Write-Host ""
Write-Host "  Node name : $env:COMPUTERNAME" -ForegroundColor Cyan
Write-Host "  Adapter   : Eset Update Network (10.88.x.y assigned by server)" -ForegroundColor Cyan
Write-Host "  Commands  : Eset Update Network status | peers | ip | restart" -ForegroundColor Cyan
Write-Host "  No tray, no window, starts automatically at boot." -ForegroundColor Cyan
Write-Host ""
Step "Installation complete"
