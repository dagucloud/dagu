#
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later
#

# Keep installer parameters and state isolated from the calling session.
& {
[CmdletBinding()]
param(
    [string]$Version = "",
    [string]$InstallDir = "",
    [ValidateSet("yes", "no")]
    [string]$Service = "",
    [ValidateSet("user", "system")]
    [string]$ServiceScope = "",
    [string]$HostAddress = "",
    [string]$Port = "",
    [string]$CoordinatorPort = "",
    [string[]]$SkillsDir = @(),
    [string]$AdminUsername = "",
    [string]$AdminPassword = "",
    [ValidateSet("yes", "no")]
    [string]$OpenBrowser = "",
    [switch]$ServiceOnly,
    [switch]$Uninstall,
    [switch]$PurgeData,
    [switch]$RemoveSkill,
    [switch]$NoPrompt,
    [switch]$DryRun,
    [switch]$VerboseMode
)

# Installer state requires a script-file scope.
if ([string]::IsNullOrWhiteSpace($MyInvocation.MyCommand.Path)) {
    $stagedInstaller = Join-Path ([IO.Path]::GetTempPath()) ("dagu-installer-" + [guid]::NewGuid().ToString("N") + ".ps1")
    $forwardArgs = @("-NoProfile", "-ExecutionPolicy", "Bypass", "-File", $stagedInstaller)
    foreach ($entry in $PSBoundParameters.GetEnumerator()) {
        if ($entry.Value -is [System.Management.Automation.SwitchParameter]) {
            if ($entry.Value.IsPresent) {
                $forwardArgs += "-$($entry.Key)"
            }
            continue
        }
        foreach ($value in @($entry.Value)) {
            $forwardArgs += @("-$($entry.Key)", [string]$value)
        }
    }

    $exitCode = 0
    try {
        [IO.File]::WriteAllText($stagedInstaller, $MyInvocation.MyCommand.Definition, [Text.Encoding]::UTF8)
        & powershell.exe @forwardArgs
        $exitCode = $LASTEXITCODE
    }
    finally {
        Remove-Item -LiteralPath $stagedInstaller -Force -ErrorAction SilentlyContinue
    }
    if ($exitCode -ne 0) {
        throw "The Dagu installer exited with code $exitCode."
    }
    return
}

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"
$ProgressPreference = "SilentlyContinue"
[Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12

$Script:InstallerSource = [IO.File]::ReadAllText($MyInvocation.MyCommand.Path, [Text.Encoding]::UTF8)
$Script:InstallerBoundParameterNames = @($PSBoundParameters.Keys)
$Script:ReleaseBase = "https://github.com/dagucloud/dagu/releases"
$Script:ReleaseApi = "https://api.github.com/repos/dagucloud/dagu/releases/latest"
$Script:WinSWVersion = "v2.12.0"
$Script:WinSWBase = "https://github.com/winsw/winsw/releases/download/$($Script:WinSWVersion)"
$Script:ServiceName = "Dagu"
# start-all leaves the coordinator on its own default host, so only the port is configurable here.
$Script:CoordinatorHost = "127.0.0.1"
$Script:ServiceWrapperExe = $null
$Script:ServiceConfigXml = $null
$Script:DaguExe = $null
$Script:DaguHome = $null
$Script:ServiceUrl = $null
$Script:DetectedSkillTargets = 0
$Script:RebootElevated = $false
$Script:SkillMode = ""
$Script:UninstallInstallPaths = @()
$Script:UninstallDaguHomes = @()
$Script:UninstallSkillDirs = @()
$Script:UninstallCopilotFiles = @()
$Script:UninstallPathScopes = @()
$Script:UninstallServicePresent = $false
$Script:WinGetPackageId = "Dagu.Dagu"
$Script:UninstallWinGetPresent = $false
$Script:UninstallMultipleInstallsConfirmed = $false

function Write-Section {
    param([string]$Message)
    Write-Host ""
    Write-Host $Message -ForegroundColor Green
}

function Write-Info {
    param([string]$Message)
    Write-Host "- $Message" -ForegroundColor DarkGray
}

function Write-WarnMessage {
    param([string]$Message)
    Write-Host "! $Message" -ForegroundColor Yellow
}

function Write-Success {
    param([string]$Message)
    Write-Host "+ $Message" -ForegroundColor Cyan
}

function Write-ErrorMessage {
    param([string]$Message)
    Write-Host "x $Message" -ForegroundColor Red
}

function Show-Banner {
    Write-Host "Dagu Installer" -ForegroundColor Green
    Write-Host "Install Dagu, set it up as a background app, and get you to the UI quickly." -ForegroundColor DarkGray
}

function Test-Interactive {
    if ($NoPrompt -or [Console]::IsInputRedirected) { return $false }
    return ($Host.Name -ne "ServerRemoteHost")
}

function Confirm-Choice {
    param(
        [string]$Prompt,
        [bool]$Default = $true
    )

    if (-not (Test-Interactive)) {
        return $Default
    }

    $suffix = if ($Default) { "[Y/n]" } else { "[y/N]" }
    $answer = Read-Host "$Prompt $suffix"
    if ([string]::IsNullOrWhiteSpace($answer)) {
        return $Default
    }
    switch ($answer.Trim().ToLowerInvariant()) {
        "y" { return $true }
        "yes" { return $true }
        "n" { return $false }
        "no" { return $false }
        default { return $Default }
    }
}

function Add-UniqueItem {
    param(
        [ref]$Collection,
        [string]$Value
    )
    if ([string]::IsNullOrWhiteSpace($Value)) {
        return
    }
    if ($Collection.Value -notcontains $Value) {
        $Collection.Value += $Value
    }
}

function Join-Values {
    param([string[]]$Values)
    $filtered = @($Values | Where-Object { -not [string]::IsNullOrWhiteSpace($_) })
    if ($filtered.Count -eq 0) {
        return ""
    }
    return ($filtered -join ", ")
}

function Choose-OperationMode {
    if ($Uninstall -or $ServiceOnly) {
        return
    }
    if (-not (Test-Interactive)) {
        return
    }
    Write-Section "Choose setup"
    if (Confirm-Choice "Install or repair Dagu now?" $true) {
        $script:Uninstall = $false
    }
    else {
        $script:Uninstall = $true
    }
}

function Read-Default {
    param(
        [string]$Prompt,
        [string]$Default = ""
    )

    if (-not (Test-Interactive)) {
        return $Default
    }

    if ($Default) {
        $value = Read-Host "$Prompt [$Default]"
        if ([string]::IsNullOrWhiteSpace($value)) {
            return $Default
        }
        return $value.Trim()
    }

    return (Read-Host $Prompt).Trim()
}

function ConvertTo-PlainText {
    param([System.Security.SecureString]$SecureString)
    $bstr = [Runtime.InteropServices.Marshal]::SecureStringToBSTR($SecureString)
    try {
        return [Runtime.InteropServices.Marshal]::PtrToStringBSTR($bstr)
    }
    finally {
        [Runtime.InteropServices.Marshal]::ZeroFreeBSTR($bstr)
    }
}

function Read-PasswordConfirm {
    param([string]$Prompt)
    if (-not (Test-Interactive)) {
        return ""
    }
    while ($true) {
        $first = ConvertTo-PlainText (Read-Host -AsSecureString $Prompt)
        $second = ConvertTo-PlainText (Read-Host -AsSecureString "Confirm $Prompt")
        if ($first -ne $second) {
            Write-WarnMessage "Passwords did not match. Try again."
            continue
        }
        return $first
    }
}

function Get-LatestVersion {
    if ($ServiceOnly) {
        return
    }
    if ($Version) {
        if ($Version -ieq "latest") {
            $script:Version = ""
        }
        elseif ($Version -notmatch '^v') {
            $script:Version = "v$Version"
            return
        }
        else {
            return
        }
    }
    if ($DryRun) {
        $script:Version = "latest"
        return
    }
    $release = Invoke-RestMethod -Uri $Script:ReleaseApi
    $script:Version = $release.tag_name
}

function Get-WindowsArch {
    if ([Environment]::Is64BitOperatingSystem) {
        if ($env:PROCESSOR_ARCHITEW6432 -eq "ARM64" -or $env:PROCESSOR_ARCHITECTURE -eq "ARM64") {
            return "arm64"
        }
        return "amd64"
    }
    return "386"
}

function Get-WrapperAssetName {
    param([string]$Arch)
    switch ($Arch) {
        "amd64" { return "WinSW-x64.exe" }
        "arm64" { return "WinSW-x64.exe" }
        "386" { return "WinSW-x86.exe" }
        default { return "WinSW-x64.exe" }
    }
}

function Has-AdminBootstrap {
    return (-not [string]::IsNullOrWhiteSpace($AdminUsername)) -and (-not [string]::IsNullOrWhiteSpace($AdminPassword))
}

function Escape-XmlValue {
    param([string]$Value)
    return [System.Security.SecurityElement]::Escape($Value)
}

function Validate-AdminBootstrap {
    if (-not [string]::IsNullOrWhiteSpace($AdminUsername) -and [string]::IsNullOrWhiteSpace($AdminPassword)) {
        throw "An admin password is required when -AdminUsername is provided."
    }
    if ([string]::IsNullOrWhiteSpace($AdminUsername) -and -not [string]::IsNullOrWhiteSpace($AdminPassword)) {
        throw "An admin username is required when -AdminPassword is provided."
    }
    if ((Has-AdminBootstrap) -and ($AdminPassword.Length -lt 8)) {
        throw "The admin password must be at least 8 characters long."
    }
}

function Validate-UninstallArgs {
    if (-not $Uninstall) {
        return
    }
    if ($Script:InstallerBoundParameterNames -contains "Version") {
        throw "-Version is only supported during install."
    }
    if (($Script:InstallerBoundParameterNames -contains "HostAddress") -or
        ($Script:InstallerBoundParameterNames -contains "Port") -or
        ($Script:InstallerBoundParameterNames -contains "CoordinatorPort")) {
        throw "-HostAddress, -Port, and -CoordinatorPort are only supported during install."
    }
    if (($Script:InstallerBoundParameterNames -contains "AdminUsername") -or ($Script:InstallerBoundParameterNames -contains "AdminPassword")) {
        throw "Admin bootstrap flags are only supported during install."
    }
    if ($Script:InstallerBoundParameterNames -contains "OpenBrowser") {
        throw "-OpenBrowser is only supported during install."
    }
    if ($Script:InstallerBoundParameterNames -contains "Service") {
        throw "-Service is only supported during install. Use -ServiceScope to narrow service uninstall discovery."
    }
    if ($ServiceOnly -and ($PurgeData -or $RemoveSkill)) {
        throw "-ServiceOnly cannot be combined with -PurgeData or -RemoveSkill."
    }
    if ($ServiceScope -and $ServiceScope -ne "system") {
        Write-WarnMessage "Windows uninstall ignores -ServiceScope user. The Dagu service is machine-scoped when installed."
    }
    if ($InstallDir) {
        $explicitExe = Join-Path $InstallDir "dagu.exe"
        $owner = Get-InstallOwner $explicitExe
        if ($owner) {
            throw "$explicitExe belongs to $owner. Remove it with $owner."
        }
    }
    if ($PurgeData -and (Test-WinGetInstall)) {
        throw "The WinGet install can keep its data in any directory, so -PurgeData could delete it. Delete unused data yourself."
    }
}

function Validate-ServiceOnlyArgs {
    if (-not $ServiceOnly) {
        return
    }
    if ($Service -ne "yes") {
        throw "-ServiceOnly requires -Service yes."
    }
    if ($Script:InstallerBoundParameterNames -contains "Version") {
        throw "-Version is not supported with -ServiceOnly. The Dagu binary must already be installed."
    }
    if ($SkillsDir.Count -gt 0) {
        throw "-SkillsDir is not supported with -ServiceOnly."
    }
    if (-not (Test-Path $DaguExe)) {
        throw "-ServiceOnly requires an existing Dagu binary at $DaguExe."
    }
}

function Resolve-Defaults {
    if (-not $Service) {
        $script:Service = if (Test-Interactive) { "yes" } else { "no" }
    }
    if (-not $HostAddress) {
        $script:HostAddress = "127.0.0.1"
    }
    if (-not $Port) {
        $script:Port = "8080"
    }
    if (-not $CoordinatorPort) {
        $script:CoordinatorPort = "50055"
    }
    if (-not $OpenBrowser) {
        $script:OpenBrowser = "yes"
    }
    if ($Service -eq "yes") {
        $script:ServiceScope = "system"
    }
    elseif (-not $ServiceScope) {
        $script:ServiceScope = "user"
    }
    if (-not $InstallDir) {
        if ($Service -eq "yes") {
            $script:InstallDir = Join-Path ${env:ProgramFiles} "Dagu"
        } else {
            $script:InstallDir = Join-Path $env:LOCALAPPDATA "Programs\dagu"
        }
    }
    if ($Service -eq "yes") {
        $script:DaguHome = Join-Path $env:ProgramData "Dagu"
    } else {
        $script:DaguHome = Join-Path $env:LOCALAPPDATA "Dagu"
    }
    $script:DaguExe = Join-Path $InstallDir "dagu.exe"
    $script:ServiceWrapperExe = Join-Path $InstallDir "dagu-service.exe"
    $script:ServiceConfigXml = Join-Path $InstallDir "dagu-service.xml"
    $script:ServiceUrl = "http://$HostAddress`:$Port"
    if ($SkillsDir.Count -gt 0) {
        $script:SkillMode = "explicit"
    }
    elseif (-not $Script:SkillMode) {
        if ($DetectedSkillTargets -gt 0) {
            $script:SkillMode = "auto"
        }
        else {
            $script:SkillMode = "skip"
        }
    }
}

function Detect-SkillTargets {
    if ($ServiceOnly) {
        return
    }
    $userHome = [Environment]::GetFolderPath("UserProfile")
    $count = 0
    $agentsHome = if ($env:AGENTS_HOME) { $env:AGENTS_HOME } else { Join-Path $userHome ".agents" }
    $codexHome = if ($env:CODEX_HOME) { $env:CODEX_HOME } else { Join-Path $userHome ".codex" }
    if (Test-Path (Join-Path $userHome ".claude\.claude.json")) { $count++ }
    if (Test-Path $agentsHome) { $count++ }
    elseif (Test-Path $codexHome) { $count++ }
    if (Test-Path (Join-Path $userHome ".config\opencode")) { $count++ }
    if (Test-Path (Join-Path $userHome ".gemini\GEMINI.md")) { $count++ }
    $xdg = if ($env:XDG_CONFIG_HOME) { $env:XDG_CONFIG_HOME } else { $userHome }
    if ((Test-Path (Join-Path $xdg ".copilot\config.json")) -or (Test-Path (Join-Path $userHome ".copilot\config.json"))) { $count++ }
    $Script:DetectedSkillTargets = $count
}

# Get-InstallOwner returns the package manager named by the install-owner
# marker next to the dagu.exe that Path resolves to, or "" when there is none.
# WinGet puts its marker next to dagu.exe and may link to it from its Links
# directory.
function Get-InstallOwner {
    param([string]$Path)
    $item = Get-Item -LiteralPath $Path -ErrorAction SilentlyContinue
    if (-not $item) {
        return ""
    }
    $target = $item.FullName
    if ($item.LinkType -eq "SymbolicLink" -and $item.Target) {
        $link = [string]@($item.Target)[0]
        $target = if ([IO.Path]::IsPathRooted($link)) { $link } else { Join-Path $item.DirectoryName $link }
    }
    $marker = Join-Path (Split-Path -Parent $target) "install-owner"
    if (-not (Test-Path -LiteralPath $marker)) {
        return ""
    }
    return (Get-Content -Raw -LiteralPath $marker).Trim()
}

# Test-WinGetInstall reports whether WinGet has installed Dagu for this user or
# the machine. WinGet records each portable package under the Uninstall
# registry key wherever it put the files, so the check holds even before its
# PATH entry reaches this session.
function Test-WinGetInstall {
    $keys = @(
        "HKCU:\Software\Microsoft\Windows\CurrentVersion\Uninstall",
        "HKLM:\Software\Microsoft\Windows\CurrentVersion\Uninstall",
        "HKLM:\Software\Wow6432Node\Microsoft\Windows\CurrentVersion\Uninstall"
    )
    # GetValue returns null for the entries of other installers, which lack the value.
    $entry = Get-ChildItem -Path $keys -ErrorAction SilentlyContinue |
        Where-Object { $_.GetValue("WinGetPackageIdentifier") -eq $Script:WinGetPackageId } |
        Select-Object -First 1
    return [bool]$entry
}

# Validate-InstallTarget stops an install on a host where WinGet manages Dagu,
# since a second copy would shadow its command or contend for its port. It also
# stops one that would replace a package-owned dagu.exe, which the registry
# check misses when another account's WinGet install is the target.
function Validate-InstallTarget {
    if (Test-WinGetInstall) {
        throw "WinGet manages Dagu on this host. Update it with 'winget upgrade --id $($Script:WinGetPackageId)', or remove it with 'winget uninstall --id $($Script:WinGetPackageId)' to install with this script."
    }
    $owner = Get-InstallOwner $DaguExe
    if ($owner) {
        throw "$DaguExe belongs to $owner. Update it with $owner, or rerun with -InstallDir to install elsewhere."
    }
}

# Add-UninstallInstallPath queues the dagu.exe at Path and the PATH entry of its
# directory, unless a package manager owns that dagu.exe.
function Add-UninstallInstallPath {
    param([string]$Path)
    if ([string]::IsNullOrWhiteSpace($Path) -or (Get-InstallOwner $Path)) {
        return
    }
    Add-UniqueItem ([ref]$Script:UninstallInstallPaths) $Path
    Add-UniqueItem ([ref]$Script:UninstallPathScopes) (Split-Path -Parent $Path)
}

# Add-UninstallDaguHome queues a data directory, unless WinGet manages Dagu,
# whose data can be in any directory.
function Add-UninstallDaguHome {
    param([string]$Path)
    if (-not $Script:UninstallWinGetPresent) {
        Add-UniqueItem ([ref]$Script:UninstallDaguHomes) $Path
    }
}

function Get-ServiceWrapperPath {
    $service = Get-CimInstance Win32_Service -Filter "Name='$($Script:ServiceName)'" -ErrorAction SilentlyContinue
    if (-not $service -or [string]::IsNullOrWhiteSpace($service.PathName)) {
        return $null
    }
    $pathName = $service.PathName.Trim()
    if ($pathName -match '^"([^"]+)"') {
        return $matches[1]
    }
    return ($pathName -split '\s+', 2)[0]
}

function Get-XmlEnvValue {
    param(
        [string]$XmlPath,
        [string]$Name
    )
    if (-not (Test-Path $XmlPath)) {
        return ""
    }
    [xml]$xml = Get-Content -Raw -Path $XmlPath
    $envNode = @($xml.service.env | Where-Object { $_.name -eq $Name } | Select-Object -First 1)
    if ($envNode.Count -eq 0) {
        return ""
    }
    return [string]$envNode[0].value
}

function Discover-SkillRemovals {
    $userHome = [Environment]::GetFolderPath("UserProfile")
    $agentsHome = if ($env:AGENTS_HOME) { $env:AGENTS_HOME } else { Join-Path $userHome ".agents" }
    $codexHome = if ($env:CODEX_HOME) { $env:CODEX_HOME } else { Join-Path $userHome ".codex" }
    $xdg = if ($env:XDG_CONFIG_HOME) { $env:XDG_CONFIG_HOME } else { $userHome }
    $claudeSkill = Join-Path $userHome ".claude\skills\dagu"
    $agentsSkill = Join-Path $agentsHome "skills\dagu"
    $codexSkill = Join-Path $codexHome "skills\dagu"
    $openCodeSkill = Join-Path $userHome ".config\opencode\skills\dagu"
    $geminiSkill = Join-Path $userHome ".gemini\skills\dagu"
    $xdgCopilot = Join-Path $xdg ".copilot\copilot-instructions.md"
    $homeCopilot = Join-Path $userHome ".copilot\copilot-instructions.md"
    foreach ($dir in @($claudeSkill, $agentsSkill, $codexSkill, $openCodeSkill, $geminiSkill)) {
        if (Test-Path $dir) {
            Add-UniqueItem ([ref]$Script:UninstallSkillDirs) $dir
        }
    }
    foreach ($file in @($xdgCopilot, $homeCopilot)) {
        if (Test-Path $file) {
            Add-UniqueItem ([ref]$Script:UninstallCopilotFiles) $file
        }
    }
    foreach ($dir in $SkillsDir) {
        Add-UniqueItem ([ref]$Script:UninstallSkillDirs) (Join-Path $dir "dagu")
    }
}

function Discover-UninstallArtifacts {
    $script:UninstallInstallPaths = @()
    $script:UninstallDaguHomes = @()
    $script:UninstallSkillDirs = @()
    $script:UninstallCopilotFiles = @()
    $script:UninstallPathScopes = @()
    $script:UninstallServicePresent = $false
    $script:UninstallWinGetPresent = Test-WinGetInstall
    if ($Script:UninstallWinGetPresent) {
        Write-WarnMessage "WinGet manages Dagu on this host, so its files and the Dagu data are kept. Remove it with 'winget uninstall --id $($Script:WinGetPackageId)'."
    }

    $serviceWrapper = Get-ServiceWrapperPath
    if ($serviceWrapper) {
        $serviceInstallDir = Split-Path -Parent $serviceWrapper
        $script:UninstallServicePresent = $true
        $script:ServiceWrapperExe = $serviceWrapper
        $script:ServiceConfigXml = Join-Path $serviceInstallDir "dagu-service.xml"
        $script:DaguExe = Join-Path $serviceInstallDir "dagu.exe"
        Add-UninstallInstallPath $Script:DaguExe
        Add-UninstallDaguHome (Get-XmlEnvValue -XmlPath $Script:ServiceConfigXml -Name "DAGU_HOME")
    }

    $cmd = Get-Command dagu.exe -ErrorAction SilentlyContinue | Select-Object -First 1
    if ($cmd) {
        Add-UninstallInstallPath $cmd.Source
    }

    $userInstallDir = Join-Path $env:LOCALAPPDATA "Programs\dagu"
    $systemInstallDir = Join-Path ${env:ProgramFiles} "Dagu"
    foreach ($path in @((Join-Path $userInstallDir "dagu.exe"), (Join-Path $systemInstallDir "dagu.exe"))) {
        if (Test-Path $path) {
            Add-UninstallInstallPath $path
        }
    }

    foreach ($homePath in @((Join-Path $env:LOCALAPPDATA "Dagu"), (Join-Path $env:ProgramData "Dagu"))) {
        if (Test-Path $homePath) {
            Add-UninstallDaguHome $homePath
        }
    }

    Discover-SkillRemovals

    if ($InstallDir) {
        $explicitExe = Join-Path $InstallDir "dagu.exe"
        $script:UninstallInstallPaths = @($Script:UninstallInstallPaths | Where-Object { $_ -eq $explicitExe })
        if ($Script:UninstallInstallPaths.Count -eq 0) {
            $script:UninstallInstallPaths = @($explicitExe)
        }
        $script:UninstallPathScopes = @($Script:UninstallPathScopes | Where-Object { $_ -eq $InstallDir })
        if ($Script:UninstallPathScopes.Count -eq 0) {
            $script:UninstallPathScopes = @($InstallDir)
        }
        if ($Script:UninstallServicePresent -and ((Split-Path -Parent $Script:ServiceWrapperExe) -ne $InstallDir)) {
            $script:UninstallServicePresent = $false
        }
        if (-not $Script:UninstallServicePresent) {
            $script:ServiceWrapperExe = Join-Path $InstallDir "dagu-service.exe"
            $script:ServiceConfigXml = Join-Path $InstallDir "dagu-service.xml"
            $script:DaguExe = $explicitExe
        }
    }

    if ($ServiceOnly) {
        $script:UninstallInstallPaths = @()
        $script:UninstallPathScopes = @()
        $script:UninstallDaguHomes = @()
        $script:UninstallSkillDirs = @()
        $script:UninstallCopilotFiles = @()
    }
}

function Validate-UninstallDiscovery {
    if (-not $Uninstall) {
        return
    }
    if ($Script:UninstallInstallPaths.Count -gt 1 -and -not $InstallDir) {
        if (-not (Test-Interactive)) {
            throw "Multiple Dagu installations were detected. Rerun with -InstallDir to choose which one to remove."
        }
        Write-WarnMessage ("Multiple Dagu binaries were detected: " + (Join-Values $Script:UninstallInstallPaths))
        if (-not (Confirm-Choice "Remove all detected Dagu binaries?" $true)) {
            throw "Rerun with -InstallDir to choose which installation to remove."
        }
        $script:UninstallMultipleInstallsConfirmed = $true
    }
}

function Invoke-UninstallWizard {
    if (-not (Test-Interactive)) {
        return
    }
    Write-Section "Uninstall options"
    if (($Script:UninstallSkillDirs.Count -gt 0 -or $Script:UninstallCopilotFiles.Count -gt 0) -and (Confirm-Choice "Remove the Dagu AI skill from detected AI tools too?" $false)) {
        $script:RemoveSkill = $true
    }
    if ($Script:UninstallDaguHomes.Count -gt 0 -and (Confirm-Choice "Delete the detected Dagu data directory too?" $false)) {
        $script:PurgeData = $true
    }
}

function Show-UninstallPlan {
    Write-Section "Uninstall plan"
    Write-Host ("Binary paths".PadRight(20) + $(if ($Script:UninstallInstallPaths.Count -gt 0) { Join-Values $Script:UninstallInstallPaths } else { "none" }))
    Write-Host ("Background service".PadRight(20) + $(if ($Script:UninstallServicePresent) { $Script:ServiceName } else { "none" }))
    $dataAction = if ($PurgeData) { "remove" } else { "keep" }
    Write-Host ("Data directory".PadRight(20) + "${dataAction}: $(if ($Script:UninstallDaguHomes.Count -gt 0) { Join-Values $Script:UninstallDaguHomes } else { 'none detected' })")
    Write-Host ("PATH cleanup".PadRight(20) + $(if ($Script:UninstallPathScopes.Count -gt 0) { Join-Values $Script:UninstallPathScopes } else { "none detected" }))
    if ($RemoveSkill) {
        $skillTargets = @($Script:UninstallSkillDirs + $Script:UninstallCopilotFiles)
        Write-Host ("AI skill removal".PadRight(20) + $(if ($skillTargets.Count -gt 0) { Join-Values $skillTargets } else { "requested, but nothing detected" }))
    }
    else {
        Write-Host ("AI skill removal".PadRight(20) + "keep")
    }
    if ($DryRun) {
        Write-Host ("Dry run".PadRight(20) + "yes")
    }
}

function Test-UninstallHasAnything {
    return ($Script:UninstallInstallPaths.Count -gt 0) -or
        $Script:UninstallServicePresent -or
        ($Script:UninstallPathScopes.Count -gt 0) -or
        ($Script:UninstallDaguHomes.Count -gt 0) -or
        ($Script:UninstallSkillDirs.Count -gt 0) -or
        ($Script:UninstallCopilotFiles.Count -gt 0)
}

function Normalize-InstallerPath {
    param([string]$Path)
    if ([string]::IsNullOrWhiteSpace($Path)) {
        return ""
    }
    try {
        return [IO.Path]::GetFullPath($Path).TrimEnd('\')
    }
    catch {
        return $Path.TrimEnd('\')
    }
}

function Test-UnsafeDeleteTarget {
    param([string]$Path)
    $normalized = Normalize-InstallerPath $Path
    $protected = @(
        [Environment]::GetFolderPath("UserProfile"),
        $env:LOCALAPPDATA,
        $env:APPDATA,
        $env:ProgramData,
        ${env:ProgramFiles},
        ${env:ProgramFiles(x86)}
    ) | Where-Object { -not [string]::IsNullOrWhiteSpace($_) } | ForEach-Object { Normalize-InstallerPath $_ }
    return $protected -contains $normalized
}

function Remove-ExactPathEntry {
    param(
        [string]$PathEntry,
        [ValidateSet("User", "Machine")]
        [string]$Scope
    )
    if ([string]::IsNullOrWhiteSpace($PathEntry)) {
        return
    }
    $current = [Environment]::GetEnvironmentVariable("Path", $Scope)
    if ([string]::IsNullOrWhiteSpace($current)) {
        return
    }
    $parts = @($current -split ';' | Where-Object { -not [string]::IsNullOrWhiteSpace($_) })
    if ($parts -notcontains $PathEntry) {
        return
    }
    if ($DryRun) {
        Write-Info "Would remove $PathEntry from the $Scope PATH"
        return
    }
    $updated = @($parts | Where-Object { $_ -ne $PathEntry }) -join ';'
    [Environment]::SetEnvironmentVariable("Path", $updated, $Scope)
}

function Remove-SkillDirectory {
    param([string]$Path)
    if ([string]::IsNullOrWhiteSpace($Path)) {
        return
    }
    if ((Split-Path -Leaf $Path) -ne "dagu") {
        Write-WarnMessage "Skipping unexpected skill path: $Path"
        return
    }
    if ($DryRun) {
        Write-Info "Would remove $Path"
        return
    }
    Remove-Item -Recurse -Force -Path $Path -ErrorAction SilentlyContinue
}

function Remove-CopilotMarkers {
    param([string]$Path)
    if (-not (Test-Path $Path)) {
        return
    }
    $lines = Get-Content -Path $Path
    $beginCount = @($lines | Where-Object { $_ -eq "<!-- BEGIN DAGU -->" }).Count
    $endCount = @($lines | Where-Object { $_ -eq "<!-- END DAGU -->" }).Count
    if (($beginCount -eq 0) -and ($endCount -eq 0)) {
        return
    }
    if ($beginCount -ne 1 -or $endCount -ne 1) {
        Write-WarnMessage "Skipping malformed Copilot instructions file: $Path"
        return
    }
    if ($DryRun) {
        Write-Info "Would remove the Dagu section from $Path"
        return
    }
    $result = New-Object System.Collections.Generic.List[string]
    $skip = $false
    foreach ($line in $lines) {
        if ($line -eq "<!-- BEGIN DAGU -->") {
            $skip = $true
            continue
        }
        if ($line -eq "<!-- END DAGU -->") {
            $skip = $false
            continue
        }
        if (-not $skip) {
            $result.Add($line)
        }
    }
    if ($result.Count -eq 0) {
        Remove-Item -Force -Path $Path -ErrorAction SilentlyContinue
        return
    }
    Set-Content -Path $Path -Value $result -Encoding UTF8
}

function Remove-UninstallDataDirectory {
    param([string]$Path)
    if ([string]::IsNullOrWhiteSpace($Path)) {
        return
    }
    if (Test-UnsafeDeleteTarget $Path) {
        Write-WarnMessage "Skipping unsafe data directory removal: $Path"
        return
    }
    if ($DryRun) {
        Write-Info "Would remove $Path"
        return
    }
    if (Test-Path $Path) {
        Remove-Item -Recurse -Force -Path $Path -ErrorAction SilentlyContinue
    }
}

function Remove-UninstallFile {
    param([string]$Path)
    if ([string]::IsNullOrWhiteSpace($Path)) {
        return
    }
    if ($DryRun) {
        Write-Info "Would remove $Path"
        return
    }
    if (Test-Path $Path) {
        Remove-Item -Force -Path $Path -ErrorAction SilentlyContinue
    }
}

function Invoke-Uninstall {
    if (-not (Test-UninstallHasAnything)) {
        Write-Section "Uninstall"
        Write-Info "Nothing to uninstall. No Dagu install, service, PATH entry, data directory, or skill install was detected."
        return
    }
    if ($DryRun) {
        Write-Success "Dry run complete. No changes were made."
        return
    }
    if ($Script:UninstallServicePresent) {
        if (Get-Service -Name $Script:ServiceName -ErrorAction SilentlyContinue) {
            if ($Script:ServiceWrapperExe -and (Test-Path $Script:ServiceWrapperExe)) {
                try { Invoke-WinSW stop } catch {}
                try { Invoke-WinSW uninstall } catch {}
            }
            else {
                try { Stop-Service -Name $Script:ServiceName -Force -ErrorAction SilentlyContinue } catch {}
                & sc.exe delete $Script:ServiceName | Out-Null
            }
            # A service that could not be removed must keep its wrapper and
            # config, or it would start at the next boot with nothing left to
            # remove it with. Windows drops a deleted service only once every
            # handle to it is closed, so give it a moment.
            $deadline = (Get-Date).AddSeconds(15)
            while ((Get-Service -Name $Script:ServiceName -ErrorAction SilentlyContinue) -and ((Get-Date) -lt $deadline)) {
                Start-Sleep -Seconds 1
            }
            if (Get-Service -Name $Script:ServiceName -ErrorAction SilentlyContinue) {
                throw "The $($Script:ServiceName) Windows service is still registered, so its files were left in place. Stop whatever holds the service open, then run the uninstall again."
            }
        }
    }
    foreach ($path in $Script:UninstallInstallPaths) {
        Remove-UninstallFile -Path $path
    }
    foreach ($path in @($Script:ServiceWrapperExe, $Script:ServiceConfigXml)) {
        Remove-UninstallFile -Path $path
    }
    foreach ($pathEntry in $Script:UninstallPathScopes) {
        Remove-ExactPathEntry -PathEntry $pathEntry -Scope User
        Remove-ExactPathEntry -PathEntry $pathEntry -Scope Machine
        if (Test-Path $pathEntry) {
            $children = @(Get-ChildItem -Force -LiteralPath $pathEntry -ErrorAction SilentlyContinue)
            if ($children.Count -eq 0) {
                Remove-Item -Force -LiteralPath $pathEntry -ErrorAction SilentlyContinue
            }
        }
    }
    if ($RemoveSkill) {
        foreach ($dir in $Script:UninstallSkillDirs) {
            Remove-SkillDirectory -Path $dir
        }
        foreach ($file in $Script:UninstallCopilotFiles) {
            Remove-CopilotMarkers -Path $file
        }
    }
    if ($PurgeData) {
        foreach ($dir in $Script:UninstallDaguHomes) {
            Remove-UninstallDataDirectory -Path $dir
        }
    }
}

function Show-UninstallSummary {
    Write-Section "Uninstall complete"
    Write-Host ("Removed binaries".PadRight(20) + $(if ($Script:UninstallInstallPaths.Count -gt 0) { Join-Values $Script:UninstallInstallPaths } else { "none" }))
    Write-Host ("Removed service".PadRight(20) + $(if ($Script:UninstallServicePresent) { $Script:ServiceName } else { "none" }))
    Write-Host ("PATH cleanup".PadRight(20) + $(if ($Script:UninstallPathScopes.Count -gt 0) { Join-Values $Script:UninstallPathScopes } else { "none" }))
    Write-Host ("Data directory".PadRight(20) + $(if ($PurgeData) { "removed" } else { "kept" }))
    Write-Host ("AI skill".PadRight(20) + $(if ($RemoveSkill) { "removed where found" } else { "kept" }))
}

function Show-Plan {
    Write-Section $(if ($ServiceOnly) { "Service setup plan" } else { "Install plan" })
    if (-not $ServiceOnly) {
        Write-Host ("Version".PadRight(20) + $Version)
    }
    Write-Host ("Install directory".PadRight(20) + $InstallDir)
    Write-Host ("Background service".PadRight(20) + $Service)
    if ($Service -eq "yes") {
        Write-Host ("Service scope".PadRight(20) + $ServiceScope)
        Write-Host ("Dagu home".PadRight(20) + $DaguHome)
        Write-Host ("Web URL".PadRight(20) + $ServiceUrl)
        Write-Host ("Coordinator port".PadRight(20) + $CoordinatorPort)
        Write-Host ("Admin bootstrap".PadRight(20) + $(if ($AdminUsername) { $AdminUsername } else { "disabled" }))
    }
    if (-not $ServiceOnly) {
        Write-Host ("Skill install".PadRight(20) + $(if ($SkillMode -eq "explicit") { "custom" } elseif ($SkillMode -eq "auto") { "detected tools" } else { "skip" }))
    }
    if ($DryRun) {
        Write-Host ("Dry run".PadRight(20) + "yes")
    }
}

function Invoke-InstallerWizard {
    if ($ServiceOnly -or -not (Test-Interactive)) {
        return
    }

    Write-Section "Recommended setup"
    $script:Service = if (Confirm-Choice "Install Dagu as a background service?" $true) { "yes" } else { "no" }
    if ($script:Service -eq "yes") {
        $script:ServiceScope = "system"
    } else {
        $script:ServiceScope = "user"
    }
    $script:HostAddress = if (Confirm-Choice "Open Dagu only on this computer?" $true) { "127.0.0.1" } else { "0.0.0.0" }
    $script:Port = Read-Default "Web UI port" $Port
    $script:InstallDir = Read-Default "Install directory" $InstallDir
    if ($script:Service -eq "yes") {
        $script:DaguHome = Read-Default "Dagu data directory" $DaguHome
        $script:AdminUsername = Read-Default "Initial admin username" $(if ($AdminUsername) { $AdminUsername } else { "admin" })
        if (-not $AdminPassword) {
            $script:AdminPassword = Read-PasswordConfirm "Initial admin password"
        }
    }
    if ($DetectedSkillTargets -gt 0 -and $SkillsDir.Count -eq 0) {
        if (-not (Confirm-Choice "Install the Dagu AI skill into detected AI tools?" $true)) {
            $script:SkillMode = "skip"
        }
        else {
            $script:SkillMode = "auto"
        }
    }
    elseif ($SkillsDir.Count -gt 0) {
        $script:SkillMode = "explicit"
    }
    Resolve-Defaults
}

function Test-IsAdmin {
    $identity = [System.Security.Principal.WindowsIdentity]::GetCurrent()
    $principal = New-Object System.Security.Principal.WindowsPrincipal($identity)
    return $principal.IsInRole([System.Security.Principal.WindowsBuiltInRole]::Administrator)
}

function Get-ForwardArgs {
    $argsList = @()
    if ($Version) { $argsList += @("-Version", $Version) }
    if ($InstallDir) { $argsList += @("-InstallDir", $InstallDir) }
    if ($Service) { $argsList += @("-Service", $Service) }
    if ($ServiceScope) { $argsList += @("-ServiceScope", $ServiceScope) }
    if ($HostAddress) { $argsList += @("-HostAddress", $HostAddress) }
    if ($Port) { $argsList += @("-Port", $Port) }
    if ($CoordinatorPort) { $argsList += @("-CoordinatorPort", $CoordinatorPort) }
    foreach ($dir in $SkillsDir) { $argsList += @("-SkillsDir", $dir) }
    if ($AdminUsername) { $argsList += @("-AdminUsername", $AdminUsername) }
    if ($AdminPassword) { $argsList += @("-AdminPassword", $AdminPassword) }
    if ($OpenBrowser) { $argsList += @("-OpenBrowser", $OpenBrowser) }
    if ($ServiceOnly) { $argsList += "-ServiceOnly" }
    if ($Uninstall) { $argsList += "-Uninstall" }
    if ($PurgeData) { $argsList += "-PurgeData" }
    if ($RemoveSkill) { $argsList += "-RemoveSkill" }
    if ($NoPrompt) { $argsList += "-NoPrompt" }
    if ($DryRun) { $argsList += "-DryRun" }
    if ($VerboseMode) { $argsList += "-VerboseMode" }
    return $argsList
}

function Ensure-ElevatedForService {
    if ($Service -ne "yes" -or $DryRun) {
        return
    }
    if (Test-IsAdmin) {
        return
    }
    if (-not (Test-Interactive)) {
        throw "Service installation on Windows requires running PowerShell as Administrator."
    }
    if (-not (Confirm-Choice "Windows service installation needs Administrator rights. Elevate now?" $true)) {
        if ($ServiceOnly) {
            throw "-ServiceOnly requires Administrator rights to configure the Windows service."
        }
        $script:Service = "no"
        Resolve-Defaults
        return
    }

    $argsList = Get-ForwardArgs
    $tmpScript = Join-Path $env:TEMP ("dagu-installer-" + [guid]::NewGuid().ToString("N") + ".ps1")
    [IO.File]::WriteAllText($tmpScript, $Script:InstallerSource, [Text.Encoding]::UTF8)
    Start-Process -Verb RunAs powershell -ArgumentList @("-NoProfile", "-ExecutionPolicy", "Bypass", "-File", $tmpScript) + $argsList | Out-Null
    exit 0
}

function Ensure-ElevatedForUninstall {
    if (-not $Uninstall -or $DryRun) {
        return
    }
    if (Test-IsAdmin) {
        return
    }
    $needsElevation = $Script:UninstallServicePresent
    if (-not $needsElevation) {
        $protectedRoots = @(
            Normalize-InstallerPath ${env:ProgramFiles},
            Normalize-InstallerPath ${env:ProgramFiles(x86)},
            Normalize-InstallerPath $env:ProgramData
        ) | Where-Object { -not [string]::IsNullOrWhiteSpace($_) }
        foreach ($path in @($Script:UninstallInstallPaths + $Script:UninstallPathScopes + $Script:UninstallDaguHomes)) {
            $normalized = Normalize-InstallerPath $path
            if ([string]::IsNullOrWhiteSpace($normalized)) {
                continue
            }
            if ($protectedRoots | Where-Object { $normalized.StartsWith($_, [System.StringComparison]::OrdinalIgnoreCase) }) {
                $needsElevation = $true
                break
            }
        }
    }
    if (-not $needsElevation) {
        return
    }
    if (-not (Test-Interactive)) {
        throw "Windows uninstall requires running PowerShell as Administrator for service or machine-scoped removals."
    }
    if (-not (Confirm-Choice "Windows uninstall needs Administrator rights. Elevate now?" $true)) {
        throw "Windows uninstall requires elevation for the detected service or machine-scoped install."
    }

    $argsList = Get-ForwardArgs
    $tmpScript = Join-Path $env:TEMP ("dagu-installer-" + [guid]::NewGuid().ToString("N") + ".ps1")
    [IO.File]::WriteAllText($tmpScript, $Script:InstallerSource, [Text.Encoding]::UTF8)
    Start-Process -Verb RunAs powershell -ArgumentList @("-NoProfile", "-ExecutionPolicy", "Bypass", "-File", $tmpScript) + $argsList | Out-Null
    exit 0
}

function Invoke-Download {
    param(
        [string]$Url,
        [string]$OutFile
    )
    Invoke-WebRequest -Uri $Url -OutFile $OutFile
}

function Verify-DaguArchive {
    param(
        [string]$ArchiveFile,
        [string]$AssetName,
        [string]$TempDir
    )
    $checksums = Join-Path $TempDir "checksums.txt"
    Invoke-Download -Url "$($Script:ReleaseBase)/download/$Version/checksums.txt" -OutFile $checksums
    $matching = Select-String -Path $checksums -Pattern ([regex]::Escape($AssetName) + '$') | Select-Object -First 1
    if (-not $matching) {
        throw "Checksum entry for $AssetName was not found."
    }
    $expected = ($matching.Line -split '\s+')[0].ToLowerInvariant()
    $actual = (Get-FileHash -Path $ArchiveFile -Algorithm SHA256).Hash.ToLowerInvariant()
    if ($expected -ne $actual) {
        throw "Checksum verification failed for $AssetName."
    }
}

function New-TempDir {
    $path = Join-Path $env:TEMP ("dagu-installer-" + [guid]::NewGuid().ToString("N"))
    New-Item -ItemType Directory -Force -Path $path | Out-Null
    return $path
}

function Install-DaguBinary {
    if ($ServiceOnly) {
        Write-Info "Using the existing Dagu binary at $DaguExe"
        return
    }
    $arch = Get-WindowsArch
    $tmpDir = New-TempDir
    try {
        $asset = "dagu_$($Version.TrimStart('v'))_windows_$arch.tar.gz"
        $archive = Join-Path $tmpDir $asset
        $extractDir = Join-Path $tmpDir "extract"
        New-Item -ItemType Directory -Force -Path $extractDir | Out-Null
        Write-Info "Downloading Dagu $Version"
        Invoke-Download -Url "$($Script:ReleaseBase)/download/$Version/$asset" -OutFile $archive
        Verify-DaguArchive -ArchiveFile $archive -AssetName $asset -TempDir $tmpDir
        tar -xzf $archive -C $extractDir
        $sourceExe = Join-Path $extractDir "dagu.exe"
        if (-not (Test-Path $sourceExe)) {
            throw "dagu.exe was not found in the downloaded archive."
        }
        if ($DryRun) {
            Write-Info "Would install $sourceExe to $DaguExe"
            return
        }
        New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null
        Move-Item -Path $sourceExe -Destination $DaguExe -Force
        Write-Success "Installed Dagu to $DaguExe"
    }
    finally {
        Remove-Item -Recurse -Force $tmpDir -ErrorAction SilentlyContinue
    }
}

function Ensure-PathEntry {
    if ($ServiceOnly) {
        return
    }
    if ($DryRun) {
        Write-Info "Would update PATH to include $InstallDir"
        return
    }
    if ($Service -eq "yes" -and (Test-IsAdmin)) {
        $scope = "Machine"
    } else {
        $scope = "User"
    }
    $current = [Environment]::GetEnvironmentVariable("Path", $scope)
    if ($current -and ($current -split ';' | Where-Object { $_ -eq $InstallDir })) {
        return
    }
    $updated = if ([string]::IsNullOrWhiteSpace($current)) { $InstallDir } else { "$current;$InstallDir" }
    [Environment]::SetEnvironmentVariable("Path", $updated, $scope)
    Write-Success "Updated the $scope PATH to include $InstallDir"
}

function Get-WinSWDownloadUrl {
    $arch = Get-WindowsArch
    $asset = Get-WrapperAssetName -Arch $arch
    return "$($Script:WinSWBase)/$asset"
}

function Install-WinSWWrapper {
    if ($DryRun) {
        Write-Info "Would download the Windows service wrapper to $ServiceWrapperExe"
        return
    }
    New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null
    Invoke-Download -Url (Get-WinSWDownloadUrl) -OutFile $ServiceWrapperExe
    Write-Success "Downloaded the Windows service wrapper"
}

function Write-ServiceXml {
    param([switch]$IncludeBootstrap)

    $logDir = Join-Path $DaguHome "logs"
    $xml = @"
<service>
  <id>$($Script:ServiceName)</id>
  <name>Dagu</name>
  <description>Dagu Workflow Engine</description>
  <executable>$(Escape-XmlValue $Script:DaguExe)</executable>
  <arguments>start-all</arguments>
  <workingdirectory>$(Escape-XmlValue $Script:DaguHome)</workingdirectory>
  <startmode>Automatic</startmode>
  <onfailure action="restart" delay="10 sec"/>
  <resetfailure>1 hour</resetfailure>
  <stoptimeout>30 sec</stoptimeout>
  <logpath>$(Escape-XmlValue $logDir)</logpath>
  <log mode="append" />
  <env name="DAGU_HOME" value="$(Escape-XmlValue $Script:DaguHome)" />
  <env name="DAGU_HOST" value="$(Escape-XmlValue $Script:HostAddress)" />
  <env name="DAGU_PORT" value="$(Escape-XmlValue $Script:Port)" />
  <env name="DAGU_COORDINATOR_PORT" value="$(Escape-XmlValue $Script:CoordinatorPort)" />
"@
    if ($IncludeBootstrap -and (Has-AdminBootstrap)) {
        $xml += @"
  <env name="DAGU_AUTH_BUILTIN_INITIAL_ADMIN_USERNAME" value="$(Escape-XmlValue $AdminUsername)" />
  <env name="DAGU_AUTH_BUILTIN_INITIAL_ADMIN_PASSWORD" value="$(Escape-XmlValue $AdminPassword)" />
"@
    }
    $xml += @"
</service>
"@
    if ($DryRun) {
        Write-Info "Would write $ServiceConfigXml"
        return
    }
    New-Item -ItemType Directory -Force -Path $DaguHome | Out-Null
    New-Item -ItemType Directory -Force -Path $logDir | Out-Null
    if (Test-Path $ServiceConfigXml) {
        Copy-Item $ServiceConfigXml "$ServiceConfigXml.$((Get-Date).ToString('yyyyMMddHHmmss')).bak"
    }
    Set-Content -Path $ServiceConfigXml -Value $xml -Encoding UTF8
}

function Invoke-WinSW {
    param([string]$Command)
    if ($DryRun) {
        Write-Info "Would run $ServiceWrapperExe $Command"
        return
    }
    & $ServiceWrapperExe $Command | Out-Null
}

function Test-PortFree {
    param(
        [string]$Address,
        [string]$PortNumber
    )
    try {
        $listener = New-Object System.Net.Sockets.TcpListener -ArgumentList `
            ([Net.IPAddress]::Parse($Address)), ([int]$PortNumber)
    }
    catch {
        # A non-literal host or port cannot be probed, so leave the report to the service start.
        return $true
    }
    try {
        $listener.Start()
        $listener.Stop()
        return $true
    }
    catch {
        return $false
    }
}

# start-all binds the web server and the coordinator, and a failure on either one
# stops the whole service. Report the conflict before a service is registered.
function Validate-ServicePorts {
    if ($Service -ne "yes") {
        return
    }
    # An upgrade replaces a service that still holds its own ports.
    if (Get-Service -Name $Script:ServiceName -ErrorAction SilentlyContinue) {
        return
    }
    if (-not (Test-PortFree -Address $HostAddress -PortNumber $Port)) {
        throw "Port $Port on $HostAddress is already in use. Rerun with -Port to pick another port for the Dagu web server."
    }
    if (-not (Test-PortFree -Address $Script:CoordinatorHost -PortNumber $CoordinatorPort)) {
        throw "Port $CoordinatorPort on $($Script:CoordinatorHost) is already in use. Rerun with -CoordinatorPort to pick another port for the Dagu coordinator."
    }
}

function Install-WindowsService {
    if ($Service -ne "yes") {
        return
    }
    Install-WinSWWrapper
    Write-ServiceXml -IncludeBootstrap
    if ($DryRun) {
        Write-Info "Would install and start the Dagu Windows service"
        return
    }
    try { Invoke-WinSW stop } catch {}
    try { Invoke-WinSW uninstall } catch {}
    Invoke-WinSW install
    Invoke-WinSW start
    Write-Success "Installed the Dagu Windows service"
}

function Wait-ForHealth {
    param([int]$Attempts = 60)
    if ($DryRun -or $Service -ne "yes") {
        return $true
    }
    for ($i = 0; $i -lt $Attempts; $i++) {
        try {
            Invoke-WebRequest -Uri "$ServiceUrl/api/v1/health" -UseBasicParsing | Out-Null
            return $true
        }
        catch {
            Start-Sleep -Seconds 1
        }
    }
    return $false
}

function Test-AdminLogin {
    if ($DryRun -or $Service -ne "yes") {
        return $true
    }
    $body = @{ username = $AdminUsername; password = $AdminPassword } | ConvertTo-Json
    try {
        $response = Invoke-RestMethod -Method Post -Uri "$ServiceUrl/api/v1/auth/login" -ContentType "application/json" -Body $body
        return [bool]$response.token
    }
    catch {
        return $false
    }
}

function Verify-Bootstrap {
    if ($Service -ne "yes") {
        return
    }
    if (-not (Has-AdminBootstrap)) {
        if ($ServiceOnly -and -not (Wait-ForHealth -Attempts 30)) {
            # Leave the service registered but stopped so it stops restarting a failing process.
            try { Invoke-WinSW stop } catch {}
            throw "The Dagu service did not become healthy at $ServiceUrl and has been stopped. Check the logs in $(Join-Path $DaguHome 'logs')."
        }
        Write-WarnMessage "No initial admin credentials were provided. Open $ServiceUrl/setup to finish the first-time setup."
        return
    }
    if (-not (Wait-ForHealth)) {
        throw "Dagu did not become healthy after the Windows service started."
    }
    if (-not (Test-AdminLogin)) {
        throw "Dagu started, but the initial admin login did not verify."
    }
    $backupPath = $null
    $backupDir = $null
    if (Test-Path $ServiceConfigXml) {
        $backupDir = New-TempDir
        $backupPath = Join-Path $backupDir "dagu-service.xml"
        Copy-Item $ServiceConfigXml $backupPath -Force
    }
    Write-ServiceXml
    try {
        if (-not $DryRun) {
            Invoke-WinSW stop
            Invoke-WinSW start
        }
        if (-not (Wait-ForHealth)) {
            throw "Dagu did not return after removing the bootstrap credentials."
        }
        if (-not (Test-AdminLogin)) {
            throw "The admin login no longer works after the bootstrap cleanup."
        }
    }
    catch {
        if ($backupPath -and (Test-Path $backupPath)) {
            Copy-Item $backupPath $ServiceConfigXml -Force
            if (-not $DryRun) {
                try { Invoke-WinSW stop } catch {}
                try { Invoke-WinSW start } catch {}
            }
            Write-WarnMessage "Restored the bootstrap configuration so you can retry safely."
        }
        throw
    }
    finally {
        if ($backupDir) {
            Remove-Item -Recurse -Force $backupDir -ErrorAction SilentlyContinue
        }
    }
    Write-Success "Verified the admin bootstrap and removed the bootstrap credentials from the service config"
}

function Install-AISkill {
    if ($SkillMode -eq "skip") {
        return
    }
    if ($DryRun) {
        if ($SkillMode -eq "explicit" -or $SkillMode -eq "auto") {
            Write-Info "Would install the Dagu AI skill with the shared skills installer"
        }
        return
    }
    if ($SkillMode -eq "explicit" -and $SkillsDir.Count -gt 0) {
        foreach ($dir in $SkillsDir) {
            Write-WarnMessage "--SkillsDir is no longer supported by the Dagu installer: $dir"
        }
        Write-WarnMessage "Install the skill with: gh skill install dagucloud/dagu dagu"
    }
    elseif ($SkillMode -eq "auto" -and (Get-Command gh -ErrorAction SilentlyContinue)) {
        & gh skill install dagucloud/dagu dagu
        if ($LASTEXITCODE -ne 0) {
            Write-WarnMessage "Failed to install the Dagu AI skill. Install manually with: gh skill install dagucloud/dagu dagu"
        }
    }
    elseif ($SkillMode -eq "auto" -and (Get-Command npx -ErrorAction SilentlyContinue)) {
        & npx skills add https://github.com/dagucloud/dagu --skill dagu
        if ($LASTEXITCODE -ne 0) {
            Write-WarnMessage "Failed to install the Dagu AI skill. Install manually with: npx skills add https://github.com/dagucloud/dagu --skill dagu"
        }
    }
    else {
        Write-WarnMessage "No shared skills installer was found. Install manually with: gh skill install dagucloud/dagu dagu"
    }
}

function Open-BrowserIfRequested {
    if ($OpenBrowser -ne "yes" -or $DryRun -or -not (Test-Interactive)) {
        return
    }
    if (-not (Confirm-Choice "Open Dagu in your browser now?" $true)) {
        return
    }
    Start-Process $ServiceUrl | Out-Null
}

function Show-Summary {
    Write-Section "Success"
    Write-Host ($(if ($ServiceOnly) { "Dagu binary" } else { "Installed" }).PadRight(20) + $DaguExe)
    if ($Service -eq "yes") {
        Write-Host ("Service URL".PadRight(20) + $ServiceUrl)
        Write-Host ("Service".PadRight(20) + $Script:ServiceName)
        Write-Host ("Logs".PadRight(20) + (Join-Path $DaguHome "logs"))
        Write-Host ("Status".PadRight(20) + "Get-Service $($Script:ServiceName)")
    }
    if ($AdminUsername) {
        Write-Host ("Admin username".PadRight(20) + $AdminUsername)
    }
    elseif ($Service -eq "yes") {
        Write-Host ("First-time setup".PadRight(20) + "$ServiceUrl/setup")
    }
    if ($Service -eq "yes") {
        Write-Host ("Workflows".PadRight(20) + (Join-Path $DaguHome "dags"))
        Write-Host ("Free monitoring".PadRight(20) + "$ServiceUrl/license#monitoring")
    }
}

Show-Banner
Choose-OperationMode

if ($Uninstall) {
    Validate-UninstallArgs
    Discover-UninstallArtifacts
    Validate-UninstallDiscovery
    Invoke-UninstallWizard
    Ensure-ElevatedForUninstall
    Show-UninstallPlan
    Invoke-Uninstall
    if (Test-UninstallHasAnything) {
        Show-UninstallSummary
    }
    return
}

Get-LatestVersion
Detect-SkillTargets
Resolve-Defaults
Invoke-InstallerWizard
Resolve-Defaults
Validate-ServiceOnlyArgs
Validate-AdminBootstrap
Validate-InstallTarget
Ensure-ElevatedForService
Show-Plan

if ($DryRun) {
    Write-Success "Dry run complete. No changes were made."
    return
}

Install-DaguBinary
Ensure-PathEntry
Validate-ServicePorts
Install-WindowsService
Verify-Bootstrap
Install-AISkill
Show-Summary
Open-BrowserIfRequested
} @args
