@echo off
setlocal

net session >nul 2>&1
if %errorlevel% neq 0 (
    echo [lynet] requesting administrator privileges...
    powershell -NoProfile -Command "Start-Process -FilePath '%~f0' -ArgumentList '%*' -Verb RunAs"
    exit /b
)

powershell -NoProfile -ExecutionPolicy Bypass -File "%~dp0uninstall.ps1" %*

echo.
pause