# Copyright The Dagu Authors
# SPDX-License-Identifier: GPL-3.0-or-later

# Checks the background service of Dagu Desktop on a hosted Windows runner
# (RFC 033): a silent install, the task that the app registers when it first
# starts, a host that runs outside the task's job, a service that admits
# runs, a host that the task's process starts again as soon as it ends, an
# uninstall that replaces the app and keeps the service, also while an AI
# agent runs the installed dagu, and an uninstall that removes it. With
# -Release it also runs the release service tests:
# nothing listens on the network for the window, a scheduled DAG runs while
# the app is closed, and a run outlives a Stop of Dagu.
param(
  [Parameter(Mandatory = $true)]
  [string] $Installer,
  [switch] $Release
)

$ErrorActionPreference = 'Stop'
# schtasks exits with 1 when it finds no task, which the checks expect.
$PSNativeCommandUseErrorActionPreference = $false

$Desktop = Join-Path $env:LOCALAPPDATA 'Dagu Desktop'
$Cli = Join-Path $Desktop 'bin'
$Versions = Join-Path $Desktop 'versions'
$Settings = Join-Path $Desktop 'settings.json'
$Uninstaller = Join-Path $Desktop 'uninstall.exe'
$Sid = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
$Task = "Dagu Desktop-$Sid"

function Show-State {
  Write-Host '--- settings.json'
  if (Test-Path $Settings) { Get-Content $Settings | Write-Host }
  Write-Host '--- service.log'
  $log = Join-Path $Desktop 'logs\service.log'
  if (Test-Path $log) { Get-Content $log -Tail 50 | Write-Host }
  Write-Host '--- task'
  schtasks /Query /TN $Task /V /FO LIST 2>&1 | Write-Host
  Write-Host '--- processes'
  Get-CimInstance Win32_Process -Filter "Name='dagu-desktop.exe' OR Name='dagu.exe'" |
    ForEach-Object { "$($_.ProcessId) parent=$($_.ParentProcessId) $($_.CommandLine)" } |
    Write-Host
}

function Assert([string] $What, [bool] $Condition) {
  if (-not $Condition) {
    Show-State
    throw "Failed: $What"
  }
  Write-Host "OK: $What"
}

function Wait-Until([string] $What, [scriptblock] $Condition, [int] $Seconds = 180) {
  $deadline = (Get-Date).AddSeconds($Seconds)
  while (-not (& $Condition)) {
    if ((Get-Date) -gt $deadline) {
      Show-State
      throw "Timed out: $What"
    }
    Start-Sleep -Seconds 1
  }
  Write-Host "OK: $What"
}

function Test-Task {
  schtasks /Query /TN $Task *> $null
  return $LASTEXITCODE -eq 0
}

# The processes that run from the copies of the service.
function Get-CopyProcess {
  return @(Get-CimInstance Win32_Process | Where-Object { $_.ExecutablePath -like "$Versions\*" })
}

# The hosts that run from the copies, outside the task's job.
function Get-HostProcess {
  return @(Get-CopyProcess | Where-Object { $_.Name -eq 'dagu-desktop.exe' -and $_.CommandLine -like '*--service --relaunched*' })
}

# The task's process, which waits on the host.
function Get-TaskProcess {
  return @(Get-CopyProcess | Where-Object { $_.Name -eq 'dagu-desktop.exe' -and $_.CommandLine -notlike '*--relaunched*' })
}

function Read-Settings {
  return Get-Content $Settings -Raw | ConvertFrom-Json
}

