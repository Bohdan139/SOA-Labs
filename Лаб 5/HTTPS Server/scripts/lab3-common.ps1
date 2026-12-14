$script:Lab3Root = Split-Path -Parent $PSScriptRoot
$script:Lab3Gateway = "http://127.0.0.1"
$script:Lab3StatePath = Join-Path $env:LOCALAPPDATA "HTTP-MicroServer\lab3-state.json"

function Get-Lab3State {
  if (-not (Test-Path -LiteralPath $script:Lab3StatePath)) {
    throw "Test account state not found. Run scripts/init-lab3.ps1 first."
  }
  return Get-Content -LiteralPath $script:Lab3StatePath -Raw | ConvertFrom-Json
}

function Save-Lab3State {
  param([Parameter(Mandatory=$true)]$State)
  $directory = Split-Path -Parent $script:Lab3StatePath
  New-Item -ItemType Directory -Path $directory -Force | Out-Null
  $State | ConvertTo-Json -Depth 8 | Set-Content -LiteralPath $script:Lab3StatePath -Encoding UTF8
}

function Get-Lab3Password {
  param([Parameter(Mandatory=$true)]$State)
  $securePassword = ConvertTo-SecureString $State.EncryptedPassword
  $pointer = [Runtime.InteropServices.Marshal]::SecureStringToBSTR($securePassword)
  try {
    return [Runtime.InteropServices.Marshal]::PtrToStringBSTR($pointer)
  }
  finally {
    [Runtime.InteropServices.Marshal]::ZeroFreeBSTR($pointer)
  }
}

function Get-Lab3Token {
  param([Parameter(Mandatory=$true)]$State)
  $password = Get-Lab3Password $State
  $body = @{email=$State.Email;password=$password} | ConvertTo-Json
  $login = Invoke-RestMethod -Method Post -Uri "$script:Lab3Gateway/login" `
    -Headers @{Host="auth.localhost"} -ContentType "application/json" -Body $body
  return $login.access_token
}

function Invoke-Lab3Api {
  param(
    [Parameter(Mandatory=$true)][ValidateSet("auth","catalog","storage")][string]$Service,
    [Parameter(Mandatory=$true)][string]$Method,
    [Parameter(Mandatory=$true)][string]$Path,
    [string]$Token,
    [object]$Body
  )
  $headers = @{Host="$Service.localhost"}
  if ($Token) {
    $headers.Authorization = "Bearer $Token"
  }
  $parameters = @{
    Method=$Method
    Uri="$script:Lab3Gateway$Path"
    Headers=$headers
    ErrorAction="Stop"
  }
  if ($PSBoundParameters.ContainsKey("Body")) {
    $parameters.ContentType = "application/json"
    $parameters.Body = $Body | ConvertTo-Json -Depth 8
  }
  return Invoke-RestMethod @parameters
}

function New-Lab3Upload {
  param(
    [Parameter(Mandatory=$true)]$State,
    [Parameter(Mandatory=$true)][string]$Token,
    [Parameter(Mandatory=$true)][string]$Name,
    [string]$FolderName
  )
  if (-not $FolderName) {
    $FolderName = $State.FolderName
  }
  $imagePath = Join-Path $script:Lab3Root "test-image.jpg"
  if (-not (Test-Path -LiteralPath $imagePath)) {
    throw "Test image not found: $imagePath"
  }
  $headersPath = Join-Path $env:TEMP "lab3-$([guid]::NewGuid().ToString('N')).headers"
  $bodyPath = Join-Path $env:TEMP "lab3-$([guid]::NewGuid().ToString('N')).json"
  try {
    $uri = "$script:Lab3Gateway/$($State.UserId)/$FolderName/images"
    $codeOutput = & curl.exe --connect-timeout 5 --max-time 45 -sS `
      -D $headersPath -o $bodyPath -w "%{http_code}" -X POST $uri `
      -H "Host: storage.localhost" -H "Authorization: Bearer $Token" `
      -F "file=@$imagePath;filename=$Name" -F "name=$Name"
    $curlExitCode = $LASTEXITCODE
    if ($curlExitCode -ne 0) {
      $response = if (Test-Path $bodyPath) { Get-Content $bodyPath -Raw } else { "" }
      throw "Upload request failed (curl exit code $curlExitCode). Response: $response"
    }
    $statusCode = ($codeOutput | Out-String).Trim()
    if ($statusCode -ne "201") {
      $response = if (Test-Path $bodyPath) { Get-Content $bodyPath -Raw } else { "" }
      throw "Upload returned HTTP $statusCode. Response: $response"
    }
    $headerText = Get-Content $headersPath -Raw
    $sagaId = ([regex]::Match($headerText, "(?im)^X-Saga-Id:\s*(.+)\r?$")).Groups[1].Value.Trim()
    $response = Get-Content $bodyPath -Raw | ConvertFrom-Json
    if (-not $sagaId) {
      $sagaId = $response.saga_id
    }
    if (-not $sagaId) {
      throw "Upload response did not contain a saga ID."
    }
    return [pscustomobject]@{SagaId=$sagaId;ImageId=$response.id;Name=$Name}
  }
  finally {
    Remove-Item -LiteralPath $headersPath,$bodyPath -Force -ErrorAction SilentlyContinue
  }
}

