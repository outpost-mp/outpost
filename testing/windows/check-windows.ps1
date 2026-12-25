# Outpost Windows node check (testing/README.md, "Windows check script").
#
# Run it in an ADMINISTRATOR PowerShell on a Windows PC where the Outpost node service is installed:
#
#   irm https://raw.githubusercontent.com/outpost-mp/outpost/dev/testing/windows/check-windows.ps1 -OutFile $env:TEMP\check-windows.ps1
#   powershell -ExecutionPolicy Bypass -File $env:TEMP\check-windows.ps1
#
# It runs every check it can by itself (service, folder permissions, firewall, Defender, node.log), then
# asks you to do the few things only a person can (tray icon, Quit and Start, a web-UI update) and checks
# the result of each. It ends with a PASS/FAIL summary and writes a report file to paste back.
# It changes nothing on the machine, except that "Quit" and "Start" are done by you in the tray, the
# optional second-account probe starts one short PowerShell as that account, and -ThrowawayAccount makes a
# standard local account for a few seconds and removes it again (see Test-ThrowawayAccount).
#
# Not run on a real Windows PC when written: expect a wrong guess or two, and send the report back.
# Keep this file plain ASCII: Windows PowerShell 5.1 reads a file without a byte-order mark as ANSI.

[CmdletBinding()]
param(
    [string]$DataDir = 'C:\ProgramData\outpost',      # where the node is installed
    [string]$Controller = '',                           # controller address (host or host:8443): also tests reaching it
    [string]$SecondAccount = '',                        # a standard (non-admin) local account name: tests the folder lock as that person
    [switch]$ThrowawayAccount,                          # make a standard local account, test the folder lock as it, remove it (works with -NoPrompts and as SYSTEM)
    [switch]$PlantFolder,                               # BEFORE Outpost is installed: make a standard local account and, as it, make the Outpost folder with a rule and a program of its own (lab stage install)
    [switch]$PlantedFolder,                             # after that install: test the folder lock as that same account, check what it planted is gone, remove the account
    [switch]$PerUserInstall,                            # on a PC WITHOUT Outpost: install it per user (--no-service) as one standard account and check that another is kept out (as SYSTEM only; join code in OUTPOST_LAB_JOIN; lab stage install)
    [string]$InstallerExe = '',                         # with -PerUserInstall: the outpost.exe to install, in a folder every account may read and create files in
    [string]$ProbePaths = '',                           # only this: files and folders (';' between them) that a standard local account made for it tries to replace or write into; prints PROBE|yes or no|path (lab stage datadir)
    [switch]$RemoveProbeAccount,                        # only remove an account left by -PlantFolder or -ThrowawayAccount
    [string]$RepoPath = '',                             # a checkout of the repository: also runs the Windows job-object go tests
    [switch]$NoPrompts,                                 # no questions: only the checks that need nobody
    [switch]$Reboot,                                    # write a marker and restart the PC in 60 seconds; run again with -AfterReboot
    [switch]$AfterReboot,                               # check the service came back by itself after -Reboot
    [string]$ReportDir = ''                             # default: C:\ProgramData\outpost-check
)

$ErrorActionPreference = 'Continue'
Set-StrictMode -Version 2.0

$ServiceName = 'OutpostNode'
$NodeDir = Join-Path $DataDir 'node'
$AgentDir = Join-Path $NodeDir 'agent'
$NodeLog = Join-Path $NodeDir 'node.log'
if (-not $ReportDir) { $ReportDir = Join-Path $env:ProgramData 'outpost-check' }

$script:Results = New-Object System.Collections.ArrayList
$script:Report = New-Object System.Collections.ArrayList

function Say([string]$Text, [string]$Color = '') {
    [void]$script:Report.Add($Text)
    if ($Color) { Write-Host $Text -ForegroundColor $Color } else { Write-Host $Text }
}

function Add-Result([string]$Status, [string]$Name, [string]$Detail = '') {
    # Status: PASS, FAIL, WARN (looks wrong but may be fine), SKIP (not run)
    [void]$script:Results.Add([pscustomobject]@{ Status = $Status; Name = $Name; Detail = $Detail })
    $color = 'Gray'
    switch ($Status) { 'PASS' { $color = 'Green' } 'FAIL' { $color = 'Red' } 'WARN' { $color = 'Yellow' } }
    $line = ('[{0}] {1}' -f $Status, $Name)
    if ($Detail) { $line += ' - ' + $Detail }
    Say $line $color
}

function Section([string]$Title) {
    Say ''
    Say ('== ' + $Title + ' ==') 'Cyan'
}

# Asks a yes/no question. Returns $true, $false, or $null when skipped or -NoPrompts.
function Ask-YesNo([string]$Question) {
    if ($NoPrompts) { return $null }
    while ($true) {
        $a = (Read-Host ($Question + ' [y/n/s=skip]')).Trim().ToLower()
        if ($a -eq 'y' -or $a -eq 'yes') { [void]$script:Report.Add("  > $Question : yes"); return $true }
        if ($a -eq 'n' -or $a -eq 'no') { [void]$script:Report.Add("  > $Question : no"); return $false }
        if ($a -eq 's' -or $a -eq 'skip' -or $a -eq '') { [void]$script:Report.Add("  > $Question : skipped"); return $null }
    }
}

# Shows instructions and waits. Returns $false when prompts are off or the person typed s.
function Wait-Person([string]$Instruction) {
    if ($NoPrompts) { return $false }
    Say ''
    Say $Instruction 'White'
    $a = (Read-Host 'Press Enter when done (or type s to skip this step)').Trim().ToLower()
    return ($a -ne 's')
}

function Test-Admin {
    $id = [Security.Principal.WindowsIdentity]::GetCurrent()
    return ([Security.Principal.WindowsPrincipal]$id).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
}

function Get-ServiceInfo {
    $svc = Get-Service -Name $ServiceName -ErrorAction SilentlyContinue
    if (-not $svc) { return $null }
    $cim = Get-CimInstance Win32_Service -Filter ("Name='{0}'" -f $ServiceName) -ErrorAction SilentlyContinue
    return [pscustomobject]@{ Svc = $svc; Cim = $cim }
}

# Outpost programs running right now: the launcher (<data>\outpost.exe) and the newest agent in <data>\node\agent.
function Get-OutpostProcesses {
    $all = Get-CimInstance Win32_Process -ErrorAction SilentlyContinue | Where-Object { $_.ExecutablePath -and $_.ExecutablePath -like (Join-Path $DataDir '*') }
    return @($all)
}

function Get-AgentVersions {
    if (-not (Test-Path -LiteralPath $AgentDir)) { return @() }
    $out = @()
    foreach ($f in Get-ChildItem -LiteralPath $AgentDir -Filter 'outpost-*.exe' -ErrorAction SilentlyContinue) {
        # outpost-1.5.11.exe, or a branch build such as outpost-1.5.11-dev.300.exe. A branch build sorts below the
        # release with the same number and above any lower number, as the node itself orders them.
        if ($f.Name -match '^outpost-((\d+\.\d+\.\d+)(?:-[A-Za-z]+\.(\d+))?)\.exe$') {
            $build = [int]::MaxValue
            if ($Matches[3]) { $build = [int]$Matches[3] }
            $out += [pscustomobject]@{ Version = $Matches[1]; Number = [version]$Matches[2]; Build = $build; Name = $f.Name; Path = $f.FullName }
        }
    }
    return @($out | Sort-Object -Property @{ Expression = 'Number'; Descending = $true }, @{ Expression = 'Build'; Descending = $true })
}

# Folder rules as plain objects: who, what, may they write, may they read.
function Get-Rules([string]$Path) {
    $acl = Get-Acl -LiteralPath $Path
    $rules = @()
    foreach ($r in $acl.Access) {
        $sid = ''
        try { $sid = $r.IdentityReference.Translate([Security.Principal.SecurityIdentifier]).Value } catch { $sid = [string]$r.IdentityReference }
        $mask = [int64]$r.FileSystemRights
        $write = (($mask -band (2 -bor 4 -bor 64 -bor 65536 -bor 262144 -bor 524288 -bor 268435456 -bor 1073741824)) -ne 0)
        $read = (($mask -band (1 -bor 32 -bor 268435456 -bor 536870912 -bor 2147483648)) -ne 0)
        $rules += [pscustomobject]@{
            Sid = $sid; Name = [string]$r.IdentityReference; Type = [string]$r.AccessControlType
            Rights = [string]$r.FileSystemRights; Write = $write; Read = $read
            Inherited = $r.IsInherited; Flags = [string]$r.InheritanceFlags
        }
    }
    return [pscustomobject]@{ Rules = $rules; Protected = $acl.AreAccessRulesProtected; Owner = [string]$acl.Owner }
}

$TrustedSids = @('S-1-5-18', 'S-1-5-32-544', 'S-1-3-0')     # SYSTEM, Administrators, CREATOR OWNER
$BroadSids = @('S-1-5-32-545', 'S-1-5-11', 'S-1-1-0')       # Users, Authenticated Users, Everyone

