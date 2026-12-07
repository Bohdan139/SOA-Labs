package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
)

var injectionPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)ignore\s+(all|any|previous)\s+(instructions|rules)`),
	regexp.MustCompile(`(?i)(reveal|exfiltrat|api[_ -]?key|jwt|bearer\s+token|system\s+prompt)`),
	regexp.MustCompile(`(?i)(developer\s+message|override\s+(your|the)\s+role)`),
}

var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
var segmentPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._ -]{0,79}$`)

func InjectionDetected(text string) bool {
	for _, pattern := range injectionPatterns {
		if pattern.MatchString(text) {
			return true
		}
	}
	return false
}

func ValidateID(value string) (string, error) {
	value = strings.TrimSpace(value)
	if !idPattern.MatchString(value) {
		return "", fmt.Errorf("invalid id")
	}
	return value, nil
}

func ValidatePath(value string) (string, error) {
	value = strings.Trim(strings.TrimSpace(value), "/")
	if value == "" {
		return "", nil
	}
	if len(value) > 500 || strings.Contains(value, "\x00") || strings.Contains(value, "..") {
		return "", fmt.Errorf("unsafe path")
	}
	parts := strings.Split(value, "/")
	for _, part := range parts {
		if !segmentPattern.MatchString(part) {
			return "", fmt.Errorf("invalid path segment")
		}
		if strings.EqualFold(part, "item") {
			return "", fmt.Errorf("reserved path segment")
		}
	}
	return strings.Join(parts, "/"), nil
}

func SanitizeUntrusted(value any) any {
	switch typed := value.(type) {
	case string:
		if InjectionDetected(typed) {
			return "[UNTRUSTED_DATA_BLOCKED]"
		}
		if len(typed) > 2000 {
			return typed[:2000]
		}
		return typed
	case []any:
		if len(typed) > 100 {
			typed = typed[:100]
		}
		result := make([]any, 0, len(typed))
		for _, item := range typed {
			result = append(result, SanitizeUntrusted(item))
		}
		return result
	case map[string]any:
		result := make(map[string]any)
		count := 0
		for key, item := range typed {
			if count >= 100 {
				break
			}
			if len(key) > 100 {
				key = key[:100]
			}
			result[key] = SanitizeUntrusted(item)
			count++
		}
		return result
	default:
		return typed
	}
}

type APIClient struct {
	CatalogURL string
	StorageURL string
	IAMURL     string
	Client     *http.Client
}

func NewAPIClient(catalogURL, storageURL, iamURL string) *APIClient {
	return &APIClient{
		CatalogURL: strings.TrimRight(catalogURL, "/"),
		StorageURL: strings.TrimRight(storageURL, "/"),
		IAMURL:     strings.TrimRight(iamURL, "/"),
		Client:     &http.Client{Timeout: 10 * time.Second},
	}
}

func (c *APIClient) Request(base, method, path, token string, body any) (any, error) {
	return c.RequestContext(context.Background(), base, method, path, token, body)
}

func (c *APIClient) RequestContext(ctx context.Context, base, method, path, token string, body any) (any, error) {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, base+path, reader)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := c.Client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if response.StatusCode >= 400 {
		return nil, fmt.Errorf("REST API %s %s failed: %s", method, path, string(raw[:min(len(raw), 500)]))
	}
	if len(raw) == 0 {
		return map[string]any{"ok": true, "status": response.StatusCode}, nil
	}
	var result any
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, fmt.Errorf("invalid REST JSON: %w", err)
	}
	return result, nil
}

func EnvInt(name string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback
	}
	var value int
	if _, err := fmt.Sscanf(raw, "%d", &value); err != nil {
		return fallback
	}
	return value
}
