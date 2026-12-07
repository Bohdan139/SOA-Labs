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

Both agents publish Agent Cards. Producer's JSON-RPC endpoint is `http://127.0.0.1:8081/`; Consumer is exposed on `http://127.0.0.1:8082/` for local task/result inspection. The agents support JSON-RPC `tasks/send` and `tasks/get` with Bearer authentication. Skills are selected through the A2A message metadata field `skill_id`.

```powershell
Invoke-RestMethod http://127.0.0.1:8081/.well-known/agent.json
```

`initiate-image-operation` uploads the supplied Base64 image through Storage. Storage publishes the real `image.uploaded` event to RabbitMQ; the A2A Consumer then waits for the saga and verifies the Catalog item. `get-saga-state` returns an existing saga for the authenticated user. Run `scripts/test-lab4-a2a.ps1` for an end-to-end example using the Lab 3 test account and image.

## Tests

```powershell
cd ai-protocols
go test ./...
```