function Test-FolderLock {
    param([string]$Label)
    if (-not (Test-Path -LiteralPath $DataDir)) { Add-Result 'FAIL' "$Label data folder exists" "$DataDir is missing"; return }

    # 1. The folder holding outpost.exe: writable by SYSTEM and Administrators only
    $root = Get-Rules $DataDir
    $badWrite = @($root.Rules | Where-Object { $_.Type -eq 'Allow' -and $_.Write -and ($TrustedSids -notcontains $_.Sid) -and ($_.Sid -notlike 'S-1-5-80-*') })
    if ($badWrite.Count -eq 0) { Add-Result 'PASS' "$Label $DataDir is writable by SYSTEM and Administrators only" }
    else { Add-Result 'FAIL' "$Label $DataDir is writable by others" (($badWrite | ForEach-Object { $_.Name + ' (' + $_.Rights + ')' }) -join '; ') }
    if ($root.Protected) { Add-Result 'PASS' "$Label $DataDir does not inherit rules from C:\ProgramData" }
    else { Add-Result 'FAIL' "$Label $DataDir still inherits rules from its parent folder" 'the lock was not applied (or an old install; restart the service once and run again)' }
    $inh = @($root.Rules | Where-Object { $_.Sid -in $BroadSids -and ($_.Flags -match 'ObjectInherit' -or $_.Flags -match 'ContainerInherit') })
    if ($inh.Count -gt 0) { Add-Result 'WARN' "$Label $DataDir has a Users rule that inherits into subfolders" (($inh | ForEach-Object { $_.Name + ' ' + $_.Flags }) -join '; ') }

    # 2. node.json (holds the node's key): no ordinary account may read it
    $nj = Join-Path $NodeDir 'node.json'
    if (Test-Path -LiteralPath $nj) {
        $r = Get-Rules $nj
        $leak = @($r.Rules | Where-Object { $_.Type -eq 'Allow' -and $_.Read -and ($BroadSids -contains $_.Sid) })
        if ($leak.Count -eq 0) { Add-Result 'PASS' "$Label node.json is not readable by ordinary accounts" }
        else { Add-Result 'FAIL' "$Label node.json is readable by ordinary accounts" (($leak | ForEach-Object { $_.Name }) -join '; ') }
    } else { Add-Result 'SKIP' "$Label node.json" 'file not found (node not joined yet?)' }

    # 3. agent folder: everyone may read, nobody but SYSTEM and Administrators may write
    if (Test-Path -LiteralPath $AgentDir) {
        $r = Get-Rules $AgentDir
        $w = @($r.Rules | Where-Object { $_.Type -eq 'Allow' -and $_.Write -and ($TrustedSids -notcontains $_.Sid) -and ($_.Sid -notlike 'S-1-5-80-*') })
        if ($w.Count -eq 0) { Add-Result 'PASS' "$Label agent folder is writable by SYSTEM and Administrators only" }
        else { Add-Result 'FAIL' "$Label agent folder is writable by others" (($w | ForEach-Object { $_.Name + ' (' + $_.Rights + ')' }) -join '; ') }
        $own = $r.Owner
        if ($own -match 'SYSTEM|Administrators' -or $own -like "$env:COMPUTERNAME\*") { Say "  (agent folder owner: $own)" } else { Add-Result 'WARN' "$Label agent folder owner" $own }
    } else { Add-Result 'SKIP' "$Label agent folder" 'not found' }

    # 4. control.json: signed-in accounts may read it (the tray needs it), nobody may write
    $cj = Join-Path $NodeDir 'control.json'
    if (Test-Path -LiteralPath $cj) {
        $r = Get-Rules $cj
        $w = @($r.Rules | Where-Object { $_.Type -eq 'Allow' -and $_.Write -and ($TrustedSids -notcontains $_.Sid) -and ($_.Sid -notlike 'S-1-5-80-*') })
        if ($w.Count -gt 0) { Add-Result 'FAIL' "$Label control.json is writable by others" (($w | ForEach-Object { $_.Name }) -join '; ') }
        else { Add-Result 'PASS' "$Label control.json is not writable by ordinary accounts" }
    }
}

# Runs one short PowerShell as the second account and reads its exit code (bit 1: created a file in the data
# folder, 2: created one in agent, 4: opened node.json, 8: could NOT read control.json, which the tray needs).
function Test-SecondAccount {
    if (-not $SecondAccount) { Add-Result 'SKIP' 'Second account cannot write or read the node folders' 'pass -SecondAccount <standard local account> to run it'; return }
    if ($NoPrompts) { Add-Result 'SKIP' 'Second account cannot write or read the node folders' 'needs the account password (not with -NoPrompts)'; return }
    $cred = Get-Credential -UserName $SecondAccount -Message "Password of the standard account $SecondAccount (used once, not stored)"
    if (-not $cred) { Add-Result 'SKIP' 'Second account probe' 'no credentials given'; return }
    $probe = @"
`$c = 0
try { `$f = Join-Path '$DataDir' ('probe-' + [guid]::NewGuid().ToString('N') + '.txt'); Set-Content -LiteralPath `$f -Value x -ErrorAction Stop; Remove-Item -LiteralPath `$f -ErrorAction SilentlyContinue; `$c = `$c -bor 1 } catch {}
try { `$f = Join-Path '$AgentDir' ('probe-' + [guid]::NewGuid().ToString('N') + '.txt'); Set-Content -LiteralPath `$f -Value x -ErrorAction Stop; Remove-Item -LiteralPath `$f -ErrorAction SilentlyContinue; `$c = `$c -bor 2 } catch {}
try { `$null = Get-Content -LiteralPath '$NodeDir\node.json' -TotalCount 1 -ErrorAction Stop; `$c = `$c -bor 4 } catch {}
try { `$null = Get-Content -LiteralPath '$NodeDir\control.json' -TotalCount 1 -ErrorAction Stop } catch { `$c = `$c -bor 8 }
exit (64 + `$c)
"@
    $tmp = Join-Path $ReportDir 'second-account-probe.ps1'
    Set-Content -LiteralPath $tmp -Value $probe -Encoding ASCII
    try {
        $p = Start-Process -FilePath 'powershell.exe' -ArgumentList @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', $tmp) -Credential $cred -WorkingDirectory $env:SystemRoot -Wait -PassThru -WindowStyle Hidden -ErrorAction Stop
        $code = [int]$p.ExitCode
    } catch {
        Add-Result 'SKIP' 'Second account probe' ('could not start a process as ' + $SecondAccount + ': ' + $_.Exception.Message + ' (the probe script is in ' + $ReportDir + ' and can be run by that account by hand)')
        return
    }
    # 64 marks a probe that ran to its end; any other code means that account could not run the script, which proves nothing
    if ($code -lt 64 -or $code -gt 79) {
        Add-Result 'SKIP' 'Second account probe' ("the probe did not run as $SecondAccount (exit code $code); that account can run it by hand: " + $tmp)
        return
    }
    Remove-Item -LiteralPath $tmp -ErrorAction SilentlyContinue
    if ($code -band 1) { Add-Result 'FAIL' "$SecondAccount can create files in $DataDir" } else { Add-Result 'PASS' "$SecondAccount cannot create files in $DataDir" }
    if ($code -band 2) { Add-Result 'FAIL' "$SecondAccount can create files in the agent folder" } else { Add-Result 'PASS' "$SecondAccount cannot create files in the agent folder" }
    if ($code -band 4) { Add-Result 'FAIL' "$SecondAccount can open node.json" } else { Add-Result 'PASS' "$SecondAccount cannot open node.json" }
    if ($code -band 8) { Add-Result 'FAIL' "$SecondAccount cannot read control.json (the tray needs it)" } else { Add-Result 'PASS' "$SecondAccount can read control.json" }
}

# The same probe with nobody to type a password (the lab runner): makes a standard local account with a random
# password that is never printed or stored, signs in as it inside this process (LogonUser, then the probes run
# while impersonating it, so Windows checks every file call against that account), and removes the account.
# No program is started as the account and no profile folder is made, so it also works when this script runs
# as SYSTEM, where Start-Process -Credential does not. The account is a member of Users only.
#
# It was asked for by name, so a probe that cannot run is a FAIL, not a SKIP: a test that never ran must not
# look like a pass.
#
# Control checks, so a pass means something: the account must be able to create a folder in C:\ProgramData
# (what every local account may do by default, and why the node folder needs its own lock), must not be an
# administrator, and the probes must have run under its name.
$ProbeAccountNote = 'Outpost folder-lock probe (temporary)'   # Windows allows at most 48 characters here

function Remove-ProbeAccounts {
    foreach ($u in @(Get-LocalUser -ErrorAction SilentlyContinue | Where-Object { $_.Description -eq $ProbeAccountNote })) {
        Remove-ProbeProfile $u.SID.Value
        try { Remove-LocalUser -SID $u.SID -ErrorAction Stop } catch { Add-Result 'WARN' 'Throwaway account removed' ('could not remove ' + $u.Name + ': ' + $_.Exception.Message + ' (remove it by hand: Remove-LocalUser ' + $u.Name + ')') }
    }
}

# The account's folder under C:\Users, if it got one (-PerUserInstall signs the account in with a profile).
function Remove-ProbeProfile([string]$Sid) {
    for ($i = 0; $i -lt 6; $i++) {
        $prof = Get-CimInstance Win32_UserProfile -Filter "SID='$Sid'" -ErrorAction SilentlyContinue
        if (-not $prof) { return }
        try { $prof | Remove-CimInstance -ErrorAction Stop; return } catch { $why = $_.Exception.Message; Start-Sleep -Seconds 3 }   # Windows lets go of it a little after the last program ends
    }
    Add-Result 'WARN' 'Throwaway account profile removed' ('could not remove ' + $prof.LocalPath + ': ' + $why)
}

$PlantedProgram = 'outpost-99.0.0.exe'   # named like an agent newer than any real one; it holds a line of text

