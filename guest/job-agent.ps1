<#
.SYNOPSIS
  Runs one GitHub Actions job in a disposable Windows VM.

.DESCRIPTION
  -Boot: the HomeCIJob task starts it at startup as the runner user. The job is
  on a disc labelled HOMECI, and the VM shuts down at the end. No disc means
  no job: it exits.
  Without -Boot, the host passes the job on standard input and stops the VM.
  The job is key=value lines: name, jit, runner_url, runner_sha256.
#>
param([switch]$Boot)
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

$StatusFile = 'C:\HomeCI\job-status.txt'
. (Join-Path $PSScriptRoot 'homeci-status.ps1')

if ($Boot) {
    Status 'job-step waiting-for-job-disc'
    $volume = $null
    for ($i = 0; $i -lt 30 -and -not $volume; $i++) {
        $volume = Get-Volume -ErrorAction SilentlyContinue | Where-Object { $_.FileSystemLabel -eq 'HOMECI' } | Select-Object -First 1
        if (-not $volume) { Start-Sleep -Seconds 1 }
    }
    if (-not $volume) { Status 'job-no-disc'; exit 0 }
}

$code = 1
try {
    Status 'job-step read-job-disc'
    if ($Boot) {
        $text = Get-Content -Raw -Path "$($volume.DriveLetter):\job.txt"
    } else {
        $text = [Console]::In.ReadToEnd()
    }
    $job = @{}
    foreach ($line in $text -split "`r?`n") {
        if ($line -match '^([a-z_0-9]+)=(.*)$') { $job[$Matches[1]] = $Matches[2] }
    }
    if ($job['runner_url'] -notlike 'https://github.com/actions/runner/releases/download/*') { throw 'Unexpected runner URL' }
    if ($job['runner_sha256'] -notmatch '^[0-9a-f]{64}$') { throw 'Missing runner SHA-256' }
    if (-not $job['jit']) { throw 'Missing JIT configuration' }
    Status "job-start $($job['name'])"
    Status 'job-step prepare-runner'
    $dir = 'C:\HomeCI\runner'
    if (Test-Path $dir) { Remove-Item -Recurse -Force $dir }
    New-Item -ItemType Directory -Path $dir | Out-Null
    $zip = Join-Path $dir 'runner.zip'
    Status 'job-step download-runner'
    Invoke-WebRequest -UseBasicParsing -Uri $job['runner_url'] -OutFile $zip
    Status 'job-step verify-runner'
    if ((Get-FileHash -Path $zip -Algorithm SHA256).Hash -ne $job['runner_sha256'].ToUpperInvariant()) {
        throw 'Runner download does not match its SHA-256'
    }
    Status 'job-step extract-runner'
    Expand-Archive -Path $zip -DestinationPath $dir
    Remove-Item $zip
    Set-Location $dir
    Status 'job-step connect-runner'
    & .\run.cmd --jitconfig $job['jit']
    $code = $LASTEXITCODE
    if ($code -ne 0) { Status "job-failed runner exit $code" }
} catch {
    Status "job-failed $($_.Exception.Message)"
} finally {
    Status "job-exit $code"
    if ($Boot) { Stop-Computer -Force }
}
exit $code
