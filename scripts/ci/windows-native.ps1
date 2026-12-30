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
function Assert-CandidateVersions([string] $Version, [string] $Baseline, [string] $Tag, [string] $Commit) {
    $shaPattern = '\A([0-9a-f]{40}|[0-9a-f]{64})\z'
    $tagPattern = '\Av(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?(\+[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?\z'
    if (-not $Tag -and -not $Commit -and $Version.StartsWith('commit-', [StringComparison]::Ordinal)) {
        $Commit = $Version.Substring('commit-'.Length)
    }
    if ($Commit -cnotmatch $shaPattern) { throw 'Require the full candidate commit SHA.' }
    $expected = "commit-$Commit"
    if ($Tag) {
        if ($Tag.Length -gt 128 -or $Tag -cnotmatch $tagPattern) { throw 'Invalid approved release tag.' }
        $expected = $Tag
    }
    if ($Version -cne $expected) { throw 'Unexpected candidate version.' }
    if ($Baseline -cne "v0.0.0-ci-$Commit" -or $Baseline -ceq $Version) {
        throw 'The Windows baseline must have a distinct version from the same commit.'
    }
}

Assert-CandidateVersions $env:TGSH_WINDOWS_VERSION $env:TGSH_WINDOWS_BASELINE_VERSION `
    $env:TGSH_WINDOWS_RELEASE_TAG $env:TGSH_WINDOWS_EXPECTED_SHA

$required = @{
    'github.com/tgsh-app/tgsh-open/internal/assignment' = @(
        'TestWindowsExclusiveTwoProcesses', 'TestWindowsExclusiveCrashRelease', 'TestWindowsExclusivePathReplacement',
        'TestWindowsExclusiveContextCancel', 'TestWindowsExclusiveLegacyClaim', 'TestWindowsExclusiveUnixParity'
    )
    'github.com/tgsh-app/tgsh-open/internal/planfile' = @(
        'TestSyncDirToleratesVolumeLimits', 'TestSyncDirReportsRealCreateFileFailure',
        'TestMkdirPrivateOwnerAndInheritance', 'TestMkdirPrivateRefusesOtherUsers'
    )
    'github.com/tgsh-app/tgsh-open/internal/gotdconfig' = @(
        'TestQRDestinationWindowsACL', 'TestQRLoginFailureDiscardsSession', 'TestQRLoginRejectsInvalidProxyBeforeDestination'
    )
    'github.com/tgsh-app/tgsh-open/scripts/release' = @('TestInstallRelease', 'TestInstallWindowsCandidates')
}

# Only fixed vocabulary and bounded numeric locations may leave captured output.
function Get-NativeTestSummary([string] $Output, [string] $Diagnostics, [int] $ExitCode) {
    $files = @{
        TestWindowsExclusiveTwoProcesses = 'lock_windows_test.go'
        TestWindowsExclusiveCrashRelease = 'lock_windows_test.go'
        TestWindowsExclusivePathReplacement = 'lock_windows_test.go'
        TestWindowsExclusiveContextCancel = 'lock_windows_test.go'
        TestWindowsExclusiveLegacyClaim = 'lock_windows_test.go'
        TestWindowsExclusiveUnixParity = 'lock_windows_test.go'
        TestSyncDirToleratesVolumeLimits = 'private_windows_test.go'
        TestSyncDirReportsRealCreateFileFailure = 'private_windows_test.go'
        TestMkdirPrivateOwnerAndInheritance = 'private_windows_test.go'
        TestMkdirPrivateRefusesOtherUsers = 'private_windows_test.go'
        TestQRDestinationWindowsACL = 'qr_destination_windows_test.go'
        TestQRLoginFailureDiscardsSession = 'qr_login_test.go'
        TestQRLoginRejectsInvalidProxyBeforeDestination = 'qr_login_test.go'
        TestInstallRelease = 'install_test.go'
        TestInstallWindowsCandidates = 'install_windows_test.go'
    }
    $states = @{}; $locations = @{}
    $actions = @{ run = 'INCOMPLETE'; pass = 'PASS'; fail = 'FAIL'; skip = 'SKIP' }
    $phase = 'build-or-startup'
    $invalid = $false
    foreach ($line in ($Output -split '\r?\n')) {
        if (-not $line.Trim()) { continue }
        try { $event = ConvertFrom-Json -InputObject $line -AsHashtable -ErrorAction Stop }
        catch { $invalid = $true; continue }
        if ($event -isnot [Collections.IDictionary]) { $invalid = $true; continue }
        # Build events use ImportPath; runtime events use Package. Never echo
        # either field: select package/test names from our own fixed lists.
        foreach ($package in $required.Keys) {
            if ($event['Package'] -cne $package -and $event['ImportPath'] -cne $package) { continue }
            $test = $null
            foreach ($name in $required[$package]) {
                if ($event['Test'] -ceq $name) { $test = $name; break }
            }
            if ($event['Test'] -and -not $test) { continue }
            $key = "$package/$test"
            foreach ($action in $actions.Keys) {
                if ($event['Action'] -ceq $action) { $states[$key] = $actions[$action] }
            }
            if ($event['Action'] -ceq 'build-fail' -or
                ($event['Action'] -ceq 'fail' -and $event['FailedBuild'])) { $states["$package/"] = 'BUILD_FAIL' }
            if ($event['Action'] -ceq 'start' -or ($test -and $event['Action'] -ceq 'run')) { $phase = 'test' }
            if ($test -and $event['Output'] -is [string]) {
                $basename = $files[$test]
                if ($event['Output'] -cmatch ('(?m)^\s*' + [regex]::Escape($basename) + ':([1-9][0-9]{0,5}):')) {
                    $locations[$key] = " at=$($basename):$([int]$Matches[1])"
                }
            }
        }
    }
    "Native Go summary: phase=$phase exit=$ExitCode"
    if ($invalid) { 'Native Go category=INVALID_JSON' }
    foreach ($package in ($required.Keys | Sort-Object)) {
        foreach ($test in (@('') + $required[$package])) {
            $key = "$package/$test"
            $state = if ($states.ContainsKey($key)) { $states[$key] } else { 'NOT_RUN' }
            $location = if ($locations.ContainsKey($key)) { $locations[$key] } else { '' }
            "Native Go result: package=$package test=$test status=$state$location"
        }
    }
    $categories = @{
        PATH_LENGTH = 'filename or extension is too long|file name is too long|PathTooLongException'
        ACCESS_DENIED = 'Access is denied|Permission denied'
        RESOURCE_EXHAUSTED = 'out of memory|not enough memory|cannot allocate memory'
        TOOLCHAIN_REQUIREMENT = 'requires go >=|go.mod requires go'
        MODULE_RESOLUTION = 'module lookup disabled|missing go.sum entry|no required module provides package'
        BUILD_CONSTRAINTS = 'build constraints exclude all Go files'
        POWERSHELL_MISSING = 'Windows installer requires powershell.exe|requires Windows PowerShell'
        ARTIFACT_VALIDATION = 'candidate trust, manifest or license verification failed'
        INSTALLER_EXIT = 'installer success mismatch'
        CANDIDATE_CLI = 'installed candidate failed offline CLI/version checks'
        PRIVATE_DIRECTORY = 'could not create a private QR login directory on this filesystem'
    }
    foreach ($category in ($categories.Keys | Sort-Object)) {
        if (($Output + $Diagnostics) -match $categories[$category]) { "Native Go category=$category" }
    }
}

# Do not print raw compiler/test/subprocess output, even on failure.
function Resolve-GoExecutable {
    try {
        # Application discovery can return multiple installations in PATH order.
        return @(Get-Command go.exe -CommandType Application -All -ErrorAction Stop)[0].Source
    } catch { throw 'Go executable was not found on PATH (path withheld).' }
}

function Invoke-GoCaptured([string[]] $GoArguments, [switch] $TestJson, [string] $TestTemp) {
    $info = [Diagnostics.ProcessStartInfo]::new()
    $info.FileName = Resolve-GoExecutable
    $info.WorkingDirectory = (Get-Location).ProviderPath
    $info.UseShellExecute = $false
    $info.RedirectStandardOutput = $true
    $info.RedirectStandardError = $true
    if ($TestTemp) {
        foreach ($name in @('TEMP', 'TMP', 'GOTMPDIR')) { $info.Environment[$name] = $TestTemp }
    }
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
        if ($TestJson) {
            # Host stream keeps summary records out of the returned JSON string.
            Get-NativeTestSummary $output $diagnostics $process.ExitCode | ForEach-Object { Write-Host $_ }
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

$pattern = '^(' + (($required.Values | ForEach-Object { $_ }) -join '|') + ')$'
$testTemp = $null
try {
    # Legacy Windows PowerShell/.NET also opens nested installer paths. Use a
    # short, owned runner-local root; the tests retain their spaced directories.
    $parent = if ($env:RUNNER_TEMP) { $env:RUNNER_TEMP } else { [IO.Path]::GetTempPath() }
    $path = Join-Path $parent ('wn-' + [Guid]::NewGuid().ToString('N').Substring(0, 12))
    try { $null = New-Item -ItemType Directory -Path $path }
    catch { throw 'Native test temporary directory creation failed (path withheld).' }
    $testTemp = $path
    $output = Invoke-GoCaptured @(
        'test', '-mod=readonly', '-p=2', '-count=1', '-timeout=15m', '-json', '-run', $pattern,
        './internal/assignment', './internal/planfile', './internal/gotdconfig', './scripts/release'
    ) -TestJson -TestTemp $testTemp
} finally {
    if ($testTemp) {
        try { [IO.Directory]::Delete($testTemp, $true) }
        catch { throw 'Native test temporary directory cleanup failed (path withheld).' }
    }
}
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