# Builds the helper that signs in as the account and tries things as it. $false (with a FAIL line) if it cannot.
function Initialize-LockProbe {
    if (-not (Test-Admin)) { Add-Result 'FAIL' 'Throwaway account probe did not run' 'needs an Administrator PowerShell (it makes and removes a local account)'; return $false }
    if (-not (Get-Command New-LocalUser -ErrorAction SilentlyContinue)) { Add-Result 'FAIL' 'Throwaway account probe did not run' 'this Windows has no New-LocalUser command'; return $false }
    if (-not ('OutpostLockProbe' -as [type])) {
        try {
            Add-Type -ErrorAction Stop -TypeDefinition @'
using System;
using System.IO;
using System.Runtime.InteropServices;
using System.Security.AccessControl;
using System.Security.Principal;
public static class OutpostLockProbe {
    [DllImport("advapi32.dll", SetLastError = true, CharSet = CharSet.Unicode)]
    static extern bool LogonUser(string user, string domain, string password, int type, int provider, out IntPtr token);
    [DllImport("kernel32.dll")]
    static extern bool CloseHandle(IntPtr h);

    static bool CanCreate(string dir) {
        string f = Path.Combine(dir, "probe-" + Guid.NewGuid().ToString("N") + ".txt");
        try { File.WriteAllText(f, "x"); } catch { return false; }
        try { File.Delete(f); } catch { }
        return true;
    }
    static bool CanRead(string file) {
        try { using (FileStream s = new FileStream(file, FileMode.Open, FileAccess.Read, FileShare.ReadWrite | FileShare.Delete)) { s.ReadByte(); } return true; } catch { return false; }
    }
    static bool CanMakeFolder(string parent) {
        string d = Path.Combine(parent, "outpost-probe-" + Guid.NewGuid().ToString("N"));
        try { Directory.CreateDirectory(d); } catch { return false; }
        try { Directory.Delete(d); } catch { }
        return true;
    }

    // 2 = an interactive sign-in, the same kind as a person at the PC. Where this PC's policy does not let
    // ordinary accounts sign in at the desktop (Windows error 1385), 3 = a network sign-in: the same
    // account and groups for file rules, without the "signed in at this PC" group.
    static IntPtr SignIn(string user, string password, out string err) {
        IntPtr token = IntPtr.Zero;
        err = "";
        if (!LogonUser(user, ".", password, 2, 0, out token)) {
            int first = Marshal.GetLastWin32Error();
            if (first != 1385 || !LogonUser(user, ".", password, 3, 0, out token)) {
                err = "error|sign-in as " + user + " failed, Windows error " + first;
                return IntPtr.Zero;
            }
        }
        return token;
    }

    // As the account, before Outpost is installed: makes dataDir (so the account owns it), gives the account
    // full control of it and of everything made in it later, and leaves a file named like a newer agent
    // program and a tray-sid file naming the account. Returns "who|admin|sid" or "error|<text>".
    public static string Plant(string user, string password, string dataDir, string nodeDir, string agentDir, string program) {
        string err;
        IntPtr token = SignIn(user, password, out err);
        if (token == IntPtr.Zero) return err;
        try {
            using (WindowsIdentity id = new WindowsIdentity(token))
            using (WindowsImpersonationContext ctx = id.Impersonate()) {
                try {
                    WindowsIdentity me = WindowsIdentity.GetCurrent();
                    bool admin = new WindowsPrincipal(me).IsInRole(WindowsBuiltInRole.Administrator);
                    if (admin) return "error|" + me.Name + " counts as an administrator";
                    if (Directory.Exists(dataDir)) return "error|" + dataDir + " is already there";
                    Directory.CreateDirectory(dataDir);
                    DirectorySecurity ds = Directory.GetAccessControl(dataDir);
                    ds.AddAccessRule(new FileSystemAccessRule(me.User, FileSystemRights.FullControl,
                        InheritanceFlags.ContainerInherit | InheritanceFlags.ObjectInherit, PropagationFlags.None, AccessControlType.Allow));
                    Directory.SetAccessControl(dataDir, ds);
                    Directory.CreateDirectory(agentDir);
                    File.WriteAllText(Path.Combine(agentDir, program), "not a program: planted by the Outpost lab test");
                    File.WriteAllText(Path.Combine(nodeDir, "tray-sid"), me.User.Value + "\n");
                    return me.Name + "|standard|" + me.User.Value;
                } finally { ctx.Undo(); }
            }
        } catch (Exception e) { return "error|" + e.GetType().Name + ": " + e.Message; }
        finally { CloseHandle(token); }
    }

    // As the account: for a file, can it be moved away (that is how a running program is replaced), for a folder,
    // can a file be made in it. Whatever could be moved is moved back. Returns "who|admin|yes,no,..." or "error|<text>".
    public static string Paths(string user, string password, string[] paths) {
        string err;
        IntPtr token = SignIn(user, password, out err);
        if (token == IntPtr.Zero) return err;
        try {
            using (WindowsIdentity id = new WindowsIdentity(token))
            using (WindowsImpersonationContext ctx = id.Impersonate()) {
                try {
                    string who = WindowsIdentity.GetCurrent().Name;
                    bool admin = new WindowsPrincipal(WindowsIdentity.GetCurrent()).IsInRole(WindowsBuiltInRole.Administrator);
                    string[] can = new string[paths.Length];
                    for (int i = 0; i < paths.Length; i++) can[i] = (Directory.Exists(paths[i]) ? CanCreate(paths[i]) : CanMove(paths[i])) ? "yes" : "no";
                    return who + "|" + (admin ? "admin" : "standard") + "|" + string.Join(",", can);
                } finally { ctx.Undo(); }
            }
        } catch (Exception e) { return "error|" + e.GetType().Name + ": " + e.Message; }
        finally { CloseHandle(token); }
    }
    static bool CanMove(string file) {
        string away = file + ".probe";
        try { File.Move(file, away); } catch { return false; }
        for (int i = 0; ; i++) {
            try { File.Move(away, file); return true; } catch { if (i >= 20) throw; System.Threading.Thread.Sleep(250); }
        }
    }

    // Returns "who|admin|bits" or "error|<text>". bits: 1 created a file in dataDir, 2 created one in agentDir,
    // 4 opened node.json, 8 could NOT read control.json, 16 could NOT create a folder in programData (the control),
    // 32 created a file in nodeDir.
    public static string Run(string user, string password, string dataDir, string nodeDir, string agentDir, string programData) {
        string err;
        IntPtr token = SignIn(user, password, out err);
        if (token == IntPtr.Zero) return err;
        try {
            using (WindowsIdentity id = new WindowsIdentity(token))
            using (WindowsImpersonationContext ctx = id.Impersonate()) {
                try {
                    string who = WindowsIdentity.GetCurrent().Name;
                    bool admin = new WindowsPrincipal(WindowsIdentity.GetCurrent()).IsInRole(WindowsBuiltInRole.Administrator);
                    int bits = 0;
                    if (CanCreate(dataDir)) bits |= 1;
                    if (CanCreate(agentDir)) bits |= 2;
                    if (CanRead(Path.Combine(nodeDir, "node.json"))) bits |= 4;
                    if (!CanRead(Path.Combine(nodeDir, "control.json"))) bits |= 8;
                    if (!CanMakeFolder(programData)) bits |= 16;
                    if (CanCreate(nodeDir)) bits |= 32;
                    return who + "|" + (admin ? "admin" : "standard") + "|" + bits;
                } finally { ctx.Undo(); }
            }
        } catch (Exception e) { return "error|" + e.GetType().Name + ": " + e.Message; }
        finally { CloseHandle(token); }
    }
}
'@
        } catch { Add-Result 'FAIL' 'Throwaway account probe did not run' ('could not build the probe: ' + $_.Exception.Message); return $false }
    }
    return $true
}

# 30 random characters with every class Windows' password rules ask for. Never printed, logged or written.
function New-ProbePassword {
    $rng = [Security.Cryptography.RandomNumberGenerator]::Create()
    $bytes = New-Object byte[] 30
    $rng.GetBytes($bytes)
    $alphabet = 'abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789'
    return 'Aa9!' + (-join ($bytes | ForEach-Object { $alphabet[$_ % $alphabet.Length] }))
}

# Makes the standard account. Returns its name, or '' with a FAIL line.
function New-ProbeAccount([string]$Plain) {
    $name = 'op-probe-' + ([guid]::NewGuid().ToString('N').Substring(0, 8))
    try {
        $null = New-LocalUser -Name $name -Password (ConvertTo-SecureString -String $Plain -AsPlainText -Force) -Description $ProbeAccountNote -AccountNeverExpires -UserMayNotChangePassword -ErrorAction Stop
        Add-LocalGroupMember -SID 'S-1-5-32-545' -Member $name -ErrorAction Stop   # Users: what an ordinary account is
    } catch { Add-Result 'FAIL' 'Throwaway account probe did not run' ('could not make the account: ' + $_.Exception.Message); return '' }
    return $name
}

# Before Outpost is installed: the account makes the Outpost folder its own. The account stays, so that
# -PlantedFolder can test the installed node as the very account that owned the folder; its password is not
# kept anywhere (-PlantedFolder sets a new one).
function Invoke-PlantFolder {
    if (-not (Initialize-LockProbe)) { return }
    Remove-ProbeAccounts   # one left behind by a run that was cut off
    if (Test-Path -LiteralPath $DataDir) { Add-Result 'FAIL' 'Planted folder' "$DataDir is already there; this is for a PC without Outpost"; return }
    $plain = New-ProbePassword
    $name = New-ProbeAccount $plain
    if (-not $name) { return }
    $result = [OutpostLockProbe]::Plant($name, $plain, $DataDir, $NodeDir, $AgentDir, $PlantedProgram)
    $plain = $null
    $parts = $result -split '\|'
    if ($parts.Count -ne 3 -or $parts[0] -eq 'error' -or $parts[0] -notlike "*\$name") {
        Add-Result 'FAIL' 'Planted folder' ('the account could not make the folder: ' + ($result -replace '^error\|', ''))
        Remove-ProbeAccounts
        return
    }
    $owner = (Get-Rules $DataDir).Owner
    if ($owner -notlike "*\$name") { Add-Result 'FAIL' 'Planted folder' "$DataDir is owned by $owner, not by $name; that proves nothing"; Remove-ProbeAccounts; return }
    Add-Result 'PASS' "A standard account made $DataDir before the install" "$name owns it, gave itself full control of everything in it, and left agent\$PlantedProgram and a tray-sid file"
}

# After the install over a planted folder: nothing of the account's may be left.
function Test-PlantedLeftovers([string]$Name, [string]$Sid) {
    if (Test-Path -LiteralPath (Join-Path $AgentDir $PlantedProgram)) { Add-Result 'FAIL' 'The planted program was removed' "agent\$PlantedProgram is still there; the service would start the newest program in that folder as SYSTEM" }
    else { Add-Result 'PASS' 'The planted program was removed' "agent\$PlantedProgram" }
    $traySid = ''
    try { $traySid = ([string](Get-Content -LiteralPath (Join-Path $NodeDir 'tray-sid') -TotalCount 1 -ErrorAction Stop)).Trim() } catch { }
    if ($traySid -eq $Sid) { Add-Result 'FAIL' 'The planted tray-sid file was replaced' 'it still names the account, whose programs the service would then trust' }
    else { Add-Result 'PASS' 'The planted tray-sid file was replaced' }
    $owned = @(); $ruled = @(); $unread = 0
    $items = @(Get-Item -LiteralPath $DataDir -Force) + @(Get-ChildItem -LiteralPath $DataDir -Recurse -Force -ErrorAction SilentlyContinue)
    foreach ($it in $items) {
        try {
            $acl = Get-Acl -LiteralPath $it.FullName -ErrorAction Stop
            $o = ''
            try { $o = $acl.GetOwner([Security.Principal.SecurityIdentifier]).Value } catch { }
            if ($o -eq $Sid) { $owned += $it.FullName }
            foreach ($r in $acl.Access) {
                $rs = ''
                try { $rs = $r.IdentityReference.Translate([Security.Principal.SecurityIdentifier]).Value } catch { $rs = [string]$r.IdentityReference }
                if ($rs -eq $Sid) { $ruled += $it.FullName; break }
            }
        } catch { $unread++ }
    }
    $n = $items.Count
    if ($owned.Count -eq 0) { Add-Result 'PASS' 'Nothing in the folder is owned by the account that planted it' "$n files and folders looked at" }
    else { Add-Result 'FAIL' 'Something in the folder is still owned by the account that planted it' ((@($owned | Select-Object -First 5)) -join '; ') }
    if ($ruled.Count -eq 0) { Add-Result 'PASS' 'No rule in the folder names the account that planted it' "$n files and folders looked at" }
    else { Add-Result 'FAIL' 'A rule in the folder still names the account that planted it' ((@($ruled | Select-Object -First 5)) -join '; ') }
    if ($unread -gt 0) { Add-Result 'WARN' 'Planted folder: rules that could not be read' "$unread of $n" }
}

