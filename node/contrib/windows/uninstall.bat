@echo off
rem Uninstall the Vyrion node (keeps your data folder and node key).
powershell -NoProfile -ExecutionPolicy Bypass -File "%~dp0uninstall.ps1" %*
pause
