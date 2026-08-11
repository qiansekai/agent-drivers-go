# agent-drivers-go 冒烟测试：起临时实例 → 跑全部用例 → 清理
# 用法: pwsh -File scripts/smoke-test.ps1 [-Port 2227] [-Exe "D:\...\agent-drivers-go.exe"]
param(
  [int]$Port = 2227,
  [string]$Exe = (Join-Path (Split-Path $PSScriptRoot -Parent) "agent-drivers-go.exe")
)
$ErrorActionPreference = "Stop"
$pass = 0; $fail = 0
function Check($name, $cond) {
  if ($cond) { Write-Host "PASS: $name"; $script:pass++ }
  else { Write-Host "FAIL: $name"; $script:fail++ }
}

$env:PORT = "$Port"
$env:AUTH_TOKEN = ""
$p = Start-Process -FilePath $Exe -WindowStyle Hidden -PassThru
Start-Sleep 2
$base = "http://127.0.0.1:$Port"
try {
  $h = curl -s -m 5 "$base/health" | ConvertFrom-Json
  Check "health ok" ($h.ok -eq $true)

  $r = curl -s -m 60 -X POST "$base/chat" -H "Content-Type: application/json" -d '{"agent":"pi","text":"回复 OK 两个字"}' | ConvertFrom-Json
  Check "pi chat" ($r.text -match "OK")

  $r2 = curl -s -m 120 -X POST "$base/chat" -H "Content-Type: application/json" -d '{"agent":"claude","text":"1+1=? 只回数字"}' | ConvertFrom-Json
  Check "claude chat" ($r2.text -eq "2")
  Check "claude session_id" ($r2.session_id.Length -gt 0)

  # 长任务 + busy 409 + abort
  $job = Start-Job { param($b) curl -s -m 60 -X POST "$b/chat" -H "Content-Type: application/json" -d '{"agent":"claude","text":"写一篇 500 字短文"}'; } -ArgumentList $base
  Start-Sleep 3
  $busy = curl -s -X POST "$base/chat" -H "Content-Type: application/json" -d '{"agent":"claude","text":"第二个请求"}'
  Check "busy 409" ($busy -match "busy")
  $ab = curl -s -X POST "$base/abort"
  Check "abort" ($ab -match '"aborted":true')
  Start-Sleep 2
  Stop-Job $job -ErrorAction SilentlyContinue; Remove-Job $job -ErrorAction SilentlyContinue
  $h2 = curl -s -m 5 "$base/health" | ConvertFrom-Json
  Check "health after abort" ($h2.busy -eq $false)

  # 中文
  $rc = curl -s -m 60 -X POST "$base/chat" -H "Content-Type: application/json" -d '{"agent":"pi","text":"回复：中文正常"}' | ConvertFrom-Json
  Check "chinese output" ($rc.text.Length -gt 0)

  # auth：带 token 重启验证 401/200（注意切端口，避免与主实例冲突）
  $env:AUTH_TOKEN = "smoke123"
  $env:PORT = "$($Port + 1)"
  $p2 = Start-Process -FilePath $Exe -WindowStyle Hidden -PassThru
  Start-Sleep 2
  $b2 = "http://127.0.0.1:$($Port + 1)"
  $noAuth = curl -s -m 5 "$b2/health"
  Check "auth 401" ($noAuth -match "unauthorized")
  $withAuth = curl -s -m 5 -H "X-Auth-Token: smoke123" "$b2/health"
  Check "auth 200" ($withAuth -match '"auth":true')
  Stop-Process -Id $p2.Id -Force
  $env:AUTH_TOKEN = ""
} finally {
  Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue
}
Write-Host ""
Write-Host "RESULT: pass=$pass fail=$fail"
if ($fail -gt 0) { exit 1 }
