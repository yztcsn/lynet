@echo off
setlocal
rem Auto-detect MinGW64 (old E: path is no longer valid on many machines)
set "MINGW=%MINGW_HOME%"
if not defined MINGW set "MINGW=E:\installed\mingw64\bin"
if not exist "%MINGW%\g++.exe" set "MINGW=D:\codeEnv\mingw64\bin"
if not exist "%MINGW%\g++.exe" for %%P in (g++.exe) do set "MINGW=%%~dpP"
if not exist "%MINGW%\g++.exe" (
    echo ERROR: g++.exe not found. Set MINGW_HOME to your MinGW64 bin directory. >&2
    exit /b 1
)
set "PATH=%MINGW%;%PATH%"
set "SRC=%~dp0src"
set "OUT=%~dp0dist"

if not exist "%OUT%" mkdir "%OUT%"

rem Embed libsodium.dll + VCRUNTIME140.dll into the exe so a fresh machine
rem without VC++ runtime still gets a valid X25519 public key.
rem Symbols: _binary_<name>_start / _end (dots and dashes become underscores).
copy /Y "%~dp0libsodium.dll" "%SRC%\libsodium.dll" >nul
if not exist "%~dp0vcruntime140.dll" (
    echo ERROR: vcruntime140.dll missing at project root >&2
    exit /b 1
)
copy /Y "%~dp0vcruntime140.dll" "%SRC%\vcruntime140.dll" >nul
pushd "%SRC%"
ld -r -b binary -o sodium_embed.o libsodium.dll
if errorlevel 1 (popd & exit /b 1)
ld -r -b binary -o vcruntime_embed.o vcruntime140.dll
if errorlevel 1 (popd & exit /b 1)
popd

g++.exe -std=c++17 -O2 -static-libgcc -static-libstdc++ "%SRC%\main.cpp" "%SRC%\crypto.cpp" "%SRC%\stream.cpp" "%SRC%\proxy.cpp" "%SRC%\ctl.cpp" "%SRC%\sodium_embed.o" "%SRC%\vcruntime_embed.o" -o "%OUT%\lynet-cpp.exe" -I "%SRC%" -lws2_32 -liphlpapi -lwinhttp -lbcrypt
if errorlevel 1 exit /b 1

copy /Y "%~dp0wintun.dll" "%OUT%\wintun.dll" >nul
copy /Y "%~dp0libsodium.dll" "%OUT%\libsodium.dll" >nul
if defined MINGW (
    copy /Y "%MINGW%\libgcc_s_seh-1.dll" "%OUT%\" >nul
    copy /Y "%MINGW%\libstdc++-6.dll" "%OUT%\" >nul
    copy /Y "%MINGW%\libwinpthread-1.dll" "%OUT%\" >nul
)
copy /Y "%~dp0README.md" "%OUT%\README.md" >nul
del /Q "%SRC%\libsodium.dll" "%SRC%\vcruntime140.dll" "%SRC%\sodium_embed.o" "%SRC%\vcruntime_embed.o" >nul 2>&1
echo Build OK: %OUT%
endlocal