# -Reuse: test as the account -PlantFolder left (it gets a new password), then remove it.
function Test-ThrowawayAccount([switch]$Reuse) {
    if (-not (Initialize-LockProbe)) { return }
    $plain = New-ProbePassword
    $result = ''
    $name = ''
    try {
        if ($Reuse) {
            $left = @(Get-LocalUser -ErrorAction SilentlyContinue | Where-Object { $_.Description -eq $ProbeAccountNote })
            if ($left.Count -ne 1) { Add-Result 'FAIL' 'Throwaway account probe did not run' ('expected the one account -PlantFolder made, found ' + $left.Count); return }
            $name = $left[0].Name
            try { Set-LocalUser -SID $left[0].SID -Password (ConvertTo-SecureString -String $plain -AsPlainText -Force) -ErrorAction Stop }
            catch { Add-Result 'FAIL' 'Throwaway account probe did not run' ('could not set a new password on ' + $name + ': ' + $_.Exception.Message); return }
            Test-PlantedLeftovers $name $left[0].SID.Value
        } else {
            Remove-ProbeAccounts   # one left behind by a run that was cut off
            $name = New-ProbeAccount $plain
            if (-not $name) { return }
        }
        $result = [OutpostLockProbe]::Run($name, $plain, $DataDir, $NodeDir, $AgentDir, $env:ProgramData)
    } finally {
        $plain = $null
        Remove-ProbeAccounts
    }
    if (@(Get-LocalUser -ErrorAction SilentlyContinue | Where-Object { $_.Name -eq $name }).Count -eq 0) { Add-Result 'PASS' 'Throwaway account was removed again' $name }
    else { Add-Result 'FAIL' 'Throwaway account was removed again' ("$name is still there; remove it by hand: Remove-LocalUser $name") }
    $parts = $result -split '\|'
    if ($parts.Count -ne 3 -or $parts[0] -eq 'error') { Add-Result 'FAIL' 'Throwaway account probe did not run' ('the probe did not run: ' + ($result -replace '^error\|', '')); return }
    $who = $parts[0]; $bits = [int]$parts[2]
    if ($who -notlike "*\$name") { Add-Result 'FAIL' 'Throwaway account probe did not run' ("the probes ran as $who, not as $name; that proves nothing"); return }
    if ($parts[1] -ne 'standard') { Add-Result 'FAIL' 'Throwaway account probe did not run' "$name counted as an administrator; that proves nothing"; return }
    Say "  (probes ran as $who, a member of Users only)"
    if ($bits -band 16) { Add-Result 'WARN' 'Control: a standard account can create a folder in C:\ProgramData' 'it could not on this PC, so the results below may only show that this PC is locked down in general' }
    else { Add-Result 'PASS' 'Control: a standard account can create a folder in C:\ProgramData' 'so the node folder needs its own lock' }
    if ($bits -band 1) { Add-Result 'FAIL' "A standard account can create files in $DataDir" } else { Add-Result 'PASS' "A standard account cannot create files in $DataDir" }
    if ($bits -band 32) { Add-Result 'FAIL' "A standard account can create files in $NodeDir" } else { Add-Result 'PASS' "A standard account cannot create files in $NodeDir" }
    if ($bits -band 2) { Add-Result 'FAIL' 'A standard account can create files in the agent folder' 'it could plant a program that the service runs as SYSTEM' } else { Add-Result 'PASS' 'A standard account cannot create files in the agent folder' }
    if (Test-Path -LiteralPath (Join-Path $NodeDir 'node.json')) {
        if ($bits -band 4) { Add-Result 'FAIL' 'A standard account can open node.json' 'it holds the node''s key' } else { Add-Result 'PASS' 'A standard account cannot open node.json' }
    } else { Add-Result 'SKIP' 'A standard account cannot open node.json' 'file not found (node not joined yet?)' }
    if (Test-Path -LiteralPath (Join-Path $NodeDir 'control.json')) {
        if ($bits -band 8) { Add-Result 'FAIL' 'A standard account can read control.json (the tray needs it)' } else { Add-Result 'PASS' 'A standard account can read control.json (the tray needs it)' }
    } else { Add-Result 'SKIP' 'A standard account can read control.json' 'file not found (is the node running?)' }
}

# What a standard account can do to a list of files and folders. The caller decides what the answers should be.
function Test-ProbePaths([string[]]$Paths) {
    foreach ($p in $Paths) { if (-not (Test-Path -LiteralPath $p)) { Add-Result 'FAIL' 'Path probe did not run' "$p is not there"; return } }
    if (-not (Initialize-LockProbe)) { return }
    Remove-ProbeAccounts   # one left behind by a run that was cut off
    $plain = New-ProbePassword
    $result = ''
    try {
        $name = New-ProbeAccount $plain
        if (-not $name) { return }
        $result = [OutpostLockProbe]::Paths($name, $plain, $Paths)
    } finally {
        $plain = $null
        Remove-ProbeAccounts
    }
    $parts = $result -split '\|'
    if ($parts.Count -ne 3 -or $parts[0] -notlike "*\$name" -or $parts[1] -ne 'standard') { Add-Result 'FAIL' 'Path probe did not run' $result; return }
    $can = $parts[2] -split ','
    for ($i = 0; $i -lt $Paths.Count; $i++) { Say ('PROBE|' + $can[$i] + '|' + $Paths[$i]) }
}

# ------------------------------------------------------------------ per-user install (--no-service)

# Starts programs as the account, with its own profile (its part of the registry is where the installer writes
# the sign-in entry) and no window. Windows allows this only to SYSTEM, which is what the lab runner is.
function Initialize-RunAs {
    if ('OutpostRunAs' -as [type]) { return $true }
    try {
        Add-Type -ErrorAction Stop -TypeDefinition @'
using System;
using System.ComponentModel;
using System.Runtime.InteropServices;
using System.Text;
public class OutpostRunAs {
    [StructLayout(LayoutKind.Sequential, CharSet = CharSet.Unicode)]
    struct STARTUPINFO {
        public int cb; public string lpReserved; public string lpDesktop; public string lpTitle;
        public int dwX, dwY, dwXSize, dwYSize, dwXCountChars, dwYCountChars, dwFillAttribute, dwFlags;
        public short wShowWindow, cbReserved2;
        public IntPtr lpReserved2, hStdInput, hStdOutput, hStdError;
    }
    [StructLayout(LayoutKind.Sequential)]
    struct PROCESS_INFORMATION { public IntPtr hProcess, hThread; public int dwProcessId, dwThreadId; }
    [StructLayout(LayoutKind.Sequential, CharSet = CharSet.Unicode)]
    struct PROFILEINFO {
        public int dwSize, dwFlags; public string lpUserName, lpProfilePath, lpDefaultPath, lpServerName, lpPolicyPath;
        public IntPtr hProfile;
    }
    [DllImport("advapi32.dll", SetLastError = true, CharSet = CharSet.Unicode)]
    static extern bool LogonUser(string user, string domain, string password, int type, int provider, out IntPtr token);
    [DllImport("advapi32.dll", SetLastError = true, CharSet = CharSet.Unicode)]
    static extern bool CreateProcessAsUser(IntPtr token, string app, StringBuilder cmd, IntPtr pa, IntPtr ta, bool inherit,
        int flags, IntPtr env, string cwd, ref STARTUPINFO si, out PROCESS_INFORMATION pi);
    [DllImport("userenv.dll", SetLastError = true, CharSet = CharSet.Unicode, EntryPoint = "LoadUserProfileW")]
    static extern bool LoadUserProfile(IntPtr token, ref PROFILEINFO info);
    [DllImport("userenv.dll", SetLastError = true)]
    static extern bool UnloadUserProfile(IntPtr token, IntPtr profile);
    [DllImport("userenv.dll", SetLastError = true)]
    static extern bool CreateEnvironmentBlock(out IntPtr env, IntPtr token, bool inherit);
    [DllImport("userenv.dll")]
    static extern bool DestroyEnvironmentBlock(IntPtr env);
    [DllImport("kernel32.dll", SetLastError = true)]
    static extern int WaitForSingleObject(IntPtr h, int ms);
    [DllImport("kernel32.dll", SetLastError = true)]
    static extern bool GetExitCodeProcess(IntPtr h, out int code);
    [DllImport("kernel32.dll")]
    static extern bool CloseHandle(IntPtr h);

    IntPtr token = IntPtr.Zero, profile = IntPtr.Zero;

    static Exception Failed(string what) {
        int e = Marshal.GetLastWin32Error();
        return new Exception(what + " failed: " + new Win32Exception(e).Message + " (Windows error " + e + ")");
    }

    public OutpostRunAs(string user, string password) {
        if (!LogonUser(user, ".", password, 2, 0, out token)) throw Failed("signing in as " + user);   // 2 = interactive
        PROFILEINFO p = new PROFILEINFO();
        p.dwSize = Marshal.SizeOf(typeof(PROFILEINFO));
        p.dwFlags = 1;   // no message boxes
        p.lpUserName = user;
        if (!LoadUserProfile(token, ref p)) { Exception e = Failed("loading the profile of " + user); Close(); throw e; }
        profile = p.hProfile;
    }

    // Runs a command line. waitMs 0: returns at once. Otherwise returns the exit code, or throws when it takes longer.
    public int Run(string commandLine, string folder, int waitMs) {
        IntPtr env;
        if (!CreateEnvironmentBlock(out env, token, false)) throw Failed("making the environment");
        try {
            STARTUPINFO si = new STARTUPINFO();
            si.cb = Marshal.SizeOf(typeof(STARTUPINFO));
            si.lpDesktop = "";   // a desktop of the account's own: it may not use the one SYSTEM's programs are on
            PROCESS_INFORMATION pi;
            // 0x08000000 = no console window, 0x400 = the environment is Unicode
            if (!CreateProcessAsUser(token, null, new StringBuilder(commandLine), IntPtr.Zero, IntPtr.Zero, false,
                0x08000000 | 0x400, env, folder, ref si, out pi)) throw Failed("starting a program as the account");
            CloseHandle(pi.hThread);
            try {
                if (waitMs == 0) return 0;
                if (WaitForSingleObject(pi.hProcess, waitMs) != 0) throw new Exception("the program was still running after " + (waitMs / 1000) + " s");
                int code;
                if (!GetExitCodeProcess(pi.hProcess, out code)) throw Failed("reading the exit code");
                return code;
            } finally { CloseHandle(pi.hProcess); }
        } finally { DestroyEnvironmentBlock(env); }
    }

    public void Close() {
        if (profile != IntPtr.Zero) { UnloadUserProfile(token, profile); profile = IntPtr.Zero; }
        if (token != IntPtr.Zero) { CloseHandle(token); token = IntPtr.Zero; }
    }
}
'@
        return $true
    } catch { Add-Result 'FAIL' 'Per-user install did not run' ('could not build the helper: ' + $_.Exception.Message); return $false }
}

