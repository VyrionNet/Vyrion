<#
  Vyrion node installer for Windows (PowerShell 5.1+, no admin needed).

  Double-click install.bat, or run:
    powershell -ExecutionPolicy Bypass -File install.ps1
  Unattended:
    powershell -ExecutionPolicy Bypass -File install.ps1 -Role miner -Principal xxxxx-... -ExternalUrl http://1.2.3.4:9737 -Quiet

  What it does
    1. Copies vyriond.exe, vyriond-bg.exe, vyrion-cli.exe (and vyrion-gpuminer.exe) to %LOCALAPPDATA%\Vyrion\bin
    2. Creates %APPDATA%\Vyrion\vyrion.conf (asks for role, principal, peers)
    3. Locks the data folder to your user account (it holds your node key)
    4. Adds the bin folder to your PATH and creates helper commands
    5. Starts the node in the background at every login, and starts it now
#>
[CmdletBinding()]
param(
  [ValidateSet('miner', 'validator', 'full', '')] [string] $Role = '',
  [string]   $Principal = '',
  [string]   $ExternalUrl = '',
  [string[]] $AddNode = @(),
  [string]   $ModelUrl = 'http://127.0.0.1:8080',
  [string]   $ModelId = 'llama-3.1-8b-instruct-q8_0',
  [switch]   $NoAutostart,
  [switch]   $NoFirewall,
  [switch]   $Quiet
)

$ErrorActionPreference = 'Stop'
$here     = Split-Path -Parent $MyInvocation.MyCommand.Path
$binDir   = Join-Path $env:LOCALAPPDATA 'Vyrion\bin'
$dataDir  = Join-Path $env:APPDATA 'Vyrion'
$conf     = Join-Path $dataDir 'vyrion.conf'
$taskName = 'Vyrion Node'

function Say([string]$msg, [string]$color = 'Cyan') { Write-Host $msg -ForegroundColor $color }
function Ask([string]$q, [string]$def) {
  if ($Quiet) { return $def }
  $a = Read-Host "$q [$def]"
  if ([string]::IsNullOrWhiteSpace($a)) { return $def } else { return $a.Trim() }
}
# Windows PowerShell 5.1 turns a native program's stderr into a terminating
# error when ErrorActionPreference is Stop, so run vyrion-cli through this.
function Invoke-Cli([string[]]$cliArgs) {
  $old = $ErrorActionPreference; $ErrorActionPreference = 'Continue'
  try {
    $out = & (Join-Path $binDir 'vyrion-cli.exe') -datadir $dataDir @cliArgs 2>$null
    return @{ ok = ($LASTEXITCODE -eq 0); out = $out }
  } catch { return @{ ok = $false; out = $null } }
  finally { $ErrorActionPreference = $old }
}
function Find-Bin([string]$name) {
  foreach ($d in @($here, (Join-Path $here '..'), (Join-Path $here '..\..'), (Join-Path $here '..\..\bin'))) {
    $p = Join-Path $d $name
    if (Test-Path $p) { return (Resolve-Path $p).Path }
  }
  return $null
}

Say ''
Say '  V Y R I O N   node installer' 'Magenta'
Say ''

# ---- 1. binaries --------------------------------------------------------------
$fg  = Find-Bin 'vyriond.exe'
$bg  = Find-Bin 'vyriond-bg.exe'
$cli = Find-Bin 'vyrion-cli.exe'
if (-not $fg -or -not $cli) {
  $src = Resolve-Path (Join-Path $here '..\..') -ErrorAction SilentlyContinue
  if ((Get-Command go -ErrorAction SilentlyContinue) -and $src -and (Test-Path (Join-Path $src 'go.mod'))) {
    Say 'Binaries not found; building from source with Go...'
    $out = Join-Path $env:TEMP 'vyrion-build'
    New-Item -ItemType Directory -Force -Path $out | Out-Null
    Push-Location $src
    try {
      $env:CGO_ENABLED = '0'
      go build -trimpath -ldflags '-s -w' -o (Join-Path $out 'vyriond.exe') ./cmd/vyriond
      go build -trimpath -ldflags '-s -w -H=windowsgui' -o (Join-Path $out 'vyriond-bg.exe') ./cmd/vyriond
      go build -trimpath -ldflags '-s -w' -o (Join-Path $out 'vyrion-cli.exe') ./cmd/vyrion-cli
    } finally { Pop-Location }
    $fg = Join-Path $out 'vyriond.exe'; $bg = Join-Path $out 'vyriond-bg.exe'; $cli = Join-Path $out 'vyrion-cli.exe'
  } else {
    throw "vyriond.exe / vyrion-cli.exe not found next to this script. Extract the Windows release zip and run install.bat from inside it."
  }
}
if (-not $bg) { $bg = $fg }  # older packages: background mode falls back to the console build

