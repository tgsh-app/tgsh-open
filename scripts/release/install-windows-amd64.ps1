#requires -Version 5.1
[CmdletBinding(DefaultParameterSetName = 'Install')]
param(
    [Parameter(Mandatory, ParameterSetName = 'Install')]
    [string] $Archive,

    [Parameter(Mandatory, ParameterSetName = 'Install')]
    [string] $TrustedSha256,

    [Parameter(Mandatory, ParameterSetName = 'Rollback')]
    [switch] $Rollback,

    [Parameter(Mandatory)]
    [string] $TargetDirectory
)

$ErrorActionPreference = 'Stop'
$architecture = $env:PROCESSOR_ARCHITECTURE
if ($env:PROCESSOR_ARCHITEW6432) { $architecture = $env:PROCESSOR_ARCHITEW6432 }
if ($env:OS -ne 'Windows_NT' -or $architecture -ne 'AMD64') {
    throw 'Run on Windows x86-64.'
}

function Test-InstallFile([string] $Path) {
    try { $attributes = [IO.File]::GetAttributes($Path) }
    catch [IO.FileNotFoundException] { return $false }
    if ($attributes -band ([IO.FileAttributes]::Directory -bor [IO.FileAttributes]::ReparsePoint -bor [IO.FileAttributes]::Device)) {
        throw "Expected a regular executable at $Path"
    }
    return $true
}

function Export-ZipMember($Zip, [string] $Name, [string] $Path) {
    $entries = @($Zip.Entries | Where-Object { $_.FullName -eq $Name })
    if ($entries.Count -ne 1 -or $entries[0].FullName -cne $Name -or $entries[0].Length -eq 0) {
        throw "Expected one nonempty package member: $Name"
    }
    # Write to a fixed staging path without interpreting the member name as a path.
    $inputStream = $entries[0].Open()
    try {
        $outputStream = [IO.File]::Create($Path)
        try { $inputStream.CopyTo($outputStream) }
        finally { $outputStream.Dispose() }
    } finally { $inputStream.Dispose() }
}

$target = [IO.Path]::GetFullPath($ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($TargetDirectory))
$binary = [IO.Path]::Combine($target, 'tgsh-open.exe')
$previous = "$binary.previous"
$lock = [IO.Path]::Combine($target, '.tgsh-open-install.lock')
$work = $null
$stage = $null
$lockStream = $null
try {
    if (-not $Rollback) {
        if ($TrustedSha256 -notmatch '\A[0-9a-f]{64}\z') { throw 'Provide a trusted 64-digit SHA-256.' }
        $archivePath = [IO.Path]::GetFullPath($ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($Archive))
        $name = [IO.Path]::GetFileName($archivePath)
        if ($name -cnotmatch '\Atgsh-open-[A-Za-z0-9._+-]+-windows-amd64\.zip\z' -or -not [IO.File]::Exists($archivePath)) {
            throw 'Provide a local tgsh-open Windows amd64 release archive with its original filename.'
        }
        $root = [IO.Path]::GetFileNameWithoutExtension($name)

        # Verify the same private snapshot that will be read as a ZIP.
        $work = [IO.Path]::Combine([IO.Path]::GetTempPath(), ('tgsh-open-' + [guid]::NewGuid()))
        $null = [IO.Directory]::CreateDirectory($work)
        $snapshot = [IO.Path]::Combine($work, 'archive.zip')
        [IO.File]::Copy($archivePath, $snapshot)
        if ((Get-FileHash -LiteralPath $snapshot -Algorithm SHA256).Hash -ne $TrustedSha256) {
            throw 'Archive SHA-256 mismatch.'
        }
        Add-Type -AssemblyName System.IO.Compression
        $manifest = [IO.Path]::Combine($work, 'SHA256SUMS')
        $candidate = [IO.Path]::Combine($work, 'tgsh-open.exe')
        $archiveStream = [IO.File]::OpenRead($snapshot)
        try {
            $zip = [IO.Compression.ZipArchive]::new($archiveStream, [IO.Compression.ZipArchiveMode]::Read)
            try {
                Export-ZipMember $zip "$root/SHA256SUMS" $manifest
                Export-ZipMember $zip "$root/tgsh-open.exe" $candidate
            } finally { $zip.Dispose() }
        } finally { $archiveStream.Dispose() }

        $binarySha256 = $null
        foreach ($line in [IO.File]::ReadLines($manifest)) {
            if ($line -cnotmatch '\A([0-9a-f]{64})  \./(.+)\z') { throw 'Invalid SHA256SUMS entry.' }
            if ($Matches[2] -eq 'tgsh-open.exe') {
                if ($binarySha256 -or $Matches[2] -cne 'tgsh-open.exe') {
                    throw 'Ambiguous executable entry in SHA256SUMS.'
                }
                $binarySha256 = $Matches[1]
            }
        }
        if (-not $binarySha256 -or (Get-FileHash -LiteralPath $candidate -Algorithm SHA256).Hash -ne $binarySha256) {
            throw 'Executable SHA-256 mismatch or missing SHA256SUMS entry.'
        }
        $null = [IO.Directory]::CreateDirectory($target)
    }

    $attributes = [IO.File]::GetAttributes($target)
    if (-not ($attributes -band [IO.FileAttributes]::Directory) -or ($attributes -band [IO.FileAttributes]::ReparsePoint)) {
        throw 'The target must be an ordinary directory.'
    }
    $lockStream = [IO.File]::Open($lock, [IO.FileMode]::CreateNew, [IO.FileAccess]::Write, [IO.FileShare]::None)
    $haveBinary = Test-InstallFile $binary
    $havePrevious = Test-InstallFile $previous
    if ($Rollback) {
        if (-not $havePrevious) { throw 'No previous executable to restore.' }
        $candidate = $previous
    } elseif (-not $haveBinary -and $havePrevious) {
        throw 'Restore the previous executable before updating this target.'
    }

    if (-not $Rollback -and $haveBinary) {
        $installed = Get-FileHash -LiteralPath $binary -Algorithm SHA256 -ErrorAction SilentlyContinue
        if ($installed -and $installed.Hash -eq $binarySha256) {
            Write-Output "Already installed $binary"
            return
        }
    }

    $stage = [IO.Path]::Combine($target, ('.tgsh-open-install-' + [guid]::NewGuid()))
    $null = [IO.Directory]::CreateDirectory($stage)
    $next = [IO.Path]::Combine($stage, 'next.exe')
    [IO.File]::Copy($candidate, $next)
    if ($haveBinary) {
        $backup = $previous
        if ($Rollback) { $backup = [IO.Path]::Combine($stage, 'displaced.exe') }
        try {
            [IO.File]::Replace($next, $binary, $backup)
        } catch {
            # Some replacement errors occur after Windows has moved the old binary.
            if (-not [IO.File]::Exists($binary) -and [IO.File]::Exists($backup)) {
                try { [IO.File]::Copy($backup, $binary) }
                catch {
                    if ($Rollback) { $stage = $null }
                    throw "Replacement failed. Recover the displaced executable from $backup. $_"
                }
            }
            throw
        }
    } else {
        [IO.File]::Move($next, $binary)
    }
    if ($Rollback) { Write-Output "Restored $binary" }
    else { Write-Output "Installed $binary" }
} finally {
    if ($stage) { Remove-Item -LiteralPath $stage -Recurse -Force -ErrorAction Continue }
    if ($lockStream) {
        $lockStream.Dispose()
        Remove-Item -LiteralPath $lock -Force -ErrorAction Continue
    }
    if ($work) { Remove-Item -LiteralPath $work -Recurse -Force -ErrorAction Continue }
}
