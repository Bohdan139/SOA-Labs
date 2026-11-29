# Lab 4 components

## Function Calling

Without an `LLM_API_KEY`, the agent uses a local mock response and performs no token-consuming API call.

Run the HTTP service:

```powershell
python ai-protocols/function_calling.py --serve
Invoke-RestMethod -Uri http://127.0.0.1:8091/run -Method Post -ContentType application/json -Body '{"prompt":"Ensure folder Lab exists","user_id":"user1"}'
```

The real client is OpenAI-compatible and uses `LLM_API_KEY`, `LLM_BASE_URL`, and `LLM_MODEL`.
Limits are configured by `MAX_TOOL_STEPS`, `MAX_TOKENS_PER_REQUEST`, and `MAX_SESSION_TOKENS`.

## MCP

HTTP transport:

```powershell
$env:MCP_TRANSPORT="http"
python ai-protocols/mcp_server.py
npx @modelcontextprotocol/inspector
```

In MCP Inspector, connect to `Streamable HTTP` and enter `http://localhost:8090/mcp`.

Stdio transport:

```powershell
$env:MCP_TRANSPORT="stdio"
python ai-protocols/mcp_server.py
```

The server exposes guarded `catalog_*` and `storage_get_saga` tools, catalog/saga resources, and the `ensure-user-folder` prompt.

## A2A

Run Producer and Consumer separately:

```powershell
python ai-protocols/a2a_agents.py --role producer
python ai-protocols/a2a_agents.py --role consumer
```

Producer:

```powershell
Invoke-RestMethod http://127.0.0.1:8081/.well-known/agent.json
Invoke-RestMethod -Uri http://127.0.0.1:8081/tasks/send -Method Post -ContentType application/json -Body '{"message":{"text":"process image"} }'
```

Consumer exposes the same Agent Card and task endpoints on port `8080` in Docker.

## Tests

```powershell
python -m unittest discover -s ai-protocols -p "test_*.py" -v
```
