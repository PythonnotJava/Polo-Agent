# 一键验证：vet → 构建 → headless 冒烟 → exe 图标资源检查
# （仓库里不放测试代码；这里只做「能编译 + 能跑起来」的冒烟）
$ErrorActionPreference = "Stop"
$root = Split-Path -Parent $PSScriptRoot
Set-Location $root

Write-Host "== 1/4 go vet ==" -ForegroundColor Cyan
& go vet ./...
if ($LASTEXITCODE -ne 0) { throw "go vet 失败" }

Write-Host "== 2/4 构建 exe ==" -ForegroundColor Cyan
& "$PSScriptRoot\build.ps1"
if ($LASTEXITCODE -ne 0) { throw "构建失败" }

Write-Host "== 3/4 headless 冒烟（隔离配置，用 fake provider，不联网） ==" -ForegroundColor Cyan
$ws = Join-Path $env:TEMP ("polo-verify-" + (Get-Random))
New-Item -ItemType Directory -Path $ws -Force | Out-Null
Set-Content -Path (Join-Path $ws "a.txt") -Value "hello polo"
# 隔离配置目录：写一张 fake 模型卡，避免受用户真实配置（也避免联网/需要 key）
$cfgDir = Join-Path $env:TEMP ("polo-verify-cfg-" + (Get-Random))
New-Item -ItemType Directory -Path $cfgDir -Force | Out-Null
@{
    version = 1; approvalMode = "auto"; maxConcurrentRuns = 2
    chatSlots = 2; otherSlots = 4; maxSubAgents = 3; language = "zh-CN"
    models = @(@{ id = "fake"; name = "Fake"; protocol = "fake"; baseUrl = ""
                  apiKeyEnv = "POLO_FAKE_KEY"; model = "fake-model"
                  contextWindow = 0; maxOutputTokens = 0 })
    mainModelId = "fake"; chatModelId = ""
} | ConvertTo-Json -Depth 6 | Set-Content -Path (Join-Path $cfgDir "config.json") -Encoding UTF8
$env:POLO_CONFIG_DIR = $cfgDir
$json = & .\release\polo.exe run --workspace $ws --message "读取 a.txt 并总结" --json --max-wait-ms 20000
$env:POLO_CONFIG_DIR = $null
Remove-Item $cfgDir -Recurse -Force -ErrorAction SilentlyContinue
if ($LASTEXITCODE -ne 0) { throw "headless 冒烟失败" }
if (-not ($json -match 'workspace\.opened')) { throw "冒烟输出缺少 workspace.opened" }
if (-not (Test-Path (Join-Path $ws ".agent\state.db"))) { throw "冒烟后没有生成 .agent/state.db" }
Write-Host ("冒烟 OK：{0} 行事件，已生成 .agent/state.db" -f $json.Count) -ForegroundColor Green
Remove-Item $ws -Recurse -Force -ErrorAction SilentlyContinue

Write-Host "== 4/4 exe 图标资源检查 ==" -ForegroundColor Cyan
Add-Type -AssemblyName System.Drawing
$ico = [System.Drawing.Icon]::ExtractAssociatedIcon((Join-Path $root "release\\PoloAgent.exe"))
if ($ico -eq $null) { throw "PoloAgent.exe 里取不到图标资源（iconres 没跑？）" }
$shell = New-Object -ComObject Shell.Application
$f = $shell.Namespace((Join-Path $root "release")).ParseName("PoloAgent.exe")
$fv = $f.ExtendedProperty("FileVersion")
if (-not $fv) { throw "exe 没有版本信息（iconres 没跑？）" }
Write-Host ("图标 OK：{0}x{1}，FileVersion={2}" -f $ico.Width, $ico.Height, $fv) -ForegroundColor Green

Write-Host "全部验证通过。" -ForegroundColor Green
