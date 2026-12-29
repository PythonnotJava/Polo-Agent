# 一键验证。先生成 go:embed 所需的前端产物，再进行静态检查、测试和离线冒烟。
$ErrorActionPreference = "Stop"
$root = Split-Path -Parent $PSScriptRoot
Set-Location $root

Write-Host "== 1/4 构建 exe ==" -ForegroundColor Cyan
& "$PSScriptRoot\build.ps1"
if ($LASTEXITCODE -ne 0) { throw "构建失败" }

Write-Host "== 2/4 go vet 与 go test ==" -ForegroundColor Cyan
& go vet ./...
if ($LASTEXITCODE -ne 0) { throw "go vet 失败" }

$temp = (Resolve-Path -LiteralPath ([IO.Path]::GetTempPath())).Path
$testDir = Join-Path $temp ("polo-verify-" + [guid]::NewGuid().ToString("N"))
$previousConfig = $env:POLO_CONFIG_DIR
New-Item -ItemType Directory -Path $testDir | Out-Null
try {
    $env:POLO_CONFIG_DIR = Join-Path $testDir "test-config"
    & go test -count=1 ./...
    if ($LASTEXITCODE -ne 0) { throw "go test 失败" }

    Write-Host "== 3/4 离线 headless 冒烟 ==" -ForegroundColor Cyan
    $ws = Join-Path $testDir "workspace"
    $cfgDir = Join-Path $testDir "config"
    New-Item -ItemType Directory -Path $ws, $cfgDir | Out-Null
    Set-Content -LiteralPath (Join-Path $ws "a.txt") -Value "hello polo"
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
    if ($LASTEXITCODE -ne 0) { throw "headless 冒烟失败" }
    if (-not ($json -match 'workspace\.opened')) { throw "冒烟输出缺少 workspace.opened" }
    if (-not (Test-Path -LiteralPath (Join-Path $ws ".agent\state.db"))) { throw "冒烟后没有生成 .agent/state.db" }
    Write-Host ("冒烟通过，共 {0} 行事件" -f $json.Count) -ForegroundColor Green
} finally {
    $env:POLO_CONFIG_DIR = $previousConfig
    $resolved = (Resolve-Path -LiteralPath $testDir).Path
    if ($resolved -ne $testDir -or (Split-Path -Parent $resolved) -ne $temp.TrimEnd('\') -or
        (Get-Item -LiteralPath $resolved).Attributes.HasFlag([IO.FileAttributes]::ReparsePoint)) {
        throw "临时目录路径异常，跳过清理"
    }
    Remove-Item -LiteralPath $resolved -Recurse -Force
}

Write-Host "== 4/4 检查版本与图标 ==" -ForegroundColor Cyan
$expected = (Get-Content -LiteralPath "web/package.json" -Raw | ConvertFrom-Json).version
$version = & .\release\polo.exe version
if ($LASTEXITCODE -ne 0 -or $version -ne "polo-agent $expected") { throw "CLI 版本与前端不一致" }
Add-Type -AssemblyName System.Drawing
foreach ($name in "PoloAgent.exe", "polo.exe") {
    $file = Get-Item -LiteralPath (Join-Path $root "release\$name")
    $info = $file.VersionInfo
    $actual = "{0}.{1}.{2}" -f $info.FileMajorPart, $info.FileMinorPart, $info.FileBuildPart
    if ($actual -ne $expected) { throw "$name 版本 $actual 与 $expected 不一致" }
    $icon = [System.Drawing.Icon]::ExtractAssociatedIcon($file.FullName)
    if ($null -eq $icon) { throw "$name 缺少图标" }
    $icon.Dispose()
    Write-Host "$name $actual" -ForegroundColor Green
}
Write-Host "全部验证通过。" -ForegroundColor Green
