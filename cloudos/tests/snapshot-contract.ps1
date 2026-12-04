$ErrorActionPreference = 'Stop'
foreach ($command in 'go','qemu-img','qemu-io') {
  Get-Command $command -CommandType Application -ErrorAction Stop | Out-Null
}
Push-Location (Join-Path $PSScriptRoot '../../guestool')
try {
  & go test -count=1 ./internal/layerstore ./internal/nativevhd ./internal/runtime
  if ($LASTEXITCODE -ne 0) { throw 'CloudOS snapshot and recovery tests failed.' }
} finally {
  Pop-Location
}
Write-Output 'CloudOS snapshot and recovery tests passed.'
