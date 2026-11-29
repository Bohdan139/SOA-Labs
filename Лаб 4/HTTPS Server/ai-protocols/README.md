# Lab 4 components (Go implementation)

## Function Calling

Without an `LLM_API_KEY`, the agent uses a local mock response and performs no token-consuming API call.

Run through Docker:

```powershell
docker compose up -d --build agent-fc
Invoke-RestMethod -Uri http://127.0.0.1:8091/run -Method Post -ContentType application/json -Body '{"prompt":"Ensure folder Lab exists","user_id":"user1","token":"JWT"}'
```

The real client is OpenAI-compatible and uses `LLM_API_KEY`, `LLM_BASE_URL`, and `LLM_MODEL`.
Limits are configured by `MAX_TOOL_STEPS`, `MAX_TOKENS_PER_REQUEST`, and `MAX_SESSION_TOKENS`.

## MCP

HTTP transport:

```powershell
docker compose up -d --build mcp-server
npx @modelcontextprotocol/inspector
```

In MCP Inspector, connect to `Streamable HTTP` and enter `http://localhost:8090/mcp`.

Stdio transport:

Set `MCP_TRANSPORT=stdio` and run the local binary from the `ai-protocols` module.

The server exposes guarded `catalog_*` and `storage_get_saga` tools, catalog/saga resources, and the `ensure-user-folder` prompt.

## A2A

Run Producer and Consumer separately:

```powershell
docker compose up -d --build a2a-producer a2a-consumer
```

Producer is available at `http://127.0.0.1:8081`; Consumer is available at `http://127.0.0.1:8082` for local task/result inspection.

```powershell
Invoke-RestMethod http://127.0.0.1:8081/.well-known/agent.json
Invoke-RestMethod -Uri http://127.0.0.1:8081/tasks/send -Method Post -ContentType application/json -Body '{"message":{"text":"process image"} }'
```

The Consumer exposes the same Agent Card and task endpoints on host port `8082` (container port `8080`).

## Tests

```powershell
cd ai-protocols
go test ./...
```
