<#
  lynet C++ client uninstaller.
  Usage: right-click uninstall.bat -> Run as administrator, or
         powershell -ExecutionPolicy Bypass -File uninstall.ps1 [-RemoveConfig]
#>
param([switch]$RemoveConfig)

$ErrorActionPreference = 'SilentlyContinue'
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8

$taskName   = 'lynet-cpp'
$installDir = Join-Path $env:ProgramFiles 'lynet-cpp'
$dataDir    = Join-Path $env:ProgramData 'lynet'

function Step($m) { Write-Host "[lynet-cpp] $m" -ForegroundColor Green }

$id = [Security.Principal.WindowsIdentity]::GetCurrent()
$principal = New-Object Security.Principal.WindowsPrincipal($id)
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    Write-Host "[lynet-cpp] ERROR: Administrator privileges required" -ForegroundColor Red
    exit 1
}

Step 'stopping client...'
try { & (Join-Path $installDir 'lynet-cpp.exe') stop 2>$null | Out-Null } catch {}
schtasks /End /TN $taskName 2>$null | Out-Null
Stop-ScheduledTask -TaskName $taskName -ErrorAction SilentlyContinue
Stop-Process -Name 'lynet-cpp' -Force -ErrorAction SilentlyContinue

Step 'removing scheduled task...'
Unregister-ScheduledTask -TaskName $taskName -Confirm:$false -ErrorAction SilentlyContinue
schtasks /Delete /TN $taskName /F 2>$null | Out-Null

Step 'removing autostart entries...'
Remove-ItemProperty -Path 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run' -Name $taskName -ErrorAction SilentlyContinue
Remove-ItemProperty -Path 'HKLM:\Software\Microsoft\Windows\CurrentVersion\Run' -Name $taskName -ErrorAction SilentlyContinue

Step 'removing firewall rules...'
Remove-NetFirewallRule -DisplayName 'lynet-cpp*' -ErrorAction SilentlyContinue

Step 'cleaning system PATH...'
$oldPath = [Environment]::GetEnvironmentVariable('Path', 'Machine')
if ($oldPath -and $oldPath -like "*$installDir*") {
    $newPath = ($oldPath -split ';' | Where-Object { $_ -and $_.TrimEnd('\') -ne $installDir.TrimEnd('\') }) -join ';'
    [Environment]::SetEnvironmentVariable('Path', $newPath, 'Machine')
}

Step 'removing program files...'
Remove-Item (Join-Path $env:ProgramData 'Microsoft\Windows\Start Menu\Programs\lynet.cmd') -ErrorAction SilentlyContinue
Remove-Item -Path $installDir -Recurse -Force -ErrorAction SilentlyContinue

if ($RemoveConfig) {
    Remove-Item -Path $dataDir -Recurse -Force -ErrorAction SilentlyContinue
    Step "config removed: $dataDir"
} else {
    Write-Host "[lynet-cpp] config kept: $dataDir (run with -RemoveConfig to delete)" -ForegroundColor Yellow
}

Write-Host "[lynet-cpp] uninstall complete" -ForegroundColor Green
Write-Host "[lynet-cpp] note: the Wintun adapter 'lynet' may remain; remove it in Device Manager if no longer needed." -ForegroundColor Yellow
