# release-notes.ps1 — 从 CHANGELOG.md 里取出指定版本的条目，拼成 GitHub Release 说明。
#
# 为什么单独一个脚本：发布流程里最容易「人肉复制漏一段」的就是 Release 说明。
# 让 CI 用同一份 CHANGELOG 生成，版本条目与仓库里的记录就不会对不上。
#
# 用法：
#   .\tools\release-notes.ps1 -Version 0.5.0                      # 打印到屏幕
#   .\tools\release-notes.ps1 -Version 0.5.0 -OutFile notes.md   # 写入文件
param(
    [Parameter(Mandatory = $true)]
    [string]$Version,
    [string]$Changelog = "",
    [string]$OutFile = ""
)

$ErrorActionPreference = "Stop"
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8

$root = Split-Path -Parent $PSScriptRoot
if (-not $Changelog) { $Changelog = Join-Path $root "CHANGELOG.md" }
if (-not (Test-Path $Changelog)) { throw "找不到 $Changelog" }

$text = Get-Content -Path $Changelog -Raw
$pattern = "(?ms)^## \[$([regex]::Escape($Version))\][^\n]*\n.*?(?=^## \[|\z)"
$m = [regex]::Match($text, $pattern)
if (-not $m.Success) {
    throw "CHANGELOG.md 里没有 [$Version] 的条目；先补 CHANGELOG 再发版。"
}
$section = $m.Value.TrimEnd()

# 下载与校验说明放在最前面：用户点进 Release 第一眼要知道下哪个、怎么确认没被改过。
$header = @'
全平台绿色分发包：下载解压后直接运行，无需安装，不写系统目录。

- **Windows x64**：`tongtu-VER-windows-x64.exe`（双击直接运行）
- **macOS arm64**：`tongtu-VER-darwin-arm64.tar.gz`（解压后拖入「应用程序」；如遇未公证拦截请执行 `xattr -cr Tongtu.app`）
- **Linux amd64 / arm64**：`tongtu-VER-linux-amd64.tar.gz` / `tongtu-VER-linux-arm64.tar.gz`

**校验下载**（与 `SHA256SUMS.txt` 比对）：

```powershell
# Windows (PowerShell)
Get-FileHash .\tongtu-VER-windows-x64.exe -Algorithm SHA256
```

```bash
# macOS / Linux
shasum -a 256 tongtu-VER-*.tar.gz
```

---

'@ -replace 'VER', $Version

$notes = $header + "`n" + $section + "`n"

if ($OutFile) {
    $dir = Split-Path -Parent $OutFile
    if ($dir) { New-Item -ItemType Directory -Force -Path $dir | Out-Null }
    [System.IO.File]::WriteAllText($OutFile, $notes, (New-Object System.Text.UTF8Encoding $false))
    Write-Host "已写入 $OutFile（$([math]::Round($notes.Length / 1KB, 1)) KB）" -ForegroundColor Gray
} else {
    Write-Output $notes
}
