package a2a

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"

	"ai-protocols/internal/core"
)

type TaskStatus struct {
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
}

type Task struct {
	ID        string           `json:"id"`
	Status    TaskStatus       `json:"status"`
	Messages  []map[string]any `json:"messages"`
	History   []map[string]any `json:"history"`
	Artifacts []map[string]any `json:"artifacts,omitempty"`
}

type TaskStore struct {
	mu    sync.Mutex
	tasks map[string]*Task
}

func NewTaskStore() *TaskStore {
	return &TaskStore{tasks: map[string]*Task{}}
}

func (s *TaskStore) Create(id string, message map[string]any) *Task {
	s.mu.Lock()
	defer s.mu.Unlock()
	task := &Task{
		ID: id, Status: TaskStatus{State: "submitted"},
		Messages: []map[string]any{message},
		History:  []map[string]any{{"state": "submitted", "at": time.Now().Unix()}},
	}
	s.tasks[id] = task
	return cloneTask(task)
}

func (s *TaskStore) CreateIfAbsent(id string, message map[string]any) (*Task, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.tasks[id]; exists {
		return nil, false
	}
	task := &Task{
		ID: id, Status: TaskStatus{State: "submitted"},
		Messages: []map[string]any{message},
		History:  []map[string]any{{"state": "submitted", "at": time.Now().Unix()}},
	}
	s.tasks[id] = task
	return cloneTask(task), true
}

func (s *TaskStore) Transition(id, state, message string, artifacts []map[string]any) (*Task, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	task, ok := s.tasks[id]
	if !ok {
		return nil, false
	}
	task.Status = TaskStatus{State: state, Message: message}
	task.History = append(task.History, map[string]any{"state": state, "at": time.Now().Unix()})
	if artifacts != nil {
		task.Artifacts = artifacts
	}
	return cloneTask(task), true
}

func (s *TaskStore) Get(id string) (*Task, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	task, ok := s.tasks[id]
	if !ok {
		return nil, false
	}
	return cloneTask(task), true
}

func cloneTask(task *Task) *Task {
	raw, _ := json.Marshal(task)
	var copied Task
	_ = json.Unmarshal(raw, &copied)
	return &copied
}

type Publisher struct {
	URL string
}

func (p *Publisher) Publish(routingKey string, payload map[string]any) bool {
	if p.URL == "" {
		return false
	}
	connection, err := amqp.Dial(p.URL)
	if err != nil {
		return false
	}
	defer connection.Close()
	channel, err := connection.Channel()
	if err != nil {
		return false
	}
	defer channel.Close()
	_ = channel.ExchangeDeclare("images", "topic", true, false, false, false, nil)
	body, _ := json.Marshal(payload)
	taskID, _ := payload["taskId"].(string)
	return channel.Publish("images", routingKey, false, false, amqp.Publishing{
		ContentType: "application/json", DeliveryMode: amqp.Persistent,
		MessageId: fmt.Sprintf("%d", time.Now().UnixNano()), CorrelationId: taskID, Body: body,
	}) == nil
}

type Agent struct {
	Role         string
	Card         map[string]any
	Tasks        *TaskStore
	API          *core.APIClient
	Publish      *Publisher
	taskOwners   map[string][32]byte
	taskOwnersMu sync.RWMutex
}

func NewAgent(role string) *Agent {
	port := env("A2A_PORT", "8080")
	publicURL := env("A2A_PUBLIC_URL", "http://0.0.0.0:"+port)
	var skills []map[string]any
	name, description := "", ""
	if role == "producer" {
		name = "storage-a2a-producer"
		description = "A2A producer for image uploads and saga operations"
		skills = []map[string]any{
			{
				"id": "initiate-image-operation", "name": "Upload an image",
				"description": "Uploads an image through Storage, then asks the Catalog agent to verify the RabbitMQ-backed upload saga.",
				"tags":        []string{"storage", "catalog", "saga", "producer"},
				"examples":    []string{"Upload the supplied image to the requested folder."},
				"inputModes":  []string{"application/json"}, "outputModes": []string{"application/json"},
			},
			{
				"id": "get-saga-state", "name": "Get upload saga state",
				"description": "Returns the state of an upload saga owned by the authenticated user.",
				"tags":        []string{"storage", "saga", "status"},
				"examples":    []string{"Get the state of the supplied saga ID."},
				"inputModes":  []string{"application/json"}, "outputModes": []string{"application/json"},
			},
		}
	} else {
		name = "catalog-a2a-consumer"
		description = "A2A consumer that verifies Catalog processing of Storage image events"
		skills = []map[string]any{
			{
				"id": "verify-image-upload", "name": "Verify image upload",
				"description": "Waits for the Storage saga and verifies that the Catalog consumer registered the uploaded image.",
				"tags":        []string{"catalog", "rabbitmq", "saga", "consumer"},
				"examples":    []string{"Verify the Catalog item created for the supplied upload saga."},
				"inputModes":  []string{"application/json"}, "outputModes": []string{"application/json"},
			},
		}
	}
	card := map[string]any{
		"name": name, "description": description, "url": publicURL,
		"protocolVersion": "0.3.0", "version": "1.0.0",
		"capabilities":      map[string]any{"streaming": false, "pushNotifications": false, "stateTransitionHistory": true},
		"authentication":    map[string]any{"schemes": []string{"Bearer"}},
		"defaultInputModes": []string{"application/json"}, "defaultOutputModes": []string{"application/json"},
		"skills": skills,
	}
	return &Agent{
		Role:       role,
		Card:       card,
		Tasks:      NewTaskStore(),
		API:        core.NewAPIClient(env("CATALOG_URL", "http://catalog.localhost"), env("STORAGE_URL", "http://storage.localhost"), os.Getenv("IAM_VERIFY_URL")),
		Publish:    &Publisher{URL: os.Getenv("RABBITMQ_URL")},
		taskOwners: make(map[string][32]byte),
	}
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func (a *Agent) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /", a.handleJSONRPC)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /.well-known/agent.json", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, a.Card) })
	mux.HandleFunc("GET /.well-known/agent-card.json", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, a.Card) })
	mux.HandleFunc("GET /tasks/{task_id}", func(w http.ResponseWriter, r *http.Request) {
		token, err := a.authenticate(r.Context(), r.Header.Get("Authorization"))
		if err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		id, err := core.ValidateID(r.PathValue("task_id"))
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		if !a.ownsTask(id, token) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "task not found"})
			return
		}
		task, ok := a.Tasks.Get(id)
		if !ok {
			writeJSON(w, 404, map[string]string{"error": "task not found"})
			return
		}
		writeJSON(w, 200, task)
	})
	mux.HandleFunc("POST /tasks", a.postTask)
	mux.HandleFunc("POST /tasks/send", a.postTask)
	return mux
}

