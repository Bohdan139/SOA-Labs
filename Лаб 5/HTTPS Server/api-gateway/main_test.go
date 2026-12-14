package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHasScope(t *testing.T) {
	if !hasScope("openid catalog:read", "catalog:read") {
		t.Fatal("expected catalog:read")
	}
	if hasScope("catalog:read", "catalog:write") {
		t.Fatal("unexpected catalog:write")
	}
}

func TestCORSAllowsOnlyConfiguredOrigin(t *testing.T) {
	handler := withCORS(map[string]struct{}{"https://cad.kpi.ua": {}}, http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		},
	))

	request := httptest.NewRequest(http.MethodOptions, "http://catalog.localhost/", nil)
	request.Header.Set("Origin", "https://evil.example")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("status = %d", response.Code)
	}

	request = httptest.NewRequest(http.MethodOptions, "http://catalog.localhost/", nil)
	request.Header.Set("Origin", "https://cad.kpi.ua")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent ||
		response.Header().Get("Access-Control-Allow-Origin") != "https://cad.kpi.ua" {
		t.Fatalf("status = %d, headers = %#v", response.Code, response.Header())
	}
}
