#requires -Version 7.0
# Run from the checkout root after downloading the exact same-run artifact ID.
[CmdletBinding()]
param()

$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest

if (-not $IsWindows -or [Runtime.InteropServices.RuntimeInformation]::ProcessArchitecture -ne 'X64') {
    throw 'Native Windows x64 PowerShell is required.'
}
if ($env:GO111MODULE -ne 'on' -or $env:GOPROXY -ne 'off' -or $env:GOSUMDB -ne 'off' -or
    $env:GOENV -ne 'off' -or $env:GOTOOLCHAIN -ne 'local' -or $env:GOWORK -ne 'off') {
    throw 'Use module mode with a local Go toolchain and offline tests.'
}
if ($env:TGSH_WINDOWS_VERSION -cnotmatch '\Acommit-([0-9a-f]{40}|[0-9a-f]{64})\z') {
    throw 'Require the full candidate commit version.'
}
$commit = $env:TGSH_WINDOWS_VERSION.Substring('commit-'.Length)
if ($env:TGSH_WINDOWS_BASELINE_VERSION -cne "v0.0.0-ci-$commit") {
    throw 'The Windows baseline must come from the same commit.'
}

# Do not print raw compiler/test/subprocess output, even on failure. Only the
# checked pass records below reach the Actions log. No logs are uploaded.
function Resolve-GoExecutable {
    try {
        # Application discovery can return multiple installations in PATH order.
        return @(Get-Command go.exe -CommandType Application -All -ErrorAction Stop)[0].Source
    } catch { throw 'Go executable was not found on PATH (path withheld).' }
}

function Invoke-GoCaptured([string[]] $GoArguments) {
    $info = [Diagnostics.ProcessStartInfo]::new()
    $info.FileName = Resolve-GoExecutable
    $info.WorkingDirectory = (Get-Location).ProviderPath
    $info.UseShellExecute = $false
    $info.RedirectStandardOutput = $true
    $info.RedirectStandardError = $true
    foreach ($argument in $GoArguments) { $info.ArgumentList.Add($argument) }
    $process = [Diagnostics.Process]::new()
    $process.StartInfo = $info
    try {
        try { $null = $process.Start() }
        catch { throw 'Native Go command could not start (output withheld).' }
        $stdout = $process.StandardOutput.ReadToEndAsync()
        $stderr = $process.StandardError.ReadToEndAsync()
        if (-not $process.WaitForExit(30 * 60 * 1000)) {
            $process.Kill($true)
            throw 'Native Windows checks timed out (output withheld).'
        }
        $output = $stdout.GetAwaiter().GetResult()
        $diagnostics = $stderr.GetAwaiter().GetResult()
        # These are synthetic fixtures, never real credentials. Check the raw
        # streams before parsing JSON so a failing test cannot disclose them.
        $combined = $output + $diagnostics
        foreach ($marker in @(
            '00112233445566778899aabbccddeeff', 'tg://login?token=',
            'synthetic-secret', 'synthetic-password', 'synthetic-proxy-secret',
            'proxy%zzsecret', 'synthetic-profile-secret', 'synthetic-session-secret', 'synthetic-wal-secret'
        )) {
            if ($combined.Contains($marker)) { throw 'Synthetic credential found in captured output (withheld).' }
        }
        if ($combined -match '(?i)(socks5://[^\s"/]+:[^\s"/]+@|gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|-----BEGIN [A-Z ]*PRIVATE KEY-----)') {
            throw 'Credential-shaped data found in captured output (withheld).'
        }
        if ($process.ExitCode -ne 0) { throw 'Native Go command failed (output withheld).' }
        return $output
    } finally { $process.Dispose() }
}

# Run the controlled-PATH regression in the existing Windows CI entry point.
& "$PSScriptRoot/windows-native.Tests.ps1"

$platform = (Invoke-GoCaptured @('env', 'GOOS', 'GOARCH')).Trim() -split '\r?\n'
if ($platform.Count -ne 2 -or $platform[0] -cne 'windows' -or $platform[1] -cne 'amd64') {
    throw 'Go must run native windows-amd64 tests.'
}

