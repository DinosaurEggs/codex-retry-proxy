@echo off
setlocal
cd /d "%~dp0"

set "GO=F:\Programs\Go\1.27\bin\go.exe"
set "OUTPUT=F:\Programs\codex-retry-proxy"

if not exist "%OUTPUT%\" mkdir "%OUTPUT%"
"%GO%" build -trimpath -o "%OUTPUT%\codex-retry-proxy.exe" .
exit /b %errorlevel%
