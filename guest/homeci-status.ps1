# Status for both Windows provisioning and runner startup. The caller sets
# StatusFile to its guest log; the host collects the same HOMECI lines.
function Status([string]$Message) {
    $line = "HOMECI $Message"
    Write-Host $line
    Add-Content -Path $StatusFile -Value $line
    try {
        $port = [IO.Ports.SerialPort]::new('COM1', 115200)
        try {
            $port.Open()
            $port.WriteLine($line)
        } finally { $port.Dispose() }
    } catch { }
    Write-StatusDisk (Get-Content -Raw -Path $StatusFile)
}

# QEMU on the Mac has no serial port that Windows on ARM can open, so it
# attaches a 1 MiB raw USB disk, and the host reads these lines from it
# (internal/homeci/qemu.go). The newest lines win if they do not fit.
function Write-StatusDisk([string]$Text) {
    try {
        $disk = Get-Disk | Where-Object { $_.BusType -eq 'USB' -and $_.PartitionStyle -eq 'RAW' -and $_.Size -eq 1MB } |
            Select-Object -First 1
        if (-not $disk) { return }
        if ($disk.IsOffline) { Set-Disk -Number $disk.Number -IsOffline $false }
        if ($disk.IsReadOnly) { Set-Disk -Number $disk.Number -IsReadOnly $false }
        $bytes = [Text.Encoding]::UTF8.GetBytes($Text)
        $buffer = New-Object byte[] (1MB)
        $count = [Math]::Min($bytes.Length, $buffer.Length - 512)
        [Array]::Copy($bytes, $bytes.Length - $count, $buffer, 0, $count)
        $stream = [IO.FileStream]::new("\\.\PhysicalDrive$($disk.Number)", 'Open', 'ReadWrite', 'ReadWrite')
        try { $stream.Write($buffer, 0, $buffer.Length); $stream.Flush() } finally { $stream.Close() }
    } catch { }
}
