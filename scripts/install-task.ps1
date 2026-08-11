# 注册 agent-drivers-go 开机自启计划任务（对齐 Node 版 agent-drivers）
# 用法: pwsh -File scripts/install-task.ps1 （管理员权限运行一次）
# 注意：VBS 隐藏启动以保持 UTF-8 代码页（Start-Process Hidden 会是 gb2312 中文乱码）

$ErrorActionPreference = "Stop"
$BaseDir = $PSScriptRoot

$GoExe    = Resolve-Path (Join-Path $BaseDir "..\agent-drivers-go.exe")
$LogDir   = Join-Path $BaseDir "logs"
New-Item -ItemType Directory -Path $LogDir -Force | Out-Null

# 端口：默认 2225（与 Node 版 :2224 并存）；若要替代 Node 版改 2224 前先停 Node server
$Port = "2225"

# VBS 隐藏启动（带 PORT 环境变量：vbs 无法直接设 env，用 wscript 启动的进程继承父环境，
# 故在 vbs 里通过 cmd 设置再启动）
$goSshVbs = Join-Path $BaseDir "start-agentdrivers.vbs"
@"
Set WshShell = CreateObject("WScript.Shell")
WshShell.Environment("Process")("PORT") = "$Port"
WshShell.Run """$GoExe""", 0, False
"@ | Out-File -FilePath $goSshVbs -Encoding ASCII -Force

$currentUser = [System.Security.Principal.WindowsIdentity]::GetCurrent().Name
$action = New-ScheduledTaskAction -Execute "wscript.exe" -Argument "`"$goSshVbs`""
$trigger = New-ScheduledTaskTrigger -AtLogOn
$principal = New-ScheduledTaskPrincipal -UserId $currentUser -LogonType Interactive -RunLevel Limited
Register-ScheduledTask -TaskName "AgentDriversGo" -Action $action -Trigger $trigger -Principal $principal -Force
Write-Host "AgentDriversGo 计划任务已注册（$currentUser，端口 $Port）。启动器: $goSshVbs"
