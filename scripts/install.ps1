# Installs the newest stable hackl to %LOCALAPPDATA%\Programs\hackl, where it
# keeps itself up to date.
#   irm https://raw.githubusercontent.com/computor-org/hackl/main/scripts/install.ps1 | iex
$ErrorActionPreference = "Stop"

$arch = if ($env:PROCESSOR_ARCHITECTURE -eq "ARM64") { "arm64" } else { "amd64" }
$release = Invoke-RestMethod "https://api.github.com/repos/computor-org/hackl/releases/latest"
$version = $release.tag_name.TrimStart("v")
$asset = "hackl-$version-windows-$arch.exe"
$base = "https://github.com/computor-org/hackl/releases/download/$($release.tag_name)"

$dir = Join-Path $env:LOCALAPPDATA "Programs\hackl"
New-Item -ItemType Directory -Force -Path $dir | Out-Null
$tmp = Join-Path $dir ".hackl.new.exe"

Write-Host "Downloading hackl $version for windows/$arch"
Invoke-WebRequest -UseBasicParsing -Uri "$base/$asset" -OutFile $tmp
$sums = (Invoke-WebRequest -UseBasicParsing -Uri "$base/SHA256SUMS").Content
if ($sums -is [byte[]]) { $sums = [Text.Encoding]::UTF8.GetString($sums) }
$want = ($sums -split "`n" | Where-Object { ($_ -split "\s+")[1] -in @($asset, "*$asset") } | ForEach-Object { ($_ -split "\s+")[0] }) | Select-Object -First 1
$got = (Get-FileHash -Algorithm SHA256 $tmp).Hash.ToLower()
if (-not $want -or $want.ToLower() -ne $got) {
  Remove-Item $tmp
  throw "hackl: checksum mismatch for $asset"
}
$exe = Join-Path $dir "hackl.exe"
if (Test-Path $exe) { Move-Item -Force $exe "$exe.old" }
Move-Item -Force $tmp $exe
Write-Host "Installed hackl $(& $exe --version) to $exe"

$path = [Environment]::GetEnvironmentVariable("Path", "User")
if (($path -split ";") -notcontains $dir) {
  [Environment]::SetEnvironmentVariable("Path", "$dir;$path", "User")
  Write-Host "Added $dir to your PATH; open a new terminal to use hackl"
}
