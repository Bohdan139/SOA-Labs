package a2a

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAgentCardAndTaskLifecycle(t *testing.T) {
	t.Setenv("A2A_PORT", "8080")
	t.Setenv("A2A_PUBLIC_URL", "http://127.0.0.1:8080")
	producer := NewAgent("producer")
	consumer := NewAgent("consumer")

	if producer.Card["name"] != "storage-a2a-producer" {
		t.Fatal("invalid producer card")
	}
	if consumer.Card["name"] != "catalog-a2a-consumer" {
		t.Fatal("invalid consumer card")
	}
	if _, ok := producer.Card["skills"].([]map[string]any); !ok {
		t.Fatal("producer skills missing")
	}

	task := consumer.Tasks.Create("task-1", map[string]any{"role": "user", "content": "process image"})
	consumer.Tasks.Transition(task.ID, "working", "", nil)
	consumer.Tasks.Transition(task.ID, "completed", "", []map[string]any{{"name": "result"}})
	result, ok := consumer.Tasks.Get("task-1")
	if !ok || result.Status.State != "completed" {
		t.Fatalf("unexpected task: %#v", result)
	}
}

func TestAgentHTTPCardAndTask(t *testing.T) {
	t.Setenv("A2A_ROLE", "consumer")
	t.Setenv("A2A_PORT", "8080")
	agent := NewAgent("consumer")
	server := httptest.NewServer(agent.Handler())
	defer server.Close()

	response, err := http.Get(server.URL + "/.well-known/agent.json")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("card status: %d", response.StatusCode)
	}
}
