param(
  [int]$AgentCount = 3,
  [string]$AgentInterval = "1s",
  [string]$ServerUrl = "http://127.0.0.1:8080"
)

$ErrorActionPreference = "Stop"

$root = Split-Path -Parent $PSScriptRoot
$serverDir = Join-Path $root "server"
$clientDir = Join-Path $root "admin-client"
$guestoolDir = Join-Path $root "guestool"
$demoDataDir = Join-Path $root "data\demo"

New-Item -ItemType Directory -Force -Path $demoDataDir | Out-Null

$envPathPrefix = "C:\Program Files\Git\cmd;C:\Program Files\nodejs;"
$dbPath = Join-Path $demoDataDir "tci.db"

Start-Process powershell -WindowStyle Normal -WorkingDirectory $serverDir -ArgumentList @(
  "-NoExit",
  "-Command",
  "`$env:Path='$envPathPrefix'+`$env:Path; `$env:TCI_LISTEN_ADDR=':8080'; `$env:TCI_DB_PATH='$dbPath'; go run .\cmd\tci-server"
)

Start-Sleep -Seconds 2

Start-Process powershell -WindowStyle Normal -WorkingDirectory $clientDir -ArgumentList @(
  "-NoExit",
  "-Command",
  "`$env:Path='$envPathPrefix'+`$env:Path; & 'C:\Program Files\nodejs\npm.cmd' run dev"
)

Start-Sleep -Seconds 2

Start-Process powershell -WindowStyle Normal -WorkingDirectory $guestoolDir -ArgumentList @(
  "-NoExit",
  "-Command",
  "`$env:Path='$envPathPrefix'+`$env:Path; `$env:GOCACHE='$root\.tmp\go-build'; go run .\cmd\guestool-sim -server $ServerUrl -count $AgentCount -interval $AgentInterval"
)

Write-Host "TCI demo started."
Write-Host "Server: $ServerUrl"
Write-Host "Admin: Electron dev window"
Write-Host "Simulated agents: $AgentCount, interval: $AgentInterval"
