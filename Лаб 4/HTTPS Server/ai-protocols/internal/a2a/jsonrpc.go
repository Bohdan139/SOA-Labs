package a2a

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"time"

	"ai-protocols/internal/core"
)

const (
	maxA2ARequestBytes = 16 << 20
	maxImageBytes      = 10 << 20
	taskTimeout        = 3 * time.Minute
)

type jsonRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type jsonRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type jsonRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *jsonRPCError   `json:"error,omitempty"`
}

type uploadTaskInput struct {
	UserID      string `json:"user_id"`
	FolderPath  string `json:"folder_path"`
	Name        string `json:"name"`
	ImageBase64 string `json:"image_base64"`
}

type verifyTaskInput struct {
	UserID     string `json:"user_id"`
	SagaID     string `json:"saga_id"`
	ImageID    string `json:"image_id"`
	FolderPath string `json:"folder_path"`
}

func (a *Agent) handleJSONRPC(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxA2ARequestBytes)
	var request jsonRPCRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeJSONRPCError(w, nil, -32700, "parse error")
		return
	}
	if request.JSONRPC != "2.0" || request.Method == "" || len(request.ID) == 0 {
		writeJSONRPCError(w, request.ID, -32600, "invalid request")
		return
	}

	switch request.Method {
	case "tasks/send", "tasks/get":
	default:
		writeJSONRPCError(w, request.ID, -32601, "method not found")
		return
	}

	token, err := a.authenticate(r.Context(), r.Header.Get("Authorization"))
	if err != nil {
		writeJSONRPCError(w, request.ID, -32000, err.Error())
		return
	}

	var result any
	switch request.Method {
	case "tasks/send":
		result, err = a.sendTask(request.Params, token)
	case "tasks/get":
		result, err = a.getTask(request.Params, token)
	}
	if err != nil {
		writeJSONRPCError(w, request.ID, -32602, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": result})
}

func writeJSONRPCError(w http.ResponseWriter, id json.RawMessage, code int, message string) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"jsonrpc": "2.0", "id": id,
		"error": map[string]any{"code": code, "message": message},
	})
}

func (a *Agent) authenticate(ctx context.Context, authorization string) (string, error) {
	if !strings.HasPrefix(strings.ToLower(authorization), "bearer ") {
		return "", fmt.Errorf("Bearer access token is required")
	}
	token := strings.TrimSpace(authorization[len("Bearer "):])
	if token == "" || a.API.IAMURL == "" {
		return "", fmt.Errorf("IAM token verification is not configured")
	}
	if _, err := a.API.RequestContext(ctx, a.API.IAMURL, http.MethodGet, "", token, nil); err != nil {
		return "", fmt.Errorf("access token verification failed")
	}
	return token, nil
}

func (a *Agent) sendTask(rawParams json.RawMessage, token string) (*Task, error) {
	var params struct {
		ID      string         `json:"id"`
		Message map[string]any `json:"message"`
	}
	if err := json.Unmarshal(rawParams, &params); err != nil {
		return nil, fmt.Errorf("invalid tasks/send params")
	}
	if params.Message == nil {
		return nil, fmt.Errorf("message is required")
	}
	role, _ := params.Message["role"].(string)
	if role != "user" {
		return nil, fmt.Errorf("message role must be user")
	}
	text, err := messageText(params.Message)
	if err != nil {
		return nil, err
	}
	if len(text) > maxA2ARequestBytes {
		return nil, fmt.Errorf("message exceeds size limit")
	}
	skillID := messageSkillID(params.Message)
	if skillID == "" {
		return nil, fmt.Errorf("message.metadata.skill_id is required")
	}
	if params.ID == "" {
		params.ID = fmt.Sprintf("task-%d", time.Now().UnixNano())
	}
	params.ID, err = core.ValidateID(params.ID)
	if err != nil {
		return nil, err
	}

	task, created := a.Tasks.CreateIfAbsent(params.ID, map[string]any{
		"role":     "user",
		"parts":    []map[string]any{{"text": "Requested skill: " + skillID}},
		"metadata": map[string]any{"skill_id": skillID},
	})
	if !created {
		return nil, fmt.Errorf("task already exists")
	}
	a.taskOwnersMu.Lock()
	a.taskOwners[params.ID] = sha256.Sum256([]byte(token))
	a.taskOwnersMu.Unlock()
	task, ok := a.Tasks.Transition(params.ID, "working", "", nil)
	if !ok {
		return nil, fmt.Errorf("could not start task")
	}
	go a.runTask(params.ID, skillID, text, token)
	return task, nil
}