# The health of the service on its local socket, the only place where health
# tells whether the service admits runs (Spec 110).
function Get-SocketHealth {
  $key = (Read-Settings).profile.id.Substring(0, 16)
  $socket = [Net.Sockets.Socket]::new([Net.Sockets.AddressFamily]::Unix, [Net.Sockets.SocketType]::Stream, [Net.Sockets.ProtocolType]::Unspecified)
  try {
    $socket.ReceiveTimeout = 5000
    $socket.Connect([Net.Sockets.UnixDomainSocketEndPoint]::new((Join-Path $Desktop "run\$key.sock")))
    $stream = [Net.Sockets.NetworkStream]::new($socket)
    # HTTP/1.0 makes the server close the connection after its reply.
    $request = [Text.Encoding]::ASCII.GetBytes("GET /api/v1/health HTTP/1.0`r`nHost: localhost`r`n`r`n")
    $stream.Write($request, 0, $request.Length)
    $reply = [IO.StreamReader]::new($stream).ReadToEnd()
  } finally {
    $socket.Dispose()
  }
  return ($reply -split "`r`n`r`n", 2)[1] | ConvertFrom-Json
}

function Test-Admitting {
  try {
    return (Get-SocketHealth).admission -eq 'open'
  } catch {
    return $false
  }
}

function Test-OnPath {
  $path = (Get-Item 'HKCU:\Environment').GetValue('Path', '', 'DoNotExpandEnvironmentNames')
  return ($path -split ';') -contains $Cli
}

# Runs file with arguments and fails unless it exits with 0 within five
# minutes.
function Invoke-Setup([string] $File, [string] $Arguments) {
  $process = Start-Process -FilePath $File -ArgumentList $Arguments -PassThru
  if (-not $process.WaitForExit(300000)) {
    Show-State
    throw "$File $Arguments did not finish"
  }
  Assert "$File $Arguments succeeds" ($process.ExitCode -eq 0)
}

# The value of the Run key that the app writes to start at login, and that
# only an uninstaller removes.
function Test-StartsAtLogin {
  $run = Get-Item 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run'
  return $null -ne $run.GetValue('Dagu Desktop')
}

function Test-Running([int] $ProcessId) {
  return $null -ne (Get-Process -Id $ProcessId -ErrorAction SilentlyContinue)
}

# Sends command to the host over its IPC pipe, as the tray does, and fails
# unless the host replies within the tray's ten seconds.
function Send-Command([string] $Command) {
  $pipe = [IO.Pipes.NamedPipeClientStream]::new('.', "dagu-desktop-$Sid", [IO.Pipes.PipeDirection]::InOut, [IO.Pipes.PipeOptions]::Asynchronous)
  try {
    $pipe.Connect(5000)
    $writer = [IO.StreamWriter]::new($pipe)
    $writer.WriteLine("{`"command`": `"$Command`"}")
    $writer.Flush()
    $read = [IO.StreamReader]::new($pipe).ReadLineAsync()
    if (-not $read.Wait(10000)) {
      Show-State
      throw "Timed out: the host's reply to $Command"
    }
    $reply = $read.Result | ConvertFrom-Json
  } finally {
    $pipe.Dispose()
  }
  Assert "the host takes $Command" ($null -eq $reply.error)
}

