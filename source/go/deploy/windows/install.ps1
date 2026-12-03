# lynet Windows client installer (run install.bat as Administrator)
param(
    [string]$Server = "",
    [string]$Secret = "",
    [string]$Name = "",
    [string]$Iface = "lynet",
    [string]$Socks = "127.0.0.1:11080",
    [string]$Forward = "",
    [int]$UdpPort = 7789,
    [switch]$ProxyMode,
    [switch]$NoStart
)

$ErrorActionPreference = "Stop"
$InstallDir = Join-Path $env:ProgramFiles "lynet"
$DataDir = Join-Path $env:ProgramData "lynet"
$Exe = Join-Path $InstallDir "lynet.exe"
$Cfg = Join-Path $DataDir "lynet.json"
$Vbs = Join-Path $InstallDir "lynet-start.vbs"
$TaskName = "lynet"

function Step($m) { Write-Host "[lynet] $m" -ForegroundColor Green }
function Fail($m) { Write-Host "[lynet] ERROR: $m" -ForegroundColor Red; exit 1 }
# native tools (schtasks/wscript) writing to stderr must not abort the script
function Invoke-Native($exe, [string[]]$args2) {
    $ErrorActionPreference = "Continue"
    & $exe @args2 2>&1 | Out-Null
}

$id = [Security.Principal.WindowsIdentity]::GetCurrent()
$principal = New-Object Security.Principal.WindowsPrincipal($id)
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    Fail "Administrator privileges required. Right-click install.bat and Run as administrator."
}

# 1. install binary + wintun driver dll
$srcExe = Join-Path $PSScriptRoot "lynet.exe"
if (-not (Test-Path $srcExe)) { $srcExe = Join-Path (Split-Path $PSScriptRoot -Parent) "lynet.exe" }
if (-not (Test-Path $srcExe)) { Fail "lynet.exe not found. Put install.bat and lynet.exe in the same folder." }
$srcDll = Join-Path $PSScriptRoot "wintun.dll"
if (-not (Test-Path $srcDll)) { $srcDll = Join-Path (Split-Path $PSScriptRoot -Parent) "wintun.dll" }

New-Item -ItemType Directory -Force -Path $InstallDir, $DataDir | Out-Null
Step "Installing to $InstallDir"
Stop-Process -Name lynet -Force -ErrorAction SilentlyContinue
Invoke-Native schtasks @("/Delete", "/TN", $TaskName, "/F")
Remove-ItemProperty -Path "HKCU:\Software\Microsoft\Windows\CurrentVersion\Run" -Name "lynet" -ErrorAction SilentlyContinue
Start-Sleep -Milliseconds 400
Copy-Item $srcExe $Exe -Force
if (Test-Path $srcDll) {
    Copy-Item $srcDll (Join-Path $InstallDir "wintun.dll") -Force
    Step "wintun driver library installed"
} else {
    Write-Host "[lynet] WARNING: wintun.dll not found, TUN mode will not work" -ForegroundColor Yellow
}

# 2. write config
if (-not (Test-Path $Cfg)) {
    if (-not $Server) { $Server = Read-Host "Server address (e.g. YOUR_SERVER_IP:7788)" }
    if (-not $Secret) { $Secret = Read-Host "Network secret" }
    $Name = $env:COMPUTERNAME   # 节点名固定取计算机名
    $mode = "tun"
    if ($ProxyMode) { $mode = "proxy" }
    $arguments = @("-config", $Cfg, "init", "-server", $Server, "-secret", $Secret,
                   "-name", $Name, "-mode", $mode, "-socks", $Socks, "-iface", $Iface, "-listen", "$UdpPort")
    if ($Forward) { $arguments += @("-forward", $Forward) }
    Invoke-Native $Exe $arguments
    if (-not (Test-Path $Cfg)) { Fail "Failed to write config to $Cfg" }
    Step "Config written to $Cfg (mode=$mode)"
} else {
    Step "Existing config detected, kept: $Cfg"
}

# 3. hidden autostart at logon, elevated (TUN needs admin), tray visible
$vbsContent = 'Set sh = CreateObject("WScript.Shell")' + "`r`n" +
              'sh.Run """' + $Exe + '"" -config ""' + $Cfg + '"" run", 0, False' + "`r`n"
[IO.File]::WriteAllText($Vbs, $vbsContent, [Text.Encoding]::ASCII)