# Stop a running node before replacing files.
$running = Get-Process -Name 'vyriond', 'vyriond-bg' -ErrorAction SilentlyContinue
if ($running) {
  Say 'Stopping the running node...'
  if (Test-Path (Join-Path $binDir 'vyrion-cli.exe')) {
    Invoke-Cli @('stop') | Out-Null
    Start-Sleep -Seconds 3
  }
  Get-Process -Name 'vyriond', 'vyriond-bg' -ErrorAction SilentlyContinue | Stop-Process -Force
}

New-Item -ItemType Directory -Force -Path $binDir | Out-Null
Copy-Item $fg  (Join-Path $binDir 'vyriond.exe') -Force
Copy-Item $bg  (Join-Path $binDir 'vyriond-bg.exe') -Force
Copy-Item $cli (Join-Path $binDir 'vyrion-cli.exe') -Force
# The standalone GPU miner for rigs and pools (optional: older zips lack it).
$gpm = Find-Bin 'vyrion-gpuminer.exe'
if ($gpm) { Copy-Item $gpm (Join-Path $binDir 'vyrion-gpuminer.exe') -Force }
$ver = & (Join-Path $binDir 'vyriond.exe') -version
Say "Installed $ver to $binDir" 'Green'

# ---- 2. config ------------------------------------------------------------------
New-Item -ItemType Directory -Force -Path $dataDir | Out-Null
if (Test-Path $conf) {
  Say "Keeping existing config: $conf"
} else {
  if (-not $Role) {
    Say ''
    Say 'Hash mining (Scrypt) is built in: start it from the Mining page in the wallet,'
    Say 'or point any Scrypt miner at this node on port 3333.'
    Say 'AI role (preview):  full = normal node (recommended)   miner = serve AI with a GPU   validator = check AI work'
    $Role = Ask 'AI role' 'full'
    while (@('miner', 'validator', 'full') -notcontains $Role) { $Role = Ask 'Please type full, miner or validator' 'full' }
  }
  if (-not $ExternalUrl) {
    $ExternalUrl = Ask 'Public address, only if you have a fixed public IP, e.g. http://203.0.113.5:9737 (Enter = automatic: router port mapping or a relay)' ''
  }
  if ($AddNode.Count -eq 0) {
    $seeds = Ask 'Seed peers, comma separated (Enter to skip)' ''
    if ($seeds) { $AddNode = $seeds.Split(',') | ForEach-Object { $_.Trim() } | Where-Object { $_ } }
  }

  $lines = @(
    '# Vyrion node settings. Restart the node after editing (vyrion-stop, then vyrion-start).',
    'network=main',
    "role=$Role",
    'listen=0.0.0.0:9737',
    'stratum=1',
    'stratumport=3333',
    'rpcbind=127.0.0.1',
    'rpcport=9736',
    'modelbackend=llamacpp',
    "modelurl=$ModelUrl",
    "modelid=$ModelId",
    'epochsecs=3600',
    'chain=file'
  )
  if ($Principal)   { $lines += "principal=$Principal" }
  if ($ExternalUrl) { $lines += "externalurl=$ExternalUrl" } else { $lines += '#externalurl=http://<your-public-ip>:9737   (not needed: the node finds its address via UPnP/NAT-PMP or uses a relay)' }
  foreach ($n in $AddNode) { $lines += "addnode=$n" }
  if ($AddNode.Count -eq 0) { $lines += '#addnode=http://vyrionnet.com:9737' }
  # ASCII without BOM so the daemon reads it cleanly.
  [System.IO.File]::WriteAllLines($conf, $lines, (New-Object System.Text.ASCIIEncoding))
  Say "Wrote $conf" 'Green'
}

