$ErrorActionPreference = "Stop"
. (Join-Path $PSScriptRoot "lab3-common.ps1")

$email = "lab3-$([guid]::NewGuid().ToString('N').Substring(0,12))@example.com"
$password = "$([guid]::NewGuid().ToString('N'))A1!"
$body = @{email=$email;user_name="Lab3 Test User";password=$password} | ConvertTo-Json

Write-Host "1/4: Checking service health..."
Invoke-Lab3Api -Service auth -Method GET -Path "/healthz" | Out-Null
Invoke-Lab3Api -Service catalog -Method GET -Path "/healthz" | Out-Null
Invoke-Lab3Api -Service storage -Method GET -Path "/healthz" | Out-Null

Write-Host "2/4: Creating a dedicated test user..."
Invoke-Lab3Api -Service auth -Method POST -Path "/register" -Body (@{
  email=$email
  user_name="Lab3 Test User"
  password=$password
}) | Out-Null

$login = Invoke-Lab3Api -Service auth -Method POST -Path "/login" -Body @{
  email=$email
  password=$password
}
$token = $login.access_token
$user = Invoke-Lab3Api -Service auth -Method GET -Path "/me" -Token $token

Write-Host "3/4: Creating the test folder..."
Invoke-Lab3Api -Service catalog -Method POST -Path "/$($user.id)" -Token $token `
  -Body @{name="Lab3"} | Out-Null

$state = [pscustomobject]@{
  Email=$email
  EncryptedPassword=(ConvertFrom-SecureString (ConvertTo-SecureString $password -AsPlainText -Force))
  UserId=$user.id
  FolderName="Lab3"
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