func messageText(message map[string]any) (string, error) {
	parts, ok := message["parts"].([]any)
	if !ok || len(parts) == 0 {
		return "", fmt.Errorf("message.parts must contain at least one part")
	}
	var text strings.Builder
	for _, rawPart := range parts {
		part, ok := rawPart.(map[string]any)
		if !ok {
			return "", fmt.Errorf("invalid message part")
		}
		if value, ok := part["text"].(string); ok {
			text.WriteString(value)
			continue
		}
		if data, ok := part["data"]; ok {
			encoded, err := json.Marshal(data)
			if err != nil {
				return "", fmt.Errorf("invalid data part")
			}
			text.Write(encoded)
			continue
		}
		return "", fmt.Errorf("message part must contain text or data")
	}
	return text.String(), nil
}

func messageSkillID(message map[string]any) string {
	metadata, _ := message["metadata"].(map[string]any)
	if value, ok := metadata["skill_id"].(string); ok {
		return strings.TrimSpace(value)
	}
	if value, ok := metadata["skillId"].(string); ok {
		return strings.TrimSpace(value)
	}
	return ""
}

func (a *Agent) runTask(taskID, skillID, text, token string) {
	ctx, cancel := context.WithTimeout(context.Background(), taskTimeout)
	defer cancel()

	artifacts, err := a.executeSkill(ctx, skillID, text, token)
	if err != nil {
		a.Tasks.Transition(taskID, "failed", err.Error(), nil)
		return
	}
	a.Tasks.Transition(taskID, "completed", "", artifacts)
}

func (a *Agent) executeSkill(ctx context.Context, skillID, text, token string) ([]map[string]any, error) {
	switch {
	case a.Role == "producer" && skillID == "initiate-image-operation":
		return a.initiateImageOperation(ctx, text, token)
	case a.Role == "producer" && skillID == "get-saga-state":
		var input struct {
			UserID string `json:"user_id"`
			SagaID string `json:"saga_id"`
		}
		if err := json.Unmarshal([]byte(text), &input); err != nil {
			return nil, fmt.Errorf("invalid get-saga-state input")
		}
		userID, err := core.ValidateID(input.UserID)
		if err != nil {
			return nil, err
		}
		sagaID, err := core.ValidateID(input.SagaID)
		if err != nil {
			return nil, err
		}
		result, err := a.API.RequestContext(ctx, a.API.StorageURL, http.MethodGet, "/sagas/"+url.PathEscape(sagaID), token, nil)
		if err != nil {
			return nil, err
		}
		saga, ok := result.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("invalid Storage saga response")
		}
		if saga["user_id"] != userID {
			return nil, fmt.Errorf("saga does not belong to the authenticated user")
		}
		return []map[string]any{{"name": "saga-state", "parts": []any{result}}}, nil
	case a.Role == "consumer" && skillID == "verify-image-upload":
		var input verifyTaskInput
		if err := json.Unmarshal([]byte(text), &input); err != nil {
			return nil, fmt.Errorf("invalid verify-image-upload input")
		}
		result, err := a.verifyImageUpload(ctx, input, token)
		if err != nil {
			return nil, err
		}
		return []map[string]any{{"name": "catalog-verification", "parts": []any{result}}}, nil
	default:
		return nil, fmt.Errorf("skill %q is not available on this agent", skillID)
	}
}

