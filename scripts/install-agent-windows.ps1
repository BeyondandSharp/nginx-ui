<#
.SYNOPSIS
    Installs, upgrades or removes the standalone Nginx UI Agent on Windows.

.DESCRIPTION
    Installs nginx-ui-agent.exe as the Windows service "nginx-ui-agent",
    prepares its data directory and app.ini, optionally seeds a minimal nginx
    configuration, opens the inbound agent port in Windows Firewall and waits
    for the local health endpoint.

    Re-running the install stops and removes the existing service, replaces the
    binary, keeps an existing app.ini and restarts the service.

    The script must be run from an elevated PowerShell session (Run as
    Administrator). It is written for Windows PowerShell 5.1.

.PARAMETER BinaryPath
    Path to the nginx-ui-agent.exe to install. Required unless -Uninstall is
    specified.

.PARAMETER InstallDir
    Directory the agent binary is copied to.
    Default: C:\Program Files\nginx-ui-agent

.PARAMETER DataDir
    Directory that holds app.ini, the agent state and nginx-ui-agent.log. Its
    ACL is limited to SYSTEM and Administrators.
    Default: C:\ProgramData\nginx-ui

.PARAMETER NginxDir
    The nginx for Windows prefix (nginx.exe, conf\nginx.conf, logs\nginx.pid).
    Default: C:\nginx

.PARAMETER Port
    Agent HTTP port written to a new app.ini. Default: 9000

.PARAMETER NodeName
    Node name written to a new app.ini. Default: the computer name.

.PARAMETER NodeSecret
    Node secret written to a new app.ini. When omitted, a random secret is
    generated and printed.

