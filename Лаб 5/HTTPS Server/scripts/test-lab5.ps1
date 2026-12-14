param(
    [Parameter(Mandatory = $true)]
    [string]$Token,

    [string]$ReadOnlyToken = "",
    [string]$CatalogUrl = "http://catalog.localhost",
    [string]$AllowedOrigin = "https://cad.kpi.ua"
)

$ErrorActionPreference = "Stop"
$Token = $Token.Trim()
$ReadOnlyToken = $ReadOnlyToken.Trim()

function Invoke-TestRequest {
    param(
        [string]$Method,
        [string]$Uri,
        [string]$Authorization = "",
        [string]$Origin = "",
        [string]$Body = ""
    )

    $headers = @{}
    if ($Authorization) {
        $headers["Authorization"] = "Bearer $Authorization"
    }
    if ($Origin) {
        $headers["Origin"] = $Origin
    }

    $hostName = ([Uri]$Uri).Host
    $arguments = @(
        "-sS",
        "--resolve", "$hostName`:80:127.0.0.1",
        "-o", "NUL",
        "-w", "%{http_code}",
        "-X", $Method
    )
    foreach ($name in $headers.Keys) {
        $arguments += @("-H", "$name`: $($headers[$name])")
    }
    $bodyFile = ""
    if ($Body) {
        $bodyFile = [IO.Path]::GetTempFileName()
        [IO.File]::WriteAllText($bodyFile, $Body, [Text.UTF8Encoding]::new($false))
        $arguments += @("-H", "Content-Type: application/json", "--data-binary", "@$bodyFile")
    }
    $arguments += $Uri
    try {
        return [int](curl.exe @arguments)
    }
    finally {
        if ($bodyFile) {
            Remove-Item -Force $bodyFile
        }
    }
}

function Assert-Status {
    param([int]$Actual, [int]$Expected, [string]$Name)
    if ($Actual -ne $Expected) {
        throw "${Name}: expected HTTP $Expected, got HTTP $Actual"
    }
    Write-Host "PASS: $Name (HTTP $Actual)"
}

function Get-Subject {
    param([string]$Jwt)
    $payload = $Jwt.Split(".")[1].Replace("-", "+").Replace("_", "/")
    switch ($payload.Length % 4) {
        2 { $payload += "==" }
        3 { $payload += "=" }
    }
    $json = [Text.Encoding]::UTF8.GetString([Convert]::FromBase64String($payload))
    return ($json | ConvertFrom-Json).sub
}

$subject = Get-Subject $Token

Assert-Status (Invoke-TestRequest -Method GET -Uri "$CatalogUrl/$subject") 401 "request without token"

if ($ReadOnlyToken) {
    $readSubject = Get-Subject $ReadOnlyToken
    $forbiddenBody = @{ name = "Forbidden" } | ConvertTo-Json -Compress
    $status = Invoke-TestRequest -Method POST -Uri "$CatalogUrl/$readSubject" `
        -Authorization $ReadOnlyToken -Body $forbiddenBody
    Assert-Status $status 403 "catalog:write scope is required for POST"
}

$folderName = "Lab5-" + [Guid]::NewGuid().ToString("N").Substring(0, 8)
$folderBody = @{ name = $folderName } | ConvertTo-Json -Compress
$status = Invoke-TestRequest -Method POST -Uri "$CatalogUrl/$subject" `
    -Authorization $Token -Body $folderBody
Assert-Status $status 201 "catalog:write token can create a folder"

$catalogHost = ([Uri]$CatalogUrl).Host
$preflight = curl.exe -sS --resolve "$catalogHost`:80:127.0.0.1" -o NUL -w "%{http_code}" -X OPTIONS `
    -H "Origin: $AllowedOrigin" `
    -H "Access-Control-Request-Method: POST" `
    -H "Access-Control-Request-Headers: authorization,content-type" `
    "$CatalogUrl/$subject"
Assert-Status ([int]$preflight) 204 "CORS preflight from cad.kpi.ua"

$foreignStatus = curl.exe -sS --resolve "$catalogHost`:80:127.0.0.1" -o NUL -w "%{http_code}" -X OPTIONS `
    -H "Origin: https://evil.example" `
    -H "Access-Control-Request-Method: GET" `
    "$CatalogUrl/$subject"
Assert-Status ([int]$foreignStatus) 403 "CORS preflight from foreign origin"

Write-Host "Lab 5 checks completed."
