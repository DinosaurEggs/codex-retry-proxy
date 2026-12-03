@echo off
setlocal EnableExtensions DisableDelayedExpansion

set "GO_EXE="
set /p "GO_EXE=Go executable or installation directory (Enter: use PATH): "
if not defined GO_EXE for /f "delims=" %%I in ('where.exe $PATH:go.exe 2^>nul') do if not defined GO_EXE set "GO_EXE=%%I"
if not defined GO_EXE (
    >&2 echo Go was not found in PATH. You must enter its location.
    set /p "GO_EXE=Go location: "
)
set "GO_EXE=%GO_EXE:"=%"
if not defined GO_EXE goto invalid_go
if exist "%GO_EXE%\bin\go.exe" set "GO_EXE=%GO_EXE%\bin\go.exe"
if exist "%GO_EXE%\go.exe" set "GO_EXE=%GO_EXE%\go.exe"
if not exist "%GO_EXE%" goto invalid_go
if exist "%GO_EXE%\" goto invalid_go
for %%I in ("%GO_EXE%") do set "GO_EXE=%%~fI"

set "OUTPUT="
set /p "OUTPUT=Output directory (Enter: script directory): "
set "OUTPUT=%OUTPUT:"=%"
if not defined OUTPUT set "OUTPUT=%~dp0."
for %%I in ("%OUTPUT%") do set "OUTPUT=%%~fI"
if not exist "%OUTPUT%\" mkdir "%OUTPUT%"
if not exist "%OUTPUT%\" exit /b 1

pushd "%~dp0..\.." || exit /b 1
call packaging\windows\generate-icon.cmd "%%GO_EXE%%"
set "RESULT=%errorlevel%"
if not "%RESULT%"=="0" goto cleanup

set "CGO_ENABLED=0"
set "GOOS=windows"
"%GO_EXE%" build -trimpath -o "%OUTPUT%\codex-retry-proxy.exe" .
set "RESULT=%errorlevel%"

:cleanup
if exist rsrc_windows_amd64.syso del /q rsrc_windows_amd64.syso
if exist rsrc_windows_arm64.syso del /q rsrc_windows_arm64.syso
popd
if "%RESULT%"=="0" echo Built "%OUTPUT%\codex-retry-proxy.exe"
exit /b %RESULT%

:invalid_go
>&2 echo Enter a valid path to go.exe or its installation directory.
exit /b 1