.PARAMETER SeedNginxConf
    Back up an existing nginx.conf to nginx.conf.bak-<timestamp> and write a
    minimal nginx.conf that includes conf.d/*.conf and sites-enabled/*.conf
    inside http {} and streams-enabled/*.conf inside stream {}. The .conf
    suffix is required for wildcard includes on Windows: a bare * also matches
    "." and "..", which nginx then fails to read as a configuration file. The
    directories conf.d, sites-available, sites-enabled, streams-available,
    streams-enabled and ssl are created under <NginxDir>\conf.

.PARAMETER Uninstall
    Stop and remove the service, delete the install directory and remove the
    firewall rule. The data directory is kept unless -Purge is also given.

.PARAMETER Purge
    With -Uninstall, also remove the data directory.

.EXAMPLE
    powershell -ExecutionPolicy Bypass -File .\install-agent-windows.ps1 `
        -BinaryPath .\nginx-ui-agent-windows-amd64.exe -SeedNginxConf

.EXAMPLE
    powershell -ExecutionPolicy Bypass -File .\install-agent-windows.ps1 -Uninstall -Purge
#>
#Requires -Version 5.1
[CmdletBinding()]
param(
    [string]$BinaryPath,
    [string]$InstallDir = 'C:\Program Files\nginx-ui-agent',
    [string]$DataDir = 'C:\ProgramData\nginx-ui',
    [string]$NginxDir = 'C:\nginx',
    [int]$Port = 9000,
    [string]$NodeName,
    [string]$NodeSecret,
    [switch]$SeedNginxConf,
    [switch]$Uninstall,
    [switch]$Purge
)

$ServiceName = 'nginx-ui-agent'
$ServiceDisplayName = 'Nginx UI Agent'
$FirewallRuleName = 'nginx-ui-agent'
$AgentProcessName = 'nginx-ui-agent'

function Resolve-FullPath {
    param([string]$Path)
    if ([string]::IsNullOrWhiteSpace($Path)) {
        throw 'A path argument must not be empty.'
    }
    return [System.IO.Path]::GetFullPath($Path)
}

function Write-Utf8File {
    param([string]$Path, [string]$Content)
    $encoding = New-Object System.Text.UTF8Encoding($false)
    [System.IO.File]::WriteAllText($Path, $Content, $encoding)
}

function Assert-Elevated {
    $identity = [System.Security.Principal.WindowsIdentity]::GetCurrent()
    $principal = New-Object System.Security.Principal.WindowsPrincipal($identity)
    if (-not $principal.IsInRole([System.Security.Principal.WindowsBuiltInRole]::Administrator)) {
        throw 'This script must be run from an elevated PowerShell session (Run as Administrator).'
    }
}

function Invoke-Native {
    param(
        [string]$FilePath,
        [string[]]$ArgumentList
    )
    $previous = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    try {
        $lines = @()
        & $FilePath @ArgumentList 2>&1 | ForEach-Object {
            $lines += [string]$_
        }
        $exitCode = $LASTEXITCODE
    } finally {
        $ErrorActionPreference = $previous
    }
    return [pscustomobject]@{
        ExitCode = $exitCode
        Output   = [string[]]$lines
    }
}

function Read-IniValue {
    param(
        [string]$Path,
        [string]$Section,
        [string]$Key
    )
    if (-not (Test-Path -LiteralPath $Path -PathType Leaf)) {
        return ''
    }
    $sectionName = ''
    $wantedSection = $Section.ToLowerInvariant()
    foreach ($line in [System.IO.File]::ReadAllLines($Path)) {
        $trimmed = $line.Trim()
        if ($trimmed -eq '' -or $trimmed.StartsWith(';') -or $trimmed.StartsWith('#')) {
            continue
        }
        if ($trimmed.StartsWith('[') -and $trimmed.EndsWith(']')) {
            $sectionName = $trimmed.Substring(1, $trimmed.Length - 2).Trim().ToLowerInvariant()
            continue
        }
        if ($sectionName -ne $wantedSection) {
            continue
        }
        $separator = $trimmed.IndexOf('=')
        if ($separator -lt 0) {
            continue
        }
        $name = $trimmed.Substring(0, $separator).Trim()
        if ($name -ieq $Key) {
            $value = $trimmed.Substring($separator + 1).Trim()
            return $value.Trim('"')
        }
    }
    return ''
}

function Get-ServiceOrNull {
    param([string]$Name)
    $service = Get-Service -Name $Name -ErrorAction SilentlyContinue
    if ($null -eq $service) {
        return $null
    }
    return $service
}

function Wait-ServiceStatus {
    param(
        [string]$Name,
        [string]$Status,
        [int]$TimeoutSeconds
    )
    $deadline = (Get-Date).AddSeconds($TimeoutSeconds)
    while ((Get-Date) -lt $deadline) {
        $service = Get-ServiceOrNull -Name $Name
        if ($null -eq $service) {
            return $false
        }
        if ($service.Status -eq $Status) {
            return $true
        }
        Start-Sleep -Milliseconds 300
    }
    return $false
}

function Wait-ServiceGone {
    param(
        [string]$Name,
        [int]$TimeoutSeconds
    )
    $deadline = (Get-Date).AddSeconds($TimeoutSeconds)
    while ((Get-Date) -lt $deadline) {
        $service = Get-ServiceOrNull -Name $Name
        if ($null -eq $service) {
            return $true
        }
        Start-Sleep -Milliseconds 300
    }
    return $false
}

function Wait-ProcessExit {
    param(
        [string]$Name,
        [int]$TimeoutSeconds
    )
    $deadline = (Get-Date).AddSeconds($TimeoutSeconds)
    while ((Get-Date) -lt $deadline) {
        $process = Get-Process -Name $Name -ErrorAction SilentlyContinue
        if ($null -eq $process) {
            return $true
        }
        Start-Sleep -Milliseconds 300
    }
    return $false
}

function Remove-AgentService {
    param([string]$InstalledBinary)
    $service = Get-ServiceOrNull -Name $ServiceName
    if ($null -eq $service) {
        return $false
    }
    Write-Host ("Removing existing service {0} ..." -f $ServiceName)
    $removed = $false
    if (Test-Path -LiteralPath $InstalledBinary -PathType Leaf) {
        $result = Invoke-Native -FilePath $InstalledBinary -ArgumentList @('service', 'uninstall')
        if ($result.ExitCode -eq 0) {
            $removed = $true
        } else {
            Write-Host ("service uninstall returned exit code {0}: {1}" -f $result.ExitCode, ($result.Output -join ' '))
        }
    }
    if (-not $removed) {
        if ($service.Status -ne 'Stopped') {
            Stop-Service -Name $ServiceName -Force -ErrorAction SilentlyContinue
            [void](Wait-ServiceStatus -Name $ServiceName -Status 'Stopped' -TimeoutSeconds 20)
        }
        $sc = Join-Path $env:SystemRoot 'System32\sc.exe'
        $delete = Invoke-Native -FilePath $sc -ArgumentList @('delete', $ServiceName)
        if ($delete.ExitCode -ne 0 -and $delete.ExitCode -ne 1072) {
            throw ("sc.exe delete {0} failed with exit code {1}: {2}" -f $ServiceName, $delete.ExitCode, ($delete.Output -join ' '))
        }
    }
    if (-not (Wait-ServiceGone -Name $ServiceName -TimeoutSeconds 25)) {
        throw ("Service {0} still exists after removal. Close services.msc or other tools that hold it, then retry." -f $ServiceName)
    }
    Write-Host ("Removed service {0}." -f $ServiceName)
    return $true
}

function Set-PrivateAcl {
    param([string]$Path)
    $acl = Get-Acl -LiteralPath $Path -ErrorAction Stop
    $acl.SetAccessRuleProtection($true, $false)
    foreach ($rule in @($acl.Access)) {
        [void]$acl.RemoveAccessRuleAll($rule)
    }
    $inheritance = [System.Security.AccessControl.InheritanceFlags]'ContainerInherit, ObjectInherit'
    $propagation = [System.Security.AccessControl.PropagationFlags]::None
    $allow = [System.Security.AccessControl.AccessControlType]::Allow
    $rights = [System.Security.AccessControl.FileSystemRights]::FullControl
    $system = New-Object System.Security.Principal.SecurityIdentifier('S-1-5-18')
    $administrators = New-Object System.Security.Principal.SecurityIdentifier('S-1-5-32-544')
    $acl.AddAccessRule((New-Object System.Security.AccessControl.FileSystemAccessRule($system, $rights, $inheritance, $propagation, $allow)))
    $acl.AddAccessRule((New-Object System.Security.AccessControl.FileSystemAccessRule($administrators, $rights, $inheritance, $propagation, $allow)))
    Set-Acl -LiteralPath $Path -AclObject $acl -ErrorAction Stop
}

function Copy-AgentBinary {
    param(
        [string]$Source,
        [string]$Destination
    )
    if ([string]::Equals($Source, $Destination, [System.StringComparison]::OrdinalIgnoreCase)) {
        Write-Host ("Binary is already at {0}; skipping copy." -f $Destination)
        return
    }
    $destinationDir = Split-Path -Parent $Destination
    New-Item -ItemType Directory -Path $destinationDir -Force | Out-Null
    $lastError = $null
    for ($attempt = 1; $attempt -le 20; $attempt++) {
        try {
            Copy-Item -LiteralPath $Source -Destination $Destination -Force -ErrorAction Stop
            return
        } catch {
            $lastError = $_
            Start-Sleep -Milliseconds 250
        }
    }
    throw ("Failed to copy {0} to {1}: {2}" -f $Source, $Destination, $lastError.Exception.Message)
}

function Remove-DirectoryForce {
    param([string]$Path)
    if (-not (Test-Path -LiteralPath $Path)) {
        return
    }
    $lastError = $null
    for ($attempt = 1; $attempt -le 20; $attempt++) {
        try {
            Remove-Item -LiteralPath $Path -Recurse -Force -ErrorAction Stop
            return
        } catch {
            $lastError = $_
            Start-Sleep -Milliseconds 300
        }
    }
    throw ("Failed to remove {0}: {1}" -f $Path, $lastError.Exception.Message)
}

function Invoke-SeedNginxConf {
    param([string]$NginxDir)
    $confDir = Join-Path $NginxDir 'conf'
    if (-not (Test-Path -LiteralPath $confDir -PathType Container)) {
        New-Item -ItemType Directory -Path $confDir -Force | Out-Null
        Write-Host ("Created nginx configuration directory {0}." -f $confDir)
    }
    foreach ($name in @('conf.d', 'sites-available', 'sites-enabled', 'streams-available', 'streams-enabled', 'ssl')) {
        $directory = Join-Path $confDir $name
        if (-not (Test-Path -LiteralPath $directory -PathType Container)) {
            New-Item -ItemType Directory -Path $directory -Force | Out-Null
            Write-Host ("Created nginx directory {0}." -f $directory)
        }
    }
    $entry = Join-Path $confDir 'nginx.conf'
    if (Test-Path -LiteralPath $entry -PathType Leaf) {
        $timestamp = Get-Date -Format 'yyyyMMdd-HHmmss'
        $backup = Join-Path $confDir ("nginx.conf.bak-{0}" -f $timestamp)
        if (Test-Path -LiteralPath $backup) {
            $backup = Join-Path $confDir ("nginx.conf.bak-{0}-{1}" -f $timestamp, [guid]::NewGuid().ToString('N').Substring(0, 6))
        }
        Copy-Item -LiteralPath $entry -Destination $backup -ErrorAction Stop
        Write-Host ("Backed up nginx.conf to {0}." -f $backup)
    }
    $content = @'
# Minimal nginx.conf seeded by install-agent-windows.ps1.
# The Nginx UI Agent manages sites through sites-enabled and conf.d.
# Windows nginx cannot expand a bare "*" include because the wildcard also
# matches "." and "..", so every include uses the .conf suffix.
worker_processes  1;

events {
    worker_connections  1024;
}

http {
    include       mime.types;
    default_type  application/octet-stream;

    sendfile        on;
    keepalive_timeout  65;

    include       conf.d/*.conf;
    include       sites-enabled/*.conf;
}

stream {
    include       streams-enabled/*.conf;
}
'@
    Write-Utf8File -Path $entry -Content ($content + "`r`n")
    Write-Host ("Wrote minimal nginx configuration {0}." -f $entry)
}

function Remove-FirewallRule {
    $rules = @(Get-NetFirewallRule -DisplayName $FirewallRuleName -ErrorAction SilentlyContinue)
    if ($rules.Count -eq 0) {
        return $false
    }
    $rules | Remove-NetFirewallRule -ErrorAction Stop
    return $true
}

function Set-FirewallRule {
    param([int]$Port)
    [void](Remove-FirewallRule)
    try {
        New-NetFirewallRule -DisplayName $FirewallRuleName `
            -Description ("Nginx UI Agent (inbound TCP {0})" -f $Port) `
            -Direction Inbound `
            -Protocol TCP `
            -LocalPort $Port `
            -Action Allow `
            -Profile Any `
            -Enabled True `
            -ErrorAction Stop | Out-Null
    } catch {
        throw ("Failed to create firewall rule '{0}' for inbound TCP {1}: {2}" -f $FirewallRuleName, $Port, $_.Exception.Message)
    }
}

function Get-AgentHealth {
    param(
        [int]$Port,
        [int]$TimeoutMs = 2000
    )
    $response = $null
    try {
        $request = [System.Net.HttpWebRequest]::Create(("http://127.0.0.1:{0}/healthz" -f $Port))
        $request.Proxy = $null
        $request.Timeout = $TimeoutMs
        $request.ReadWriteTimeout = $TimeoutMs
        $request.KeepAlive = $false
        $response = $request.GetResponse()
        $status = [int]$response.StatusCode
        $reader = New-Object System.IO.StreamReader($response.GetResponseStream())
        try {
            $content = $reader.ReadToEnd()
        } finally {
            $reader.Close()
        }
        if ($status -eq 200) {
            return $content
        }
    } catch {
    } finally {
        if ($null -ne $response) {
            $response.Close()
        }
    }
    return $null
}

function Wait-AgentHealth {
    param(
        [int]$Port,
        [int]$TimeoutSeconds
    )
    $deadline = (Get-Date).AddSeconds($TimeoutSeconds)
    while ((Get-Date) -lt $deadline) {
        $service = Get-ServiceOrNull -Name $ServiceName
        if ($null -ne $service -and $service.Status -eq 'Stopped') {
            return $null
        }
        $content = Get-AgentHealth -Port $Port -TimeoutMs 1500
        if ($null -ne $content) {
            try {
                $health = $content | ConvertFrom-Json
                if ($health.status -eq 'ok') {
                    return $health
                }
            } catch {
            }
        }
        Start-Sleep -Milliseconds 500
    }
    return $null
}

function Format-LogTail {
    param(
        [string]$Path,
        [int]$Lines = 20
    )
    if (-not (Test-Path -LiteralPath $Path -PathType Leaf)) {
        return ''
    }
    try {
        $tail = @(Get-Content -LiteralPath $Path -Tail $Lines -ErrorAction Stop)
    } catch {
        return ''
    }
    if ($tail.Count -eq 0) {
        return ''
    }
    return ("`nLast {0} line(s) of {1}:`n  {2}" -f $tail.Count, $Path, ($tail -join "`n  "))
}

function Invoke-Uninstall {
    param(
        [string]$InstallDir,
        [string]$DataDir,
        [bool]$PurgeData
    )
    $installedExe = Join-Path $InstallDir 'nginx-ui-agent.exe'
    Write-Host ("==> Uninstalling Nginx UI Agent")
    if ($null -ne (Get-ServiceOrNull -Name $ServiceName)) {
        [void](Remove-AgentService -InstalledBinary $installedExe)
    } else {
        Write-Host ("Service {0} is not installed." -f $ServiceName)
    }

    [void](Wait-ProcessExit -Name $AgentProcessName -TimeoutSeconds 15)

    if (Remove-FirewallRule) {
        Write-Host ("Removed firewall rule {0}." -f $FirewallRuleName)
    } else {
        Write-Host ("Firewall rule {0} not present." -f $FirewallRuleName)
    }

    if (Test-Path -LiteralPath $InstallDir) {
        Remove-DirectoryForce -Path $InstallDir
        Write-Host ("Removed install directory {0}." -f $InstallDir)
    } else {
        Write-Host ("Install directory {0} is not present." -f $InstallDir)
    }

    if (Test-Path -LiteralPath $DataDir -PathType Container) {
        if ($PurgeData) {
            Remove-DirectoryForce -Path $DataDir
            Write-Host ("Removed data directory {0}." -f $DataDir)
        } else {
            Write-Host ("Kept data directory {0} (use -Purge to remove it)." -f $DataDir)
        }
    } else {
        Write-Host ("Data directory {0} is not present." -f $DataDir)
    }
}

try {
    Assert-Elevated

    $installDirFull = Resolve-FullPath $InstallDir
    $dataDirFull = Resolve-FullPath $DataDir
    $nginxDirFull = Resolve-FullPath $NginxDir
    $installExe = Join-Path $installDirFull 'nginx-ui-agent.exe'
    $configPath = Join-Path $dataDirFull 'app.ini'
    $logPath = Join-Path $dataDirFull 'nginx-ui-agent.log'

    if ($Purge -and -not $Uninstall) {
        throw 'The -Purge switch can only be used together with -Uninstall.'
    }

    if ($Uninstall) {
        Invoke-Uninstall -InstallDir $installDirFull -DataDir $dataDirFull -PurgeData ([bool]$Purge)
        exit 0
    }

    if ([string]::IsNullOrWhiteSpace($BinaryPath)) {
        throw 'The -BinaryPath parameter is required unless -Uninstall is specified.'
    }
    if ($Port -lt 1 -or $Port -gt 65535) {
        throw ("Invalid port: {0} (expected 1-65535)." -f $Port)
    }
    $binaryFull = Resolve-FullPath $BinaryPath
    if (-not (Test-Path -LiteralPath $binaryFull -PathType Leaf)) {
        throw ("Agent binary not found: {0}" -f $binaryFull)
    }
    if (-not (Test-Path -LiteralPath $nginxDirFull -PathType Container)) {
        throw ("Nginx directory not found: {0}. Install nginx for Windows there or pass -NginxDir." -f $nginxDirFull)
    }
    $nginxExe = Join-Path $nginxDirFull 'nginx.exe'
    if (-not (Test-Path -LiteralPath $nginxExe -PathType Leaf)) {
        Write-Host ("Warning: nginx.exe not found at {0}; nginx control will fail until nginx is installed there." -f $nginxExe)
    }
    if ($NodeName -and ($NodeName -match "[`r`n]")) {
        throw 'NodeName must not contain line breaks.'
    }
    if ($NodeSecret -and ($NodeSecret -match "[`r`n]")) {
        throw 'NodeSecret must not contain line breaks.'
    }

    Write-Host "==> Installing Nginx UI Agent"
    Write-Host ("    binary:      {0}" -f $binaryFull)
    Write-Host ("    install dir: {0}" -f $installDirFull)
    Write-Host ("    data dir:    {0}" -f $dataDirFull)
    Write-Host ("    nginx dir:   {0}" -f $nginxDirFull)

    if ($null -ne (Get-ServiceOrNull -Name $ServiceName)) {
        [void](Remove-AgentService -InstalledBinary $installExe)
        [void](Wait-ProcessExit -Name $AgentProcessName -TimeoutSeconds 15)
    }

    if (-not (Test-Path -LiteralPath $dataDirFull -PathType Container)) {
        New-Item -ItemType Directory -Path $dataDirFull -Force | Out-Null
        Write-Host ("Created data directory {0}." -f $dataDirFull)
    }
    Set-PrivateAcl -Path $dataDirFull
    Write-Host ("Limited ACL of {0} to SYSTEM and Administrators." -f $dataDirFull)

    Copy-AgentBinary -Source $binaryFull -Destination $installExe
    Write-Host ("Copied agent binary to {0}." -f $installExe)

    $versionResult = Invoke-Native -FilePath $installExe -ArgumentList @('--version')
    if ($versionResult.ExitCode -ne 0) {
        throw ("The agent binary failed to run (--version exit code {0}): {1}" -f $versionResult.ExitCode, ($versionResult.Output -join ' '))
    }
    $agentVersion = ($versionResult.Output -join ' ').Trim()

    $configExists = Test-Path -LiteralPath $configPath -PathType Leaf
    $secretGenerated = $false
    if ($configExists) {
        Write-Host ("Existing configuration kept: {0} (not overwritten)." -f $configPath)
        $configuredPort = Read-IniValue -Path $configPath -Section 'server' -Key 'Port'
        if ($configuredPort -match '^\d+$') {
            $runPort = [int]$configuredPort
        } else {
            $runPort = 9000
        }
        $runNodeName = Read-IniValue -Path $configPath -Section 'node' -Key 'Name'
        $runNodeSecret = Read-IniValue -Path $configPath -Section 'node' -Key 'Secret'
        $runSbinPath = Read-IniValue -Path $configPath -Section 'nginx' -Key 'SbinPath'
        if ([string]::IsNullOrWhiteSpace($runSbinPath)) {
            $runSbinPath = $nginxExe
        }
    } else {
        if ([string]::IsNullOrWhiteSpace($NodeName)) {
            $runNodeName = $env:COMPUTERNAME
        } else {
            $runNodeName = $NodeName.Trim()
        }
        if ([string]::IsNullOrWhiteSpace($NodeSecret)) {
            $runNodeSecret = [guid]::NewGuid().ToString()
            $secretGenerated = $true
        } else {
            $runNodeSecret = $NodeSecret.Trim()
        }
        $runPort = $Port
        $runSbinPath = $nginxExe
        $iniContent = @(
            '[server]'
            ("Port = {0}" -f $runPort)
            ''
            '[node]'
            ("Name = {0}" -f $runNodeName)
            ("Secret = {0}" -f $runNodeSecret)
            ''
            '[nginx]'
            ("SbinPath = {0}" -f $runSbinPath)
            ''
        ) -join "`r`n"
        Write-Utf8File -Path $configPath -Content $iniContent
        Write-Host ("Wrote configuration {0}." -f $configPath)
        if ($secretGenerated) {
            Write-Host ("Generated Node Secret: {0}" -f $runNodeSecret)
        }
    }

    if ($SeedNginxConf) {
        Invoke-SeedNginxConf -NginxDir $nginxDirFull
    }

    $installResult = Invoke-Native -FilePath $installExe -ArgumentList @('service', 'install', '--config', $configPath)
    if ($installResult.ExitCode -ne 0) {
        throw ("service install failed with exit code {0}: {1}" -f $installResult.ExitCode, ($installResult.Output -join ' '))
    }
    Write-Host ("Registered service {0} ({1})." -f $ServiceName, $ServiceDisplayName)

    Set-FirewallRule -Port $runPort
    Write-Host ("Opened inbound TCP port {0} in firewall rule {1}." -f $runPort, $FirewallRuleName)

    try {
        Start-Service -Name $ServiceName -ErrorAction Stop
    } catch {
        throw ("Failed to start service {0}: {1}{2}" -f $ServiceName, $_.Exception.Message, (Format-LogTail -Path $logPath))
    }

    $health = Wait-AgentHealth -Port $runPort -TimeoutSeconds 30
    if ($null -eq $health) {
        $status = 'unknown'
        $service = Get-ServiceOrNull -Name $ServiceName
        if ($null -ne $service) {
            $status = $service.Status.ToString()
        }
        throw ("Agent did not become healthy at http://127.0.0.1:{0}/healthz within 30 seconds (service status: {1}).{2}" -f $runPort, $status, (Format-LogTail -Path $logPath))
    }

    $fileSecret = Read-IniValue -Path $configPath -Section 'node' -Key 'Secret'
    if (-not [string]::IsNullOrWhiteSpace($fileSecret)) {
        $runNodeSecret = $fileSecret
    }
    $fileName = Read-IniValue -Path $configPath -Section 'node' -Key 'Name'
    if (-not [string]::IsNullOrWhiteSpace($fileName)) {
        $runNodeName = $fileName
    }

    Write-Host ''
    Write-Host "Nginx UI Agent is installed and running."
    Write-Host ("  Service:     {0} ({1})" -f $ServiceName, $ServiceDisplayName)
    Write-Host ("  Version:     {0}" -f $agentVersion)
    Write-Host ("  Node name:   {0}" -f $runNodeName)
    Write-Host ("  Node secret: {0}" -f $runNodeSecret)
    Write-Host ("  URL:         http://{0}:{1}" -f $env:COMPUTERNAME, $runPort)
    Write-Host ("  Health:      http://127.0.0.1:{0}/healthz" -f $runPort)
    Write-Host ("  Config:      {0}" -f $configPath)
    Write-Host ("  Log file:    {0}" -f $logPath)
    Write-Host ("  Nginx:       {0}" -f $runSbinPath)
    exit 0
} catch {
    [Console]::Error.WriteLine(("ERROR: {0}" -f $_.Exception.Message))
    exit 1
}
