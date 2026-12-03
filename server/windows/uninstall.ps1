<#
  lynet Windows 服务端一键卸载（右键 uninstall.bat -> 以管理员身份运行）
  默认删除程序、服务、防火墙规则与 PATH 项；配置与节点数据默认保留，使用
  -RemoveData 才会删除 C:\ProgramData\lynet。
#>
param([switch]$RemoveData)

$ErrorActionPreference = 'SilentlyContinue'
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8

$InstallDir = Join-Path $env:ProgramFiles 'lynet-server'
if (-not $env:ProgramData) { $env:ProgramData = 'C:\ProgramData' }
$DataDir = Join-Path $env:ProgramData 'lynet'
$ServiceName = 'lynet-server'

$id = [Security.Principal.WindowsIdentity]::GetCurrent()
$principal = New-Object Security.Principal.WindowsPrincipal($id)
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    Write-Host '[lynet-server] ERROR: Administrator privileges required' -ForegroundColor Red
    exit 1
}

Write-Host '[lynet-server] stopping service ...' -ForegroundColor Green
Stop-Service -Name $ServiceName -Force 2>$null
Start-Sleep -Milliseconds 500
$svc = Get-Service -Name $ServiceName -ErrorAction SilentlyContinue
if ($svc) {
    sc.exe delete $ServiceName 2>$null | Out-Null
    Write-Host '[lynet-server] service removed' -ForegroundColor Green
}
Stop-Process -Name 'lynet-server' -Force 2>$null

Write-Host '[lynet-server] removing firewall rules ...' -ForegroundColor Green
Remove-NetFirewallRule -DisplayName 'lynet-server-tcp' 2>$null
Remove-NetFirewallRule -DisplayName 'lynet-server-udp' 2>$null
Remove-NetFirewallRule -DisplayName 'lynet-server*' 2>$null

$oldPath = [Environment]::GetEnvironmentVariable('Path', 'Machine')
if ($oldPath -like "*$InstallDir*") {
    $newPath = ($oldPath -split ';' | Where-Object { $_ -and $_ -ne $InstallDir }) -join ';'
    [Environment]::SetEnvironmentVariable('Path', $newPath, 'Machine')
}

Remove-Item $InstallDir -Recurse -Force 2>$null
Write-Host '[lynet-server] program removed' -ForegroundColor Green
if ($RemoveData) {
    Remove-Item $DataDir -Recurse -Force 2>$null
    Write-Host '[lynet-server] config and state removed' -ForegroundColor Green
} else {
    Write-Host "[lynet-server] config kept: $DataDir" -ForegroundColor Yellow
}
Write-Host '[lynet-server] uninstall complete' -ForegroundColor Green