# ---- 3. protect the data folder (node.key lives here) ----------------------------
# SIDs instead of names so this works on non-English Windows too.
$mySid = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
& icacls $dataDir /inheritance:r /grant:r "*${mySid}:(OI)(CI)F" /grant:r "*S-1-5-18:(OI)(CI)F" /grant:r "*S-1-5-32-544:(OI)(CI)F" /Q | Out-Null
if ($LASTEXITCODE -eq 0) { Say 'Data folder locked to your account.' }
else { Say 'Could not restrict data folder permissions; your node key is protected only by Windows defaults.' 'Yellow' }

# ---- 4. PATH + helper commands -----------------------------------------------------
$userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
if (-not $userPath) { $userPath = '' }
if (($userPath.Split(';') | ForEach-Object { $_.TrimEnd('\') }) -notcontains $binDir.TrimEnd('\')) {
  [Environment]::SetEnvironmentVariable('Path', ($userPath.TrimEnd(';') + ';' + $binDir).TrimStart(';'), 'User')
  Say 'Added Vyrion to your PATH (open a new terminal to use it).'
}

$helpers = @{
  'vyrion-start.bat'  = "@echo off`r`nstart `"`" `"%LOCALAPPDATA%\Vyrion\bin\vyriond-bg.exe`" -datadir `"%APPDATA%\Vyrion`" -printtoconsole=false`r`necho Vyrion node started in the background. Check it with: vyrion-status`r`n"
  'vyrion-stop.bat'   = "@echo off`r`n`"%LOCALAPPDATA%\Vyrion\bin\vyrion-cli.exe`" -datadir `"%APPDATA%\Vyrion`" stop`r`n"
  'vyrion-status.bat' = "@echo off`r`n`"%LOCALAPPDATA%\Vyrion\bin\vyrion-cli.exe`" -datadir `"%APPDATA%\Vyrion`" getinfo`r`nif errorlevel 1 (`r`n  echo.`r`n  echo The node is not running. Last lines of the log:`r`n  powershell -NoProfile -Command `"Get-Content -Tail 15 '%APPDATA%\Vyrion\debug.log'`"`r`n) else (`r`n  `"%LOCALAPPDATA%\Vyrion\bin\vyrion-cli.exe`" -datadir `"%APPDATA%\Vyrion`" getmininginfo`r`n)`r`nif `"%~1`"==`"`" pause`r`n"
  'vyrion-logs.bat'   = "@echo off`r`npowershell -NoProfile -Command `"Get-Content -Path `$env:APPDATA\Vyrion\debug.log -Tail 50 -Wait`"`r`n"
  'vyrion-console.bat'= "@echo off`r`nrem Run the node in this window (Ctrl+C to stop). Use this to watch it live.`r`n`"%LOCALAPPDATA%\Vyrion\bin\vyriond.exe`" -datadir `"%APPDATA%\Vyrion`"`r`npause`r`n"
  'vyrion-wallet.bat' = "@echo off`r`n`"%LOCALAPPDATA%\Vyrion\bin\vyrion-cli.exe`" -datadir `"%APPDATA%\Vyrion`" openwallet`r`n"
  'vyrion.bat'        = "@echo off`r`nrem Shortcut for vyrion-cli, e.g.:  vyrion getinfo   vyrion help`r`n`"%LOCALAPPDATA%\Vyrion\bin\vyrion-cli.exe`" -datadir `"%APPDATA%\Vyrion`" %*`r`n"
}
foreach ($k in $helpers.Keys) {
  [System.IO.File]::WriteAllText((Join-Path $binDir $k), $helpers[$k], (New-Object System.Text.ASCIIEncoding))
}
$uninst = Join-Path $here 'uninstall.ps1'
if (Test-Path $uninst) { Copy-Item $uninst (Join-Path $binDir 'uninstall.ps1') -Force }

# Wallet shortcuts (Desktop + Start Menu). They open the wallet in its own window.
function New-WalletShortcut([string]$path) {
  $sc = (New-Object -ComObject WScript.Shell).CreateShortcut($path)
  $sc.TargetPath = Join-Path $binDir 'vyrion-cli.exe'
  $sc.Arguments = "-datadir `"$dataDir`" openwallet"
  $sc.WorkingDirectory = $binDir
  $sc.WindowStyle = 7  # minimized: the helper exits as soon as the window opens
  $sc.Description = 'Open the Vyrion Wallet'
  $icoPath = Join-Path $binDir 'vyrion.ico'
  if (Test-Path $icoPath) { $sc.IconLocation = $icoPath }
  $sc.Save()
}
$ico = Find-Bin 'vyrion.ico'
if ($ico) { Copy-Item $ico (Join-Path $binDir 'vyrion.ico') -Force }
try {
  New-WalletShortcut (Join-Path ([Environment]::GetFolderPath('Desktop')) 'Vyrion Wallet.lnk')
  $menu = Join-Path ([Environment]::GetFolderPath('Programs')) 'Vyrion'
  New-Item -ItemType Directory -Force -Path $menu | Out-Null
  New-WalletShortcut (Join-Path $menu 'Vyrion Wallet.lnk')
  Say 'Added "Vyrion Wallet" to your Desktop and Start Menu.' 'Green'
} catch { Say "Could not create shortcuts: $($_.Exception.Message)" 'Yellow' }

# ---- 5. firewall (needs admin; optional) -------------------------------------------
$isAdmin = ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
if (-not $NoFirewall) {
  if ($isAdmin) {
    if (-not (Get-NetFirewallRule -DisplayName 'Vyrion P2P (TCP 9737)' -ErrorAction SilentlyContinue)) {
      New-NetFirewallRule -DisplayName 'Vyrion P2P (TCP 9737)' -Direction Inbound -Protocol TCP -LocalPort 9737 -Action Allow -Profile Any | Out-Null
      Say 'Opened TCP port 9737 in Windows Firewall.'
    }
    if (-not (Get-NetFirewallRule -DisplayName 'Vyrion Stratum (TCP 3333)' -ErrorAction SilentlyContinue)) {
      New-NetFirewallRule -DisplayName 'Vyrion Stratum (TCP 3333)' -Direction Inbound -Protocol TCP -LocalPort 3333 -Action Allow -Profile Any | Out-Null
      Say 'Opened TCP port 3333 (Stratum, for mining rigs) in Windows Firewall.'
    }
  } else {
    Say 'Note: to accept connections from other nodes, open TCP port 9737. Run as Administrator once:' 'Yellow'
    Say "  New-NetFirewallRule -DisplayName 'Vyrion P2P (TCP 9737)' -Direction Inbound -Protocol TCP -LocalPort 9737 -Action Allow" 'Yellow'
    Say "  New-NetFirewallRule -DisplayName 'Vyrion Stratum (TCP 3333)' -Direction Inbound -Protocol TCP -LocalPort 3333 -Action Allow" 'Yellow'
  }
}

# ---- 6. autostart + start now -------------------------------------------------------
$bgExe = Join-Path $binDir 'vyriond-bg.exe'
$runArgs = "-datadir `"$dataDir`" -printtoconsole=false"
if (-not $NoAutostart) {
  $registered = $false
  try {
    $action   = New-ScheduledTaskAction -Execute $bgExe -Argument $runArgs -WorkingDirectory $dataDir
    $trigger  = New-ScheduledTaskTrigger -AtLogOn -User "$env:USERDOMAIN\$env:USERNAME"
    $settings = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries `
                  -StartWhenAvailable -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) `
                  -ExecutionTimeLimit ([TimeSpan]::Zero) -MultipleInstances IgnoreNew
    Register-ScheduledTask -TaskName $taskName -Action $action -Trigger $trigger -Settings $settings `
      -Description 'Vyrion node daemon (background)' -Force | Out-Null
    $registered = $true
    Say "Autostart: scheduled task '$taskName' (starts at login, restarts if it crashes)." 'Green'
  } catch {
    Say "Scheduled task not available ($($_.Exception.Message)); using the Startup folder instead." 'Yellow'
  }
  if (-not $registered) {
    $startup = [Environment]::GetFolderPath('Startup')
    $sh = (New-Object -ComObject WScript.Shell).CreateShortcut((Join-Path $startup 'Vyrion Node.lnk'))
    $sh.TargetPath = $bgExe; $sh.Arguments = $runArgs; $sh.WorkingDirectory = $dataDir; $sh.Save()
    Say 'Autostart: shortcut added to your Startup folder.' 'Green'
  }
}

Say 'Starting the node...'
if (-not $NoAutostart -and (Get-ScheduledTask -TaskName $taskName -ErrorAction SilentlyContinue)) {
  Start-ScheduledTask -TaskName $taskName
} else {
  Start-Process -FilePath $bgExe -ArgumentList $runArgs -WorkingDirectory $dataDir -WindowStyle Hidden
}

$ok = $false
for ($i = 0; $i -lt 15; $i++) {
  Start-Sleep -Seconds 1
  $r = Invoke-Cli @('getinfo')
  if ($r.ok) { $ok = $true; $info = $r.out; break }
}
Say ''
if ($ok) {
  Say 'Vyrion node is running.' 'Green'
  $info | Write-Host
} else {
  Say 'The node did not answer yet. Last lines of its log:' 'Yellow'
  if (Test-Path "$dataDir\debug.log") { Get-Content -Tail 12 "$dataDir\debug.log" | ForEach-Object { Say "  $_" 'Yellow' } }
  Say "Full log: $dataDir\debug.log   (it may just be starting: try vyrion-status in a minute)" 'Yellow'
}

# ---- 7. model check for miners/validators ------------------------------------------------
$cfgRole = 'full'
$m = Select-String -Path $conf -Pattern '^role=(\w+)' | Select-Object -First 1
if ($m) { $cfgRole = $m.Matches[0].Groups[1].Value }
if ($cfgRole -ne 'full') {
  try {
    Invoke-WebRequest -Uri "$ModelUrl/health" -UseBasicParsing -TimeoutSec 3 | Out-Null
    Say "Model server found at $ModelUrl." 'Green'
  } catch {
    Say ''
    Say "No model server at $ModelUrl yet. Miners and validators need one:" 'Yellow'
    Say '  1. Download llama.cpp for Windows: https://github.com/ggml-org/llama.cpp/releases' 'Yellow'
    Say "  2. Download the network model ($ModelId, GGUF format)" 'Yellow'
    Say '  3. Run:  llama-server.exe -m <model>.gguf --port 8080' 'Yellow'
  }
}

Say ''
Say 'Open the wallet: double-click "Vyrion Wallet" on your Desktop (or run vyrion-wallet).' 'Green'
Say 'Mine: open the Mining page in the wallet, or run a Scrypt miner, e.g.' 'Green'
Say '  minerd -a scrypt -o stratum+tcp://127.0.0.1:3333 -u <your Vyrion address> -p x' 'Green'
Say 'AI agents: in the wallet open AI Agents and press "Install AI engine" (runs on this PC, no cloud).' 'Green'
Say 'Commands (new terminal):  vyrion-status   vyrion-logs   vyrion-stop   vyrion-start   vyrion help' 'Cyan'
Say "Config: $conf    Data: $dataDir   (back up wallet.dat from the wallet's Settings page)" 'Cyan'
if ($ok -and -not $Quiet) {
  $open = Ask 'Open the wallet now? (Y/n)' 'Y'
  if ($open -notmatch '^[nN]') {
    $old = $ErrorActionPreference; $ErrorActionPreference = 'Continue'
    try { & (Join-Path $binDir 'vyrion-cli.exe') -datadir $dataDir openwallet 2>$null | Out-Null } catch { }
    $ErrorActionPreference = $old
  }
}
if (-not $Quiet) { Read-Host 'Press Enter to close' | Out-Null }
