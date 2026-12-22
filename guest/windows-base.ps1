<#
.SYNOPSIS
  Prepares a Windows 11 base image: Windows updates, Git, the Visual Studio C++
  tools, mise, the tools and packages that jobs used since the last refresh
  (tools.txt), and the setup scripts of the host's settings (setup-*.ps1).
  Each job's checkout decides its versions (README.md, Baked tools and
  packages), so nothing here reads the repo.

.DESCRIPTION
  First run: windows-base.ps1 -Seed <folder>. The folder holds this script,
  job-agent.ps1, bake-tools.sh, tools.txt, the setup scripts, any drivers (.inf with their files)
  and base.txt (password=<runner password>, and shutdown=1 when the host waits
  for the VM to power off). The first run installs the drivers, copies the rest to
  C:\HomeCI\setup and registers a SYSTEM task that runs the steps at every
  startup until they are done. The Windows Update API refuses remote sessions,
  so the steps always run in that task, never in the host's shell.

  Progress goes to COM1, a status disk on the Mac and to
  C:\HomeCI\base-status.txt as lines that start with "HOMECI ". The last is "HOMECI base-ready" or "HOMECI base-failed ...".
#>
param([string]$Seed, [switch]$Resume)
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$HomeCI = 'C:\HomeCI'
$Setup = Join-Path $HomeCI 'setup'
$StatusFile = Join-Path $HomeCI 'base-status.txt'
$TaskName = 'HomeCIBaseSetup'
$Arm = $env:PROCESSOR_ARCHITECTURE -eq 'ARM64'

. (Join-Path $PSScriptRoot 'homeci-status.ps1')

function Read-Settings {
    $settings = @{}
    foreach ($line in Get-Content (Join-Path $Setup 'base.txt')) {
        if ($line -match '^([a-z_]+)=(.*)$') { $settings[$Matches[1]] = $Matches[2] }
    }
    $settings
}

function Get-Done {
    $file = Join-Path $Setup 'done.txt'
    if (Test-Path $file) { @(Get-Content $file) } else { @() }
}

function Set-Done([string]$Step) { Add-Content -Path (Join-Path $Setup 'done.txt') -Value $Step }

function Get-Verified([string]$Url, [string]$Sha256, [string]$Name) {
    if ($Sha256 -notmatch '^[0-9a-fA-F]{64}$') { throw "No SHA-256 for $Url" }
    $path = Join-Path $env:TEMP $Name
    Invoke-WebRequest -UseBasicParsing -Uri $Url -OutFile $path
    if ((Get-FileHash -Path $path -Algorithm SHA256).Hash -ne $Sha256.ToUpperInvariant()) {
        Remove-Item $path
        throw "SHA-256 mismatch: $Url"
    }
    $path
}

function Add-MachinePath([string]$Folder) {
    $current = [Environment]::GetEnvironmentVariable('Path', 'Machine') -split ';' | Where-Object { $_ -and $_ -ne $Folder }
    [Environment]::SetEnvironmentVariable('Path', (@($Folder) + $current) -join ';', 'Machine')
    $env:Path = "$Folder;$env:Path"
}

function Step-Updates {
    $rounds = Join-Path $Setup 'update-rounds.txt'
    $count = if (Test-Path $rounds) { [int](Get-Content $rounds) + 1 } else { 1 }
    if ($count -gt 30) { throw 'Windows Update did not settle in 30 rounds' }
    Set-Content -Path $rounds -Value $count
    $session = New-Object -ComObject Microsoft.Update.Session
    $found = $session.CreateUpdateSearcher().Search("IsInstalled=0 and IsHidden=0 and Type='Software'").Updates
    if ($found.Count -eq 0) { return 'done' }
    $updates = New-Object -ComObject Microsoft.Update.UpdateColl
    foreach ($update in $found) {
        if (-not $update.EulaAccepted) { $update.AcceptEula() }
        [void]$updates.Add($update)
    }
    # One line for each phase, so the host sees progress between them.
    Status "base-step updates: downloading $($updates.Count)"
    $downloader = $session.CreateUpdateDownloader()
    $downloader.Updates = $updates
    [void]$downloader.Download()
    Status "base-step updates: installing $($updates.Count)"
    $installer = $session.CreateUpdateInstaller()
    $installer.Updates = $updates
    if ($installer.Install().RebootRequired) { return 'reboot' }
    'again'
}

