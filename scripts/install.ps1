# Install the latest qshare release on Windows. In PowerShell:
#   irm https://raw.githubusercontent.com/Shanki200801/qshare-cli/main/scripts/install.ps1 | iex
# Installs to %LOCALAPPDATA%\qshare and adds it to your user PATH.
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'  # makes Invoke-WebRequest much faster
$repo = 'Shanki200801/qshare-cli'
$arch = if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64') { 'arm64' } else { 'amd64' }
$asset = "qshare_windows_$arch.zip"
$base = "https://github.com/$repo/releases/latest/download"
$dir = if ($env:INSTALL_DIR) { $env:INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA 'qshare' }

$tmp = Join-Path ([IO.Path]::GetTempPath()) ([Guid]::NewGuid().ToString())
New-Item -ItemType Directory -Path $tmp | Out-Null
try {
    Write-Host "Downloading qshare for windows/$arch ..."
    Invoke-WebRequest "$base/$asset" -OutFile "$tmp\$asset" -UseBasicParsing
    Invoke-WebRequest "$base/checksums.txt" -OutFile "$tmp\checksums.txt" -UseBasicParsing
    $line = Get-Content "$tmp\checksums.txt" | Where-Object { $_ -match " $([regex]::Escape($asset))$" }
    $want = ($line -split '\s+')[0]
    $got = (Get-FileHash "$tmp\$asset" -Algorithm SHA256).Hash.ToLower()
    if (-not $want -or $want -ne $got) { throw "Checksum mismatch, aborting." }
    Expand-Archive "$tmp\$asset" -DestinationPath "$tmp\x" -Force
    New-Item -ItemType Directory -Force -Path $dir | Out-Null
    Copy-Item "$tmp\x\qshare.exe" "$dir\qshare.exe" -Force
} finally {
    Remove-Item $tmp -Recurse -Force -ErrorAction SilentlyContinue
}
Write-Host "Installed $dir\qshare.exe"

$userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
if (-not (($userPath -split ';') -contains $dir)) {
    $newPath = if ($userPath) { "$userPath;$dir" } else { $dir }
    [Environment]::SetEnvironmentVariable('Path', $newPath, 'User')
    Write-Host "Added $dir to your PATH."
}
$env:Path = "$env:Path;$dir"
Write-Host ""
Write-Host "Done! Try:  qshare --help   (in new windows too)"
