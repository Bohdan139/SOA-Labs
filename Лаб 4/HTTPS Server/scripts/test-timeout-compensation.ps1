$ErrorActionPreference = "Stop"
. (Join-Path $PSScriptRoot "lab3-common.ps1")

$state = Get-Lab3State
$token = Get-Lab3Token $state
$timeoutValue = Get-Lab3ContainerEnv -Service "storage" -Name "SAGA_TIMEOUT"
$timeoutSeconds = Convert-Lab3DurationToSeconds $timeoutValue
$testName = "timeout-$([guid]::NewGuid().ToString('N').Substring(0,8)).jpg"

try {
  Write-Host "Keeping Catalog online and delaying upload-event processing past the saga timeout..."
  Set-Lab3ConsumerMode -Mode "ignore" -MaxRetries 5

  $upload = New-Lab3Upload -State $state -Token $token -Name $testName
  $state | Add-Member -NotePropertyName TimeoutImageId -NotePropertyValue $upload.ImageId -Force
  $state | Add-Member -NotePropertyName TimeoutSagaId -NotePropertyValue $upload.SagaId -Force
  Save-Lab3State $state

  $waitSeconds = $timeoutSeconds + 180
  $saga = Wait-Lab3SagaStatus -State $state -Token $token -SagaId $upload.SagaId `
    -ExpectedStatus "COMPENSATED" -TimeoutSeconds $waitSeconds
  if ($saga.reason -notmatch "timeout") {
    throw "Saga was compensated for an unexpected reason: $($saga.reason)"
  }

  Write-Host "Waiting for Catalog to finish the delayed upload and process its compensation event..."
  Start-Sleep -Seconds 40
  $listing = Get-Lab3Listing $state $token
  $item = $listing.items | Where-Object { $_.id -eq $upload.ImageId } | Select-Object -First 1
  if ($item) {
    throw "The timed-out image unexpectedly exists in the Catalog."
  }

  Write-Host "Timeout compensation passed."
  Write-Host ("Saga status: " + $saga.status)
  Write-Host ("Saga reason: " + $saga.reason)
  Write-Host "The timed-out image is absent from the Catalog."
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
