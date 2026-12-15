<#
  Removes the Vyrion node: stops it, removes autostart, the program files and PATH entry.
  Your data folder (%APPDATA%\Vyrion, including node.key and vyrion.conf) is KEPT unless you pass -RemoveData.
    powershell -ExecutionPolicy Bypass -File uninstall.ps1 [-RemoveData]
#>
param([switch] $RemoveData)
$ErrorActionPreference = 'Continue'
$binDir  = Join-Path $env:LOCALAPPDATA 'Vyrion\bin'
$dataDir = Join-Path $env:APPDATA 'Vyrion'

Write-Host 'Stopping the Vyrion node...' -ForegroundColor Cyan
$cli = Join-Path $binDir 'vyrion-cli.exe'
if (Test-Path $cli) { try { & $cli -datadir $dataDir stop 2>$null | Out-Null } catch { }; Start-Sleep -Seconds 3 }
Get-Process -Name 'vyriond', 'vyriond-bg' -ErrorAction SilentlyContinue | Stop-Process -Force

Unregister-ScheduledTask -TaskName 'Vyrion Node' -Confirm:$false -ErrorAction SilentlyContinue
$lnk = Join-Path ([Environment]::GetFolderPath('Startup')) 'Vyrion Node.lnk'
if (Test-Path $lnk) { Remove-Item $lnk -Force }
Remove-Item (Join-Path ([Environment]::GetFolderPath('Desktop')) 'Vyrion Wallet.lnk') -Force -ErrorAction SilentlyContinue
Remove-Item (Join-Path ([Environment]::GetFolderPath('Programs')) 'Vyrion') -Recurse -Force -ErrorAction SilentlyContinue

$userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
if ($userPath) {
  $kept = ($userPath.Split(';') | Where-Object { $_ -and ($_.TrimEnd('\') -ne $binDir.TrimEnd('\')) }) -join ';'
  [Environment]::SetEnvironmentVariable('Path', $kept, 'User')
}

Remove-Item (Join-Path $env:LOCALAPPDATA 'Vyrion') -Recurse -Force -ErrorAction SilentlyContinue

if ($RemoveData) {
  Remove-Item $dataDir -Recurse -Force -ErrorAction SilentlyContinue
  Write-Host 'Removed data folder (including node.key).' -ForegroundColor Yellow
} else {
  Write-Host "Kept your data and node key in $dataDir (delete it yourself if you no longer need it)." -ForegroundColor Cyan
}
Write-Host 'Vyrion node uninstalled.' -ForegroundColor Green
