# Invoked by windows-native.ps1; no downloads or Go builds are needed.
$fixtureSha = 'a' * 40
$fixtureBaseline = "v0.0.0-ci-$fixtureSha"
$fixtureTag = 'v9.8.7-rc.1+test'
Assert-CandidateVersions "commit-$fixtureSha" $fixtureBaseline '' $fixtureSha
Assert-CandidateVersions "commit-$fixtureSha" $fixtureBaseline '' ''
Assert-CandidateVersions $fixtureTag $fixtureBaseline $fixtureTag $fixtureSha
foreach ($case in @(
    @{ Version = $fixtureTag; Baseline = $fixtureBaseline; Tag = ''; Commit = $fixtureSha },
    @{ Version = $fixtureTag; Baseline = $fixtureBaseline; Tag = $fixtureTag; Commit = '' },
    @{ Version = $fixtureTag; Baseline = "v0.0.0-ci-$('b' * 40)"; Tag = $fixtureTag; Commit = $fixtureSha },
    @{ Version = "commit-$fixtureSha"; Baseline = $fixtureBaseline; Tag = $fixtureTag; Commit = $fixtureSha },
    @{ Version = $fixtureBaseline; Baseline = $fixtureBaseline; Tag = $fixtureBaseline; Commit = $fixtureSha },
    @{ Version = "$fixtureTag`n"; Baseline = $fixtureBaseline; Tag = "$fixtureTag`n"; Commit = $fixtureSha }
)) {
    $rejected = $false
    try { Assert-CandidateVersions @case }
    catch { $rejected = $true }
    if (-not $rejected) { throw 'Invalid Windows candidate versions were accepted.' }
}

