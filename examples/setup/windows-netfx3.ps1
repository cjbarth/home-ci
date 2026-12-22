# A setup script for a Windows image (docs/hosts.md, Settings): .NET Framework
# 3.5, which older .NET builds and WiX 3 need. Windows installs it as an
# optional feature, which mise does not manage. A change that needs a restart
# exits with 3010; the build restarts Windows and runs the script again.
$ErrorActionPreference = 'Stop'
$feature = Get-WindowsOptionalFeature -Online -FeatureName 'NetFx3'
if ($feature.State -ne 'Enabled') {
    $result = Enable-WindowsOptionalFeature -Online -FeatureName 'NetFx3' -All -NoRestart
    if ($result.RestartNeeded) { exit 3010 }
}
exit 0
