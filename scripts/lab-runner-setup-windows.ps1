# Sets up a Windows PC or VM as the Windows lab runner for Gitea Actions (testing/LAB.md, "Windows lab runner").
# The same machine should also be an Outpost node (Add node > Windows), because the Windows lab workflow
# (.gitea/workflows/lab-windows.yml) checks the node service installed on the runner itself.
#
# Run it in an ADMINISTRATOR PowerShell:
#
#   powershell -ExecutionPolicy Bypass -File scripts\lab-runner-setup-windows.ps1 -Instance https://gitea.example.local -TokenFile $HOME\token.txt
#
# Options:
#   -Instance URL      Gitea address, with http:// or https:// (required on the first run)
#   -TokenFile FILE    file holding the runner registration token (or set $env:GITEA_RUNNER_REGISTRATION_TOKEN;
#                      a token on the command line would show in the process list, so it is not offered)
#   -Name NAME         runner name shown in Gitea (default: lab-windows)
#   -Labels LABELS     default: lab-windows:host (jobs run directly on this machine, as SYSTEM)
#   -Version X.Y.Z     gitea-runner version (default below)
#   -BaseUrl URL       download folder if the runner moves (default https://dl.gitea.com/gitea-runner; files are
#                      <base>/<version>/gitea-runner-<version>-windows-amd64.exe and .exe.sha256)
#   -SkipTools         do not install Git, Node.js, Python and Go with winget (install them yourself, machine-wide)
#   -RunnerDir DIR     runner folder (default C:\ProgramData\gitea-runner): config, registration, job folders
#
# What it does: installs Git, Node.js LTS (the checkout action needs it), Python 3 (the update stage runs
# testing/lab_smoke.py) and Go (the gotest stage) machine-wide with winget; downloads gitea-runner and checks
# its SHA-256; locks the runner folder to SYSTEM and Administrators (it will hold the runner's credentials);
# registers the runner (only if it is not registered yet); and adds a scheduled task "Gitea runner" that starts
# it as SYSTEM at boot and restarts it if it stops. Running it again is safe: finished steps are skipped.
# The registration token is never stored by this script.
#
# Jobs run as SYSTEM without isolation: only point this runner at a mirror you control, and prefer a VM you
# can snapshot over a PC you use. Nothing here assumes a particular network: addresses, names, labels,
# versions and the download folder are options.
#
# Untested on a real Windows machine at the time of writing (only the PowerShell parser has seen it):
# read it before running it.
# Keep this file plain ASCII: Windows PowerShell 5.1 reads a file without a byte-order mark as ANSI.

[CmdletBinding()]
param(
    [string]$Instance = '',
    [string]$TokenFile = '',
    [string]$Name = 'lab-windows',
    [string]$Labels = 'lab-windows:host',
    [string]$Version = '5.4.1',
    [string]$BaseUrl = 'https://dl.gitea.com/gitea-runner',
    [switch]$SkipTools,
    [string]$RunnerDir = 'C:\ProgramData\gitea-runner'
)

