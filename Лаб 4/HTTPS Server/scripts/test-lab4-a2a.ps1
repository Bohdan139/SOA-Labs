$ErrorActionPreference = "Stop"
. (Join-Path $PSScriptRoot "lab3-common.ps1")

$state = Get-Lab3State
$token = Get-Lab3Token -State $state
$producerUrl = "http://127.0.0.1:8081"
$consumerUrl = "http://127.0.0.1:8082"

$producerCard = Invoke-RestMethod -Method Get -Uri "$producerUrl/.well-known/agent.json"
$consumerHealth = Invoke-RestMethod -Method Get -Uri "$consumerUrl/healthz"
$consumerCard = Invoke-RestMethod -Method Get -Uri "$consumerUrl/.well-known/agent.json"
if ($producerCard.name -ne "storage-a2a-producer") {
  throw "Unexpected A2A Producer card: $($producerCard.name)"
}
if ($consumerHealth.status -ne "ok" -or $consumerCard.name -ne "catalog-a2a-consumer") {
  throw "A2A Consumer is not healthy or returned an unexpected Agent Card."
}

$consumerMessage = @{
  user_id = $state.UserId
  token = $token
  path = ""
} | ConvertTo-Json -Compress
$body = @{message=@{text=$consumerMessage}} | ConvertTo-Json -Depth 5
$producerTask = Invoke-RestMethod -Method Post -Uri "$producerUrl/tasks/send" `
  -ContentType "application/json" -Body $body

$forwardMessage = $producerTask.messages |
  Where-Object { $_.role -eq "producer" } |
  Select-Object -Last 1
if (-not $forwardMessage -or -not $forwardMessage.forwarded.forwarded) {
  throw "A2A Producer did not confirm forwarding the task to the Consumer."
}

$consumerTask = Invoke-RestMethod -Method Get -Uri "$consumerUrl/tasks/$($producerTask.id)"
if ($consumerTask.status.state -ne "completed") {
  throw "A2A Consumer task did not complete: $($consumerTask.status.state) ($($consumerTask.status.message))."
}
$resultArtifact = $consumerTask.artifacts |
  Where-Object { $_.name -eq "result" } |
  Select-Object -First 1
if (-not $resultArtifact -or $resultArtifact.parts.Count -eq 0) {
  throw "A2A Consumer returned no result artifact."
}
$listing = $resultArtifact.parts[0]
$matchingFolder = @($listing.folders | Where-Object { $_.name -eq $state.FolderName })
if ($matchingFolder.Count -eq 0) {
  throw "A2A Consumer's Catalog query did not return the initialized '$($state.FolderName)' folder."
}

Write-Host "A2A passed: Producer forwarded the task and Consumer read the user's Catalog folder."
