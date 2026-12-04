@echo off
setlocal
rem ============================================================
rem  lynet (Go, headless / no tray) preconfigured installer
rem  Change SERVER below to point at a different server, then
rem  right-click this file -> Run as administrator.
rem ============================================================
set "SERVER=YOUR_SERVER_IP:7788"

net session >nul 2>&1
if %errorlevel% neq 0 (
    echo [lynet] requesting administrator privileges...
    powershell -NoProfile -Command "Start-Process -FilePath '%~f0' -ArgumentList '%*' -Verb RunAs"
    exit /b
)

echo [lynet] server: %SERVER% (headless, no tray)
powershell -NoProfile -ExecutionPolicy Bypass -File "%~dp0install.ps1" -Server "%SERVER%"
echo.
pause
