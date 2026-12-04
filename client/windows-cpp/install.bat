@echo off
chcp 65001 >nul
setlocal
rem ============================================================
rem  lynet-cpp preconfigured installer
rem  Change SERVER below to point at a different server, then
rem  right-click this file -> Run as administrator.
rem ============================================================
set "SERVER=YOUR_SERVER_IP:7788"

net session >nul 2>&1
if %errorlevel% neq 0 (
    powershell -NoProfile -Command "Start-Process -FilePath '%~f0' -ArgumentList '%*' -Verb RunAs"
    exit /b
)

echo [lynet-cpp] server: %SERVER%
powershell -NoProfile -ExecutionPolicy Bypass -File "%~dp0install.ps1" -Server "%SERVER%"
echo.
pause
