@echo off
REM RaiseMyFish stable package launcher wrapper.
REM All validation and process control live in start.ps1 next to this file.
setlocal
cd /d "%~dp0"
powershell -NoProfile -ExecutionPolicy Bypass -File "%~dp0start.ps1" %*
exit /b %errorlevel%