func (a *Agent) initiateImageOperation(ctx context.Context, text, token string) ([]map[string]any, error) {
	var input uploadTaskInput
	if err := json.Unmarshal([]byte(text), &input); err != nil {
		return nil, fmt.Errorf("invalid initiate-image-operation input")
	}
	userID, err := core.ValidateID(input.UserID)
	if err != nil {
		return nil, err
	}
	folderPath, err := core.ValidatePath(input.FolderPath)
	if err != nil {
		return nil, err
	}
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" || len(input.Name) > 255 || strings.ContainsAny(input.Name, `/\`) || input.Name == "." || input.Name == ".." {
		return nil, fmt.Errorf("invalid image name")
	}
	if len(input.ImageBase64) > base64.StdEncoding.EncodedLen(maxImageBytes) {
		return nil, fmt.Errorf("image exceeds size limit")
	}
	image, err := base64.StdEncoding.DecodeString(input.ImageBase64)
	if err != nil || len(image) == 0 || len(image) > maxImageBytes {
		return nil, fmt.Errorf("image_base64 must contain a valid image under 10 MiB")
	}

	receipt, err := a.uploadImage(ctx, token, userID, folderPath, input.Name, image)
	if err != nil {
		return nil, err
	}
	imageID, _ := receipt["id"].(string)
	sagaID, _ := receipt["saga_id"].(string)
	if imageID == "" || sagaID == "" {
		return nil, fmt.Errorf("Storage upload response is missing image or saga ID")
	}

	verificationInput, _ := json.Marshal(verifyTaskInput{
		UserID: userID, SagaID: sagaID, ImageID: imageID,
		FolderPath: folderPath,
	})
	verification, err := a.verifyWithConsumer(ctx, token, verificationInput)
	if err != nil {
		return nil, err
	}
	return []map[string]any{
		{"name": "storage-upload", "parts": []any{receipt}},
		{"name": "catalog-verification", "parts": []any{verification}},
	}, nil
}

func (a *Agent) uploadImage(ctx context.Context, token, userID, folderPath, name string, image []byte) (map[string]any, error) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	file, err := writer.CreateFormFile("file", name)
	if err != nil {
		return nil, err
	}
	if _, err := file.Write(image); err != nil {
		return nil, err
	}
	if err := writer.WriteField("name", name); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}

	path := "/" + url.PathEscape(userID)
	if folderPath != "" {
		for _, segment := range strings.Split(folderPath, "/") {
			path += "/" + url.PathEscape(segment)
		}
	}
	path += "/images"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, a.API.StorageURL+path, &body)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	client := &http.Client{Timeout: 60 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("Storage upload request failed: %w", err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusCreated {
		return nil, fmt.Errorf("Storage upload returned HTTP %d: %s", response.StatusCode, string(raw[:min(len(raw), 300)]))
	}
	var receipt map[string]any
	if err := json.Unmarshal(raw, &receipt); err != nil {
		return nil, fmt.Errorf("invalid Storage upload response: %w", err)
	}
	return receipt, nil
}

func (a *Agent) verifyWithConsumer(ctx context.Context, token string, input []byte) (map[string]any, error) {
	consumerURL := strings.TrimRight(env("A2A_CONSUMER_URL", "http://a2a-consumer:8080"), "/")
	taskID := fmt.Sprintf("verify-%d", time.Now().UnixNano())
	rpcID := fmt.Sprintf("rpc-%d", time.Now().UnixNano())
	requestBody, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      rpcID,
		"method":  "tasks/send",
		"params": map[string]any{
			"id": taskID,
			"message": map[string]any{
				"role":     "user",
				"parts":    []map[string]string{{"text": string(input)}},
				"metadata": map[string]any{"skill_id": "verify-image-upload"},
			},
		},
	})
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 150 * time.Second}
	sendResponse, err := a.callJSONRPC(ctx, client, consumerURL, token, requestBody)
	if err != nil {
		return nil, err
	}
	var task Task
	if err := json.Unmarshal(sendResponse.Result, &task); err != nil {
		return nil, fmt.Errorf("invalid Consumer task response: %w", err)
	}
	deadline := time.Now().Add(140 * time.Second)
	for task.Status.State != "completed" && task.Status.State != "failed" {
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("timed out waiting for Consumer task")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
		getBody, err := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": fmt.Sprintf("rpc-%d", time.Now().UnixNano()),
			"method": "tasks/get", "params": map[string]any{"id": taskID},
		})
		if err != nil {
			return nil, err
		}
		getResponse, err := a.callJSONRPC(ctx, client, consumerURL, token, getBody)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(getResponse.Result, &task); err != nil {
			return nil, fmt.Errorf("invalid Consumer task status: %w", err)
		}
	}
	if task.Status.State != "completed" {
		return nil, fmt.Errorf("Consumer verification failed: %s", task.Status.Message)
	}
	return map[string]any{"task_id": task.ID, "status": task.Status, "artifacts": task.Artifacts}, nil
}

