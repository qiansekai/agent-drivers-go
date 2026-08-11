' start-agentdrivers-go hidden (VBS 隐藏启动，保持 UTF-8 代码页)
' 相对脚本自身目录定位 exe，支持任意安装位置
Set fso = CreateObject("Scripting.FileSystemObject")
Set WshShell = CreateObject("WScript.Shell")
baseDir = fso.GetParentFolderName(WScript.ScriptFullName)
exePath = fso.BuildPath(fso.GetParentFolderName(baseDir), "agent-drivers-go.exe")
WshShell.Run """" & exePath & """", 0, False