# Continue, not Stop: Windows PowerShell 5.1 turns any stderr line of a native program into an error under Stop.
$ErrorActionPreference = 'Continue'
Set-StrictMode -Version 2.0
[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

function Die([string]$Text) { Write-Host "lab-runner-setup-windows: $Text" -ForegroundColor Red; exit 1 }
function Step([string]$Text) { Write-Host ''; Write-Host "== $Text" -ForegroundColor Cyan }

$id = [Security.Principal.WindowsIdentity]::GetCurrent()
if (-not (New-Object Security.Principal.WindowsPrincipal($id)).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    Die 'run this in an Administrator PowerShell'
}
if ($Version -notmatch '^\d+\.\d+\.\d+$') { Die '-Version must look like 5.4.1' }
if ($Name -notmatch '^[A-Za-z0-9._-]+$') { Die '-Name may only use letters, digits, . _ -' }
if ($Labels -notmatch '^[A-Za-z0-9._:,/-]+$') { Die '-Labels has odd characters' }
if ($Labels -match 'ubuntu|windows-latest') { Die '-Labels must not include a GitHub runner label (the mirror would send this runner the GitHub workflows)' }
if ($env:PROCESSOR_ARCHITECTURE -ne 'AMD64') { Die "only x86-64 Windows is supported (this is $env:PROCESSOR_ARCHITECTURE)" }

# ---- tools -------------------------------------------------------------------------------------
function Refresh-Path {
    $env:Path = [Environment]::GetEnvironmentVariable('Path', 'Machine') + ';' + [Environment]::GetEnvironmentVariable('Path', 'User')
}
$addedTools = $false
if (-not $SkipTools) {
    Step 'tools (Git, Node.js, Python 3, Go)'
    if (-not (Get-Command winget -ErrorAction SilentlyContinue)) {
        Die 'winget is missing (Windows 10 21H1+ and Windows 11 have it as "App Installer"); install it or the tools by hand and use -SkipTools'
    }
    $tools = @(
        @{ Id = 'Git.Git'; Cmd = 'git' },
        @{ Id = 'OpenJS.NodeJS.LTS'; Cmd = 'node' },
        @{ Id = 'Python.Python.3.12'; Cmd = 'py' },
        @{ Id = 'GoLang.Go'; Cmd = 'go' }
    )
    foreach ($t in $tools) {
        if (Get-Command $t.Cmd -ErrorAction SilentlyContinue) { Write-Host ("{0}: already installed" -f $t.Cmd); continue }
        Write-Host ("installing {0} ..." -f $t.Id)
        & winget install --id $t.Id -e --scope machine --silent --accept-package-agreements --accept-source-agreements --disable-interactivity
        if ($LASTEXITCODE -ne 0) { Die ("winget could not install {0} (exit {1}); install it machine-wide by hand and run again" -f $t.Id, $LASTEXITCODE) }
        $addedTools = $true
        Refresh-Path
    }
}
foreach ($c in 'git', 'node', 'py', 'go') {
    if (-not (Get-Command $c -ErrorAction SilentlyContinue)) { Write-Host "warning: $c is not on PATH yet (restart Windows after this script)" -ForegroundColor Yellow }
}

# ---- runner folder -------------------------------------------------------------------------------
Step "runner folder $RunnerDir"
New-Item -ItemType Directory -Force -Path $RunnerDir -ErrorAction Stop | Out-Null
New-Item -ItemType Directory -Force -Path (Join-Path $RunnerDir 'work') | Out-Null
# Only SYSTEM and Administrators: the .runner file written at registration is the runner's credential.
& icacls.exe $RunnerDir /inheritance:r /grant:r '*S-1-5-18:(OI)(CI)F' '*S-1-5-32-544:(OI)(CI)F' | Out-Null
if ($LASTEXITCODE -ne 0) { Die "could not set permissions on $RunnerDir" }
Write-Host 'locked to SYSTEM and Administrators'

# ---- gitea-runner binary ------------------------------------------------------------------------
Step "gitea-runner $Version"
$exe = Join-Path $RunnerDir 'gitea-runner.exe'
$have = ''
if (Test-Path -LiteralPath $exe) { $have = (& $exe --version 2>$null | Out-String) }
if ($have -and $have.Contains($Version)) {
    Write-Host 'already installed'
} else {
    $f = "gitea-runner-$Version-windows-amd64.exe"
    $u = "$($BaseUrl.TrimEnd('/'))/$Version/$f"
    $tmp = Join-Path $env:TEMP ("gitea-runner-" + [guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Path $tmp | Out-Null
    try {
        try { Invoke-WebRequest -ErrorAction Stop -UseBasicParsing -Uri $u -OutFile (Join-Path $tmp $f) } catch { Die "download failed: $u (is -Version right?)" }
        try { Invoke-WebRequest -ErrorAction Stop -UseBasicParsing -Uri "$u.sha256" -OutFile (Join-Path $tmp "$f.sha256") } catch { Die "checksum download failed: $u.sha256" }
        $want = ((Get-Content -LiteralPath (Join-Path $tmp "$f.sha256") -Raw).Trim() -split '\s+')[0].ToLower()
        $got = (Get-FileHash -Algorithm SHA256 -LiteralPath (Join-Path $tmp $f)).Hash.ToLower()
        if ($want -notmatch '^[0-9a-f]{64}$' -or $want -ne $got) { Die 'checksum does not match: not installing' }
        # Stop a running runner first, or the exe is locked.
        Stop-ScheduledTask -TaskName 'Gitea runner' -ErrorAction SilentlyContinue
        Get-Process -Name 'gitea-runner' -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue
        Copy-Item -LiteralPath (Join-Path $tmp $f) -Destination $exe -Force
        Write-Host "installed $exe"
    } finally { Remove-Item -LiteralPath $tmp -Recurse -Force -ErrorAction SilentlyContinue }
}

# ---- config ----------------------------------------------------------------------------------------
Step 'config'
$conf = Join-Path $RunnerDir 'config.yaml'
if (-not (Test-Path -LiteralPath $conf)) {
    $text = (& $exe generate-config 2>$null | Out-String)
    if (-not $text.Trim()) {
        Push-Location $RunnerDir
        try { & $exe config init -c $conf 2>$null | Out-Null } finally { Pop-Location }
        if (Test-Path -LiteralPath $conf) { $text = Get-Content -LiteralPath $conf -Raw }
    }
    if (-not $text -or -not $text.Trim()) { Die "could not create the runner config (this gitea-runner has neither 'generate-config' nor 'config init')" }
    # Host jobs keep their folders under the runner folder, not SYSTEM's profile.
    $work = (Join-Path $RunnerDir 'work') -replace '\\', '/'
    if ($text -match '(?m)^(\s*)workdir_parent:.*$') {
        $text = [regex]::Replace($text, '(?m)^(\s*)workdir_parent:.*$', ('${1}workdir_parent: ' + $work))
    } else {
        Write-Host "note: no host.workdir_parent in the generated config; jobs will use the runner's default folder" -ForegroundColor Yellow
    }
    [IO.File]::WriteAllText($conf, $text, (New-Object Text.UTF8Encoding($false)))
}
Write-Host "config: $conf"

# ---- registration ----------------------------------------------------------------------------------
Step 'registration'
if (Test-Path -LiteralPath (Join-Path $RunnerDir '.runner')) {
    Write-Host "already registered ($RunnerDir\.runner exists); delete that file and the runner in Gitea to register again"
} else {
    if (-not $Instance) { Die '-Instance is needed to register (for example https://gitea.example.local)' }
    if ($Instance -notmatch '^https?://') { Die '-Instance must start with http:// or https://' }
    $token = ''
    if ($TokenFile) {
        if (-not (Test-Path -LiteralPath $TokenFile)) { Die "cannot read $TokenFile" }
        $token = (Get-Content -LiteralPath $TokenFile -Raw) -replace '\s', ''
    } elseif ($env:GITEA_RUNNER_REGISTRATION_TOKEN) {
        $token = $env:GITEA_RUNNER_REGISTRATION_TOKEN.Trim()
    } else { Die 'give the registration token with -TokenFile FILE or $env:GITEA_RUNNER_REGISTRATION_TOKEN' }
    if (-not $token) { Die 'the token is empty' }
    $tf = Join-Path $RunnerDir ('reg-' + [guid]::NewGuid().ToString('N') + '.txt')
    try {
        [IO.File]::WriteAllText($tf, $token, (New-Object Text.ASCIIEncoding))
        # Run from the runner folder: the .runner file is written to the working directory.
        Push-Location $RunnerDir
        try { & $exe register --no-interactive -c $conf --instance $Instance --token-file $tf --name $Name --labels $Labels }
        finally { Pop-Location }
        if ($LASTEXITCODE -ne 0) { Die 'registration failed (check the address is reachable from this machine and the token is current)' }
    } finally { Remove-Item -LiteralPath $tf -Force -ErrorAction SilentlyContinue }
    if (-not (Test-Path -LiteralPath (Join-Path $RunnerDir '.runner'))) { Die "registration said OK but $RunnerDir\.runner is missing" }
}

# ---- scheduled task ----------------------------------------------------------------------------------
Step 'scheduled task "Gitea runner" (SYSTEM, at boot)'
$action = New-ScheduledTaskAction -Execute $exe -Argument ('daemon --config "' + $conf + '"') -WorkingDirectory $RunnerDir
$trigger = New-ScheduledTaskTrigger -AtStartup
$principal = New-ScheduledTaskPrincipal -UserId 'SYSTEM' -LogonType ServiceAccount -RunLevel Highest
$settings = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -StartWhenAvailable `
    -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) -ExecutionTimeLimit ([TimeSpan]::Zero) -MultipleInstances IgnoreNew
Register-ScheduledTask -ErrorAction Stop -TaskName 'Gitea runner' -Action $action -Trigger $trigger -Principal $principal -Settings $settings -Force | Out-Null
Start-ScheduledTask -TaskName 'Gitea runner'
Start-Sleep -Seconds 3
if (-not (Get-Process -Name 'gitea-runner' -ErrorAction SilentlyContinue)) { Die ('the runner did not start; run it by hand to see why: & "' + $exe + '" daemon --config "' + $conf + '"') }

Write-Host ''
Write-Host "Done. The runner '$Name' should show as Idle in Gitea (repo Settings, Actions, Runners)." -ForegroundColor Green
if ($addedTools) {
    Write-Host 'Restart Windows once now: the runner started before the new tools were on its PATH.' -ForegroundColor Yellow
}
Write-Host 'Next:'
Write-Host '  1. Make sure this machine is an Outpost node (Add node > Windows in the web UI, in an admin PowerShell).'
Write-Host '  2. The Windows workflow uses the same mirror secrets as the Lab workflow: OUTPOST_LAB_URL, OUTPOST_LAB_TOKEN,'
Write-Host '     OUTPOST_LAB_FINGERPRINT. Nothing more to add.'
Write-Host '  3. If this is a VM, take a snapshot now, then run Actions > Lab (Windows) > Run workflow.'
Write-Host "Keep this runner's labels as ${Labels}: never give it ubuntu-24.04 or windows-latest."