function Step-Git {
    $release = Invoke-RestMethod -Uri 'https://api.github.com/repos/git-for-windows/git/releases/latest' -Headers @{ 'User-Agent' = 'home-ci' }
    $pattern = if ($Arm) { '^Git-[\d.]+-arm64\.exe$' } else { '^Git-[\d.]+-64-bit\.exe$' }
    $asset = @($release.assets | Where-Object { $_.name -match $pattern })
    if ($asset.Count -ne 1) { throw 'Git for Windows has no single installer for this architecture' }
    $installer = Get-Verified $asset[0].browser_download_url ($asset[0].digest -replace '^sha256:', '') 'homeci-git.exe'
    $process = Start-Process -FilePath $installer -Wait -PassThru -ArgumentList @(
        '/VERYSILENT', '/NORESTART', '/NOCANCEL', '/SP-', '/SUPPRESSMSGBOXES', '/o:PathOption=Cmd')
    if ($process.ExitCode -ne 0) { throw "Git installer exit $($process.ExitCode)" }
    Remove-Item $installer
    # `shell: bash` steps need Git's bash ahead of any other bash.exe on the
    # PATH, such as WSL's.
    Add-MachinePath 'C:\Program Files\Git\bin'
    & 'C:\Program Files\Git\cmd\git.exe' config --system core.longpaths true | Out-Host
    if ($LASTEXITCODE -ne 0) { throw 'git config failed' }
    'done'
}

function Step-BuildTools {
    $installer = Join-Path $env:TEMP 'homeci-vs-buildtools.exe'
    Invoke-WebRequest -UseBasicParsing -Uri 'https://aka.ms/vs/17/release/vs_buildtools.exe' -OutFile $installer
    $signature = Get-AuthenticodeSignature $installer
    if ($signature.Status -ne 'Valid' -or $signature.SignerCertificate.Subject -notmatch 'O=Microsoft Corporation') {
        throw 'The Visual Studio Build Tools installer is not signed by Microsoft'
    }
    $components = @('--add', 'Microsoft.VisualStudio.Workload.VCTools', '--includeRecommended')
    if ($Arm) { $components += @('--add', 'Microsoft.VisualStudio.Component.VC.Tools.ARM64') }
    $process = Start-Process -FilePath $installer -Wait -PassThru -ArgumentList (@('--quiet', '--wait', '--norestart', '--nocache') + $components)
    Remove-Item $installer
    if ($process.ExitCode -eq 3010) { return 'reboot' }
    if ($process.ExitCode -ne 0) { throw "Visual Studio Build Tools installer exit $($process.ExitCode)" }
    $toolset = if ($Arm) { 'Microsoft.VisualStudio.Component.VC.Tools.ARM64' } else { 'Microsoft.VisualStudio.Component.VC.Tools.x86.x64' }
    $found = & "${env:ProgramFiles(x86)}\Microsoft Visual Studio\Installer\vswhere.exe" -products * -requires $toolset -property installationPath
    if (-not $found) { throw "vswhere does not find $toolset" }
    'done'
}

function Step-Settings {
    $keys = @(
        # Developer Mode lets jobs make symbolic links, as Git and Flutter do.
        @('HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\AppModelUnlock', 'AllowDevelopmentWithoutDevLicense', 1),
        @('HKLM\SYSTEM\CurrentControlSet\Control\FileSystem', 'LongPathsEnabled', 1),
        @('HKLM\SYSTEM\CurrentControlSet\Control\BitLocker', 'PreventDeviceEncryption', 1),
        # A clone must not update or restart itself during a job; a refresh
        # brings updates.
        @('HKLM\SOFTWARE\Policies\Microsoft\Windows\WindowsUpdate\AU', 'NoAutoUpdate', 1)
    )
    foreach ($key in $keys) {
        # reg add changes the named value without replacing the key or its subkeys.
        reg.exe add $key[0] /v $key[1] /t REG_DWORD /d $key[2] /f /reg:64 | Out-Null
        if ($LASTEXITCODE -ne 0) { throw "reg add failed for $($key[0]) $($key[1]) (exit $LASTEXITCODE)" }
    }
    # Real-time scanning of build trees multiplies build times; the clone is
    # discarded after one job.
    try { Add-MpPreference -ExclusionPath $HomeCI, 'C:\Users\runner' } catch { Status "base-step settings: no Defender exclusions ($($_.Exception.Message))" }
    powercfg /hibernate off | Out-Null
    powercfg /change standby-timeout-ac 0 | Out-Null
    'done'
}

