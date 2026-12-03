# lynet Windows client uninstaller
param([switch]$KeepConfig)
$ErrorActionPreference = "SilentlyContinue"
$InstallDir = Join-Path $env:ProgramFiles "lynet"
$DataDir = Join-Path $env:ProgramData "lynet"

$id = [Security.Principal.WindowsIdentity]::GetCurrent()
$principal = New-Object Security.Principal.WindowsPrincipal($id)
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    Write-Host "[lynet] ERROR: Administrator privileges required" -ForegroundColor Red; exit 1
}

Write-Host "[lynet] stopping client..." -ForegroundColor Green
try { & (Join-Path $InstallDir "lynet.exe") stop 2>$null | Out-Null } catch {}
Stop-Process -Name lynet -Force 2>$null
schtasks /End /TN "lynet" 2>$null | Out-Null
schtasks /Delete /TN "lynet" /F 2>$null | Out-Null

Write-Host "[lynet] removing autostart entry..." -ForegroundColor Green
Remove-ItemProperty -Path "HKCU:\Software\Microsoft\Windows\CurrentVersion\Run" -Name "lynet" 2>$null

Write-Host "[lynet] removing firewall rules..." -ForegroundColor Green
Remove-NetFirewallRule -DisplayName "lynet" 2>$null
# 清理所有 lynet* 残留规则（lynet-udp / lynet-icmp / lynet-tun / 历史命名等）。
Remove-NetFirewallRule -DisplayName "lynet*" -ErrorAction SilentlyContinue 2>$null

$oldPath = [Environment]::GetEnvironmentVariable("Path", "Machine")
if ($oldPath -like "*$InstallDir*") {
    $newPath = ($oldPath -split ";" | Where-Object { $_ -and $_ -ne $InstallDir }) -join ";"
    [Environment]::SetEnvironmentVariable("Path", $newPath, "Machine")
}

Remove-Item $InstallDir -Recurse -Force 2>$null
if (-not $KeepConfig) {
    Remove-Item $DataDir -Recurse -Force 2>$null
    Write-Host "[lynet] config removed" -ForegroundColor Green
} else {
    Write-Host "[lynet] config kept: $DataDir" -ForegroundColor Yellow
}
Write-Host "[lynet] uninstall complete" -ForegroundColor Green