# Use a local Windows executable as a synthetic Go installation so discovery
# and Process.Start are both exercised, including paths containing spaces.
$savedPath = $env:PATH
$work = Join-Path ([IO.Path]::GetTempPath()) ([Guid]::NewGuid().ToString('N'))
try {
    $first = Join-Path $work 'first Go installation'
    $second = Join-Path $work 'second Go installation'
    $empty = Join-Path $work 'empty path'
    foreach ($directory in @($first, $second, $empty)) {
        $null = [IO.Directory]::CreateDirectory($directory)
    }
    $fixture = Join-Path $env:SystemRoot 'System32/cmd.exe'
    foreach ($directory in @($first, $second)) {
        [IO.File]::Copy($fixture, (Join-Path $directory 'go.exe'))
    }
    foreach ($case in @(
        @{ Path = "$first;$second"; Expected = $first },
        @{ Path = "$second;$first"; Expected = $second },
        @{ Path = $first; Expected = $first }
    )) {
        $env:PATH = $case.Path
        if ((Resolve-GoExecutable) -cne (Join-Path $case.Expected 'go.exe')) {
            throw 'Unexpected Go selection.'
        }
        if ((Invoke-GoCaptured @('/d', '/c', 'echo captured-go')).Trim() -cne 'captured-go') {
            throw 'Unexpected captured output.'
        }
    }
    $env:PATH = $empty
    $message = ''
    try { $null = Invoke-GoCaptured @('version') }
    catch { $message = $_.Exception.Message }
    if ($message -cne 'Go executable was not found on PATH (path withheld).') {
        throw 'Missing Go did not fail safely.'
    }

    # A discovered but invalid executable must not expose its path on failure.
    [IO.File]::WriteAllText((Join-Path $empty 'go.exe'), 'invalid executable')
    $message = ''
    try { $null = Invoke-GoCaptured @('version') }
    catch { $message = $_.Exception.Message }
    if ($message -cne 'Native Go command could not start (output withheld).') {
        throw 'Process start did not fail safely.'
    }

    $package = 'github.com/tgsh-app/tgsh-open/scripts/release'
    $qrPackage = 'github.com/tgsh-app/tgsh-open/internal/gotdconfig'
    $assignmentPackage = 'github.com/tgsh-app/tgsh-open/internal/assignment'
    $planfilePackage = 'github.com/tgsh-app/tgsh-open/internal/planfile'
    $events = @(
        @{ Package = $package; Action = 'start' },
        @{ Package = $package; Test = 'TestInstallRelease'; Action = 'pass' },
        @{ Package = $package; Test = 'TestInstallWindowsCandidates'; Action = 'output';
            Output = "    install_windows_test.go:113: installer success mismatch C:\hidden\file`n" },
        @{ Package = $package; Test = 'TestInstallWindowsCandidates'; Action = 'fail' },
        @{ Package = $package; Action = 'fail' },
        @{ Package = $qrPackage; Test = 'TestQRDestinationWindowsACL'; Action = 'skip' },
        @{ Package = $qrPackage; Test = 'TestQRLoginFailureDiscardsSession'; Action = 'run' },
        @{ Package = 'unknown'; Test = 'unknown'; Action = 'fail'; Output = 'untrusted text' },
        @{ Package = $package; Test = 'TestInstallRelease/unknown'; Action = 'fail';
            Output = '    install_test.go:999: untrusted text' }
    ) | ForEach-Object { $_ | ConvertTo-Json -Compress }
    $summary = @(Get-NativeTestSummary ($events -join "`n") 'untrusted stderr' 7)
    foreach ($expected in @(
        'Native Go summary: phase=test exit=7',
        "Native Go result: package=$package test=TestInstallRelease status=PASS",
        "Native Go result: package=$package test=TestInstallWindowsCandidates status=FAIL at=install_windows_test.go:113",
        "Native Go result: package=$qrPackage test=TestQRDestinationWindowsACL status=SKIP",
        "Native Go result: package=$qrPackage test=TestQRLoginFailureDiscardsSession status=INCOMPLETE",
        "Native Go result: package=$qrPackage test=TestQRLoginRejectsInvalidProxyBeforeDestination status=NOT_RUN",
        "Native Go result: package=$assignmentPackage test=TestWindowsExclusiveTwoProcesses status=NOT_RUN",
        "Native Go result: package=$assignmentPackage test=TestWindowsExclusivePathReplacement status=NOT_RUN",
        "Native Go result: package=$planfilePackage test=TestSyncDirReportsRealCreateFileFailure status=NOT_RUN",
        'Native Go category=INSTALLER_EXIT'
    )) {
        if ($summary -cnotcontains $expected) { throw 'Missing safe summary record.' }
    }
    if ($summary.Count -ne 21 -or ($summary -join "`n") -match 'hidden|untrusted|unknown|999') {
        throw 'Summary exposed untrusted fields.'
    }
    $build = @(
        @{ ImportPath = 'unknown'; Action = 'build-fail' },
        @{ Package = $package; Action = 'fail'; FailedBuild = 'unknown' }
    ) | ForEach-Object { $_ | ConvertTo-Json -Compress }
    $summary = @(Get-NativeTestSummary (($build -join "`n") + "`nnot-json") 'PathTooLongException C:\hidden' 1)
    foreach ($expected in @(
        'Native Go summary: phase=build-or-startup exit=1',
        "Native Go result: package=$package test= status=BUILD_FAIL",
        'Native Go category=INVALID_JSON', 'Native Go category=PATH_LENGTH'
    )) {
        if ($summary -cnotcontains $expected) { throw 'Missing safe build summary.' }
    }

    # Exercise nonzero capture, and prove scans precede even safe summaries.
    $env:PATH = $first
    foreach ($name in @('TEMP', 'TMP', 'GOTMPDIR')) {
        if ((Invoke-GoCaptured @('/d', '/c', "echo %$name%") -TestTemp $empty).Trim() -cne $empty) {
            throw 'Controlled test temporary directory was not inherited.'
        }
    }
    foreach ($command in @('exit 7', 'echo synthetic-secret', 'echo synthetic-secret 1>&2')) {
        $records = [Collections.Generic.List[string]]::new()
        $message = ''
        try {
            Invoke-GoCaptured @('/d', '/c', $command) -TestJson -TestTemp $empty 6>&1 |
                ForEach-Object { $records.Add([string]$_) }
        } catch { $message = $_.Exception.Message }
        if ($command -ceq 'exit 7') {
            if ($message -cne 'Native Go command failed (output withheld).' -or
                $records.Count -ne 15 -or $records[0] -cne 'Native Go summary: phase=build-or-startup exit=7') {
                throw 'Nonzero capture lost its safe summary.'
            }
        } elseif ($message -cne 'Synthetic credential found in captured output (withheld).' -or $records.Count -ne 0) {
            throw 'Secret scan did not suppress the summary.'
        }
    }
} catch { throw 'Native Windows CI regression failed (output withheld).' }
finally {
    $env:PATH = $savedPath
    try {
        if ([IO.Directory]::Exists($work)) { [IO.Directory]::Delete($work, $true) }
    } catch { throw 'Go PATH regression cleanup failed (output withheld).' }
}
Write-Output 'PASS Go PATH selection and captured process startup'
Write-Output 'PASS allowlisted native failure summaries and secret scan ordering'