function Step-Agent([hashtable]$BaseSettings) {
    $password = $BaseSettings['password']
    if (-not (Get-LocalUser -Name 'runner' -ErrorAction SilentlyContinue)) {
        New-LocalUser -Name 'runner' -Password (ConvertTo-SecureString $password -AsPlainText -Force) -PasswordNeverExpires | Out-Null
        Add-LocalGroupMember -Group 'Administrators' -Member 'runner'
    }
    $agent = Join-Path $HomeCI 'agent'
    New-Item -ItemType Directory -Force -Path $agent | Out-Null
    Copy-Item (Join-Path $Setup 'job-agent.ps1') (Join-Path $agent 'job-agent.ps1') -Force
    Copy-Item (Join-Path $Setup 'homeci-status.ps1') (Join-Path $agent 'homeci-status.ps1') -Force
    $action = New-ScheduledTaskAction -Execute 'powershell.exe' -Argument "-NoProfile -ExecutionPolicy Bypass -File $agent\job-agent.ps1 -Boot"
    $taskSettings = New-ScheduledTaskSettingsSet -ExecutionTimeLimit (New-TimeSpan -Hours 4) -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries
    Register-ScheduledTask -TaskName 'HomeCIJob' -Action $action -Trigger (New-ScheduledTaskTrigger -AtStartup) `
        -User 'runner' -Password $password -RunLevel Highest -Settings $taskSettings -Force | Out-Null
    'done'
}

# Runs a script as runner, which from SYSTEM only a scheduled task can do, and
# returns the lines that it outputs. The task can start with the environment
# from before a step changed it, so a script reads what it needs of it again.
function Invoke-AsRunner([hashtable]$BaseSettings, [int]$Minutes, [string]$Script) {
    $file = Join-Path $HomeCI 'as-runner.ps1'
    $result = Join-Path $HomeCI 'as-runner.txt'
    Remove-Item $result -ErrorAction SilentlyContinue
    Set-Content -Path $file -Value @"
`$ErrorActionPreference = 'Stop'
try { `$lines = @(& { $Script }) + 'ok' } catch { `$lines = @("failed: `$(`$_.Exception.Message)") }
Set-Content -Path '$result.partial' -Value `$lines
Move-Item '$result.partial' '$result'
"@
    $action = New-ScheduledTaskAction -Execute 'powershell.exe' -Argument "-NoProfile -ExecutionPolicy Bypass -File $file"
    Register-ScheduledTask -TaskName 'HomeCIAsRunner' -Action $action -User 'runner' -Password $BaseSettings['password'] `
        -RunLevel Highest -Force | Out-Null
    try {
        Start-ScheduledTask -TaskName 'HomeCIAsRunner'
        $deadline = (Get-Date).AddMinutes($Minutes)
        while (-not (Test-Path $result) -and (Get-Date) -lt $deadline) { Start-Sleep 5 }
    } finally {
        Unregister-ScheduledTask -TaskName 'HomeCIAsRunner' -Confirm:$false
        Remove-Item $file -ErrorAction SilentlyContinue
    }
    if (-not (Test-Path $result)) { throw "The script as runner did not finish in $Minutes minutes" }
    $lines = @(Get-Content $result)
    Remove-Item $result
    if ($lines[-1] -ne 'ok') { throw "As runner: $($lines[-1])" }
    $lines | Select-Object -SkipLast 1
}

# Jobs can install what they need with winget. Windows ships it in App
# Installer, which an ISO may carry in a version that does not work and which
# registers per user. Jobs run as runner, so runner repairs its own with
# Microsoft's module and then installs mise with it, which proves that jobs
# can use it. The module refuses to run as SYSTEM in Windows PowerShell, so
# this task only installs it for all users.
function Step-Winget([hashtable]$BaseSettings) {
    Install-PackageProvider -Name NuGet -Force | Out-Null
    Install-Module -Name Microsoft.WinGet.Client -Repository PSGallery -Scope AllUsers -Force | Out-Null
    $versions = Invoke-AsRunner $BaseSettings 30 @'
    Import-Module Microsoft.WinGet.Client
    Repair-WinGetPackageManager -Latest | Out-Null
    winget install --id jdx.mise --exact --source winget --silent --accept-package-agreements --accept-source-agreements --disable-interactivity | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "winget install jdx.mise exit $LASTEXITCODE" }
    $env:Path = [Environment]::GetEnvironmentVariable('Path', 'Machine') + ';' + [Environment]::GetEnvironmentVariable('Path', 'User')
    $mise = mise --version
    if ($LASTEXITCODE -ne 0) { throw "mise --version exit $LASTEXITCODE" }
    "winget $(winget --version), mise $mise"
'@
    Status "base-step winget: $versions"
    'done'
}

function Step-Tools([hashtable]$BaseSettings) {
    # mise's own default is a Unix path on the current drive.
    $folder = Join-Path $HomeCI 'mise'
    New-Item -ItemType Directory -Force -Path $folder | Out-Null
    [Environment]::SetEnvironmentVariable('MISE_SYSTEM_DATA_DIR', $folder, 'Machine')
    $baked = Invoke-AsRunner $BaseSettings 180 @'
    $env:Path = [Environment]::GetEnvironmentVariable('Path', 'Machine') + ';' + [Environment]::GetEnvironmentVariable('Path', 'User')
    $env:MISE_SYSTEM_DATA_DIR = [Environment]::GetEnvironmentVariable('MISE_SYSTEM_DATA_DIR', 'Machine')
    & 'C:\Program Files\Git\bin\bash.exe' 'C:/HomeCI/setup/bake-tools.sh' 'C:/HomeCI/setup/tools.txt'
    if ($LASTEXITCODE -ne 0) { throw "bake-tools.sh exit $LASTEXITCODE" }
'@
    foreach ($line in $baked) { Status "base-step tools: $line" }
    'done'
}

