@echo off
setlocal
rem ============================================================
rem  lynet server one-click uninstaller (Windows)
rem  Right-click -> Run as administrator.
rem  Add -RemoveData to delete config and node state as well.
rem ============================================================
net session >nul 2>&1
if %errorlevel% neq 0 (
    echo [lynet-server] requesting administrator privileges...
    powershell -NoProfile -Command "Start-Process -FilePath '%~f0' -ArgumentList '%*' -Verb RunAs"
    exit /b
)

powershell -NoProfile -ExecutionPolicy Bypass -File "%~dp0uninstall.ps1" %*
echo.
pause
