@echo off
setlocal
cd /d "%~dp0"

set "GO=F:\Programs\Go\1.27\bin\go.exe"
set "OUTPUT=F:\Programs\codex-retry-proxy"

if not exist "%OUTPUT%\" mkdir "%OUTPUT%"
call "%~dp0packaging\windows\generate-icon.cmd" "%GO%"
set "RESULT=%errorlevel%"
if not "%RESULT%"=="0" goto cleanup
"%GO%" build -trimpath -o "%OUTPUT%\codex-retry-proxy.exe" .
set "RESULT=%errorlevel%"

:cleanup
if exist rsrc_windows_amd64.syso del /q rsrc_windows_amd64.syso
if exist rsrc_windows_arm64.syso del /q rsrc_windows_arm64.syso
exit /b %RESULT%
