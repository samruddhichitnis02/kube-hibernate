# Asks Windows not to idle-sleep while this script runs. Changes no settings.
# Stops by itself when the file named by -StopFile appears, or after -Hours.
param([string]$StopFile = "", [double]$Hours = 24)
Add-Type -Name Power -Namespace Win32 -MemberDefinition '[DllImport("kernel32.dll")] public static extern uint SetThreadExecutionState(uint f);'
$end = (Get-Date).AddHours($Hours)
while ((Get-Date) -lt $end) {
  # ES_CONTINUOUS | ES_SYSTEM_REQUIRED | ES_DISPLAY_REQUIRED. The display must stay on:
  # on laptops with Modern Standby, a dark screen puts the whole machine in standby.
  [Win32.Power]::SetThreadExecutionState([uint32]"0x80000003") | Out-Null
  if ($StopFile -and (Test-Path $StopFile)) { break }
  Start-Sleep -Seconds 30
}
[Win32.Power]::SetThreadExecutionState([uint32]"0x80000000") | Out-Null