$autoStart = $false
try {
    $act = New-ScheduledTaskAction -Execute "wscript.exe" -Argument ("`"" + $Vbs + "`"")
    $trg = New-ScheduledTaskTrigger -AtLogOn -User $env:USERNAME
    $pri = New-ScheduledTaskPrincipal -UserId ("$env:USERDOMAIN\$env:USERNAME") -LogonType Interactive -RunLevel Highest
    $set = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -ExecutionTimeLimit ([TimeSpan]::Zero) -MultipleInstances IgnoreNew
    Register-ScheduledTask -TaskName $TaskName -Action $act -Trigger $trg -Principal $pri -Settings $set -Force | Out-Null
    $autoStart = $true
    Step "Autostart registered (logon, highest privileges, tray + TUN)"
} catch {
    Write-Host "[lynet] Scheduled task failed, falling back to Run key (TUN may need manual admin run)" -ForegroundColor Yellow
    $runKey = "HKCU:\Software\Microsoft\Windows\CurrentVersion\Run"
    New-Item -Path $runKey -Force | Out-Null
    Set-ItemProperty -Path $runKey -Name "lynet" -Value ("wscript.exe `"" + $Vbs + "`"")
    Step "Autostart registered (current user logon)"
}

# 4. firewall
Remove-NetFirewallRule -DisplayName "lynet" -ErrorAction SilentlyContinue
New-NetFirewallRule -DisplayName "lynet" -Direction Inbound -Program $Exe -Action Allow -Profile Any | Out-Null
Remove-NetFirewallRule -DisplayName "lynet-udp" -ErrorAction SilentlyContinue
New-NetFirewallRule -DisplayName "lynet-udp" -Direction Inbound -Protocol UDP -LocalPort $UdpPort -Action Allow -Profile Any | Out-Null
Remove-NetFirewallRule -DisplayName "lynet-icmp" -ErrorAction SilentlyContinue
New-NetFirewallRule -DisplayName "lynet-icmp" -Direction Inbound -Protocol ICMPv4 -IcmpType 8 -Action Allow -Profile Any | Out-Null
Step "Firewall rules added (program / UDP $UdpPort / ICMP)"

# 5. PATH
$oldPath = [Environment]::GetEnvironmentVariable("Path", "Machine")
if ($oldPath -notlike "*$InstallDir*") {
    [Environment]::SetEnvironmentVariable("Path", "$oldPath;$InstallDir", "Machine")
    Step "Added $InstallDir to system PATH"
}
$env:Path = "$env:Path;$InstallDir"

# 6. start
if (-not $NoStart) {
    Start-Process -FilePath "wscript.exe" -ArgumentList "`"$Vbs`"" -WindowStyle Hidden
    # Wait for Wintun adapter. FriendlyName is "<Iface> Tunnel"; exact -Name lynet misses it.
    $realIface = "$Iface Tunnel"
    for ($i = 0; $i -lt 40; $i++) {
        $ad = Get-NetAdapter -Name "$Iface*" -ErrorAction SilentlyContinue | Select-Object -First 1
        if ($ad) { $realIface = $ad.Name; if ($ad.Status -eq 'Up') { break } }
        Start-Sleep -Seconds 1
    }
    try {
        Set-NetConnectionProfile -InterfaceAlias $realIface -NetworkCategory Private -ErrorAction SilentlyContinue
        Remove-NetFirewallRule -DisplayName "lynet-tun" -ErrorAction SilentlyContinue
        New-NetFirewallRule -DisplayName "lynet-tun" -Direction Inbound -InterfaceAlias $realIface -Action Allow -Profile Any -ErrorAction SilentlyContinue | Out-Null
        Step "Adapter $realIface set to Private with inbound allowed"
    } catch {
        Write-Host "[lynet] WARN: adapter firewall/category setup failed: $($_.Exception.Message)" -ForegroundColor Yellow
    }
    Step "Client started (tray icon should appear)"
}

Write-Host ""
Write-Host "  Network adapter : $Iface (wintun, assigned 10.147.x.y automatically)" -ForegroundColor Cyan
Write-Host "  Commands        : lynet start | stop | restart | status | peers | ip" -ForegroundColor Cyan
Write-Host "  Interactive     : type  lynet  alone for the CLI console (status/peers/ip/stop)" -ForegroundColor Cyan
Write-Host "  Access peers    : use their virtual IP directly, e.g.  ssh root@10.147.0.3" -ForegroundColor Cyan
Write-Host ""
Step "Installation complete"
