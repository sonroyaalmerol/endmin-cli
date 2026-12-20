$ErrorActionPreference = 'Stop'

# Ensure TLS 1.2+ on Windows PowerShell 5.1.
try {
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
} catch {
}

$Repo = if ($env:ENDMIN_REPO) { $env:ENDMIN_REPO } else { 'sonroyaalmerol/endmin-cli' }
$Version = if ($env:ENDMIN_VERSION) { $env:ENDMIN_VERSION } else { 'latest' }
$InstallDir = if ($env:ENDMIN_INSTALL_DIR) { $env:ENDMIN_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA 'endmin\bin' }

function Get-EndminArch {
    try {
        $arch = [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString().ToLowerInvariant()
        switch ($arch) {
            'x64'   { return 'amd64' }
            'arm64' { return 'arm64' }
        }
    } catch {
    }

    $procArch = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
    switch ($procArch.ToUpperInvariant()) {
        'AMD64' { return 'amd64' }
        'ARM64' { return 'arm64' }
        default { throw "Unsupported Windows architecture: $procArch" }
    }
}

function Resolve-LatestVersion {
    param([string]$Repository)
    $headers = @{ 'User-Agent' = 'endmin-installer' }
    $release = Invoke-RestMethod -Uri "https://api.github.com/repos/$Repository/releases/latest" -Headers $headers
    if (-not $release.tag_name) {
        throw "Failed to determine the latest release version for $Repository"
    }
    return [string]$release.tag_name
}

$Arch = Get-EndminArch
if ($Version -eq 'latest') {
    $Version = Resolve-LatestVersion -Repository $Repo
}

$ArchiveName = "endmin-$Version-windows-$Arch.zip"
$BaseUrl = "https://github.com/$Repo/releases/download/$Version"
$TempDir = Join-Path ([System.IO.Path]::GetTempPath()) ("endmin-install-" + [System.Guid]::NewGuid().ToString('N'))

New-Item -ItemType Directory -Path $TempDir -Force | Out-Null
try {
    $ArchivePath = Join-Path $TempDir $ArchiveName
    $ChecksumsPath = Join-Path $TempDir 'checksums.txt'

    Write-Host "Downloading endmin $Version (windows/$Arch)..."
    Invoke-WebRequest -Uri "$BaseUrl/$ArchiveName" -OutFile $ArchivePath -UseBasicParsing
    Invoke-WebRequest -Uri "$BaseUrl/checksums.txt" -OutFile $ChecksumsPath -UseBasicParsing

    $ExpectedHash = $null
    foreach ($line in Get-Content -Path $ChecksumsPath) {
        if ($line -match '^\s*([0-9a-fA-F]{64})\s+\*?(.+?)\s*$') {
            if ($Matches[2] -eq $ArchiveName) {
                $ExpectedHash = $Matches[1].ToLowerInvariant()
                break
            }
        }
    }
    if (-not $ExpectedHash) {
        throw "Checksum for $ArchiveName not found in checksums.txt"
    }

    $ActualHash = (Get-FileHash -Path $ArchivePath -Algorithm SHA256).Hash.ToLowerInvariant()
    if ($ActualHash -ne $ExpectedHash) {
        throw "Checksum mismatch for $ArchiveName (expected $ExpectedHash, got $ActualHash)"
    }

    $ExtractDir = Join-Path $TempDir 'extract'
    Expand-Archive -Path $ArchivePath -DestinationPath $ExtractDir -Force

    $SrcDir = Join-Path $ExtractDir "endmin-$Version-windows-$Arch"
    New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null

    $bin = 'endmin.exe'
    $src = Join-Path $SrcDir $bin
    if (-not (Test-Path -LiteralPath $src)) {
        throw "Binary $bin not found in archive"
    }
    $dest = Join-Path $InstallDir $bin
    # A daemon still running the old version holds the file; stop it first.
    if (Test-Path -LiteralPath $dest) {
        & $dest daemon stop *> $null
    }
    Copy-Item -LiteralPath $src -Destination $dest -Force
    # endmin-web became endmin daemon, which serves the web UI.
    Remove-Item -LiteralPath (Join-Path $InstallDir 'endmin-web.exe') -Force -ErrorAction SilentlyContinue
    # endmin-cli became endmin.
    $old = Join-Path $InstallDir 'endmin-cli.exe'
    if (Test-Path -LiteralPath $old) {
        & $old daemon stop *> $null
        Remove-Item -LiteralPath $old -Force -ErrorAction SilentlyContinue
        Write-Host "endmin-cli is now endmin. If you ran endmin-cli daemon install, run endmin daemon install again."
    }

    Write-Host "Installed endmin.exe ($Version) to $InstallDir"

    if ($env:ENDMIN_NO_MODIFY_PATH -ne '1') {
        $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
        $entries = @()
        if ($userPath) {
            $entries = $userPath -split ';' | Where-Object { $_ -ne '' }
        }
        $normalizedInstall = $InstallDir.TrimEnd('\')
        $alreadyInUserPath = $false
        foreach ($entry in $entries) {
            if ($entry.TrimEnd('\').Equals($normalizedInstall, [System.StringComparison]::OrdinalIgnoreCase)) {
                $alreadyInUserPath = $true
                break
            }
        }
        if (-not $alreadyInUserPath) {
            $newUserPath = if ($userPath) { "$userPath;$InstallDir" } else { $InstallDir }
            [Environment]::SetEnvironmentVariable('Path', $newUserPath, 'User')
            Write-Host "Added $InstallDir to your user PATH."
        }

        $inSessionPath = $false
        foreach ($entry in ($env:Path -split ';')) {
            if ($entry.TrimEnd('\').Equals($normalizedInstall, [System.StringComparison]::OrdinalIgnoreCase)) {
                $inSessionPath = $true
                break
            }
        }
        if (-not $inSessionPath) {
            $env:Path = "$InstallDir;$env:Path"
        }
    }
} finally {
    if (Test-Path -LiteralPath $TempDir) {
        Remove-Item -LiteralPath $TempDir -Recurse -Force -ErrorAction SilentlyContinue
    }
}