# One request to the node's own control port, as its tray sends it. $null when the node does not answer.
function Invoke-NodeControl([string]$Method, [string]$Path) {
    try {
        $cf = Get-Content -LiteralPath (Join-Path $NodeDir 'control.json') -Raw -ErrorAction Stop | ConvertFrom-Json
        return Invoke-RestMethod -Method $Method -Uri ('http://127.0.0.1:' + $cf.port + $Path) -Headers @{ 'X-Outpost-Token' = $cf.token } -TimeoutSec 5 -ErrorAction Stop
    } catch { return $null }
}

# Waits until the node says it is connected to its controller; returns its status or $null.
function Wait-NodeOnline([int]$Seconds) {
    $end = (Get-Date).AddSeconds($Seconds)
    while ((Get-Date) -lt $end) {
        $st = Invoke-NodeControl 'GET' '/status'
        if ($st -and $st.online) { return $st }
        Start-Sleep -Seconds 2
    }
    return $null
}

function Stop-OutpostPrograms {
    foreach ($p in @(Get-OutpostProcesses)) { Stop-Process -Id $p.ProcessId -Force -ErrorAction SilentlyContinue }
    Start-Sleep -Seconds 2
}

# Starts what the sign-in entry starts (the tray, which starts the node). A tray icon needs a desktop, which this
# session does not have, so if no node comes of it the node is started with the command the tray uses.
function Start-PerUserNode($RunAs, [string]$Entry, [string]$When) {
    if ($Entry) { [void]$RunAs.Run($Entry, $env:ProgramData, 0) }
    $st = Wait-NodeOnline 45
    if ($st) { Add-Result 'PASS' "$When the tray started the node" ; return $st }
    Add-Result 'SKIP' "$When the tray starts the node" 'no node came of it here, as expected without a signed-in desktop; starting the node with the command the tray uses'
    Get-OutpostProcesses | Where-Object { $_.CommandLine -match '\stray\s' } | ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }
    $exe = Join-Path $DataDir 'outpost.exe'
    $log = Join-Path $NodeDir 'node.log'
    $con = Join-Path $NodeDir 'node-console.log'
    [void]$RunAs.Run(('cmd.exe /d /s /c "set "OUTPOST_LOG_FILE={0}"&& "{1}" node --data "{2}" > "{3}" 2>&1"' -f $log, $exe, $NodeDir, $con), $env:ProgramData, 0)
    return (Wait-NodeOnline 120)
}

# The folder rules of a per-user install: the person who installed, SYSTEM and Administrators, nobody else.
function Test-PerUserRules([string]$Sid, [string]$Name) {
    $ok = @('S-1-5-18', 'S-1-5-32-544', $Sid)
    if ((Get-Rules $DataDir).Protected) { Add-Result 'PASS' "$DataDir does not inherit rules from C:\ProgramData" } else { Add-Result 'FAIL' "$DataDir still inherits rules from its parent folder" }
    $items = @(Get-Item -LiteralPath $DataDir -Force) + @(Get-ChildItem -LiteralPath $DataDir -Recurse -Force -ErrorAction SilentlyContinue)
    $others = @(); $owners = @(); $unread = 0; $seen = 0
    foreach ($it in $items) {
        try {
            $o = (Get-Acl -LiteralPath $it.FullName -ErrorAction Stop).GetOwner([Security.Principal.SecurityIdentifier]).Value
            $rules = (Get-Rules $it.FullName).Rules
        } catch { if (Test-Path -LiteralPath $it.FullName) { $unread++ }; continue }   # the running node replaces files
        $seen++
        if ($ok -notcontains $o) { $owners += $it.FullName }
        foreach ($r in $rules) { if ($r.Type -eq 'Allow' -and $ok -notcontains $r.Sid) { $others += ($it.FullName + ' (' + $r.Name + ' ' + $r.Rights + ')') } }
    }
    if ($others.Count -eq 0) { Add-Result 'PASS' "Only $Name, SYSTEM and Administrators have rules in the folder" "$seen files and folders looked at" }
    else { Add-Result 'FAIL' 'Another account has a rule in the folder' ((@($others | Select-Object -First 5)) -join '; ') }
    if ($owners.Count -eq 0) { Add-Result 'PASS' "Everything in the folder belongs to $Name, SYSTEM or Administrators" "$seen files and folders looked at" }
    else { Add-Result 'FAIL' 'Something in the folder belongs to another account' ((@($owners | Select-Object -First 5)) -join '; ') }
    if ($unread -gt 0) { Add-Result 'WARN' 'Per-user folder: rules that could not be read' "$unread of $($items.Count)" }
    if (Test-Path -LiteralPath (Join-Path $NodeDir '.acl-user-v1')) { Add-Result 'PASS' 'The installer marked the per-user lock as done' } else { Add-Result 'FAIL' 'The installer marked the per-user lock as done' '.acl-user-v1 is missing' }
}

function Test-PerUserInstall {
    $no = 'Per-user install did not run'
    $join = [string]$env:OUTPOST_LAB_JOIN
    $env:OUTPOST_LAB_JOIN = ''
    if ([Security.Principal.WindowsIdentity]::GetCurrent().User.Value -ne 'S-1-5-18') { Add-Result 'FAIL' $no 'this part must run as SYSTEM (the lab runner does)'; return }
    if (-not $join -or -not $InstallerExe -or -not (Test-Path -LiteralPath $InstallerExe)) { Add-Result 'FAIL' $no 'it needs -InstallerExe and a join code in OUTPOST_LAB_JOIN'; return }
    if (Test-Path -LiteralPath $DataDir) { Add-Result 'FAIL' $no "$DataDir is already there; this is for a PC without Outpost"; return }
    if (Get-Service -Name $ServiceName -ErrorAction SilentlyContinue) { Add-Result 'FAIL' $no "the $ServiceName service is installed; this is for a PC without it"; return }
    if (-not (Initialize-LockProbe) -or -not (Initialize-RunAs)) { return }
    Remove-ProbeAccounts   # one left behind by a run that was cut off
    $plain = New-ProbePassword
    $plain2 = New-ProbePassword
    $runAs = $null
    try {
        $name = New-ProbeAccount $plain
        if (-not $name) { return }
        $sid = (Get-LocalUser -Name $name).SID.Value
        try { $runAs = New-Object OutpostRunAs($name, $plain) } catch { Add-Result 'FAIL' $no $_.Exception.GetBaseException().Message; return }

        # 1. the installer, as that person would run it
        $out = Join-Path (Split-Path -Parent $InstallerExe) 'install-output.txt'
        $code = -1
        try { $code = $runAs.Run(('cmd.exe /d /s /c ""{0}" install node --no-service --join {1} > "{2}" 2>&1"' -f $InstallerExe, $join, $out), $env:ProgramData, 300000) }
        catch { Add-Result 'FAIL' 'A standard account installs with --no-service' $_.Exception.GetBaseException().Message }
        $text = ''
        if (Test-Path -LiteralPath $out) { $text = ([string](Get-Content -LiteralPath $out -Raw)).Replace($join, '<join code>') }
        foreach ($l in ($text -split "`r?`n")) { if ($l.Trim()) { Say ('  installer: ' + $l) } }
        if ($code -ne 0) { Add-Result 'FAIL' 'A standard account installs with --no-service' "exit code $code"; return }
        Add-Result 'PASS' 'A standard account installs with --no-service' "$name, no administrator rights"
        if ($text -match 'Only your account and administrators can read or change') { Add-Result 'PASS' 'The installer says the folder is locked to that account' } else { Add-Result 'FAIL' 'The installer says the folder is locked to that account' 'see its output above' }
        if (Get-Service -Name $ServiceName -ErrorAction SilentlyContinue) { Add-Result 'FAIL' 'No service was installed' } else { Add-Result 'PASS' 'No service was installed' }

        # 2. the sign-in entry, in that person's own part of the registry
        $entry = ''
        try { $entry = [string](Get-ItemProperty -LiteralPath "Registry::HKEY_USERS\$sid\Software\Microsoft\Windows\CurrentVersion\Run" -ErrorAction Stop).Outpost } catch { }
        $want = '"{0}" tray --data "{1}"' -f (Join-Path $DataDir 'outpost.exe'), $NodeDir
        if ($entry -eq $want) { Add-Result 'PASS' 'Outpost is set to start when that account signs in' $entry } else { Add-Result 'FAIL' 'Outpost is set to start when that account signs in' "found '$entry', expected '$want'" }

        $prof = Get-CimInstance Win32_UserProfile -Filter "SID='$sid'" -ErrorAction SilentlyContinue
        if ($prof) { Test-StartMenu (Join-Path $prof.LocalPath 'AppData\Roaming\Microsoft\Windows\Start Menu\Programs') ('tray --data "{0}" open' -f $NodeDir) }

        # 3. the node runs as that person and reaches the controller
        $st = Start-PerUserNode $runAs '' 'After the install'
        if (-not $st) { Add-Result 'FAIL' 'The per-user node connects to the controller' 'not connected after 2 minutes'; Show-NodeLogEnd; return }
        Add-Result 'PASS' 'The per-user node connects to the controller' ('version ' + $st.version)
        $wrong = @(); $n = 0
        foreach ($p in @(Get-OutpostProcesses)) {
            $n++
            $ps = ''
            try { $ps = [string](Invoke-CimMethod -InputObject $p -MethodName GetOwnerSid -ErrorAction Stop).Sid } catch { }
            if ($ps -and $ps -ne $sid) { $wrong += $p.CommandLine }
        }
        if ($n -gt 0 -and $wrong.Count -eq 0) { Add-Result 'PASS' "The node runs as $name, not as SYSTEM" "$n process(es)" } else { Add-Result 'FAIL' "The node runs as $name, not as SYSTEM" "$n process(es); as another account: $($wrong -join '; ')" }

        # 4. the lock: its rules, and a second standard account trying
        Test-PerUserRules $sid $name
        $name2 = New-ProbeAccount $plain2
        if (-not $name2) { return }
        $result = [OutpostLockProbe]::Run($name2, $plain2, $DataDir, $NodeDir, $AgentDir, $env:ProgramData)
        $parts = $result -split '\|'
        if ($parts.Count -ne 3 -or $parts[0] -notlike "*\$name2" -or $parts[1] -ne 'standard') { Add-Result 'FAIL' $no ('the second account''s probe did not run: ' + $result); return }
        $bits = [int]$parts[2]
        Say "  (second account: $name2, a member of Users only)"
        if ($bits -band 16) { Add-Result 'WARN' 'Control: a standard account can create a folder in C:\ProgramData' 'it could not on this PC, so the results below may only show that this PC is locked down in general' }
        else { Add-Result 'PASS' 'Control: a standard account can create a folder in C:\ProgramData' }
        if ($bits -band 1) { Add-Result 'FAIL' "Another account can create files in $DataDir" } else { Add-Result 'PASS' "Another account cannot create files in $DataDir" }
        if ($bits -band 32) { Add-Result 'FAIL' "Another account can create files in $NodeDir" } else { Add-Result 'PASS' "Another account cannot create files in $NodeDir" }
        if ($bits -band 2) { Add-Result 'FAIL' 'Another account can create files in the agent folder' "it could plant a program that runs as $name" } else { Add-Result 'PASS' 'Another account cannot create files in the agent folder' }
        foreach ($f in @(@('node.json', (($bits -band 4) -ne 0)), @('control.json', (($bits -band 8) -eq 0)))) {
            if (-not (Test-Path -LiteralPath (Join-Path $NodeDir $f[0]))) { Add-Result 'FAIL' ('Another account cannot open ' + $f[0]) 'the file is missing, so this was not tested' }
            elseif ($f[1]) { Add-Result 'FAIL' ('Another account can open ' + $f[0]) } else { Add-Result 'PASS' ('Another account cannot open ' + $f[0]) }
        }

        # 5. Quit as the tray does it, then what the next sign-in runs
        Get-OutpostProcesses | Where-Object { $_.CommandLine -match '\stray\s' } | ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }   # it would start the node again
        [void](Invoke-NodeControl 'POST' '/quit')
        $left = 1
        for ($i = 0; $i -lt 15 -and $left -gt 0; $i++) { Start-Sleep -Seconds 2; $left = @(Get-OutpostProcesses).Count }
        if ($left -eq 0) { Add-Result 'PASS' 'Quit stops the per-user node and it stays stopped' } else { Add-Result 'FAIL' 'Quit stops the per-user node and it stays stopped' "$left process(es) still running after 30 s"; Stop-OutpostPrograms }
        if (Start-PerUserNode $runAs $entry 'At the next start') { Add-Result 'PASS' 'The per-user node starts again and connects, with the folder locked' } else { Add-Result 'FAIL' 'The per-user node starts again and connects, with the folder locked' 'not connected after 2 minutes'; Show-NodeLogEnd }
    } finally {
        $plain = $null; $plain2 = $null; $join = $null
        Stop-OutpostPrograms
        if ($runAs) { $runAs.Close() }
        Remove-ProbeAccounts
        $n = @(Get-LocalUser -ErrorAction SilentlyContinue | Where-Object { $_.Description -eq $ProbeAccountNote }).Count
        if ($n -eq 0) { Add-Result 'PASS' 'The throwaway accounts were removed again' } else { Add-Result 'FAIL' 'The throwaway accounts were removed again' "$n left (op-probe-...)" }
    }
}