func (a *Agent) callJSONRPC(ctx context.Context, client *http.Client, endpoint, token string, body []byte) (*jsonRPCResponse, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("A2A Consumer request failed: %w", err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("A2A Consumer returned HTTP %d", response.StatusCode)
	}
	var result jsonRPCResponse
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, fmt.Errorf("invalid A2A Consumer response: %w", err)
	}
	if result.Error != nil {
		return nil, fmt.Errorf("A2A Consumer error: %s", result.Error.Message)
	}
	return &result, nil
}

func (a *Agent) verifyImageUpload(ctx context.Context, input verifyTaskInput, token string) (map[string]any, error) {
	userID, err := core.ValidateID(input.UserID)
	if err != nil {
		return nil, err
	}
	sagaID, err := core.ValidateID(input.SagaID)
	if err != nil {
		return nil, err
	}
	imageID, err := core.ValidateID(input.ImageID)
	if err != nil {
		return nil, err
	}
	folderPath, err := core.ValidatePath(input.FolderPath)
	if err != nil {
		return nil, err
	}

	deadline := time.Now().Add(120 * time.Second)
	var saga map[string]any
	for {
		value, err := a.API.RequestContext(ctx, a.API.StorageURL, http.MethodGet, "/sagas/"+url.PathEscape(sagaID), token, nil)
		if err != nil {
			return nil, err
		}
		var ok bool
		saga, ok = value.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("invalid Storage saga response")
		}
		if saga["user_id"] != userID || saga["image_id"] != imageID {
			return nil, fmt.Errorf("saga does not match the requested user and image")
		}
		switch saga["status"] {
		case "COMPLETED":
			goto catalogCheck
		case "FAILED", "COMPENSATED":
			return nil, fmt.Errorf("upload saga ended with status %s", saga["status"])
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("timed out waiting for upload saga completion")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}

catalogCheck:
	catalogPath := "/" + url.PathEscape(userID)
	if folderPath != "" {
		for _, segment := range strings.Split(folderPath, "/") {
			catalogPath += "/" + url.PathEscape(segment)
		}
	}
	value, err := a.API.RequestContext(ctx, a.API.CatalogURL, http.MethodGet, catalogPath, token, nil)
	if err != nil {
		return nil, err
	}
	listing, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("invalid Catalog listing response")
	}
	items, _ := listing["items"].([]any)
	for _, rawItem := range items {
		item, ok := rawItem.(map[string]any)
		if ok && item["id"] == imageID {
			return map[string]any{"saga": saga, "catalog_item": item}, nil
		}
	}
	return nil, fmt.Errorf("Catalog did not register uploaded image %s", imageID)
}

func (a *Agent) getTask(rawParams json.RawMessage, token string) (*Task, error) {
	var params struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rawParams, &params); err != nil {
		return nil, fmt.Errorf("invalid tasks/get params")
	}
	id, err := core.ValidateID(params.ID)
	if err != nil {
		return nil, err
	}
	if !a.ownsTask(id, token) {
		return nil, fmt.Errorf("task not found")
	}
	task, ok := a.Tasks.Get(id)
	if !ok {
		return nil, fmt.Errorf("task not found")
	}
	return task, nil
}

func (a *Agent) ownsTask(id, token string) bool {
	a.taskOwnersMu.RLock()
	owner, exists := a.taskOwners[id]
	a.taskOwnersMu.RUnlock()
	return exists && owner == sha256.Sum256([]byte(token))
}
