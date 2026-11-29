package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"time"

	"ai-protocols/internal/core"
	"ai-protocols/internal/functioncalling"
)

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func main() {
	api := core.NewAPIClient(
		env("CATALOG_URL", "http://catalog.localhost"),
		env("STORAGE_URL", "http://storage.localhost"),
		env("IAM_VERIFY_URL", ""),
	)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("POST /run", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 16384)
		var input struct {
			Prompt string `json:"prompt"`
			UserID string `json:"user_id"`
			Token  string `json:"token"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
			return
		}
		var llm functioncalling.LLMClient
		if key := os.Getenv("LLM_API_KEY"); key != "" {
			llm = &functioncalling.OpenAIClient{
				BaseURL: env("LLM_BASE_URL", "https://api.openai.com/v1"),
				APIKey:  key,
				Model:   env("LLM_MODEL", "gpt-4o-mini"),
				Client:  &http.Client{Timeout: 60 * time.Second},
			}
		} else {
			llm = &functioncalling.MockClient{}
		}
		engine := &functioncalling.Engine{
			API: api, LLM: llm, Token: input.Token,
			MaxSteps:         core.EnvInt("MAX_TOOL_STEPS", 8),
			MaxRequestTokens: core.EnvInt("MAX_TOKENS_PER_REQUEST", 8000),
			MaxSessionTokens: core.EnvInt("MAX_SESSION_TOKENS", 20000),
		}
		result, err := engine.Run(context.Background(), "For user "+input.UserID+": "+input.Prompt)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, result)
	})
	port := env("AGENT_FC_PORT", "8091")
	log.Printf("Function Calling server listening on :%s", port)
	log.Fatal(http.ListenAndServe("0.0.0.0:"+port, mux))
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
