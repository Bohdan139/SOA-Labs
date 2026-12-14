$ErrorActionPreference = "Stop"
. (Join-Path $PSScriptRoot "lab3-common.ps1")

$state = Get-Lab3State
$token = Get-Lab3Token $state
$saga = Wait-Lab3SagaStatus -State $state -Token $token -SagaId $state.InitialSagaId `
  -ExpectedStatus "COMPLETED" -TimeoutSeconds 90

$listing = Get-Lab3Listing $state $token
$item = $listing.items | Where-Object { $_.id -eq $state.InitialImageId } | Select-Object -First 1
if (-not $item) {
  throw "The uploaded image was not found in the Catalog folder."
}

$downloadPath = Join-Path $env:TEMP "lab3-download-$([guid]::NewGuid().ToString('N')).jpg"
try {
  $uri = "$script:Lab3Gateway/$($state.UserId)/$($state.FolderName)/images/$($state.InitialImageId)"
  $status = & curl.exe --connect-timeout 5 --max-time 30 -sS -o $downloadPath `
    -w "%{http_code}" $uri -H "Host: storage.localhost" -H "Authorization: Bearer $token"
  if ($LASTEXITCODE -ne 0 -or ($status | Out-String).Trim() -ne "200") {
    throw "Storage download did not return HTTP 200."
  }
  $originalHash = (Get-FileHash (Join-Path $script:Lab3Root "test-image.jpg") -Algorithm SHA256).Hash
  $downloadHash = (Get-FileHash $downloadPath -Algorithm SHA256).Hash
  if ($originalHash -ne $downloadHash) {
    throw "Downloaded image content does not match test-image.jpg."
  }
}
finally {
  Remove-Item -LiteralPath $downloadPath -Force -ErrorAction SilentlyContinue
}

Write-Host "Happy path passed."
Write-Host ("Saga status: " + $saga.status)
Write-Host ("Catalog item: " + $item.id)
Write-Host "Downloaded image matches the original test file."
