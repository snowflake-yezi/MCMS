@echo off
powershell.exe -NoProfile -ExecutionPolicy RemoteSigned -File "%~dp0deploy\open-remote-inbox.ps1" %*
if errorlevel 1 pause
