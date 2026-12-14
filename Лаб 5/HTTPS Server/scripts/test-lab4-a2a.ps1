$ErrorActionPreference = "Stop"
. (Join-Path $PSScriptRoot "lab3-common.ps1")

function Invoke-A2ARpc {
  param(
    [Parameter(Mandatory=$true)][string]$Url,
    [Parameter(Mandatory=$true)][string]$Token,
    [Parameter(Mandatory=$true)][hashtable]$Request
  )

  $body = $Request | ConvertTo-Json -Depth 12
  return Invoke-RestMethod -Method Post -Uri $Url -Headers @{Authorization="Bearer $Token"} `
    -ContentType "application/json" -Body $body -TimeoutSec 30
}

function Wait-A2ATask {
  param(
    [Parameter(Mandatory=$true)][string]$Url,
    [Parameter(Mandatory=$true)][string]$Token,
    [Parameter(Mandatory=$true)][string]$TaskId,
    [int]$TimeoutSeconds = 180
  )

  $deadline = (Get-Date).AddSeconds($TimeoutSeconds)
  do {
    $rpc = Invoke-A2ARpc -Url $Url -Token $Token -Request @{
      jsonrpc = "2.0"
      id = [guid]::NewGuid().ToString()
      method = "tasks/get"
      params = @{id=$TaskId}
    }
    if ($rpc.error) {
      throw "A2A tasks/get failed: $($rpc.error.message)"
    }
    $task = $rpc.result
    if ($task.status.state -eq "completed") {
      return $task
    }
    if ($task.status.state -eq "failed") {
      throw "A2A task failed: $($task.status.message)"
    }
    Start-Sleep -Seconds 2
  } while ((Get-Date) -lt $deadline)

  throw "Timed out waiting for A2A task $TaskId."
}

$state = Get-Lab3State
$token = Get-Lab3Token -State $state
$producerBase = "http://127.0.0.1:8081"
$producerUrl = "$producerBase/"
$consumerUrl = "http://127.0.0.1:8082"

try {
  $producerCard = Invoke-RestMethod -Method Get -Uri "$producerBase/.well-known/agent.json"
}
catch {
  throw "Cannot reach the A2A Producer at $producerBase. Start the protocol services with 'docker compose --env-file .env up -d --build a2a-producer a2a-consumer'. Details: $($_.Exception.Message)"
}
try {
  $consumerHealth = Invoke-RestMethod -Method Get -Uri "$consumerUrl/healthz"
  $consumerCard = Invoke-RestMethod -Method Get -Uri "$consumerUrl/.well-known/agent.json"
}
catch {
  throw "Cannot reach the A2A Consumer at $consumerUrl. Start the protocol services with 'docker compose --env-file .env up -d --build a2a-producer a2a-consumer'. Details: $($_.Exception.Message)"
}
if ($producerCard.name -ne "storage-a2a-producer") {
  throw "Unexpected A2A Producer card: $($producerCard.name)"
}
if ($consumerHealth.status -ne "ok" -or $consumerCard.name -ne "catalog-a2a-consumer") {
  throw "A2A Consumer is not healthy or returned an unexpected Agent Card."
}

$imagePath = Join-Path $script:Lab3Root "test-image.jpg"
if (-not (Test-Path -LiteralPath $imagePath)) {
  throw "A2A test image not found: $imagePath"
}
$fileName = "a2a-test-$([guid]::NewGuid().ToString('N').Substring(0,8)).jpg"
$uploadInput = @{
  user_id = $state.UserId
  folder_path = $state.FolderName
  name = $fileName
  image_base64 = [Convert]::ToBase64String([IO.File]::ReadAllBytes($imagePath))
} | ConvertTo-Json -Compress

$send = Invoke-A2ARpc -Url $producerUrl -Token $token -Request @{
  jsonrpc = "2.0"
  id = [guid]::NewGuid().ToString()
  method = "tasks/send"
  params = @{
    message = @{
      role = "user"
      parts = @(@{text=$uploadInput})
      metadata = @{skill_id="initiate-image-operation"}
    }
  }
}
if ($send.error) {
  throw "A2A upload request failed: $($send.error.message)"
}
$uploadTask = Wait-A2ATask -Url $producerUrl -Token $token -TaskId $send.result.id
$uploadArtifact = $uploadTask.artifacts |
  Where-Object { $_.name -eq "storage-upload" } |
  Select-Object -First 1
$verificationArtifact = $uploadTask.artifacts |
  Where-Object { $_.name -eq "catalog-verification" } |
  Select-Object -First 1
if (-not $uploadArtifact -or -not $verificationArtifact) {
  throw "Producer task did not return both Storage and Consumer results."
}

$receipt = $uploadArtifact.parts[0]
$consumerResult = $verificationArtifact.parts[0]
$consumerArtifact = $consumerResult.artifacts |
  Where-Object { $_.name -eq "catalog-verification" } |
  Select-Object -First 1
if (-not $consumerArtifact -or $consumerArtifact.parts[0].catalog_item.id -ne $receipt.id) {
  throw "Consumer did not confirm the uploaded Catalog item."
}

$sagaInput = @{user_id=$state.UserId;saga_id=$receipt.saga_id} | ConvertTo-Json -Compress
$sagaSend = Invoke-A2ARpc -Url $producerUrl -Token $token -Request @{
  jsonrpc = "2.0"
  id = [guid]::NewGuid().ToString()
  method = "tasks/send"
  params = @{
    message = @{
      role = "user"
      parts = @(@{text=$sagaInput})
      metadata = @{skill_id="get-saga-state"}
    }
  }
}
if ($sagaSend.error) {
  throw "A2A get-saga-state request failed: $($sagaSend.error.message)"
}
$sagaTask = Wait-A2ATask -Url $producerUrl -Token $token -TaskId $sagaSend.result.id
$sagaArtifact = $sagaTask.artifacts |
  Where-Object { $_.name -eq "saga-state" } |
  Select-Object -First 1
if (-not $sagaArtifact -or $sagaArtifact.parts[0].status -ne "COMPLETED") {
  throw "Producer get-saga-state skill did not return a completed upload saga."
}

Write-Host "A2A passed: JSON-RPC tasks/send/get, image upload, and Consumer Catalog verification succeeded."
Write-Host ("Uploaded test image: " + $receipt.name)
Write-Host ("Catalog item ID: " + $receipt.id)
Write-Host ("Saga ID: " + $receipt.saga_id)
Write-Host "The test image remains in the Lab3 folder for inspection."
