$ErrorActionPreference = "Stop"
. (Join-Path $PSScriptRoot "lab3-common.ps1")

$state = Get-Lab3State
$token = Get-Lab3Token -State $state
$uri = "http://127.0.0.1:8090/mcp"
$headers = @{Authorization = "Bearer $token"}

function Invoke-McpRpc {
  param(
    [Parameter(Mandatory=$true)][int]$Id,
    [Parameter(Mandatory=$true)][string]$Method,
    [hashtable]$Params
  )

  $request = @{jsonrpc="2.0";id=$Id;method=$Method}
  if ($null -ne $Params) {
    $request.params = $Params
  }
  $body = $request | ConvertTo-Json -Depth 10
  return Invoke-RestMethod -Method Post -Uri $uri -Headers $headers `
    -ContentType "application/json" -Body $body
}

$initialized = Invoke-McpRpc -Id 1 -Method "initialize" -Params @{
  protocolVersion = "2025-06-18"
  capabilities = @{}
  clientInfo = @{name="lab4-protocol-test";version="1.0"}
}
if ($initialized.error) {
  throw "MCP initialize failed: $($initialized.error.message)"
}

$notification = @{jsonrpc="2.0";method="notifications/initialized"} | ConvertTo-Json
Invoke-RestMethod -Method Post -Uri $uri -Headers $headers `
  -ContentType "application/json" -Body $notification | Out-Null

$toolsResponse = Invoke-McpRpc -Id 2 -Method "tools/list"
if ($toolsResponse.error) {
  throw "MCP tools/list failed: $($toolsResponse.error.message)"
}
$toolsJson = $toolsResponse.result | ConvertTo-Json -Depth 10
Write-Host "Received MCP tools/list response:"
Write-Host $toolsJson

$toolNames = @($toolsResponse.result.tools | ForEach-Object { $_.name })
if ($toolNames -notcontains "catalog_list_folder") {
  throw "MCP server did not advertise catalog_list_folder."
}
Write-Host "Confirmed: tools/list includes catalog_list_folder."

$callResponse = Invoke-McpRpc -Id 3 -Method "tools/call" -Params @{
  name = "catalog_list_folder"
  arguments = @{user_id=$state.UserId;path=""}
}
if ($callResponse.error) {
  throw "MCP tool call failed: $($callResponse.error.message)"
}
if (-not $callResponse.result.content -or $callResponse.result.content.Count -eq 0) {
  throw "MCP tool call returned no content."
}

$listing = $callResponse.result.content[0].text | ConvertFrom-Json
$matchingFolder = @($listing.folders | Where-Object { $_.name -eq $state.FolderName })
if ($matchingFolder.Count -eq 0) {
  throw "MCP catalog_list_folder did not return the initialized '$($state.FolderName)' folder."
}

Write-Host "MCP passed: initialize, tools/list, and catalog_list_folder succeeded."
