# Offline. With -ReleaseDir, run only version and node-update-check on the built programs.
param([string]$ReleaseDir)
$ErrorActionPreference = 'Stop'
$installer = Join-Path $PSScriptRoot '../deploy/install-windows.ps1'
$fixture = Join-Path ([IO.Path]::GetTempPath()) ([guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $fixture | Out-Null
$original = @{}
foreach ($key in 'OS','PROCESSOR_ARCHITECTURE','PROCESSOR_ARCHITEW6432','USERPROFILE','PERSONA_HOME','PERSONA_RELEASE_REPO') {
    $original[$key] = [Environment]::GetEnvironmentVariable($key)
}
try {
    $env:OS = 'Windows_NT'
    $env:PROCESSOR_ARCHITECTURE = 'AMD64'
    $env:PROCESSOR_ARCHITEW6432 = $null
    $env:USERPROFILE = $fixture
    $env:PERSONA_HOME = $null
    $env:PERSONA_RELEASE_REPO = $null
    $base = 'https://github.com/ffffhx/persona/releases'
    $sample = '{"version":"1.2.3","build":202612010101,"channel":"release","notes":"offline test","files":{"windows-amd64":{"name":"personad-windows-amd64.gz"}}}'
    $manifestFile = Join-Path $fixture 'sample'
    [IO.File]::WriteAllText($manifestFile, $sample)
    $digest = (Get-FileHash -LiteralPath $manifestFile -Algorithm SHA256).Hash
    $requests = [Collections.Generic.List[string]]::new()
    function Invoke-WebRequest([switch]$UseBasicParsing, $Uri, $OutFile) {
        $requests.Add($Uri)
        if ($Uri -eq "$base/latest/download/latest.json") { Copy-Item $manifestFile $OutFile }
        elseif ($Uri -eq "$base/download/v1.2.3/SHA256SUMS") { [IO.File]::WriteAllText($OutFile, $mockSums) }
        elseif ($Uri -eq "$base/download/v1.2.3/personad-windows-amd64.gz") { [IO.File]::WriteAllText($OutFile, 'corrupt') }
        else { throw "Unexpected URL $Uri" }
    }
    $mockSums = "$digest  latest.json"
    & $installer -Action Check
    if ($requests.Count -ne 2) { throw 'Expected manifest and sums' }
    foreach ($bad in @('', "$digest  latest.json`r`n$digest  latest.json", ('0' * 64 + '  latest.json'))) {
        $mockSums = $bad
        try { & $installer -Action Check; throw 'Invalid manifest accepted' }
        catch { if ($_.Exception.Message -notlike '*Invalid SHA256SUMS*') { throw } }
    }
    $mockSums = "$digest  latest.json`r`n$digest  personad-windows-amd64.gz"
    try { & $installer; throw 'Invalid archive accepted' }
    catch { if ($_.Exception.Message -notlike '*damaged download: personad*') { throw } }
    try { & $installer -Repository nwverse/persona -Action Check; throw 'Upstream accepted' }
    catch { if ($_.Exception.Message -notlike '*fork release repository*') { throw } }
    if ($ReleaseDir) {
        $version = (Get-Content -LiteralPath (Join-Path $ReleaseDir 'VERSION') -Raw).Trim()
        function Invoke-WebRequest([switch]$UseBasicParsing, $Uri, $OutFile) {
            $name = ([Uri]$Uri).Segments[-1]
            if ($Uri -ne "$base/latest/download/latest.json" -and $Uri -ne "$base/download/v$version/$name") {
                throw "Unexpected release URL $Uri"
            }
            Copy-Item -LiteralPath (Join-Path $ReleaseDir $name) -Destination $OutFile
        }
        & $installer -Action Verify
    }
    if (Test-Path (Join-Path $fixture '.persona')) { throw 'Check modified installation' }
    Write-Host 'Offline installer tests passed.'
} finally {
    foreach ($key in $original.Keys) { [Environment]::SetEnvironmentVariable($key, $original[$key]) }
    Remove-Item -LiteralPath $fixture -Recurse -Force
}
