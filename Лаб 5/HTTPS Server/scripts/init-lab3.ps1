$ErrorActionPreference = "Stop"
. (Join-Path $PSScriptRoot "lab3-common.ps1")

$token = Get-Lab3AccessToken

Write-Host "1/4: Checking service health..."
$discovery = Invoke-RestMethod -Method Get `
  -Uri "http://localhost:8180/realms/http-microserver/.well-known/openid-configuration"
if ($discovery.issuer -ne "http://localhost:8180/realms/http-microserver") {
  throw "Keycloak returned an unexpected issuer: $($discovery.issuer)"
}
Invoke-Lab3Api -Service catalog -Method GET -Path "/healthz" | Out-Null
Invoke-Lab3Api -Service storage -Method GET -Path "/healthz" | Out-Null

Write-Host "2/4: Validating the access token..."
$user = Invoke-Lab3Api -Service auth -Method GET -Path "/me" -Token $token
if ([string]::IsNullOrWhiteSpace($user.id)) {
  throw "IAM /me did not return a user ID."
}

Write-Host "3/4: Creating the test folder..."
$folderName = "Lab3-" + [guid]::NewGuid().ToString("N").Substring(0,8)
Invoke-Lab3Api -Service catalog -Method POST -Path "/$($user.id)" -Token $token `
  -Body @{name=$folderName} | Out-Null

$state = [pscustomobject]@{
  UserId=$user.id
  FolderName=$folderName
  InitialImageId=""
  InitialSagaId=""
}

Write-Host "4/4: Uploading the initial test image..."
$upload = New-Lab3Upload -State $state -Token $token -Name "initial-test.jpg"
$state.InitialImageId = $upload.ImageId
$state.InitialSagaId = $upload.SagaId
Save-Lab3State $state

Write-Host "Initialization complete."
Write-Host ("User ID: " + $state.UserId)
Write-Host ("Initial Saga ID: " + $state.InitialSagaId)
Write-Host "Run ./scripts/test-happy-path.ps1, ./scripts/test-dlq-compensation.ps1, or ./scripts/test-timeout-compensation.ps1."
