$ErrorActionPreference = 'Stop'
foreach ($command in 'go','qemu-img','qemu-io') {
  Get-Command $command -CommandType Application -ErrorAction Stop | Out-Null
}
$savedWork = $env:GOWORK
Push-Location -LiteralPath (Join-Path $PSScriptRoot '../core')
try {
  $env:GOWORK = 'off'
  & go test -count=1 ./internal/layerstore ./internal/nativevhd ./internal/runtime
  if ($LASTEXITCODE -ne 0) { throw 'CloudOS snapshot and recovery tests failed.' }
} finally {
  $env:GOWORK = $savedWork
  Pop-Location
}
Write-Output 'CloudOS snapshot and recovery tests passed.'
