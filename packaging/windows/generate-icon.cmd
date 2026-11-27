@echo off
setlocal
cd /d "%~dp0..\.."
set "GO=%~1"
if not defined GO set "GO=go"
"%GO%" run github.com/tc-hib/go-winres@v0.3.3 make --in packaging/windows/winres.json --arch amd64,arm64 --out rsrc
exit /b %errorlevel%