func (a *Agent) postTask(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 65536)
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid JSON"})
		return
	}
	message, _ := body["message"].(map[string]any)
	if message == nil {
		message = map[string]any{"text": body["text"]}
	}
	text, _ := message["text"].(string)
	if text == "" {
		text, _ = message["content"].(string)
	}
	if len(text) > 4000 || core.InjectionDetected(text) {
		writeJSON(w, 400, map[string]string{"error": "invalid or unsafe task message"})
		return
	}
	id, _ := body["id"].(string)
	if id == "" {
		id = fmt.Sprintf("task-%d", time.Now().UnixNano())
	}
	id, err := core.ValidateID(id)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	task := a.Tasks.Create(id, map[string]any{"role": "user", "content": text})
	if a.Role == "producer" {
		a.Tasks.Transition(id, "working", "", nil)
		consumerURL := strings.TrimRight(env("A2A_CONSUMER_URL", "http://a2a-consumer:8080"), "/")
		payload, _ := json.Marshal(map[string]any{"id": id, "message": map[string]any{"text": text}})
		response, err := http.Post(consumerURL+"/tasks/send", "application/json", strings.NewReader(string(payload)))
		forwarded := map[string]any{"forwarded": true}
		if err != nil {
			a.Tasks.Transition(id, "failed", "consumer unavailable", nil)
			forwarded = map[string]any{"forwarded": false, "error": err.Error()}
		} else {
			response.Body.Close()
			a.Publish.Publish("a2a.task.forwarded", map[string]any{"taskId": id, "skill": "initiate-image-operation"})
		}
		task, _ = a.Tasks.Get(id)
		task.Messages = append(task.Messages, map[string]any{"role": "producer", "forwarded": forwarded})
		writeJSON(w, 202, task)
		return
	}
	a.Tasks.Transition(id, "working", "", nil)
	a.Publish.Publish("a2a.task.received", map[string]any{"taskId": id, "text": text})
	result, err := a.process(text)
	if err != nil {
		task, _ = a.Tasks.Transition(id, "failed", err.Error(), nil)
	} else {
		task, _ = a.Tasks.Transition(id, "completed", "", []map[string]any{{"name": "result", "parts": []any{result}}})
		a.Publish.Publish("a2a.task.completed", map[string]any{"taskId": id, "skill": "consume-image-event"})
	}
	writeJSON(w, 202, task)
}

func (a *Agent) process(text string) (any, error) {
	var parts map[string]any
	if err := json.Unmarshal([]byte(text), &parts); err != nil {
		if strings.TrimSpace(text) == "" {
			return nil, fmt.Errorf("empty task message")
		}
		return map[string]any{"accepted": true, "summary": "event message processed"}, nil
	}
	userID, err := core.ValidateID(fmt.Sprint(parts["user_id"]))
	if err != nil {
		return nil, err
	}
	token, _ := parts["token"].(string)
	path := ""
	if raw, ok := parts["path"].(string); ok {
		path, err = core.ValidatePath(raw)
		if err != nil {
			return nil, err
		}
	}
	value, err := a.API.Request(a.API.CatalogURL, http.MethodGet, "/"+userID+(func() string {
		if path != "" {
			return "/" + path
		}
		return ""
	}()), token, nil)
	if err != nil {
		return nil, err
	}
	if sagaID, ok := parts["saga_id"].(string); ok && sagaID != "" {
		sagaID, err = core.ValidateID(sagaID)
		if err != nil {
			return nil, err
		}
		saga, err := a.API.Request(a.API.StorageURL, http.MethodGet, "/sagas/"+sagaID, token, nil)
		if err != nil {
			return nil, err
		}
		if catalog, ok := value.(map[string]any); ok {
			catalog["saga"] = saga
		}
	}
	return value, nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
