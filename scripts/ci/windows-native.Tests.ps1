# Invoked by windows-native.ps1; no downloads or Go builds are needed.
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
} catch { throw 'Go PATH regression failed (output withheld).' }
finally {
    $env:PATH = $savedPath
    try {
        if ([IO.Directory]::Exists($work)) { [IO.Directory]::Delete($work, $true) }
    } catch { throw 'Go PATH regression cleanup failed (output withheld).' }
}
Write-Output 'PASS Go PATH selection and captured process startup'
