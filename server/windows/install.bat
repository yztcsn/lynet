@echo off
setlocal
rem ============================================================
rem  lynet server one-click installer (Windows)
rem  Right-click -> Run as administrator. Parameters are forwarded.
rem  Example: install.bat -Port 7788 -Cidr 10.88.0.0/16 -Secret YOUR_KEY
rem ============================================================
net session >nul 2>&1
if %errorlevel% neq 0 (
    echo [lynet-server] requesting administrator privileges...
    powershell -NoProfile -Command "Start-Process -FilePath '%~f0' -ArgumentList '%*' -Verb RunAs"
    exit /b
)

powershell -NoProfile -ExecutionPolicy Bypass -File "%~dp0install.ps1" %*
echo.
pause
