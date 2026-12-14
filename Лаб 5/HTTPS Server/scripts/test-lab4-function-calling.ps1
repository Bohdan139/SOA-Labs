$ErrorActionPreference = "Stop"
. (Join-Path $PSScriptRoot "lab3-common.ps1")

$state = Get-Lab3State
$token = Get-Lab3Token -State $state
$prompt = "Use catalog_list_folder to read this user's root folder. Do not create, rename, move, or delete anything. Report the names of the folders returned."
$body = @{
  prompt = $prompt
  user_id = $state.UserId
  token = $token
} | ConvertTo-Json -Depth 8

$result = Invoke-RestMethod -Method Post -Uri "http://127.0.0.1:8091/run" `
  -ContentType "application/json" -Body $body

if ($result.status -ne "completed") {
  throw "Function Calling did not complete: $($result.status) ($($result.reason))."
}
if ([int]$result.usage.steps -lt 2) {
  throw "The LLM did not complete a tool-call round trip. Check LLM_API_KEY and the agent logs."
}
if ([int]$result.usage.total_tokens -le 0) {
  throw "No LLM tokens were reported; the agent may be using MockClient."
}
if ($result.answer -notmatch [regex]::Escape([string]$state.FolderName)) {
  throw "The LLM response did not confirm the initialized '$($state.FolderName)' folder."
}

Write-Host "Function Calling passed: the LLM used a tool and found the initialized folder."