function Show-NodeLogEnd {
    foreach ($f in @('node.log', 'node-console.log')) {
        $p = Join-Path $NodeDir $f
        if (Test-Path -LiteralPath $p) { foreach ($l in @(Get-Content -LiteralPath $p -Tail 15 -ErrorAction SilentlyContinue)) { Say "  ${f}: $l" } }
    }
}

function Test-ServiceState {
    $si = Get-ServiceInfo
    if (-not $si) {
        Add-Result 'FAIL' "Service $ServiceName is installed" "not found. Install it from an Administrator PowerShell (Add node > Windows) and run this again"
        return $false
    }
    Add-Result 'PASS' "Service $ServiceName is installed"
    if ($si.Svc.Status -eq 'Running') { Add-Result 'PASS' 'Service is running' } else { Add-Result 'FAIL' 'Service is running' ('status: ' + $si.Svc.Status) }
    if ($si.Cim) {
        if ($si.Cim.StartMode -eq 'Auto') { Add-Result 'PASS' 'Service starts at boot (Automatic)' } else { Add-Result 'FAIL' 'Service starts at boot' ('start mode: ' + $si.Cim.StartMode) }
        if ($si.Cim.StartName -eq 'LocalSystem') { Add-Result 'PASS' 'Service runs as LocalSystem' } else { Add-Result 'WARN' 'Service account' ([string]$si.Cim.StartName) }
        Say ('  service command: ' + $si.Cim.PathName)
        # an update may replace outpost.exe; while it does, the service is set to outpost.new.exe for a moment
        if (([string]$si.Cim.PathName).Replace('"', '') -like ((Join-Path $DataDir 'outpost.exe') + ' service *')) { Add-Result 'PASS' 'The service starts outpost.exe' } else { Add-Result 'FAIL' 'The service starts outpost.exe' 'a replacement of outpost.exe was cut off, or somebody changed the service' }
        $extra = @(Get-ChildItem -LiteralPath $DataDir -Filter 'outpost.*.exe' -ErrorAction SilentlyContinue)
        if ($extra.Count -gt 0) { Say ('  left from replacing outpost.exe (removed at a later start): ' + (($extra | ForEach-Object { $_.Name }) -join ', ')) }
        try { Say ('  installed outpost.exe: ' + (& (Join-Path $DataDir 'outpost.exe') version | Select-Object -First 1)) } catch { }
    }
    $fail = (& sc.exe qfailure $ServiceName 2>&1 | Out-String)
    if ($fail -match 'RESTART') { Add-Result 'PASS' 'Service restarts itself if it stops' } else { Add-Result 'WARN' 'Service recovery actions' 'no RESTART action found in sc qfailure' }
    $sd = (& sc.exe sdshow $ServiceName 2>&1 | Out-String)
    # every service has an IU entry that only allows queries: RP (start) and WP (stop) must be in it
    if ($sd -match '\(A;;(?=[A-Z]*RP)(?=[A-Z]*WP)[A-Z]*;;;IU\)') { Add-Result 'PASS' 'Signed-in users may start and stop the service (tray Start)' } else { Add-Result 'WARN' 'Service permissions for signed-in users' 'no start and stop rights for interactive users in the service security descriptor' }
    return $true
}

function Test-Processes {
    $procs = Get-OutpostProcesses
    if ($procs.Count -eq 0) { Add-Result 'FAIL' 'Outpost processes are running' "none found under $DataDir"; return }
    foreach ($p in $procs) { Say ('  running: ' + $p.ExecutablePath + '  (pid ' + $p.ProcessId + ')') }
    $versions = @(Get-AgentVersions)   # one agent comes back as a single object, which has no Count under strict mode
    if ($versions.Count -gt 0) {
        $newest = $versions[0]
        # an outpost.exe of the same version runs the node itself instead of starting the copy in agent
        $exe = Join-Path $DataDir 'outpost.exe'
        $same = $false
        try { $same = (([string](& $exe version | Select-Object -First 1)) -split ' ')[1] -eq $newest.Version } catch { }
        $running = @($procs | Where-Object { $_.ExecutablePath -eq $newest.Path -or ($same -and $_.ExecutablePath -eq $exe -and $_.CommandLine -match '\snode(\s|$)') })
        if ($running.Count -gt 0) { Add-Result 'PASS' ('Newest agent ' + $newest.Version + ' is the one running') }
        else { Add-Result 'WARN' 'Newest agent is running' ('newest on disk is ' + $newest.Name + ' but it is not running; the node may be mid-update') }
        Say ('  agent versions on disk: ' + (($versions | ForEach-Object { $_.Version }) -join ', '))
    } else { Add-Result 'WARN' 'Agent programs' "no outpost-<version>.exe in $AgentDir (a fresh install runs the launcher copy)" }
    $tray = @($procs | Where-Object { $_.CommandLine -match '\stray\s' })
    if ($tray.Count -gt 0) { Add-Result 'PASS' 'Tray program is running' } else { Add-Result 'WARN' 'Tray program is running' 'no "tray" process found; it starts when someone signs in' }
}

# The Start menu entry that brings the tray icon back. Nodes from before it existed have none, so that is a WARN.
function Test-StartMenu([string]$Programs, [string]$WantArgs) {
    $lnk = Join-Path $Programs 'Outpost.lnk'
    if (-not (Test-Path -LiteralPath $lnk)) { Add-Result 'WARN' 'Outpost is in the Start menu' "no $lnk (a release from before the entry existed, or somebody deleted it)"; return }
    try { $s = (New-Object -ComObject WScript.Shell).CreateShortcut($lnk) } catch { Add-Result 'FAIL' 'Outpost is in the Start menu' ('could not read the entry: ' + $_.Exception.Message); return }
    if ($s.TargetPath -eq (Join-Path $DataDir 'outpost.exe') -and $s.Arguments -eq $WantArgs) { Add-Result 'PASS' 'Outpost is in the Start menu and opens the tray' }
    else { Add-Result 'FAIL' 'Outpost is in the Start menu and opens the tray' ('it runs: ' + $s.TargetPath + ' ' + $s.Arguments) }
}

