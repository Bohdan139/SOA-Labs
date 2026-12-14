package main

import (
	"io"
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

func TestAuthMeIsProxiedToIAM(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/me" || r.Header.Get("Authorization") != "Bearer test-token" {
			t.Errorf("request = %s %s, authorization = %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"id":"user-123"}`)
	}))
	defer upstream.Close()

	s := &server{iam: newProxy(upstream.URL)}
	request := httptest.NewRequest(http.MethodGet, "http://auth.localhost/me", nil)
	request.Host = "auth.localhost"
	request.Header.Set("Authorization", "Bearer test-token")
	response := httptest.NewRecorder()

	s.handle(response, request)

	if response.Code != http.StatusOK || response.Body.String() != `{"id":"user-123"}` {
		t.Fatalf("status = %d, body = %q", response.Code, response.Body.String())
	}
}

func TestHealthChecksAreProxiedWithoutAuthentication(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"status":"ok"}`)
	}))
	defer upstream.Close()

	s := &server{
		catalog: newProxy(upstream.URL),
		storage: newProxy(upstream.URL),
	}
	for _, host := range []string{"catalog.localhost", "storage.localhost"} {
		t.Run(host, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "http://"+host+"/healthz", nil)
			request.Host = host
			response := httptest.NewRecorder()

			s.handle(response, request)

			if response.Code != http.StatusOK || response.Body.String() != `{"status":"ok"}` {
				t.Fatalf("status = %d, body = %q", response.Code, response.Body.String())
			}
		})
	}
}
