$ErrorActionPreference = 'Stop'
[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

$repo = if ($env:BRUTE_GITHUB_REPO) { $env:BRUTE_GITHUB_REPO } else { 'A2gent/brute' }
$installDir = if ($env:AAGENT_INSTALL_DIR) { $env:AAGENT_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA 'Programs\brute' }
$binName = if ($env:AAGENT_PRIMARY_BIN) { $env:AAGENT_PRIMARY_BIN } else { 'brute' }

$arch = $env:PROCESSOR_ARCHITEW6432
if (-not $arch) { $arch = $env:PROCESSOR_ARCHITECTURE }
$asset = switch ($arch) {
    'AMD64' { 'brute-windows-amd64.exe' }
    'ARM64' { 'brute-windows-arm64.exe' }
    default { throw "Unsupported Windows architecture: $arch" }
}

$target = Join-Path $installDir "$binName.exe"
$tmp = "$target.download"
New-Item -ItemType Directory -Force -Path $installDir | Out-Null

Write-Host "Downloading prebuilt $asset from $repo..."
Invoke-WebRequest -UseBasicParsing -Uri "https://github.com/$repo/releases/download/latest/$asset" -OutFile $tmp

# A running brute.exe cannot be overwritten, but Windows allows renaming it out of the way.
if (Test-Path $target) {
    Remove-Item "$target.old" -Force -ErrorAction SilentlyContinue
    Rename-Item $target "$binName.exe.old"
}
Move-Item $tmp $target
Write-Host "Installed: $target"

$userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
if (($userPath -split ';') -notcontains $installDir) {
    [Environment]::SetEnvironmentVariable('Path', (@($userPath, $installDir) | Where-Object { $_ }) -join ';', 'User')
    Write-Host "Added $installDir to your user PATH."
}
if (($env:Path -split ';') -notcontains $installDir) {
    $env:Path = "$env:Path;$installDir"
}
