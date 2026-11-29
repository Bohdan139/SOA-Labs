package a2a

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTaskOwnershipAndDuplicateIDs(t *testing.T) {
	const taskID = "owner-task"
	agent := NewAgent("producer")
	if _, created := agent.Tasks.CreateIfAbsent(taskID, map[string]any{"role": "user"}); !created {
		t.Fatal("expected initial task creation to succeed")
	}
	agent.taskOwners[taskID] = sha256.Sum256([]byte("owner-token"))

	if _, err := agent.getTask(json.RawMessage(`{"id":"owner-task"}`), "other-token"); err == nil {
		t.Fatal("expected another token to be denied access to the task")
	}
	if _, err := agent.getTask(json.RawMessage(`{"id":"owner-task"}`), "owner-token"); err != nil {
		t.Fatalf("expected task owner to read the task: %v", err)
	}
	if _, created := agent.Tasks.CreateIfAbsent(taskID, map[string]any{"role": "user"}); created {
		t.Fatal("expected duplicate task ID to be rejected")
	}
}

func callA2ARPC(t *testing.T, endpoint, token string, request map[string]any) jsonRPCResponse {
	t.Helper()
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	httpRequest, err := http.NewRequest(http.MethodPost, endpoint+"/", strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	httpRequest.Header.Set("Authorization", "Bearer "+token)
	httpRequest.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(httpRequest)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("unexpected A2A HTTP status %d: %s", response.StatusCode, body)
	}
	var result jsonRPCResponse
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if result.Error != nil {
		t.Fatalf("unexpected JSON-RPC error %d: %s", result.Error.Code, result.Error.Message)
	}
	return result
}

func taskFromRPC(t *testing.T, response jsonRPCResponse) Task {
	t.Helper()
	var task Task
	if err := json.Unmarshal(response.Result, &task); err != nil {
		t.Fatal(err)
	}
	return task
}

func waitForA2ATask(t *testing.T, endpoint, token, id string) Task {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		response := callA2ARPC(t, endpoint, token, map[string]any{
			"jsonrpc": "2.0", "id": "get-task", "method": "tasks/get",
			"params": map[string]any{"id": id},
		})
		task := taskFromRPC(t, response)
		if task.Status.State == "completed" || task.Status.State == "failed" {
			return task
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for A2A task")
	return Task{}
}

func TestJSONRPCConsumerVerifiesCompletedStorageSaga(t *testing.T) {
	const token = "test-token"
	iam := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer iam.Close()

	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/sagas/saga-1" || r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unexpected saga request", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"saga_id":"saga-1","image_id":"image-1","user_id":"user1","status":"COMPLETED"}`))
	}))
	defer storage.Close()

	catalog := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user1/Lab3" || r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unexpected catalog request", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"folders":[],"items":[{"id":"image-1","name":"test.jpg"}]}`))
	}))
	defer catalog.Close()

	t.Setenv("IAM_VERIFY_URL", iam.URL+"/verify")
	t.Setenv("STORAGE_URL", storage.URL)
	t.Setenv("CATALOG_URL", catalog.URL)
	agent := NewAgent("consumer")
	server := httptest.NewServer(agent.Handler())
	defer server.Close()

	input, _ := json.Marshal(verifyTaskInput{
		UserID: "user1", SagaID: "saga-1", ImageID: "image-1", FolderPath: "Lab3",
	})
	response := callA2ARPC(t, server.URL, token, map[string]any{
		"jsonrpc": "2.0", "id": "send-task", "method": "tasks/send",
		"params": map[string]any{
			"id": "verify-task-1",
			"message": map[string]any{
				"role": "user", "parts": []any{map[string]any{"text": string(input)}},
				"metadata": map[string]any{"skill_id": "verify-image-upload"},
			},
		},
	})
	initial := taskFromRPC(t, response)
	if initial.Status.State != "working" {
		t.Fatalf("expected task to start working, got %q", initial.Status.State)
	}

	task := waitForA2ATask(t, server.URL, token, initial.ID)
	if task.Status.State != "completed" {
		t.Fatalf("consumer task failed: %s", task.Status.Message)
	}
	if len(task.Artifacts) != 1 || task.Artifacts[0]["name"] != "catalog-verification" {
		t.Fatalf("unexpected consumer artifacts: %#v", task.Artifacts)
	}
}