# Validate the entire transfer, not just whichever ZIP a glob happens to find.
$root = $env:TGSH_WINDOWS_CANDIDATES
if (-not $root -or -not (Test-Path -LiteralPath $root -PathType Container)) {
    throw 'Same-run candidates directory is required.'
}
$directories = @('linux-amd64', 'windows-amd64', 'darwin-arm64', 'darwin-amd64', 'windows-amd64-baseline')
$children = @(Get-ChildItem -LiteralPath $root -Force)
if ($children.Count -ne $directories.Count) { throw 'Unexpected candidate transfer contents.' }
foreach ($child in $children) {
    if (-not $child.PSIsContainer -or $child.LinkType -or $child.Name -cnotin $directories) {
        throw 'Unexpected candidate transfer member (name withheld).'
    }
    $target = $child.Name
    $version = $env:TGSH_WINDOWS_VERSION
    if ($target -ceq 'windows-amd64-baseline') {
        $target = 'windows-amd64'
        $version = $env:TGSH_WINDOWS_BASELINE_VERSION
    }
    $extension = if ($target -ceq 'windows-amd64') { 'zip' } else { 'tar.gz' }
    $archive = "tgsh-open-$version-$target.$extension"
    $files = @(Get-ChildItem -LiteralPath $child.FullName -Force)
    if ($files.Count -ne 2) { throw 'Each candidate must have exactly an archive and its checksum.' }
    foreach ($file in $files) {
        if ($file.PSIsContainer -or $file.LinkType -or $file.Length -eq 0 -or $file.Name -cnotin @($archive, "$archive.sha256")) {
            throw 'Unexpected candidate artifact (name withheld).'
        }
    }
}
Write-Output 'Same-run artifact inventory verified: four targets and a versioned Windows baseline.'

$required = @{
    'github.com/tgsh-app/tgsh-open/internal/gotdconfig' = @(
        'TestQRDestinationWindowsACL', 'TestQRLoginFailureDiscardsSession', 'TestQRLoginRejectsInvalidProxyBeforeDestination'
    )
    'github.com/tgsh-app/tgsh-open/scripts/release' = @('TestInstallRelease', 'TestInstallWindowsCandidates')
}
$pattern = '^(' + (($required.Values | ForEach-Object { $_ }) -join '|') + ')$'
$output = Invoke-GoCaptured @(
    'test', '-mod=readonly', '-p=2', '-count=1', '-timeout=15m', '-json', '-run', $pattern,
    './internal/gotdconfig', './scripts/release'
)
$passes = @{}
$packagePasses = @{}
foreach ($line in ($output -split '\r?\n')) {
    if (-not $line.Trim()) { continue }
    try { $event = $line | ConvertFrom-Json }
    catch { throw 'Invalid go test JSON (output withheld).' }
    if (-not $event.PSObject.Properties['Action'] -or -not $event.PSObject.Properties['Package']) {
        throw 'Incomplete go test event.'
    }
    if ($event.Action -in @('skip', 'fail')) { throw 'A required native test was skipped or failed (output withheld).' }
    if ($event.Action -ceq 'pass') {
        if ($event.PSObject.Properties['Test']) {
            $key = $event.Package + '/' + $event.Test
            if ($passes.ContainsKey($key)) { throw 'Duplicate test completion.' }
            $passes[$key] = $true
        } else { $packagePasses[$event.Package] = $true }
    }
}
foreach ($package in ($required.Keys | Sort-Object)) {
    if (-not $packagePasses.ContainsKey($package)) { throw 'Required native package did not pass.' }
    foreach ($test in $required[$package]) {
        if (-not $passes.ContainsKey("$package/$test")) { throw "Required native test did not execute: $test" }
        Write-Output "PASS $test (native windows-amd64, uncached)"
    }
}
Write-Output 'Captured native test output passed synthetic secret checks; raw output was withheld.'
