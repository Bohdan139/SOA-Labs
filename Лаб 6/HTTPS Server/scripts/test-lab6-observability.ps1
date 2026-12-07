param(
    [switch]$StartStack
)

$ErrorActionPreference = "Stop"
$root = Split-Path -Parent $PSScriptRoot
Set-Location $root

if ($StartStack) {
    docker compose up -d --build iam catalog storage prometheus grafana loki promtail jaeger otel-collector alertmanager n8n
    if ($LASTEXITCODE -ne 0) { throw "Docker Compose failed" }
}

function Assert-HttpOk {
    param([string]$Name, [string]$Uri, [hashtable]$Headers = @{})
    try {
        $response = Invoke-WebRequest -Uri $Uri -Headers $Headers -TimeoutSec 10 -UseBasicParsing
        if ($response.StatusCode -ge 400) { throw "$Name returned HTTP $($response.StatusCode)" }
        Write-Host "[OK] $Name - $Uri"
    } catch {
        throw "[FAIL] $Name - $Uri - $($_.Exception.Message)"
    }
}

Assert-HttpOk "Prometheus" "http://127.0.0.1:9090/-/ready"
Assert-HttpOk "Grafana" "http://127.0.0.1:3000/api/health"
Assert-HttpOk "Loki" "http://127.0.0.1:3100/ready"
Assert-HttpOk "Jaeger" "http://127.0.0.1:16686/"
Assert-HttpOk "Alertmanager" "http://127.0.0.1:9093/-/ready"
Assert-HttpOk "n8n" "http://127.0.0.1:5678/"

Assert-HttpOk "IAM metrics" "http://127.0.0.1/metrics" @{ Host = "auth.localhost" }
Assert-HttpOk "Catalog metrics" "http://127.0.0.1/metrics" @{ Host = "catalog.localhost" }
Assert-HttpOk "Storage metrics" "http://127.0.0.1/metrics" @{ Host = "storage.localhost" }

$prometheusQuery = Invoke-RestMethod -Uri "http://127.0.0.1:9090/api/v1/query" -Body @{ query = "up" } -Method Get
if (-not $prometheusQuery.data.result -or $prometheusQuery.data.result.Count -eq 0) {
    throw "Prometheus returned no targets"
}

Write-Host "[OK] Prometheus targets: $($prometheusQuery.data.result.Count)"
