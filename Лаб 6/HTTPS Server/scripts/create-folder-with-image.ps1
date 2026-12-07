param(
  [string]$FolderName
)

$ErrorActionPreference = "Stop"
. (Join-Path $PSScriptRoot "lab3-common.ps1")

if (-not $FolderName) {
  $FolderName = "Lab3-" + [DateTime]::UtcNow.ToString("yyyyMMdd-HHmmss") + "-" +
    [guid]::NewGuid().ToString("N").Substring(0,8)
}

if ($FolderName -notmatch '^[A-Za-z0-9][A-Za-z0-9._-]*$') {
  throw "FolderName must contain Latin letters, digits, dots, hyphens or underscores only."
}

$state = Get-Lab3State
$token = Get-Lab3Token $state

Write-Host ("Creating folder: " + $FolderName)
Invoke-Lab3Api -Service catalog -Method POST -Path "/$($state.UserId)" -Token $token `
  -Body @{name=$FolderName} | Out-Null

$imageName = "test-image-" + [guid]::NewGuid().ToString("N").Substring(0,8) + ".jpg"
Write-Host ("Uploading test-image.jpg as: " + $imageName)
$upload = New-Lab3Upload -State $state -Token $token -Name $imageName -FolderName $FolderName

$state | Add-Member -NotePropertyName LatestFolderName -NotePropertyValue $FolderName -Force
$state | Add-Member -NotePropertyName LatestImageId -NotePropertyValue $upload.ImageId -Force
$state | Add-Member -NotePropertyName LatestSagaId -NotePropertyValue $upload.SagaId -Force
Save-Lab3State $state

$saga = Wait-Lab3SagaStatus -State $state -Token $token -SagaId $upload.SagaId `
  -ExpectedStatus "COMPLETED" -TimeoutSeconds 90

$listing = Get-Lab3Listing -State $state -Token $token -FolderName $FolderName
$item = $listing.items | Where-Object { $_.id -eq $upload.ImageId } | Select-Object -First 1
if (-not $item) {
  throw "The uploaded image was not found in the new folder."
}

Write-Host "Folder and image creation passed."
Write-Host ("Folder name: " + $FolderName)
Write-Host ("Image name: " + $imageName)
Write-Host ("Image ID: " + $upload.ImageId)
Write-Host ("Saga ID: " + $upload.SagaId)
Write-Host ("Saga status: " + $saga.status)
