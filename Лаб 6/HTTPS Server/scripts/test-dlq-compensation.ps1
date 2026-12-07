$ErrorActionPreference = "Stop"
. (Join-Path $PSScriptRoot "lab3-common.ps1")

$state = Get-Lab3State
$token = Get-Lab3Token $state
$previousDlqCount = Get-Lab3DlqCount
$testName = "dlq-$([guid]::NewGuid().ToString('N').Substring(0,8)).jpg"

try {
  Write-Host "Starting Catalog with controlled consumer failures..."
  Set-Lab3ConsumerMode -Mode "always" -MaxRetries 5

  $upload = New-Lab3Upload -State $state -Token $token -Name $testName
  $state | Add-Member -NotePropertyName DlqImageId -NotePropertyValue $upload.ImageId -Force
  $state | Add-Member -NotePropertyName DlqSagaId -NotePropertyValue $upload.SagaId -Force
  Save-Lab3State $state

  $saga = Wait-Lab3SagaStatus -State $state -Token $token -SagaId $upload.SagaId `
    -ExpectedStatus "COMPENSATED" -TimeoutSeconds 120
  $dlqCount = Wait-Lab3DlqIncrease -PreviousCount $previousDlqCount -TimeoutSeconds 90
  $listing = Get-Lab3Listing $state $token
  $item = $listing.items | Where-Object { $_.id -eq $upload.ImageId } | Select-Object -First 1
  if ($item) {
    throw "The compensated image still exists in the Catalog."
  }

  Write-Host "DLQ compensation passed."
  Write-Host ("Saga status: " + $saga.status)
  Write-Host ("DLQ ready message count: " + $dlqCount)
  Write-Host "The compensated image is absent from the Catalog."
}
finally {
  try {
    Write-Host "Restoring the normal Catalog consumer mode..."
    Set-Lab3ConsumerMode -Mode "off" -MaxRetries 5
  }
  catch {
    Write-Warning "Could not restore Catalog automatically. Run docker compose up -d --force-recreate catalog."
  }
}
