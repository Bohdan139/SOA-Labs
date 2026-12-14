package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/MicahParks/jwkset"
	"github.com/MicahParks/keyfunc/v3"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/time/rate"
)

type claims struct {
	Email string `json:"email"`
	Name  string `json:"name"`
	Scope string `json:"scope"`
	jwt.RegisteredClaims
}

type verifier struct {
	keyfunc  jwt.Keyfunc
	issuer   string
	audience string
}

type server struct {
	verifier *verifier
	catalog  *httputilProxy
	storage  *httputilProxy
	keycloak *httputilProxy
	iam      *httputilProxy
	origins  map[string]struct{}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	v, err := newVerifier(ctx)
	if err != nil {
		log.Fatalf("OIDC verifier: %v", err)
	}

	s := &server{
		verifier: v,
		catalog:  newProxy(requiredEnv("CATALOG_URL")),
		storage:  newProxy(requiredEnv("STORAGE_URL")),
		keycloak: newProxy(requiredEnv("KEYCLOAK_URL")),
		iam:      newProxy(requiredEnv("IAM_URL")),
		origins:  origins(os.Getenv("CORS_ALLOWED_ORIGINS")),
	}

	httpServer := &http.Server{
		Addr:              env("ADDR", ":8080"),
		Handler:           s.routes(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
	}()

	log.Printf("API gateway listening on %s", httpServer.Addr)
	if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

func newVerifier(ctx context.Context) (*verifier, error) {
	timeout, err := time.ParseDuration(env("OIDC_TIMEOUT", "5s"))
	if err != nil || timeout <= 0 {
		return nil, errors.New("OIDC_TIMEOUT must be a positive duration")
	}

	jwksURL := requiredEnv("OIDC_JWKS_URL")
	remote, err := jwkset.NewStorageFromHTTP(jwksURL, jwkset.HTTPClientStorageOptions{
		Client:                    &http.Client{Timeout: timeout},
		Ctx:                       ctx,
		HTTPTimeout:               timeout,
		NoErrorReturnFirstHTTPReq: true,
		RefreshInterval:           time.Hour,
	})
	if err != nil {
		return nil, err
	}

	storage, err := jwkset.NewHTTPClient(jwkset.HTTPClientOptions{
		HTTPURLs:          map[string]jwkset.Storage{jwksURL: remote},
		RefreshUnknownKID: rate.NewLimiter(rate.Every(30*time.Second), 1),
	})
	if err != nil {
		return nil, err
	}

	keys, err := keyfunc.New(keyfunc.Options{
		Ctx:          ctx,
		Storage:      storage,
		UseWhitelist: []jwkset.USE{jwkset.UseSig},
	})
	if err != nil {
		return nil, err
	}

	return &verifier{
		keyfunc:  keys.Keyfunc,
		issuer:   requiredEnv("OIDC_ISSUER"),
		audience: requiredEnv("OIDC_AUDIENCE"),
	}, nil
}

func (v *verifier) verify(raw string) (*claims, error) {
	var c claims
	token, err := jwt.ParseWithClaims(raw, &c, v.keyfunc,
		jwt.WithValidMethods([]string{"RS256"}),
		jwt.WithIssuer(v.issuer),
		jwt.WithAudience(v.audience),
		jwt.WithExpirationRequired(),
		jwt.WithLeeway(30*time.Second),
	)
	if err != nil || !token.Valid || c.Subject == "" {
		return nil, errors.New("invalid token")
	}
	return &c, nil
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handle)
	return withCORS(s.origins, mux)
}

func (s *server) handle(w http.ResponseWriter, r *http.Request) {
	switch strings.ToLower(r.Host) {
	case "auth.localhost":
		if r.URL.Path == "/me" {
			s.iam.ServeHTTP(w, r)
			return
		}
		s.keycloak.ServeHTTP(w, r)
		return
	case "catalog.localhost":
		if isHealthCheck(r) {
			s.catalog.ServeHTTP(w, r)
			return
		}
		s.authorize(w, r, "catalog:read", "catalog:write", s.catalog)
		return
	case "storage.localhost":
		if isHealthCheck(r) {
			s.storage.ServeHTTP(w, r)
			return
		}
		s.authorize(w, r, "storage:read", "storage:write", s.storage)
		return
	default:
		writeError(w, http.StatusNotFound, "not found")
	}
}

func isHealthCheck(r *http.Request) bool {
	return r.Method == http.MethodGet && r.URL.Path == "/healthz"
}

func (s *server) authorize(
	w http.ResponseWriter,
	r *http.Request,
	readScope string,
	writeScope string,
	next http.Handler,
) {
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || raw == "" {
		w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
		writeError(w, http.StatusUnauthorized, "invalid token")
		return
	}

	c, err := s.verifier.verify(raw)
	if err != nil {
		w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
		writeError(w, http.StatusUnauthorized, "invalid token")
		return
	}

	required := readScope
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		required = writeScope
	}
	if !hasScope(c.Scope, required) {
		w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope", scope="`+required+`"`)
		writeError(w, http.StatusForbidden, "insufficient scope")
		return
	}

	for name := range r.Header {
		if strings.HasPrefix(strings.ToLower(name), "x-user-") {
			r.Header.Del(name)
		}
	}
	r.Header.Set("X-User-ID", c.Subject)
	r.Header.Set("X-User-Email", c.Email)
	r.Header.Set("X-User-Name", c.Name)
	next.ServeHTTP(w, r)
}

func hasScope(scopeList, required string) bool {
	for _, scope := range strings.Fields(scopeList) {
		if scope == required {
			return true
		}
	}
	return false
}

func withCORS(allowed map[string]struct{}, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin == "" {
			next.ServeHTTP(w, r)
			return
		}

		w.Header().Add("Vary", "Origin")
		if _, ok := allowed[origin]; !ok {
			if r.Method == http.MethodOptions {
				writeError(w, http.StatusForbidden, "origin not allowed")
				return
			}
			next.ServeHTTP(w, r)
			return
		}

		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Access-Control-Expose-Headers", "X-Saga-Id")
		if r.Method == http.MethodOptions {
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			w.Header().Set("Access-Control-Max-Age", "600")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writeError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"error":"` + message + `"}`))
}

func origins(raw string) map[string]struct{} {
	result := make(map[string]struct{})
	for _, origin := range strings.Split(raw, ",") {
		if origin = strings.TrimSpace(origin); origin != "" {
			result[origin] = struct{}{}
		}
	}
	return result
}

func requiredEnv(key string) string {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		log.Fatalf("%s is required", key)
	}
	return value
}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
