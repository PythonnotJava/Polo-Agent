# 一键构建：前端 → 内嵌 → iconres → 两个 exe → release/
$ErrorActionPreference = "Stop"
$root = Split-Path -Parent $PSScriptRoot
Set-Location $root

Write-Host "== 1/5 前端类型检查 ==" -ForegroundColor Cyan
Push-Location "$root\web"
& pnpm exec tsc --noEmit
if ($LASTEXITCODE -ne 0) { throw "typecheck 失败" }

Write-Host "== 2/5 前端构建 → cmd/polo/cli/webdist（go:embed 用） ==" -ForegroundColor Cyan
& pnpm exec vite build
if ($LASTEXITCODE -ne 0) { throw "vite build 失败" }
Pop-Location

Write-Host "== 3/5 生成 Windows 图标资源（.syso，图标 ID=3） ==" -ForegroundColor Cyan
& go run ./tools/iconres -ico assets/icon.ico -out cmd/polo-gui/rsrc_windows.syso -product "Polo Agent"
if ($LASTEXITCODE -ne 0) { throw "生成图标资源失败" }
& go run ./tools/iconres -ico assets/icon.ico -out cmd/polo/rsrc_windows.syso -product "Polo Agent CLI"
if ($LASTEXITCODE -ne 0) { throw "生成图标资源失败" }

Write-Host "== 4/5 构建 CLI exe ===" -ForegroundColor Cyan
New-Item -ItemType Directory -Path "$root\release" -Force | Out-Null
# 注意：desktop,production 是 Wails 的真实窗口实现，缺了只会得到「弹 Error」的空壳
& go build -tags "desktop,production" -o release/polo.exe ./cmd/polo
if ($LASTEXITCODE -ne 0) { throw "构建 polo.exe 失败" }

Write-Host "== 5/5 构建桌面 exe（无控制台窗口） ==" -ForegroundColor Cyan
& go build -tags "desktop,production" -ldflags "-H windowsgui" -o release/PoloAgent.exe ./cmd/polo-gui
if ($LASTEXITCODE -ne 0) { throw "构建 PoloAgent.exe 失败" }

Get-ChildItem release/*.exe | Select-Object Name, @{n = 'MB'; e = { [math]::Round($_.Length / 1MB, 2) } } | Format-Table -AutoSize
Write-Host "构建完成：release/" -ForegroundColor Green
