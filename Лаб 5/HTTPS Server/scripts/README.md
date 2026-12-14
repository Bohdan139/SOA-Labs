# Lab 3 test scripts

Run all commands from the repository root in PowerShell.

## Lab administrator account

- Email: `admin@example.com`
- Password: `Admin123!`
- Login endpoint: `http://127.0.0.1/login`
- Admin users endpoint: `http://127.0.0.1/admin/users`

Use the `Host: auth.localhost` header for direct requests to the IAM service.

1. Start the Docker Compose stack and configure `.env`.
2. Run `.\scripts\init-lab3.ps1` once. It creates a test account, the `Lab3` folder, and an initial image.
3. Run any test script; each test signs in as the account created by initialization.

Available tests:

- `.\scripts\create-folder-with-image.ps1` creates a new folder and uploads `test-image.jpg`. An optional name can be supplied: `.\scripts\create-folder-with-image.ps1 -FolderName "MyFolder"`.
- `.\scripts\test-happy-path.ps1` waits for `COMPLETED`, checks the Catalog item, downloads the image, and compares its SHA-256 hash.
- `.\scripts\test-dlq-compensation.ps1` temporarily enables controlled failures in Catalog, checks bounded retries and DLQ compensation, then restores normal consumer mode.
- `.\scripts\test-timeout-compensation.ps1` sets Catalog to `CONSUMER_FAIL_MODE=ignore`, delays upload-event processing past the Storage saga timeout, verifies compensation and Catalog cleanup, and restores normal consumer mode.

The shared account state is stored in `%LOCALAPPDATA%\HTTP-MicroServer\lab3-state.json`. Its generated password is protected with the current Windows user's DPAPI and is not written to the repository.

The DLQ and timeout scripts recreate Catalog using `docker-compose.lab3-test.yml`. They restore `CONSUMER_FAIL_MODE=off` when finished. If a script is interrupted before cleanup, run:

```powershell
docker compose -f docker-compose.yml -f docker-compose.lab3-test.yml up -d --force-recreate catalog
```

By default this override starts Catalog with consumer failures disabled.

## Lab 4 protocol integration tests

Run `scripts/init-lab3.ps1` first. The protocol tests reuse its account and `Lab3` folder. Function Calling and MCP only read the Catalog; the A2A test uploads a uniquely named copy of `test-image.jpg` and leaves it in `Lab3` for inspection.

Start the protocol services:

```powershell
docker compose --env-file .env up -d --build agent-fc mcp-server a2a-producer a2a-consumer
```

Run each real-service test independently:

```powershell
.\scripts\test-lab4-function-calling.ps1
.\scripts\test-lab4-mcp.ps1
.\scripts\test-lab4-a2a.ps1
```

Function Calling requires a configured `LLM_API_KEY` and verifies an LLM tool-call round trip. MCP prints the `tools/list` response, confirms `catalog_list_folder` is advertised, and reads the initialized user's Catalog folder. A2A uses the standard JSON-RPC `tasks/send` and `tasks/get` methods: Producer uploads through Storage, Storage publishes `image.uploaded` to RabbitMQ, and Consumer verifies the completed saga and Catalog item. The A2A Consumer is exposed on `127.0.0.1:8082` for local inspection only.
