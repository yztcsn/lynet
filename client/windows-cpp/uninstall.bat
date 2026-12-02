@echo off
chcp 65001 >nul
setlocal
rem lynet-cpp one-click uninstaller (auto-elevate, then run uninstall.ps1)
net session >nul 2>&1
if %errorlevel% neq 0 (
    powershell -NoProfile -Command "Start-Process -FilePath '%~f0' -Verb RunAs"
    exit /b
)
powershell -NoProfile -ExecutionPolicy Bypass -File "%~dp0uninstall.ps1" %*
echo.
pause