func TestProducerSkillsUploadAndGetSaga(t *testing.T) {
	const token = "test-token"
	iam := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer iam.Close()

	var uploaded bool
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "missing bearer token", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/sagas/saga-1" {
			_, _ = w.Write([]byte(`{"saga_id":"saga-1","image_id":"image-1","user_id":"user1","status":"COMPLETED"}`))
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/user1/Lab3/images" {
			http.Error(w, "unexpected Storage request", http.StatusBadRequest)
			return
		}
		reader, err := r.MultipartReader()
		if err != nil {
			http.Error(w, "expected multipart upload", http.StatusBadRequest)
			return
		}
		var fileSeen, nameSeen bool
		for {
			part, err := reader.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				http.Error(w, "invalid multipart upload", http.StatusBadRequest)
				return
			}
			data, _ := io.ReadAll(part)
			if part.FormName() == "file" && len(data) > 0 {
				fileSeen = true
			}
			if part.FormName() == "name" && string(data) == "a2a-test.jpg" {
				nameSeen = true
			}
		}
		if !fileSeen || !nameSeen {
			http.Error(w, "missing upload data", http.StatusBadRequest)
			return
		}
		uploaded = true
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"image-1","saga_id":"saga-1","name":"a2a-test.jpg"}`))
	}))
	defer storage.Close()

	var consumerCalled bool
	consumer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "missing forwarded token", http.StatusUnauthorized)
			return
		}
		var request jsonRPCRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "invalid JSON-RPC", http.StatusBadRequest)
			return
		}
		if request.Method != "tasks/send" {
			http.Error(w, "unexpected A2A method", http.StatusBadRequest)
			return
		}
		var params struct {
			Message map[string]any `json:"message"`
		}
		if err := json.Unmarshal(request.Params, &params); err != nil {
			http.Error(w, "invalid task params", http.StatusBadRequest)
			return
		}
		metadata, _ := params.Message["metadata"].(map[string]any)
		if metadata["skill_id"] != "verify-image-upload" {
			http.Error(w, "wrong consumer skill", http.StatusBadRequest)
			return
		}
		consumerCalled = true
		task := Task{
			ID: "verify-saga-1", Status: TaskStatus{State: "completed"},
			Artifacts: []map[string]any{{"name": "catalog-verification", "parts": []any{map[string]any{"ok": true}}}},
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": task})
	}))
	defer consumer.Close()

	t.Setenv("IAM_VERIFY_URL", iam.URL+"/verify")
	t.Setenv("STORAGE_URL", storage.URL)
	t.Setenv("A2A_CONSUMER_URL", consumer.URL)
	producer := NewAgent("producer")
	server := httptest.NewServer(producer.Handler())
	defer server.Close()

	input, _ := json.Marshal(uploadTaskInput{
		UserID: "user1", FolderPath: "Lab3", Name: "a2a-test.jpg",
		ImageBase64: base64.StdEncoding.EncodeToString([]byte("test image bytes")),
	})
	response := callA2ARPC(t, server.URL, token, map[string]any{
		"jsonrpc": "2.0", "id": "send-upload", "method": "tasks/send",
		"params": map[string]any{
			"id": "upload-task-1",
			"message": map[string]any{
				"role": "user", "parts": []any{map[string]any{"text": string(input)}},
				"metadata": map[string]any{"skill_id": "initiate-image-operation"},
			},
		},
	})
	initial := taskFromRPC(t, response)
	task := waitForA2ATask(t, server.URL, token, initial.ID)
	if task.Status.State != "completed" {
		t.Fatalf("producer task failed: %s", task.Status.Message)
	}
	if !uploaded || !consumerCalled {
		t.Fatalf("expected Storage upload and A2A Consumer call (uploaded=%v, consumer=%v)", uploaded, consumerCalled)
	}
	if len(task.Artifacts) != 2 || task.Artifacts[0]["name"] != "storage-upload" || task.Artifacts[1]["name"] != "catalog-verification" {
		t.Fatalf("unexpected Producer artifacts: %#v", task.Artifacts)
	}

	sagaInput, _ := json.Marshal(map[string]string{"user_id": "user1", "saga_id": "saga-1"})
	sagaResponse := callA2ARPC(t, server.URL, token, map[string]any{
		"jsonrpc": "2.0", "id": "get-saga", "method": "tasks/send",
		"params": map[string]any{
			"id": "saga-task-1",
			"message": map[string]any{
				"role": "user", "parts": []any{map[string]any{"text": string(sagaInput)}},
				"metadata": map[string]any{"skill_id": "get-saga-state"},
			},
		},
	})
	sagaTask := waitForA2ATask(t, server.URL, token, taskFromRPC(t, sagaResponse).ID)
	if sagaTask.Status.State != "completed" || len(sagaTask.Artifacts) != 1 || sagaTask.Artifacts[0]["name"] != "saga-state" {
		t.Fatalf("get-saga-state skill failed: %#v", sagaTask)
	}
}