function Get-Lab3Saga {
  param($State,[string]$Token,[string]$SagaId)
  return Invoke-Lab3Api -Service storage -Method GET -Path "/sagas/$SagaId" -Token $Token
}

function Get-Lab3Listing {
  param($State,[string]$Token,[string]$FolderName)
  if (-not $FolderName) {
    $FolderName = $State.FolderName
  }
  return Invoke-Lab3Api -Service catalog -Method GET `
    -Path "/$($State.UserId)/$FolderName" -Token $Token
}

function Wait-Lab3SagaStatus {
  param($State,[string]$Token,[string]$SagaId,[string]$ExpectedStatus,[int]$TimeoutSeconds=120)
  $deadline = (Get-Date).AddSeconds($TimeoutSeconds)
  do {
    $saga = Get-Lab3Saga $State $Token $SagaId
    if ($saga.status -eq $ExpectedStatus) {
      return $saga
    }
    if ($saga.status -in @("COMPLETED","COMPENSATED","FAILED") -and $saga.status -ne $ExpectedStatus) {
      throw "Saga $SagaId reached unexpected status $($saga.status); expected $ExpectedStatus."
    }
    Start-Sleep -Seconds 2
  } while ((Get-Date) -lt $deadline)
  throw "Timed out waiting for saga $SagaId to reach $ExpectedStatus."
}

function Set-Lab3ConsumerMode {
  param([string]$Mode,[int]$MaxRetries=5)
  $env:LAB3_CONSUMER_FAIL_MODE = $Mode
  $env:LAB3_CONSUMER_MAX_RETRIES = [string]$MaxRetries
  Push-Location $script:Lab3Root
  try {
    & $env:ComSpec /d /s /c "docker compose -f docker-compose.yml -f docker-compose.lab3-test.yml up -d --no-deps --force-recreate catalog 1>nul 2>nul"
    if ($LASTEXITCODE -ne 0) {
      throw "Could not recreate Catalog with the requested test mode."
    }
  }
  finally {
    Pop-Location
  }
  $deadline = (Get-Date).AddSeconds(90)
  do {
    try {
      Invoke-Lab3Api -Service catalog -Method GET -Path "/healthz" | Out-Null
      return
    }
    catch {
      Start-Sleep -Seconds 2
    }
  } while ((Get-Date) -lt $deadline)
  throw "Catalog did not become healthy after changing consumer mode."
}

function Get-Lab3ContainerEnv {
  param([string]$Service,[string]$Name)
  Push-Location $script:Lab3Root
  try {
    $id = (& docker compose ps -q $Service | Out-String).Trim()
    if (-not $id) {
      throw "Container for service $Service is not running."
    }
    $values = & docker inspect --format '{{range .Config.Env}}{{println .}}{{end}}' $id
    $line = $values | Where-Object { $_ -like "$Name=*" } | Select-Object -First 1
    if (-not $line) {
      throw "Environment variable $Name is missing from service $Service."
    }
    return $line.Substring($Name.Length + 1)
  }
  finally {
    Pop-Location
  }
}

function Convert-Lab3DurationToSeconds {
  param([string]$Duration)
  $pattern = [regex]'(?<value>\d+(?:\.\d+)?)(?<unit>ns|us|ms|s|m|h)'
  $matches = $pattern.Matches($Duration)
  if ($matches.Count -eq 0) {
    throw "Cannot parse Go duration: $Duration"
  }
  $seconds = 0.0
  foreach ($match in $matches) {
    $value = [double]::Parse($match.Groups["value"].Value,[Globalization.CultureInfo]::InvariantCulture)
    switch ($match.Groups["unit"].Value) {
      "h" {$seconds += $value * 3600}
      "m" {$seconds += $value * 60}
      "s" {$seconds += $value}
      "ms" {$seconds += $value / 1000}
      "us" {$seconds += $value / 1000000}
      "ns" {$seconds += $value / 1000000000}
    }
  }
  return [int][math]::Ceiling($seconds)
}

function Get-Lab3DlqCount {
  Push-Location $script:Lab3Root
  try {
    $output = & docker compose exec -T rabbitmq rabbitmqctl list_queues name messages_ready
    if ($LASTEXITCODE -ne 0) {
      throw "Could not read RabbitMQ queue counts."
    }
    $line = $output | Where-Object { $_ -match '^catalog\.image-events\.dlq\s+(\d+)' } | Select-Object -First 1
    if (-not $line) {
      throw "The Catalog DLQ was not found in RabbitMQ."
    }
    return [int]([regex]::Match($line,'\s(\d+)$')).Groups[1].Value
  }
  finally {
    Pop-Location
  }
}

function Wait-Lab3DlqIncrease {
  param([int]$PreviousCount,[int]$TimeoutSeconds=90)
  $deadline = (Get-Date).AddSeconds($TimeoutSeconds)
  do {
    $count = Get-Lab3DlqCount
    if ($count -gt $PreviousCount) {
      return $count
    }
    Start-Sleep -Seconds 2
  } while ((Get-Date) -lt $deadline)
  throw "The Catalog DLQ count did not increase."
}
