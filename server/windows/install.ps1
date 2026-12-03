<#
  lynet Windows 服务端一键安装（右键 install.bat -> 以管理员身份运行）
  安装内容：程序目录 + 配置 + 防火墙规则 + Windows 服务（开机自启）。
  支持重复运行升级：默认保留 secret / cidr / open_join / lease_ttl_hours / admin 账户。
#>
param(
    [int]$Port = 7788,
    [string]$Cidr = "10.88.0.0/16",
    [string]$Secret = "",
    [string]$Advertise = "",
    [int]$AdminPort = 19999,
    [switch]$NoStart,
    [switch]$ResetConfig
)

$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
$OutputEncoding = [System.Text.Encoding]::UTF8

$InstallDir = Join-Path $env:ProgramFiles 'lynet-server'
if (-not $env:ProgramData) { $env:ProgramData = 'C:\ProgramData' }
$DataDir = Join-Path $env:ProgramData 'lynet'
$Exe = Join-Path $InstallDir 'lynet-server.exe'
$Cfg = Join-Path $DataDir 'server.json'
$ServiceName = 'lynet-server'
$ServiceDisplay = 'lynet coordination server'

function Step($m) { Write-Host "[lynet-server] $m" -ForegroundColor Green }
function Warn($m) { Write-Host "[lynet-server] WARN: $m" -ForegroundColor Yellow }
function Fail($m) { Write-Host "[lynet-server] ERROR: $m" -ForegroundColor Red; exit 1 }
function Invoke-Native($exe, [string[]]$args2) {
    $ErrorActionPreference = 'Continue'
    & $exe @args2 2>&1 | Out-Null
}

$id = [Security.Principal.WindowsIdentity]::GetCurrent()
$principal = New-Object Security.Principal.WindowsPrincipal($id)
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    Fail 'Administrator privileges required. Right-click install.bat and Run as administrator.'
}

$srcExe = Join-Path $PSScriptRoot 'lynet-server.exe'
if (-not (Test-Path $srcExe)) { $srcExe = Join-Path (Split-Path $PSScriptRoot -Parent) 'lynet-server.exe' }
if (-not (Test-Path $srcExe)) { Fail 'lynet-server.exe not found next to install.ps1' }

# 1) 安装程序
New-Item -ItemType Directory -Force -Path $InstallDir, $DataDir | Out-Null
$existing = Get-Service -Name $ServiceName -ErrorAction SilentlyContinue
if ($existing) {
    Stop-Service -Name $ServiceName -Force -ErrorAction SilentlyContinue
    Start-Sleep -Milliseconds 500
}
Stop-Process -Name 'lynet-server' -Force -ErrorAction SilentlyContinue | Out-Null
Copy-Item $srcExe $Exe -Force
Step "Program installed to $InstallDir"

# 2) 配置：升级时保留既有密钥/网段/其他自定义字段
$old = $null
if ((Test-Path $Cfg) -and (-not $ResetConfig)) {
    try { $old = Get-Content -LiteralPath $Cfg -Raw -Encoding UTF8 | ConvertFrom-Json }
    catch { Warn "Existing config unreadable, regenerating: $($_.Exception.Message)" }
}
if ($old) {
    if (-not $Secret) { $Secret = [string]$old.secret }
    if (-not $Cidr -or $Cidr -eq '10.88.0.0/16') { $Cidr = [string]$old.cidr }
    if (-not $Advertise) { $Advertise = [string]$old.advertise }
    if (-not $AdminPort -or $AdminPort -eq 19999) { $AdminPort = [int]$old.admin_listen.Split(':')[-1] }
}
if (-not $Secret) {
    # 24 位字母数字随机密钥；不内置固定密钥，避免任何人凭安装包接入网络。
    $chars = 'ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789'
    $rb = New-Object byte[] 24
    (New-Object System.Security.Cryptography.RNGCryptoServiceProvider).GetBytes($rb)
    $Secret = -join ($rb | ForEach-Object { $chars[$_ % $chars.Length] })
    Step 'Network secret generated'
} else {
    Step 'Network secret kept from previous config / -Secret'
}
if (-not $Cidr) { $Cidr = '10.88.0.0/16' }
$cfgObj = [ordered]@{
    secret        = $Secret
    listen        = "0.0.0.0:$Port"
    cidr          = $Cidr
    advertise     = $Advertise
    admin_listen  = "127.0.0.1:$AdminPort"
    state_path    = (Join-Path $DataDir 'state.json').Replace('\', '/')
    open_join     = $true
    lease_ttl_hours = 168
}
# 保留用户自定义字段（forwards / 其他），但不覆盖上面受控字段
if ($old) {
    foreach ($p in $old.PSObject.Properties) {
        if (-not $cfgObj.Contains($p.Name)) { $cfgObj[$p.Name] = $p.Value }
    }
}
$json = $cfgObj | ConvertTo-Json -Depth 20
# 必须写无 BOM UTF-8：Go 的 encoding/json 不接受文件开头的 BOM。
[System.IO.File]::WriteAllText($Cfg, $json, (New-Object System.Text.UTF8Encoding($false)))
Step "Config ready: $Cfg"

# 3) Windows 服务
$binPath = '"' + $Exe + '" -config "' + $Cfg + '"'
if ($existing) {
    Invoke-Native sc.exe @('config', $ServiceName, "binPath= $binPath", 'start= auto', "DisplayName= $ServiceDisplay")
    Step 'Existing service updated'
} else {
    $svc = New-Service -Name $ServiceName -BinaryPathName $binPath -DisplayName $ServiceDisplay -StartupType Automatic
    Step "Windows service registered: $ServiceName (auto start)"
}

# 4) 防火墙（服务端 7788 TCP+UDP；管理界面仅本机监听，不对公网放行）
Remove-NetFirewallRule -DisplayName 'lynet-server-tcp' -ErrorAction SilentlyContinue
New-NetFirewallRule -DisplayName 'lynet-server-tcp' -Direction Inbound -Protocol TCP -LocalPort $Port -Action Allow -Profile Any | Out-Null
Remove-NetFirewallRule -DisplayName 'lynet-server-udp' -ErrorAction SilentlyContinue
New-NetFirewallRule -DisplayName 'lynet-server-udp' -Direction Inbound -Protocol UDP -LocalPort $Port -Action Allow -Profile Any | Out-Null
Step "Firewall rules added (TCP/UDP $Port)"

# 5) PATH，便于直接敲 lynet-server
$oldPath = [Environment]::GetEnvironmentVariable('Path', 'Machine')
if ($oldPath -notlike "*$InstallDir*") {
    [Environment]::SetEnvironmentVariable('Path', "$oldPath;$InstallDir", 'Machine')
    Step "Added $InstallDir to system PATH"
}

# 6) 启动
if (-not $NoStart) {
    Start-Service -Name $ServiceName
    Start-Sleep -Seconds 2
    $svc = Get-Service -Name $ServiceName
    if ($svc.Status -ne 'Running') { Fail "Service not running (status=$($svc.Status)); check Event Viewer" }
    Step 'Service started'
}

Write-Host ''
Write-Host "  Listen      : 0.0.0.0:$Port (TCP+UDP)" -ForegroundColor Cyan
Write-Host "  Network CIDR: $Cidr" -ForegroundColor Cyan
Write-Host "  Secret      : $Secret" -ForegroundColor Cyan
Write-Host "  Admin UI    : http://127.0.0.1:$AdminPort (local only, first visit creates admin)" -ForegroundColor Cyan
Write-Host '  Client install: run install.bat on each client with server address <this-ip>:7788' -ForegroundColor Cyan
Write-Host ''
Step 'Installation complete'