# Writes a DAG whose one step writes marker.started, with Hold waits until
# marker.release exists, and then writes marker.
function Write-Dag([string] $Path, [string] $Marker, [string] $Schedule = '', [switch] $Hold) {
  $lines = @()
  if ($Schedule) { $lines += "schedule: `"$Schedule`"" }
  $lines += @(
    'steps:'
    '  - id: mark'
    '    run: |'
    "      Set-Content -LiteralPath '$Marker.started' -Value started -Encoding ascii"
  )
  if ($Hold) { $lines += "      while (-not (Test-Path -LiteralPath '$Marker.release')) { Start-Sleep -Seconds 1 }" }
  $lines += @(
    "      Set-Content -LiteralPath '$Marker' -Value done -Encoding ascii"
    '    with:'
    '      shell: powershell'
  )
  Set-Content -LiteralPath $Path -Value $lines -Encoding ascii
}

Invoke-Setup $Installer '/S'
Assert 'the installer ships dagu' (Test-Path (Join-Path $Cli 'dagu.exe'))
Assert 'the installer ships the third-party notices' (Test-Path (Join-Path $Desktop 'THIRD-PARTY-NOTICES.txt'))
Assert 'the shipped dagu follows the desktop profile' (Test-Path (Join-Path $Cli 'desktop-profile'))
Assert 'Dagu Desktop owns the shipped dagu' ((Get-Content (Join-Path $Cli 'install-owner') -Raw).Trim() -eq 'desktop')
Assert 'a silent install adds dagu to PATH' (Test-OnPath)

$app = Start-Process -FilePath (Join-Path $Desktop 'dagu-desktop.exe') -ArgumentList '--hidden' -PassThru
Wait-Until 'the app registers the task' { Test-Task }
Wait-Until 'Dagu admits runs' { Test-Admitting }

$active = (Read-Settings).activeVersion
Assert 'the copy carries the managed-copy marker' ((Get-Content (Join-Path $Versions "$active\install-owner") -Raw).Trim() -eq 'managed-copy')
$hostProcesses = Get-HostProcess
Assert 'one host runs from the copy, relaunched' ($hostProcesses.Count -eq 1)
Wait-Until "the task's process waits on the host" { (Get-TaskProcess).Count -eq 1 }
$parent = Get-CimInstance Win32_Process -Filter "ProcessId=$($hostProcesses[0].ParentProcessId)"
Write-Host "The parent of the host: $($parent.Name)"
$services = @(Get-CopyProcess | Where-Object Name -eq 'dagu.exe')
Assert 'the service runs from the copy' ($services.Count -eq 1)

$watcher = (Get-TaskProcess)[0].ProcessId
Stop-Process -Id $hostProcesses[0].ProcessId -Force
Wait-Until 'the service stops once its host ends' { -not (Test-Running $services[0].ProcessId) }
Wait-Until "the task's process starts the host again" { @(Get-HostProcess | Where-Object ProcessId -ne $hostProcesses[0].ProcessId).Count -eq 1 } 30
Assert "the same task's process started it" (Test-Running $watcher)
Wait-Until 'Dagu admits runs again' { Test-Admitting }

# Should the task's process die, the task's repetition starts another, which
# waits on the running host instead of starting one.
$restarted = (Get-HostProcess)[0].ProcessId
Stop-Process -Id $watcher -Force
Wait-Until "the task starts another process" { @(Get-TaskProcess | Where-Object ProcessId -ne $watcher).Count -eq 1 } 150
Assert 'the host keeps running' ((Test-Running $restarted) -and (Get-HostProcess).Count -eq 1)
Stop-Process -Id $restarted -Force
Wait-Until "the new task's process starts the host again" { @(Get-HostProcess | Where-Object ProcessId -ne $restarted).Count -eq 1 } 30
Wait-Until 'Dagu admits runs once more' { Test-Admitting }

# A passive install over the same version runs the old uninstaller from the
# reinstall page of Tauri's template, which marks the run as a replacement
# (hooks.nsh).
Assert 'the app starts at login' (Test-StartsAtLogin)
$running = @(Get-HostProcess) + @(Get-CopyProcess | Where-Object Name -eq 'dagu.exe')
Stop-Process -Id $app.Id -Force
# An AI agent runs the installed dagu until it closes its standard input. The
# key only lets it start.
$bridge = [Diagnostics.ProcessStartInfo]::new((Join-Path $Cli 'dagu.exe'), 'mcp')
$bridge.UseShellExecute = $false
$bridge.RedirectStandardInput = $true
$bridge.Environment['DAGU_MCP_API_KEY'] = 'unused'
$agent = [Diagnostics.Process]::Start($bridge)
Start-Sleep -Seconds 2
Assert 'an agent runs the installed dagu' (-not $agent.HasExited)
Invoke-Setup $Installer '/P'
Assert 'the replacing install keeps the dagu of the agent running' (-not $agent.HasExited)
Assert 'the replacing install moves that dagu aside' ((Test-Path (Join-Path $Cli '*.tmp')) -and (Test-Path (Join-Path $Cli 'dagu.exe')))
$agent.StandardInput.Close()
Assert 'the dagu of the agent ends' ($agent.WaitForExit(10000))
Assert 'the replacing install ran the old uninstaller' (-not (Test-StartsAtLogin))
Assert 'the replacing install keeps the task' (Test-Task)
Assert 'the replacing install keeps the host and the service' (@($running | Where-Object { -not (Test-Running $_.ProcessId) }).Count -eq 0)
Assert 'Dagu admits runs after the replacing install' (Test-Admitting)
Assert 'the replacing install adds the app again' (Test-Path (Join-Path $Desktop 'dagu-desktop.exe'))
Assert 'the replacing install keeps dagu on PATH' (Test-OnPath)

if ($Release) {
  # The window reaches Dagu in process; only the service listens, and only
  # for browsers on this computer.
  $app = Start-Process -FilePath (Join-Path $Desktop 'dagu-desktop.exe') -PassThru
  Wait-Until 'the app opens its window' { (Get-Process -Id $app.Id).MainWindowHandle -ne 0 } 60
  Start-Sleep -Seconds 5
  Assert 'the app listens on no port' ($null -eq (Get-NetTCPConnection -State Listen -OwningProcess $app.Id -ErrorAction SilentlyContinue))
  $service = (Get-CopyProcess | Where-Object Name -eq 'dagu.exe')[0].ProcessId
  $remote = @(Get-NetTCPConnection -State Listen -OwningProcess $service | Where-Object { $_.LocalAddress -notin @('127.0.0.1', '::1') })
  Assert 'the service listens on loopback only' ($remote.Count -eq 0)
  Stop-Process -Id $app.Id -Force

  $dagu = Join-Path $Cli 'dagu.exe'
  $dags = ((& $dagu config | Select-String '^DAGs directory:\s*(.+)$').Matches[0].Groups[1].Value).Trim()
  $markers = Join-Path ([IO.Path]::GetTempPath()) 'dagu-release-check'
  New-Item -ItemType Directory -Force $markers, $dags | Out-Null

  $scheduled = Join-Path $dags 'release-check-scheduled.yaml'
  Write-Dag $scheduled (Join-Path $markers 'scheduled') '* * * * *'
  Wait-Until 'a scheduled DAG runs while the app is closed' { Test-Path (Join-Path $markers 'scheduled') } 150
  Remove-Item $scheduled

  $survivor = Join-Path $markers 'survivor.yaml'
  Write-Dag $survivor (Join-Path $markers 'survived') -Hold
  & $dagu enqueue $survivor
  Assert 'dagu enqueues a run' ($LASTEXITCODE -eq 0)
  Wait-Until 'the run starts' { Test-Path (Join-Path $markers 'survived.started') } 60
  Send-Command 'stop'
  # The run waits for its release, so a Stop that waits for runs never ends.
  Wait-Until 'Dagu stops' { -not (Test-Running $service) } 60
  Set-Content -LiteralPath (Join-Path $markers 'survived.release') -Value release -Encoding ascii
  Wait-Until 'the run finishes after Stop' { Test-Path (Join-Path $markers 'survived') } 60
  Send-Command 'start'
  Wait-Until 'Dagu admits runs after Start' { Test-Admitting }
}

# The uninstaller runs in place, so that the wait covers it. The path after
# _?= takes no quotes.
Invoke-Setup $Uninstaller "/S _?=$Desktop"
Assert 'the uninstaller removes the task' (-not (Test-Task))
Assert 'the uninstaller stops Dagu' ((Get-CopyProcess).Count -eq 0)
Assert 'the uninstaller removes the copies' (-not (Test-Path $Versions))
Assert 'the uninstaller removes dagu from PATH' (-not (Test-OnPath))
Assert 'the uninstaller removes the installed dagu' (-not (Test-Path $Cli))
Assert 'the uninstaller removes the third-party notices' (-not (Test-Path (Join-Path $Desktop 'THIRD-PARTY-NOTICES.txt')))
Assert 'the uninstaller keeps the settings without an active version' ($null -eq (Read-Settings).activeVersion)
exit 0
