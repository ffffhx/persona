# Windows PowerShell 5.1 or PowerShell 7. Run as the intended desktop user.
[CmdletBinding()]
param(
    [ValidateSet('Install','Check','Update','Pair','Status','Verify')]
    [string]$Action = 'Install',
    [string]$Repository = $(if ($env:PERSONA_RELEASE_REPO) { $env:PERSONA_RELEASE_REPO } else { 'ffffhx/persona' })
)
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

function Assert-ReleaseHash([string]$Path, [string]$Name, [string[]]$Sums) {
    $pattern = '^([0-9a-fA-F]{64}) [ *]' + [regex]::Escape($Name) + '$'
    $rows = @($Sums | Where-Object { $_ -cmatch $pattern })
    if ($rows.Count -ne 1 -or (Get-FileHash -LiteralPath $Path -Algorithm SHA256).Hash -ne $rows[0].Substring(0,64)) {
        throw "Invalid SHA256SUMS entry or damaged download: $Name"
    }
}

function Get-Asset([string]$Name, [string]$Target, $Entry) {
    if ($Entry.name -cne $Name) { throw "Missing release artifact: $Name" }
    $archive = Join-Path $stage $Name
    Invoke-WebRequest -UseBasicParsing -Uri "$tag/$Name" -OutFile $archive
    Assert-ReleaseHash $archive $Name $sums
    if ((Get-Item -LiteralPath $archive).Length -ne $Entry.size -or
        (Get-FileHash -LiteralPath $archive -Algorithm SHA256).Hash -ne $Entry.sha256) { throw "Manifest mismatch: $Name" }
    $file = [IO.File]::OpenRead($archive)
    try {
        $gzip = [IO.Compression.GZipStream]::new($file, [IO.Compression.CompressionMode]::Decompress)
        try {
            $out = [IO.File]::Create($Target)
            try { $gzip.CopyTo($out) } finally { $out.Dispose() }
        } finally { $gzip.Dispose() }
    } finally { $file.Dispose() }
    if ((Get-FileHash -LiteralPath $Target -Algorithm SHA256).Hash -ne $Entry.binary_sha256) { throw "Invalid executable: $Name" }
    $stamp = @(& $Target version -v)
    if ($LASTEXITCODE -ne 0 -or $stamp[0] -cne $manifest.version -or $stamp[1] -cne "channel release, build $($manifest.build)") {
        throw "Release stamp mismatch: $Name"
    }
}

function Install-Link([string]$Link, [string]$Daemon, [bool]$Pair) {
    if ($Pair) {
        $secret = Read-Host 'Pairing link' -AsSecureString
        $value = [Net.NetworkCredential]::new('', $secret).Password
        if ([string]::IsNullOrWhiteSpace($value)) { throw 'Empty pairing link' }
        $value | & $Link install --personad $Daemon --pair -
    } else {
        & $Link install --personad $Daemon
    }
    if ($LASTEXITCODE -ne 0) { throw 'Persona Link installation failed. Check the scheduled task and retry.' }
}

$arch = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
if ($env:OS -ne 'Windows_NT' -or $arch -ne 'AMD64') {
    throw 'This installer requires Windows x64.'
}
if ($Repository -cnotmatch '^[a-zA-Z0-9][a-zA-Z0-9-]*/[a-zA-Z0-9][a-zA-Z0-9._-]*$' -or $Repository -eq 'nwverse/persona') {
    throw 'Use the fork release repository.'
}
$root = Join-Path $env:USERPROFILE '.persona'
if ($env:PERSONA_HOME) {
    if ($env:PERSONA_HOME -notmatch '^[A-Za-z]:[\\/]') { throw 'Use an absolute local PERSONA_HOME.' }
    $root = $env:PERSONA_HOME
}
$daemon = Join-Path $root 'bin\personad.exe'
$link = Join-Path $root 'bin\persona-link.exe'
$installed = (Test-Path -LiteralPath $daemon) -and (Test-Path -LiteralPath $link)
if ($Action -in 'Pair','Status','Update' -and !$installed) { throw 'Run Install first.' }
if ($Action -eq 'Status') {
    & $link status
    if ($LASTEXITCODE) { throw 'Cannot read Link status.' }
    return
}
if ($Action -eq 'Pair') { Install-Link $link $daemon $true; return }

[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
$stage = Join-Path ([IO.Path]::GetTempPath()) ('persona-' + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $stage | Out-Null
try {
    $base = "https://github.com/$Repository/releases"
    $json = Join-Path $stage 'latest.json'
    Invoke-WebRequest -UseBasicParsing -Uri "$base/latest/download/latest.json" -OutFile $json
    $manifest = Get-Content -LiteralPath $json -Raw -Encoding UTF8 | ConvertFrom-Json
    if ($manifest.version -cnotmatch '^[0-9]+\.[0-9]+\.[0-9]+$' -or $manifest.channel -cne 'release' -or
        "$($manifest.build)" -notmatch '^\d{12}$') { throw 'Invalid stable release.' }
    $tag = "$base/download/v$($manifest.version)"
    $sumFile = Join-Path $stage 'SHA256SUMS'
    Invoke-WebRequest -UseBasicParsing -Uri "$tag/SHA256SUMS" -OutFile $sumFile
    $sums = Get-Content -LiteralPath $sumFile -Encoding UTF8
    Assert-ReleaseHash $json 'latest.json' $sums
    $current = 'none'
    $currentBuild = 0L
    if (Test-Path -LiteralPath $daemon) {
        $stamp = @(& $daemon version -v)
        if ($LASTEXITCODE) { throw 'Cannot read installed version.' }
        $current = $stamp[0]
        if ($stamp[1] -match 'build (\d{12})$') { $currentBuild = [long]$Matches[1] }
    }
    Write-Host "Repository $Repository | Current $current | Latest $($manifest.version)"
    Write-Host $manifest.notes
    if ($Action -eq 'Check') {
        if ($currentBuild -lt [long]$manifest.build) { Write-Host 'Update available. Run with -Action Update.' }
        return
    }
    if ($currentBuild -gt [long]$manifest.build) { throw 'Refusing to downgrade.' }
    if ($Action -eq 'Update' -and $currentBuild -eq [long]$manifest.build -and (& $link version) -eq $manifest.version) {
        Write-Host 'Already up to date.'
        return
    }
    $newDaemon = Join-Path $stage 'personad.exe'
    $newLink = Join-Path $stage 'persona-link.exe'
    Get-Asset 'personad-windows-amd64.gz' $newDaemon $manifest.files.'windows-amd64'
    Get-Asset 'persona-link-windows-amd64.gz' $newLink $manifest.links.'windows-amd64'
    $identity = & $newDaemon node-update-check | ConvertFrom-Json
    if ($LASTEXITCODE -or $identity.repository -cne 'ffffhx/persona' -or $identity.program -ne 'personad' -or
        $identity.os -ne 'windows' -or $identity.arch -ne 'amd64') { throw 'Unexpected distribution or architecture.' }
    if ($Action -eq 'Verify') {
        Write-Host 'Verified both Windows programs. No installation requested.'
        return
    }
    # Link stops its own job before reinstalling. The Hub's live update path uses the resident watchdog.
    Install-Link $newLink $newDaemon ($Action -eq 'Install')
    if ((& $daemon version) -cne $manifest.version -or (& $link version) -cne $manifest.version) { throw 'Installed version mismatch.' }
    & $link status
    if ($LASTEXITCODE) { throw 'Cannot read installed Link status.' }
} finally {
    Remove-Item -LiteralPath $stage -Recurse -Force
}
