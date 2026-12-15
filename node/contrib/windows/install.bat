@echo off
rem Vyrion node installer - double-click to run.
rem Runs install.ps1 with PowerShell (no admin required).
setlocal
cd /d "%~dp0"
powershell -NoProfile -ExecutionPolicy Bypass -File "%~dp0install.ps1" %*
if errorlevel 1 (
  echo.
  echo Installation failed. See the message above.
  pause
)
endlocal