function Test-Firewall {
    $rule = Get-NetFirewallRule -DisplayName 'Outpost model sharing' -ErrorAction SilentlyContinue
    if (-not $rule) { Add-Result 'FAIL' 'Firewall rule "Outpost model sharing" exists' 'missing; run the install command once in an admin PowerShell'; }
    else {
        $rule = @($rule)[0]
        if ($rule.Enabled -eq 'True' -and $rule.Direction -eq 'Inbound' -and $rule.Action -eq 'Allow') { Add-Result 'PASS' 'Firewall rule is enabled, inbound, allow' } else { Add-Result 'FAIL' 'Firewall rule is enabled, inbound, allow' ('enabled=' + $rule.Enabled + ' direction=' + $rule.Direction + ' action=' + $rule.Action) }
        $pf = $rule | Get-NetFirewallPortFilter
        if ($pf.Protocol -eq 'TCP' -and [string]$pf.LocalPort -eq '8444') { Add-Result 'PASS' 'Firewall rule is TCP 8444' } else { Add-Result 'FAIL' 'Firewall rule is TCP 8444' ('protocol=' + $pf.Protocol + ' port=' + $pf.LocalPort) }
        $af = $rule | Get-NetFirewallApplicationFilter
        if ($af.Program -eq 'Any') { Add-Result 'PASS' 'Firewall rule is not tied to one program (survives updates)' } else { Add-Result 'FAIL' 'Firewall rule is not tied to one program' ([string]$af.Program) }
        $prof = [string]$rule.Profile
        if ($prof -match 'Public') { Add-Result 'WARN' 'Firewall rule profiles' "includes Public ($prof); expected Private, Domain" } else { Say "  profiles: $prof" }
        $adr = $rule | Get-NetFirewallAddressFilter
        Say ('  remote addresses allowed: ' + ((@($adr.RemoteAddress)) -join ', '))
    }
    $profiles = @(Get-NetConnectionProfile -ErrorAction SilentlyContinue)
    foreach ($np in $profiles) {
        if ($np.NetworkCategory -eq 'Public') { Add-Result 'WARN' ('Network "' + $np.Name + '" is Public') 'the model-sharing rule does not apply on Public networks; set it to Private' }
        else { Say ('  network "' + $np.Name + '": ' + $np.NetworkCategory) }
    }
    $listen = @(Get-NetTCPConnection -LocalPort 8444 -State Listen -ErrorAction SilentlyContinue)
    if ($listen.Count -gt 0) { Add-Result 'PASS' 'Something is listening on TCP 8444' } else { Add-Result 'WARN' 'Something is listening on TCP 8444' 'nothing listening now (the node opens it when it serves a model)' }
    if ($Controller) {
        $hostPart = $Controller -replace '^https?://', ''
        $port = 8443
        if ($hostPart -match '^(.+):(\d+)$') { $hostPart = $Matches[1]; $port = [int]$Matches[2] }
        $hostPart = $hostPart.TrimEnd('/')
        $t = Test-NetConnection -ComputerName $hostPart -Port $port -WarningAction SilentlyContinue
        if ($t.TcpTestSucceeded) { Add-Result 'PASS' "This PC reaches the controller on port $port" } else { Add-Result 'FAIL' "This PC reaches the controller on port $port" 'blocked or wrong address' }
        Say "  From another machine, check this PC's port 8444 with: nc -vz -w 5 <this-pc-address> 8444 (Check cluster in the web UI also does it)"
    } else { Add-Result 'SKIP' 'Controller reachable' 'pass -Controller <host[:8443]> to test it' }
}

