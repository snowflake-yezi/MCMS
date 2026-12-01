@echo off
if exist "%~dp0key\remote-ssh.json" (
  powershell.exe -NoProfile -ExecutionPolicy RemoteSigned -File "%~dp0deploy\open-remote-inbox.ps1" %*
) else (
  powershell.exe -NoProfile -ExecutionPolicy RemoteSigned -File "%~dp0deploy\start-local.ps1" %*
)
if errorlevel 1 pause
