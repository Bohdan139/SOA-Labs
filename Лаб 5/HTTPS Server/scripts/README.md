# Lab 3 test scripts

Run all commands from the repository root in PowerShell.

## Keycloak access token

The old IAM `/login`, `/register`, and `/admin/users` endpoints are no longer available. Authenticate through Keycloak using the Postman collection's Authorization Code + PKCE flow. For the Lab 3/4 scripts, request all four API scopes:

```text
openid profile email catalog:read catalog:write storage:read storage:write
```

The scripts prompt for the access token using secure input. The realm's `lab5-user` can be used, or use another Keycloak user with the required client scopes.

1. Start the Docker Compose stack and configure `.env`.
2. Obtain an access token in Postman and run `.\scripts\init-lab3.ps1`; paste the token when securely prompted. The script validates it, creates a uniquely named folder for the current user, uploads an initial image, and stores the test state locally.
3. Run any test script; paste a fresh access token when prompted. Tokens are not saved to the state file.

Available tests:

- `.\scripts\create-folder-with-image.ps1` creates a new folder and uploads `test-image.jpg`. An optional name can be supplied: `.\scripts\create-folder-with-image.ps1 -FolderName "MyFolder"`.
- `.\scripts\test-happy-path.ps1` waits for `COMPLETED`, checks the Catalog item, downloads the image, and compares its SHA-256 hash.
- `.\scripts\test-dlq-compensation.ps1` temporarily enables controlled failures in Catalog, checks bounded retries and DLQ compensation, then restores normal consumer mode.
- `.\scripts\test-timeout-compensation.ps1` sets Catalog to `CONSUMER_FAIL_MODE=ignore`, delays upload-event processing past the Storage saga timeout, verifies compensation and Catalog cleanup, and restores normal consumer mode.

The test state is stored in `%LOCALAPPDATA%\HTTP-MicroServer\lab3-state.json`. It contains the user and test resource IDs, but no access token, password, or other credentials.

The DLQ and timeout scripts recreate Catalog using `docker-compose.lab3-test.yml`. They restore `CONSUMER_FAIL_MODE=off` when finished. If a script is interrupted before cleanup, run:

```powershell
docker compose -f docker-compose.yml -f docker-compose.lab3-test.yml up -d --force-recreate catalog
```

By default this override starts Catalog with consumer failures disabled.

## Lab 4 protocol integration tests

Run `scripts/init-lab3.ps1` first. The protocol tests reuse its user ID and uniquely named folder. Function Calling and MCP only read the Catalog; the A2A test uploads a uniquely named copy of `test-image.jpg` and leaves it in that folder for inspection.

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