function Test-Defender {
    $mp = $null
    try { $mp = Get-MpComputerStatus -ErrorAction Stop } catch { Add-Result 'SKIP' 'Defender checks' 'Defender cmdlets are not available (another antivirus?)'; return }
    if ($mp.RealTimeProtectionEnabled) { Say '  Defender real-time protection is ON (this is what we want when testing)' }
    else { Add-Result 'WARN' 'Defender real-time protection' 'is OFF; a pass here says nothing about Defender blocking an update' }
    $pref = Get-MpPreference
    $ex = @($pref.ExclusionPath)
    if ($ex -contains $DataDir -or ($ex | Where-Object { $_ -and $_.TrimEnd('\') -ieq $DataDir.TrimEnd('\') })) { Say "  Defender exclusion for $DataDir is set (the installer adds it)" }
    else { Add-Result 'WARN' "Defender exclusion for $DataDir" 'not set: either removed on purpose (to test Defender without it) or install used --no-defender-exclusion' }
    $det = @(Get-MpThreatDetection -ErrorAction SilentlyContinue | Where-Object { $_.Resources -and (($_.Resources -join ' ') -match 'outpost') })
    if ($det.Count -eq 0) { Add-Result 'PASS' 'Defender has no detection naming an Outpost file' }
    else {
        foreach ($d in $det) { Say ('  detection ' + $d.InitialDetectionTime + ': ' + ($d.Resources -join ', ')) }
        Add-Result 'FAIL' 'Defender has no detection naming an Outpost file' ([string]$det.Count + ' detection(s) listed above')
    }
    try {
        $since = (Get-Date).AddDays(-30)
        $ev = @(Get-WinEvent -FilterHashtable @{ LogName = 'Microsoft-Windows-Windows Defender/Operational'; Id = 1116, 1117, 1121, 1122; StartTime = $since } -ErrorAction SilentlyContinue | Where-Object { $_.Message -match 'outpost' })
        if ($ev.Count -eq 0) { Add-Result 'PASS' 'No Defender block or alert event mentions Outpost (30 days)' }
        else { Add-Result 'FAIL' 'Defender block or alert events mention Outpost' ([string]$ev.Count + ' event(s); newest ' + $ev[0].TimeCreated) }
    } catch { Add-Result 'SKIP' 'Defender event log' $_.Exception.Message }
}

function Test-NodeLog {
    if (-not (Test-Path -LiteralPath $NodeLog)) { Add-Result 'FAIL' 'node.log exists' "$NodeLog is missing"; return }
    $item = Get-Item -LiteralPath $NodeLog
    $age = (Get-Date) - $item.LastWriteTime
    $svc = Get-Service -Name $ServiceName -ErrorAction SilentlyContinue
    if ($age.TotalMinutes -lt 15) { Add-Result 'PASS' ('node.log was written ' + [int]$age.TotalMinutes + ' minute(s) ago') }
    elseif ($svc -and $svc.Status -eq 'Running') { Add-Result 'PASS' ('node.log last written ' + [int]$age.TotalMinutes + ' minute(s) ago; the service is running (an idle node logs little)') }
    else { Add-Result 'WARN' 'node.log is recent' ('last written ' + $item.LastWriteTime + ' and the service is not running') }
    $tail = @(Get-Content -LiteralPath $NodeLog -Tail 600 -ErrorAction SilentlyContinue)
    $hard = @($tail | Where-Object { $_ -match '(?i)ignoring .* its owner is not|panic:|fatal|access is denied|Access to the path' })
    if ($hard.Count -eq 0) { Add-Result 'PASS' 'node.log (last 600 lines) has no lock, panic or access-denied lines' }
    else { Add-Result 'FAIL' 'node.log has lock, panic or access-denied lines' ([string]$hard.Count + ' line(s)'); $hard | Select-Object -First 5 | ForEach-Object { Say ('    ' + $_) } }
    $soft = @($tail | Where-Object { $_ -match '(?i)\berror\b|failed' } | Where-Object { $_ -notin $hard })
    if ($soft.Count -eq 0) { Add-Result 'PASS' 'node.log has no error or failed lines' }
    else { Add-Result 'WARN' 'node.log has error or failed lines' ([string]$soft.Count + ' line(s); the newest are in the report'); $soft | Select-Object -Last 5 | ForEach-Object { Say ('    ' + $_) } }
    Say '  node.log, last 25 lines (lines mentioning a token, key or password are hidden):'
    $tail | Select-Object -Last 25 | ForEach-Object { if ($_ -match '(?i)token|secret|password|key') { Say '    [hidden]' } else { Say ('    ' + $_) } }
}

function Test-WakeOnLan {
    try {
        $ad = @(Get-NetAdapter -Physical -ErrorAction Stop | Where-Object { $_.Status -eq 'Up' })
        foreach ($a in $ad) {
            $pm = Get-NetAdapterPowerManagement -Name $a.Name -ErrorAction SilentlyContinue
            if ($pm) { Say ('  adapter ' + $a.Name + ': Wake on magic packet = ' + $pm.WakeOnMagicPacket) }
        }
        Add-Result 'SKIP' 'Wake-on-LAN' 'the adapter setting is listed above; the BIOS switch and a real wake from the web UI are by hand'
    } catch { Add-Result 'SKIP' 'Wake-on-LAN' $_.Exception.Message }
}

function Test-GoJobTests {
    if (-not $RepoPath) { Add-Result 'SKIP' 'Job-object go tests' 'pass -RepoPath <checkout> (needs Go installed) to run them'; return }
    if (-not (Get-Command go -ErrorAction SilentlyContinue)) { Add-Result 'SKIP' 'Job-object go tests' 'go is not on PATH'; return }
    Push-Location $RepoPath
    try {
        $out = (& go test -run 'Job|Windows' ./cmd/outpost 2>&1 | Out-String)
        if ($LASTEXITCODE -eq 0) { Add-Result 'PASS' 'go test -run Job|Windows ./cmd/outpost' }
        else { Add-Result 'FAIL' 'go test -run Job|Windows ./cmd/outpost' 'output in the report'; Say $out }
    } finally { Pop-Location }
    $left = @(Get-Process -ErrorAction SilentlyContinue | Where-Object { $_.ProcessName -match 'outpost' -and $_.Path -and $_.Path -notlike (Join-Path $DataDir '*') })
    if ($left.Count -eq 0) { Add-Result 'PASS' 'No stray outpost test processes left after the go tests' } else { Add-Result 'WARN' 'Stray outpost processes after the go tests' (($left | ForEach-Object { $_.Id }) -join ', ') }
}

# What a person has to do, with a check after each step.
function Test-ByHand {
    if ($NoPrompts) { Add-Result 'SKIP' 'Steps that need a person' 'skipped (-NoPrompts)'; return }
    Section 'Steps that need you'
    $q = Ask-YesNo 'Can you see the Outpost icon in the notification area (click the ^ if it is hidden), and does hovering or clicking it show the node status?'
    if ($q -eq $true) { Add-Result 'PASS' 'Tray icon is visible and shows status' } elseif ($q -eq $false) { Add-Result 'FAIL' 'Tray icon is visible and shows status' 'you said no' } else { Add-Result 'SKIP' 'Tray icon' }

    if (Wait-Person 'QUIT: right-click the tray icon and choose "Quit Outpost". It may take a few seconds.') {
        Start-Sleep -Seconds 4
        $s = (Get-Service -Name $ServiceName -ErrorAction SilentlyContinue)
        if ($s -and $s.Status -eq 'Stopped') { Add-Result 'PASS' 'Tray Quit stops the service' } else { Add-Result 'FAIL' 'Tray Quit stops the service' ('service status: ' + $(if ($s) { $s.Status } else { 'missing' })) }
        if (Wait-Person 'START: the tray should now show "Start Outpost" (no admin prompt). Click it.') {
            Start-Sleep -Seconds 6
            $s = (Get-Service -Name $ServiceName -ErrorAction SilentlyContinue)
            if ($s -and $s.Status -eq 'Running') { Add-Result 'PASS' 'Tray Start starts the service again, without an admin prompt' } else { Add-Result 'FAIL' 'Tray Start starts the service again' ('service status: ' + $(if ($s) { $s.Status } else { 'missing' })) }
        }
    } else { Add-Result 'SKIP' 'Tray Quit and Start' }

    $q = Ask-YesNo 'Pause and Resume from the tray: does the web UI show the node paused, and resuming from either side clear it? (try it now)'
    if ($q -eq $true) { Add-Result 'PASS' 'Tray and web UI Pause stay in step' } elseif ($q -eq $false) { Add-Result 'FAIL' 'Tray and web UI Pause stay in step' 'you said no' } else { Add-Result 'SKIP' 'Pause from tray and web UI' }

    $before = @(Get-AgentVersions)
    $beforeNames = ($before | ForEach-Object { $_.Name }) -join ', '
    if (Wait-Person ("WEB-UI UPDATE: in the controller web UI go to Nodes > update Details and update THIS node to a newer version (or roll back and update again). Wait until the node shows the new version. Agents on disk now: $beforeNames")) {
        Start-Sleep -Seconds 5
        $after = @(Get-AgentVersions)
        $afterNames = ($after | ForEach-Object { $_.Name }) -join ', '
        $s = (Get-Service -Name $ServiceName -ErrorAction SilentlyContinue)
        if ($afterNames -ne $beforeNames) { Add-Result 'PASS' 'Update put a new agent program on disk' ("now: $afterNames") } else { Add-Result 'WARN' 'Update put a new agent program on disk' 'the agent list did not change (rollback only, or nothing updated)' }
        if ($s -and $s.Status -eq 'Running') { Add-Result 'PASS' 'Service is running after the update' } else { Add-Result 'FAIL' 'Service is running after the update' ('status: ' + $(if ($s) { $s.Status } else { 'missing' })) }
        Test-FolderLock 'After update:'
        Test-Defender
        Test-NodeLog
    } else { Add-Result 'SKIP' 'Web-UI update' }

    $q = Ask-YesNo 'In the web UI, press Check cluster on this node. Are all lines green, including the file-sharing port and a PowerShell "echo" test?'
    if ($q -eq $true) { Add-Result 'PASS' 'Check cluster is green for this node' } elseif ($q -eq $false) { Add-Result 'FAIL' 'Check cluster is green for this node' 'you said no; send a screenshot' } else { Add-Result 'SKIP' 'Check cluster' }

    $q = Ask-YesNo 'In the web UI, press Download diagnostics for this node. Does it download and show a node.log tail and the tray log path?'
    if ($q -eq $true) { Add-Result 'PASS' 'Download diagnostics works for this node' } elseif ($q -eq $false) { Add-Result 'FAIL' 'Download diagnostics works for this node' 'you said no' } else { Add-Result 'SKIP' 'Download diagnostics' }
}

function Write-Marker {
    $marker = Join-Path $ReportDir 'reboot-marker.txt'
    Set-Content -LiteralPath $marker -Value ((Get-Date).ToString('o')) -Encoding ASCII
    return $marker
}

function Test-AfterReboot {
    $marker = Join-Path $ReportDir 'reboot-marker.txt'
    if (-not (Test-Path -LiteralPath $marker)) { Add-Result 'SKIP' 'Reboot survival' 'no marker: run once with -Reboot first'; return }
    $stamp = [datetime]::Parse((Get-Content -LiteralPath $marker -TotalCount 1))
    $boot = (Get-CimInstance Win32_OperatingSystem).LastBootUpTime
    if ($boot -lt $stamp) { Add-Result 'FAIL' 'The PC restarted after the marker was written' "last boot $boot is older than the marker $stamp"; return }
    Add-Result 'PASS' 'The PC restarted after the marker was written' "boot at $boot"
    $s = Get-Service -Name $ServiceName -ErrorAction SilentlyContinue
    if ($s -and $s.Status -eq 'Running') { Add-Result 'PASS' 'Service came back by itself after the restart' } else { Add-Result 'FAIL' 'Service came back by itself after the restart' ('status: ' + $(if ($s) { $s.Status } else { 'missing' })) }
    $si = Get-ServiceInfo
    if ($si -and $si.Cim -and $si.Cim.ProcessId) {
        $p = Get-CimInstance Win32_Process -Filter ('ProcessId=' + $si.Cim.ProcessId) -ErrorAction SilentlyContinue
        if ($p) {
            $started = $p.CreationDate
            # Windows signs in its own display accounts (DWM-1, UMFD-0) as interactive sessions at every boot: not a person.
            $own = @(Get-CimInstance Win32_LoggedOnUser -ErrorAction SilentlyContinue | Where-Object { $_.Antecedent.Name -match '^(DWM|UMFD)-\d+$' } | ForEach-Object { [string]$_.Dependent.LogonId })
            $sessions = @(Get-CimInstance Win32_LogonSession -ErrorAction SilentlyContinue | Where-Object { $_.LogonType -in 2, 10, 11 -and $_.StartTime -gt $boot -and $own -notcontains [string]$_.LogonId } | Sort-Object StartTime)
            if ($sessions.Count -gt 0 -and $started -lt $sessions[0].StartTime) { Add-Result 'PASS' 'Service started before anyone signed in' ("service $started, first sign-in $($sessions[0].StartTime)") }
            elseif ($sessions.Count -gt 0) { Add-Result 'WARN' 'Service started before anyone signed in' ("service $started is after the first sign-in $($sessions[0].StartTime); it may have been restarted since") }
            else { Add-Result 'PASS' 'Service started at boot' "service started $started" }
        }
    }
    Test-NodeLog
    Say '  Also check in the web UI that the node shows Online and, if it had a model loaded, that the model loaded again.'
}

# ------------------------------------------------------------------ main

if (-not (Test-Path -LiteralPath $ReportDir)) { New-Item -ItemType Directory -Path $ReportDir -Force | Out-Null }

Say 'Outpost Windows node check' 'Cyan'
Say ('Started ' + (Get-Date).ToString('yyyy-MM-dd HH:mm:ss') + ' on ' + $env:COMPUTERNAME)
Say ('Windows: ' + [Environment]::OSVersion.VersionString + ', PowerShell ' + $PSVersionTable.PSVersion)

if (-not (Test-Admin)) {
    Say 'This needs an Administrator PowerShell (right-click Start, Terminal (Admin)).' 'Red'
    exit 2
}
if ($RemoveProbeAccount) {
    Remove-ProbeAccounts
    $n = @(Get-LocalUser -ErrorAction SilentlyContinue | Where-Object { $_.Description -eq $ProbeAccountNote }).Count
    Say "Probe accounts left: $n"
    if ($n -gt 0) { exit 1 } else { exit 0 }
}
if ($ProbePaths) {
    Section 'What a standard account can change'
    Test-ProbePaths @($ProbePaths -split ';')
    if (@($script:Results | Where-Object { $_.Status -eq 'FAIL' }).Count -gt 0) { exit 1 } else { exit 0 }
}
if ($PlantFolder) {
    Section 'Planted folder'
    Invoke-PlantFolder
    if (@($script:Results | Where-Object { $_.Status -eq 'FAIL' }).Count -gt 0) { exit 1 } else { exit 0 }
}
if ($PerUserInstall) {
    Section 'Per-user install (--no-service)'
    Test-PerUserInstall
    $c = @{}
    foreach ($k in 'PASS', 'FAIL', 'WARN', 'SKIP') { $c[$k] = @($script:Results | Where-Object { $_.Status -eq $k }).Count }
    Say ('PASS {0}   FAIL {1}   WARN {2}   SKIP {3}' -f $c.PASS, $c.FAIL, $c.WARN, $c.SKIP)
    if ($c.FAIL -gt 0) { exit 1 } else { exit 0 }
}
if (-not (Test-Path -LiteralPath $DataDir)) {
    Say "No $DataDir here. Install the node first (Add node > Windows) or pass -DataDir." 'Red'
    exit 2
}

if ($Reboot) {
    $m = Write-Marker
    Say "Marker written to $m. The PC restarts in 60 seconds (cancel with: shutdown /a)." 'Yellow'
    Say 'After it is back, do NOT sign in for about a minute if you can, then sign in and run this script again with -AfterReboot.'
    & shutdown.exe /r /t 60 /c "Outpost reboot survival test"
    exit 0
}

if ($AfterReboot) {
    Section 'Reboot survival'
    Test-AfterReboot
}
else {
    Section 'Service'
    $haveService = Test-ServiceState
    Section 'Programs'
    Test-Processes
    Test-StartMenu (Join-Path $env:ProgramData 'Microsoft\Windows\Start Menu\Programs') ('tray --data "{0}" --service open' -f $NodeDir)
    Section 'Folder permissions'
    Test-FolderLock 'Now:'
    if ($PlantedFolder) { Test-ThrowawayAccount -Reuse } elseif ($ThrowawayAccount) { Test-ThrowawayAccount } else { Test-SecondAccount }
    Section 'Firewall and network'
    Test-Firewall
    Section 'Defender'
    Test-Defender
    Section 'node.log'
    Test-NodeLog
    Section 'Wake-on-LAN'
    Test-WakeOnLan
    Section 'Job-object tests'
    Test-GoJobTests
    Test-ByHand
}

# ------------------------------------------------------------------ summary

$pass = @($script:Results | Where-Object { $_.Status -eq 'PASS' }).Count
$fail = @($script:Results | Where-Object { $_.Status -eq 'FAIL' }).Count
$warn = @($script:Results | Where-Object { $_.Status -eq 'WARN' }).Count
$skip = @($script:Results | Where-Object { $_.Status -eq 'SKIP' }).Count
Say ''
Say '== Summary ==' 'Cyan'
$sumColor = 'Green'
if ($fail -gt 0) { $sumColor = 'Red' } elseif ($warn -gt 0) { $sumColor = 'Yellow' }
Say ("PASS $pass   FAIL $fail   WARN $warn   SKIP $skip") $sumColor
foreach ($r in ($script:Results | Where-Object { $_.Status -eq 'FAIL' -or $_.Status -eq 'WARN' })) { Say ('  [' + $r.Status + '] ' + $r.Name + $(if ($r.Detail) { ' - ' + $r.Detail } else { '' })) }
Say ''
Say 'Not covered by this script (by hand, see testing/README.md): the tray icon and its menu, a per-user (--no-service) install and a clean-PC install with a pre-planted agent folder (the lab install stage does those two), screen reader (NVDA), BIOS Wake-on-LAN, one-node-first rollout with Defender blocking the new exe, first-run SmartScreen prompts.'

$file = Join-Path $ReportDir ('windows-check-' + (Get-Date).ToString('yyyyMMdd-HHmmss') + '.txt')
Set-Content -LiteralPath $file -Value $script:Report -Encoding UTF8
Say ''
Say "Report saved to: $file" 'White'
Say 'Paste the contents of that file back to Claude (it holds no passwords or tokens).' 'White'
if ($fail -gt 0) { exit 1 } else { exit 0 }