# Each script runs once; an exit code of 3010 restarts Windows, and the
# script runs again after the restart.
function Step-Setup {
    foreach ($script in Get-ChildItem -Path $Setup -Filter 'setup-*.ps1' | Sort-Object Name) {
        if ((Get-Done) -contains "setup:$($script.Name)") { continue }
        Status "base-step setup: $($script.Name)"
        $env:HOMECI_JOB_USER = 'runner'
        & powershell.exe -NoProfile -ExecutionPolicy Bypass -File $script.FullName | Out-Host
        if ($LASTEXITCODE -eq 3010) { return 'reboot' }
        if ($LASTEXITCODE -ne 0) { throw "$($script.Name) exit $LASTEXITCODE" }
        Set-Done "setup:$($script.Name)"
    }
    'done'
}

function Step-Finish {
    Unregister-ScheduledTask -TaskName $TaskName -Confirm:$false
    $winlogon = 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion\Winlogon'
    Set-ItemProperty -Path $winlogon -Name 'AutoAdminLogon' -Value '0'
    Remove-ItemProperty -Path $winlogon -Name 'DefaultPassword' -ErrorAction SilentlyContinue
    Remove-Item -Recurse -Force $Setup, "$env:TEMP\*" -ErrorAction SilentlyContinue
    'done'
}

if ($Seed) {
    New-Item -ItemType Directory -Force -Path $Setup | Out-Null
    foreach ($file in 'windows-base.ps1', 'job-agent.ps1', 'homeci-status.ps1', 'bake-tools.sh', 'tools.txt', 'base.txt') { Copy-Item (Join-Path $Seed $file) $Setup -Force }
    Get-ChildItem -Path $Seed -Filter 'setup-*.ps1' | Copy-Item -Destination $Setup -Force
    # Drivers on the seed disc: on the Mac, the virtio network driver, which
    # the steps need for every download.
    foreach ($inf in Get-ChildItem -Path $Seed -Filter '*.inf') { pnputil.exe /add-driver $inf.FullName /install | Out-Host }
    $action = New-ScheduledTaskAction -Execute 'powershell.exe' -Argument "-NoProfile -ExecutionPolicy Bypass -File $Setup\windows-base.ps1 -Resume"
    $principal = New-ScheduledTaskPrincipal -UserId 'SYSTEM' -LogonType ServiceAccount -RunLevel Highest
    $taskSettings = New-ScheduledTaskSettingsSet -ExecutionTimeLimit ([TimeSpan]::Zero) -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries
    Register-ScheduledTask -TaskName $TaskName -Action $action -Trigger (New-ScheduledTaskTrigger -AtStartup) `
        -Principal $principal -Settings $taskSettings -Force | Out-Null
    Start-ScheduledTask -TaskName $TaskName
    Status 'base-step started'
    exit 0
}
if (-not $Resume) { throw 'Use -Seed <folder> for the first run' }

$settings = Read-Settings
$shutdown = $settings['shutdown'] -eq '1'
$steps = [ordered]@{
    updates = { Step-Updates }; git = { Step-Git }; buildtools = { Step-BuildTools }
    settings = { Step-Settings }; agent = { Step-Agent $settings }; winget = { Step-Winget $settings }
    tools = { Step-Tools $settings }; setup = { Step-Setup }
}
try {
    for ($i = 0; $i -lt 60 -and -not (Resolve-DnsName api.github.com -ErrorAction SilentlyContinue); $i++) { Start-Sleep 5 }
    $done = Get-Done
    foreach ($name in $steps.Keys) {
        if ($done -contains $name) { continue }
        for ($round = 1; ; $round++) {
            if ($round -gt 12) { throw "$name did not finish in 12 rounds" }
            Status "base-step $name"
            $outcome = @(& $steps[$name])[-1]
            if ($outcome -eq 'done') { Set-Done $name; break }
            if ($outcome -eq 'reboot') { Status "base-step ${name}: restarting"; Restart-Computer -Force; exit 0 }
        }
    }
    Step-Finish | Out-Null
    Status 'base-ready'
} catch {
    Status "base-failed $($_.InvocationInfo.ScriptLineNumber): $($_.Exception.Message)"
}
if ($shutdown) { Stop-Computer -Force }
