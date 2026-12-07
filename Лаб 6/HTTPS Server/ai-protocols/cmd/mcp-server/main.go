package main

import (
	"bufio"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strings"

	"ai-protocols/internal/core"
	"ai-protocols/internal/mcp"
)

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func server() *mcp.Server {
	return &mcp.Server{
		API:              core.NewAPIClient(env("CATALOG_URL", "http://catalog.localhost"), env("STORAGE_URL", "http://storage.localhost"), ""),
		MaxResponseBytes: core.EnvInt("MCP_MAX_RESPONSE_BYTES", 65536),
	}
}

func main() {
	mcpServer := server()
	if env("MCP_TRANSPORT", "http") == "stdio" {
		scanner := bufio.NewScanner(os.Stdin)
		scanner.Buffer(make([]byte, 1024), 65536)
		writer := bufio.NewWriter(os.Stdout)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			var request map[string]any
			if err := json.Unmarshal([]byte(line), &request); err != nil {
				json.NewEncoder(writer).Encode(map[string]any{"jsonrpc": "2.0", "id": nil, "error": map[string]any{"code": -32700, "message": err.Error()}})
				writer.Flush()
				continue
			}
			json.NewEncoder(writer).Encode(mcpServer.Handle(request, ""))
			writer.Flush()
		}
		return
	}
	port := env("MCP_PORT", "8090")
	http.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"ok"}`))
	})
	http.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16384)
		var request map[string]any
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			writeError(w, -32700, "invalid JSON")
			return
		}
		response := mcpServer.Handle(request, r.Header.Get("Authorization"))
		writeJSON(w, http.StatusOK, response)
	})
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
		} else {
			http.NotFound(w, r)
		}
	})
	log.Printf("MCP HTTP server listening on :%s", port)
	log.Fatal(http.ListenAndServe("0.0.0.0:"+port, nil))
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, code int, message string) {
	writeJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": nil, "error": map[string]any{"code": code, "message": message}})
}
