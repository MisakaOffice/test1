param(
    [Parameter(Mandatory = $true)][ValidatePattern('^[a-f0-9]{24}$')][string]$Attempt,
    [Parameter(Mandatory = $true)][ValidateSet('r2', 'r3')][string]$Revision
)

$ErrorActionPreference = 'Stop'
if ($env:COMPUTERNAME -ne 'CL-LTSC-1820' -or $env:SystemDrive -ne 'C:') {
    throw 'Not the disposable LAN acceptance guest.'
}
$version = Get-ItemProperty -LiteralPath 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion'
if ($version.EditionID -ne 'EnterpriseS' -or $version.CurrentBuildNumber -ne '19044') {
    throw 'Not the enrolled Windows 10 LTSC guest.'
}
Add-Type -TypeDefinition @'
using System;
using System.Runtime.InteropServices;
public static class LandistWindowsQa {
    [DllImport("kernel32.dll", SetLastError=true)]
    [return: MarshalAs(UnmanagedType.Bool)]
    public static extern bool IsNativeVhdBoot([MarshalAs(UnmanagedType.Bool)] out bool nativeVhd);
    [DllImport("kernel32.dll")] public static extern uint WTSGetActiveConsoleSessionId();
    [DllImport("user32.dll")] public static extern IntPtr GetShellWindow();
    [DllImport("user32.dll", CharSet=CharSet.Unicode)] public static extern IntPtr FindWindow(string name, string title);
    [DllImport("user32.dll")] public static extern bool IsWindowVisible(IntPtr window);
    [DllImport("user32.dll")] public static extern uint GetWindowThreadProcessId(IntPtr window, out uint process);
    [DllImport("user32.dll", SetLastError=true)] public static extern IntPtr OpenInputDesktop(uint flags, bool inherit, uint access);
    [DllImport("user32.dll")] public static extern bool CloseDesktop(IntPtr desktop);
    [DllImport("user32.dll", CharSet=CharSet.Unicode)] public static extern bool GetUserObjectInformation(IntPtr handle, int index, System.Text.StringBuilder name, int bytes, out int needed);
}
'@
$native = $false
if (-not [LandistWindowsQa]::IsNativeVhdBoot([ref]$native) -or -not $native) { throw 'Native VHD boot not confirmed.' }
$session = (Get-Process -Id $PID).SessionId
if ($session -le 0 -or $session -ne [LandistWindowsQa]::WTSGetActiveConsoleSessionId()) {
    throw 'Not the active interactive console session.'
}
$desktop = [LandistWindowsQa]::OpenInputDesktop(0, $false, 1)
if ($desktop -eq [IntPtr]::Zero) { throw 'Input desktop is unavailable.' }
try {
    $desktopName = [Text.StringBuilder]::new(128)
    [int]$required = 0
    if (-not [LandistWindowsQa]::GetUserObjectInformation($desktop, 2, $desktopName, 256, [ref]$required) -or $desktopName.ToString() -ne 'Default') {
        throw 'The active desktop is not unlocked.'
    }
} finally {
    [void][LandistWindowsQa]::CloseDesktop($desktop)
}
$shellWindow = [LandistWindowsQa]::GetShellWindow()
$taskbar = [LandistWindowsQa]::FindWindow('Shell_TrayWnd', $null)
[uint32]$shellPid = 0
[uint32]$taskbarPid = 0
[void][LandistWindowsQa]::GetWindowThreadProcessId($shellWindow, [ref]$shellPid)
[void][LandistWindowsQa]::GetWindowThreadProcessId($taskbar, [ref]$taskbarPid)
if ($shellPid -eq 0 -or $shellPid -ne $taskbarPid -or -not [LandistWindowsQa]::IsWindowVisible($taskbar)) {
    throw 'Explorer shell or visible taskbar not confirmed.'
}
if ((Get-Process -Id $shellPid).Path -ne "$env:SystemRoot\Explorer.EXE") { throw 'Unexpected shell executable.' }
$explorer = Get-Process -Id $shellPid
if ($explorer.Path -ne 'C:\Windows\explorer.exe' -or $explorer.SessionId -ne $session) {
    throw 'Unexpected Explorer process or session.'
}
$markerDirectory = [Environment]::GetFolderPath([Environment+SpecialFolder]::LocalApplicationData)
if ($markerDirectory -ne 'C:\Users\CloudLab1820\AppData\Local') { throw 'Unexpected test account marker directory.' }
$path = Join-Path $markerDirectory "CloudOS-Landist-QA-$Revision.txt"
$bytes = [Text.Encoding]::ASCII.GetBytes("CloudOS LAN final RC QA $Revision $Attempt`r`n")
$port = New-Object IO.Ports.SerialPort 'COM1',115200,'None',8,'One'
$port.WriteTimeout = 2000
$port.Open()
try {
    $output = [IO.File]::Open($path, 'CreateNew', 'Write', 'None')
    try {
        $output.Write($bytes, 0, $bytes.Length)
        $output.Flush($true)
    } finally {
        $output.Dispose()
    }
    if ([Convert]::ToBase64String([IO.File]::ReadAllBytes($path)) -ne [Convert]::ToBase64String($bytes)) {
        throw 'Windows marker readback differs.'
    }
    $line = "LANDIST_WINDOWS:${Attempt}:${Revision}:nativeVhd=True:marker=True:explorer=$shellPid"
    $port.Write("$line`r`n")
    Write-Output $line
} finally {
    $port.Dispose()
}
& "$env:SystemRoot\System32\shutdown.exe" /s /t 0
if ($LASTEXITCODE -ne 0) { throw 'Windows rejected full shutdown.' }
