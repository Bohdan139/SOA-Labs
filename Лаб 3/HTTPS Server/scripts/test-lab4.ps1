$ErrorActionPreference = "Stop"

Write-Host "Running Lab 4 Python tests..."
python -m unittest discover -s ai-protocols -p "test_*.py" -v
if ($LASTEXITCODE -ne 0) { throw "Lab 4 tests failed" }

Write-Host "Validating Docker Compose..."
docker compose --env-file .env.example config --quiet
if ($LASTEXITCODE -ne 0) { throw "Docker Compose validation failed" }

Write-Host "Lab 4 validation completed."
