@echo off
rem Build Vyrion for Windows from source. Needs Go 1.24+ (https://go.dev/dl/).
rem Output: dist\vyrion-windows-amd64\  (then run install.bat from there)
setlocal
cd /d "%~dp0"
where go >nul 2>nul || (echo Go is not installed. Get it from https://go.dev/dl/ and open a new terminal. & exit /b 1)
set CGO_ENABLED=0
set GOOS=windows
set GOARCH=amd64
set OUT=dist\vyrion-windows-amd64
if not exist "%OUT%" mkdir "%OUT%"
echo Running tests...
go test ./... || (echo Tests failed, not building. & exit /b 1)
echo Building...
go build -trimpath -ldflags "-s -w" -o "%OUT%\vyriond.exe" ./cmd/vyriond || exit /b 1
go build -trimpath -ldflags "-s -w -H=windowsgui" -o "%OUT%\vyriond-bg.exe" ./cmd/vyriond || exit /b 1
go build -trimpath -ldflags "-s -w" -o "%OUT%\vyrion-cli.exe" ./cmd/vyrion-cli || exit /b 1
copy /y contrib\windows\* "%OUT%\" >nul
copy /y contrib\vyrion.conf.example "%OUT%\" >nul
"%OUT%\vyriond.exe" -version
echo.
echo Done: %OUT%
echo To install: vyrion-stop, then run install.bat in that folder.
