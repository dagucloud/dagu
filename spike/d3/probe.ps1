# Spike D3 orchestration. Each section prints evidence; none fails the job.
param([Parameter(Mandatory)][string]$Section)
$ErrorActionPreference = 'Continue'
$Root = 'C:\d3'
$Bin = "$Root\bin"
$Logs = "$Root\logs"

function Invoke-As([string]$Name, [string]$File, [string]$Arguments, [switch]$NoWait) {
  $cred = Import-Clixml "$Root\cred-$Name.xml"
  $out = "$Root\out\$Name-" + [guid]::NewGuid().ToString('N').Substring(0, 8)
  $p = Start-Process -FilePath $File -ArgumentList $Arguments -Credential $cred -WorkingDirectory $Root `
    -RedirectStandardOutput "$out.out" -RedirectStandardError "$out.err" -PassThru
  $null = $p.Handle
  if ($NoWait) { return $p }
  if (-not $p.WaitForExit(60000)) { "timeout"; $p.Kill() }
  Get-Content "$out.out", "$out.err" -ErrorAction SilentlyContinue
  "exit=$($p.ExitCode)"
}

function Get-TaskXml([string]$User, [string]$LogonType, [string]$Arguments) {
  @"
<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <Triggers>
    <LogonTrigger>
      <Repetition>
        <Interval>PT5M</Interval>
        <StopAtDurationEnd>false</StopAtDurationEnd>
      </Repetition>
      <Enabled>true</Enabled>
      <UserId>$User</UserId>
    </LogonTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author">
      <UserId>$User</UserId>
      <LogonType>$LogonType</LogonType>
      <RunLevel>LeastPrivilege</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <AllowStartOnDemand>true</AllowStartOnDemand>
    <Enabled>true</Enabled>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>$Bin\d3probe.exe</Command>
      <Arguments>$Arguments</Arguments>
    </Exec>
  </Actions>
</Task>
"@
}

function Show-Probes {
  Get-CimInstance Win32_Process -Filter "Name='d3probe.exe'" | ForEach-Object {
    $parent = Get-CimInstance Win32_Process -Filter "ProcessId=$($_.ParentProcessId)" -ErrorAction SilentlyContinue
    "  pid=$($_.ProcessId) parent=$($parent.Name)($($_.ParentProcessId)) session=$($_.SessionId) args=$($_.CommandLine -replace '^.*d3probe.exe"?\s*', '')"
  }
}

function Show-Roles([string]$Dir) {
  Get-ChildItem "$Dir\*.log" -ErrorAction SilentlyContinue | ForEach-Object {
    $role = $_.BaseName
    Get-Content $_.FullName | ForEach-Object { "  [$role] $_" }
    $first = Get-Content $_.FullName | Select-Object -First 1
    if ($first -match 'job_pids=([\d,]+)') {
      $names = $Matches[1].Split(',') | ForEach-Object { $p = Get-Process -Id $_ -ErrorAction SilentlyContinue; if ($p) { "$($p.Name)($_)" } else { "gone($_)" } }
      "  [$role] job members: $($names -join ' ')"
    }
    if ($first -match '^pid=(\d+)') {
      $alive = [bool](Get-Process -Id $Matches[1] -ErrorAction SilentlyContinue)
      "  [$role] alive=$alive"
    }
  }
}

function Test-Task([string]$Name, [string]$Dir, [scriptblock]$Run, [scriptblock]$End, [scriptblock]$Query) {
  & $Run
  Start-Sleep -Seconds 10
  "--- $Name while running"
  & $Query
  Show-Roles $Dir
  Show-Probes
  "--- $Name end task"
  & $End
  Start-Sleep -Seconds 5
  & $Query
  Show-Roles $Dir
  Show-Probes
  Get-CimInstance Win32_Process -Filter "Name='d3probe.exe'" | ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }
}

switch ($Section) {
  'setup' {
    New-Item -ItemType Directory -Force "$Root", "$Bin", "$Logs", "$Root\out", "$Root\uds" | Out-Null
    icacls $Root /grant 'Everyone:(OI)(CI)F' | Out-Null
    foreach ($name in 'd3owner', 'd3other') {
      $sec = ConvertTo-SecureString ([guid]::NewGuid().ToString('N') + 'Aa1!') -AsPlainText -Force
      New-LocalUser -Name $name -Password $sec -PasswordNeverExpires -AccountNeverExpires | Out-Null
      Add-LocalGroupMember -Group Users -Member $name -ErrorAction SilentlyContinue
      New-Object System.Management.Automation.PSCredential($name, $sec) | Export-Clixml "$Root\cred-$name.xml"
      "user $name groups: " + ((Get-LocalGroup | Where-Object { (Get-LocalGroupMember $_ -ErrorAction SilentlyContinue).Name -match "\\$name$" }).Name -join ',')
    }
    # S4U needs the batch logon right; grant it to d3owner for the S4U variant only.
    $sid = (Get-LocalUser d3owner).SID.Value
    secedit /export /cfg "$Root\sec.inf" /areas USER_RIGHTS | Out-Null
    $c = Get-Content "$Root\sec.inf"
    if ($c -match '^SeBatchLogonRight') { $c = $c -replace '^(SeBatchLogonRight = .*)$', "`$1,*$sid" }
    else { $c = $c -replace '^\[Privilege Rights\]$', "[Privilege Rights]`r`nSeBatchLogonRight = *$sid" }
    Set-Content "$Root\sec.inf" $c -Encoding Unicode
    secedit /configure /db "$Root\sec.sdb" /cfg "$Root\sec.inf" /areas USER_RIGHTS | Out-Null
    "secedit exit=$LASTEXITCODE"
  }
  'env' {
    $os = Get-CimInstance Win32_OperatingSystem
    $cv = Get-ItemProperty 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion'
    "os=$($os.Caption) version=$($os.Version) display=$($cv.DisplayVersion) ubr=$($cv.UBR) arch=$env:PROCESSOR_ARCHITECTURE"
    "step user=$(whoami) session=$((Get-Process -Id $PID).SessionId) interactive=$([Environment]::UserInteractive)"
    whoami /groups | Select-String 'Mandatory Label|BUILTIN\\Administrators'
    $uac = Get-ItemProperty 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Policies\System'
    "EnableLUA=$($uac.EnableLUA) ConsentPromptBehaviorAdmin=$($uac.ConsentPromptBehaviorAdmin)"
    "query user:"; query user 2>&1
    "explorer:"; Get-Process explorer -IncludeUserName -ErrorAction SilentlyContinue | ForEach-Object { "  pid=$($_.Id) session=$($_.SessionId) user=$($_.UserName)" }
    "runner:"; Get-CimInstance Win32_Process -Filter "Name like 'Runner.%'" | ForEach-Object { "  $($_.Name) pid=$($_.ProcessId) session=$($_.SessionId)" }
    foreach ($k in 'HKLM:\SOFTWARE\WOW6432Node\Microsoft\EdgeUpdate\Clients\{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}',
      'HKLM:\SOFTWARE\Microsoft\EdgeUpdate\Clients\{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}') {
      $v = (Get-ItemProperty $k -ErrorAction SilentlyContinue).pv
      if ($v) { "webview2 runtime (registry)=$v" }
    }
    "step job: " + (& "$Bin\d3probe.exe" job)
    "parent chains:"
    foreach ($name in 'Runner.Listener.exe', 'explorer.exe') {
      $p = Get-CimInstance Win32_Process -Filter "Name='$name'" | Select-Object -First 1
      $chain = @()
      while ($p) { $chain += "$($p.Name)($($p.ProcessId))"; $p = Get-CimInstance Win32_Process -Filter "ProcessId=$($p.ParentProcessId)" -ErrorAction SilentlyContinue }
      "  " + ($chain -join ' <- ')
    }
    $sched = (Get-CimInstance Win32_Service -Filter "Name='Schedule'").ProcessId
    "job membership:"
    $targets = @{ 'Schedule svchost' = $sched }
    foreach ($n in 'explorer', 'Runner.Listener', 'Runner.Worker', 'sihost', 'taskhostw', 'winlogon', 'userinit') {
      Get-Process $n -ErrorAction SilentlyContinue | ForEach-Object { $targets["$n($($_.Id))"] = $_.Id }
    }
    foreach ($k in $targets.Keys) { "  $k " + (& "$Bin\d3probe.exe" injob $targets[$k]) }
  }
  'relaunch' {
    # The relaunch paths from the step itself, outside any task.
    $dir = "$Logs\step"
    & "$Bin\d3probe.exe" relaunch $dir
    Start-Sleep -Seconds 5
    Show-Roles $dir
    Show-Probes
    Get-CimInstance Win32_Process -Filter "Name='d3probe.exe'" | ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }
  }
  't1p' {
    # As T1 with task priority 5 instead of the default 7.
    $user = "$env:USERDOMAIN\$env:USERNAME"
    $dir = "$Logs\t1p"
    (Get-TaskXml $user 'InteractiveToken' "host $dir") -replace '<Enabled>true</Enabled>\s*<ExecutionTimeLimit>', '<Enabled>true</Enabled><Priority>5</Priority><ExecutionTimeLimit>' | Set-Content "$Root\t1p.xml" -Encoding Unicode
    schtasks /Create /TN D3-T1P /XML "$Root\t1p.xml" /F
    schtasks /Run /TN D3-T1P
    Start-Sleep -Seconds 8
    Get-Content "$dir\*.log" | Select-String 'priority_class' | ForEach-Object { "  $_" }
    schtasks /End /TN D3-T1P
    Get-CimInstance Win32_Process -Filter "Name='d3probe.exe'" | ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }
  }
  'webview' {
    $esc = Start-Process "$Bin\gosock.exe" -ArgumentList "tlsescape $Root\escape-ca.cer" -RedirectStandardOutput "$Root\out\escape.out" -RedirectStandardError "$Root\out\escape.err" -PassThru
    Start-Sleep -Seconds 2
    certutil -addstore Root "$Root\escape-ca.cer" | Select-Object -Last 1
    & "$Bin\d3webview.exe"
    "d3webview exit=$LASTEXITCODE"
    Start-Sleep -Seconds 1
    "--- requests that reached the network (trusted certificate for dagu.localhost):"
    Get-Content "$Root\out\escape.out", "$Root\out\escape.err"
    Stop-Process -Id $esc.Id -Force
  }
  't1' {
    # The exact task shape, for the logged-on runner account with a limited token.
    $user = "$env:USERDOMAIN\$env:USERNAME"
    $dir = "$Logs\t1"
    Get-TaskXml $user 'InteractiveToken' "host $dir" | Set-Content "$Root\t1.xml" -Encoding Unicode
    schtasks /Create /TN D3-T1 /XML "$Root\t1.xml" /F
    Test-Task 'T1' $dir { schtasks /Run /TN D3-T1 } { schtasks /End /TN D3-T1 } {
      schtasks /Query /TN D3-T1 /V /FO LIST | Select-String 'Status:|Last Result|Logon Mode|Run As User'
    }
  }
  't1s' {
    # As T1, but the host first enters a job that refuses breakaway.
    $user = "$env:USERDOMAIN\$env:USERNAME"
    $dir = "$Logs\t1s"
    Get-TaskXml $user 'InteractiveToken' "host-strict $dir" | Set-Content "$Root\t1s.xml" -Encoding Unicode
    schtasks /Create /TN D3-T1S /XML "$Root\t1s.xml" /F
    Test-Task 'T1S' $dir { schtasks /Run /TN D3-T1S } { schtasks /End /TN D3-T1S } {
      schtasks /Query /TN D3-T1S /V /FO LIST | Select-String 'Status:|Last Result|Logon Mode|Run As User'
    }
  }
  't2' {
    # A task whose principal is a standard user (S4U: it has no logon session
    # here). A standard user may not register S4U, so the admin registers it.
    $user = "$env:COMPUTERNAME\d3owner"
    $dir = "$Logs\t2"
    Get-TaskXml $user 'S4U' "host $dir" | Set-Content "$Root\t2.xml" -Encoding Unicode
    schtasks /Create /TN D3-T2 /XML "$Root\t2.xml" /F
    Test-Task 'T2' $dir { schtasks /Run /TN D3-T2 } { schtasks /End /TN D3-T2 } {
      schtasks /Query /TN D3-T2 /V /FO LIST | Select-String 'Status:|Last Result|Logon Mode|Run As User'
    }
  }
  't3' {
    # A standard user registers the exact interactive task for itself.
    $user = "$env:COMPUTERNAME\d3owner"
    Get-TaskXml $user 'InteractiveToken' "host $Logs\t3" | Set-Content "$Root\t3.xml" -Encoding Unicode
    "register as d3owner:"; Invoke-As d3owner 'schtasks.exe' "/Create /TN D3-T3 /XML $Root\t3.xml /F"
    "run as d3owner:"; Invoke-As d3owner 'schtasks.exe' '/Run /TN D3-T3'
    Start-Sleep -Seconds 5
    schtasks /Query /TN D3-T3 /V /FO LIST | Select-String 'Status:|Last Result|Logon Mode|Run As User'
    "registered by: " + (Get-ScheduledTask -TaskName D3-T3).Author
  }
  'uds' {
    $private = "$Root\uds\private"
    $inherit = "$Root\uds\inherit"
    $servers = @(
      (Invoke-As d3owner "$Bin\gosock.exe" "serve $private private" -NoWait),
      (Invoke-As d3owner "$Bin\gosock.exe" "serve $inherit inherit" -NoWait)
    )
    Start-Sleep -Seconds 4
    Get-Content "$Root\out\d3owner-*.out", "$Root\out\d3owner-*.err" -ErrorAction SilentlyContinue | Select-String 'GO_'
    "--- DACLs (read as d3owner)"
    Invoke-As d3owner 'icacls.exe' "$private"
    Invoke-As d3owner 'icacls.exe' "$private\dagu.sock"
    Invoke-As d3owner 'icacls.exe' "$inherit\dagu.sock"
    foreach ($dir in $private, $inherit) {
      foreach ($u in 'd3owner', 'd3other') {
        "--- $u -> $dir (Go)"; Invoke-As $u "$Bin\gosock.exe" "get $dir\dagu.sock"
        "--- $u -> $dir (Rust)"; Invoke-As $u "$Bin\d3probe.exe" "uds-get $dir\dagu.sock"
      }
    }
    "--- elevated runner account -> private (Go)"; & "$Bin\gosock.exe" get "$private\dagu.sock"
    $servers | ForEach-Object { Stop-Process -Id $_.Id -Force -ErrorAction SilentlyContinue }
  }
}
