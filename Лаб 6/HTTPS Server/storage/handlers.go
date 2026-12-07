package main

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	idPattern  = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	uidPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
)

type Server struct {
	blobs       BlobStore
	cipher      *Cipher
	mq          *Messaging // може бути nil, якщо RabbitMQ не налаштований
	store       *Store
	verifyURL   string // якщо задано, токен перевіряється викликом IAM /verify
	client      *http.Client
	maxUpload   int64
	sagaTimeout time.Duration
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("GET /sagas", s.auth(s.listSagas))
	mux.HandleFunc("GET /sagas/{saga_id}", s.auth(s.getSaga))
	mux.HandleFunc("POST /{user_id}/{path...}", s.auth(s.upload))
	mux.HandleFunc("GET /{user_id}/{path...}", s.auth(s.view))
	mux.HandleFunc("DELETE /{user_id}/{path...}", s.auth(s.remove))
	mux.HandleFunc("GET /metrics", metricsHandler)
	return observedHandler("storage", observeHTTP("storage", mux))
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	if err := s.blobs.Ping(r.Context()); err != nil {
		writeError(w, http.StatusServiceUnavailable, "storage unavailable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// upload: перевірка, шифрування, збереження файлу і подія image.uploaded для Catalog.
func (s *Server) upload(w http.ResponseWriter, r *http.Request, uid string) {
	if r.PathValue("user_id") != uid || !uidPattern.MatchString(uid) {
		writeError(w, http.StatusForbidden, "access denied")
		return
	}
	parts := strings.Split(r.PathValue("path"), "/")
	if len(parts) == 0 || parts[len(parts)-1] != "images" {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	folderPath, ok := buildFolderPath(uid, parts[:len(parts)-1])
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid folder path")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, s.maxUpload+(1<<20))
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, "file is too large")
		} else {
			writeError(w, http.StatusBadRequest, "invalid multipart form")
		}
		return
	}
	defer r.MultipartForm.RemoveAll()

	file, hdr, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, `form field "file" is required`)
		return
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, s.maxUpload+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "cannot read file")
		return
	}
	if int64(len(data)) > s.maxUpload {
		writeError(w, http.StatusRequestEntityTooLarge, "file is too large")
		return
	}

	// 1. валідація за вмістом
	contentType, err := validateImage(data)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, errUnsupported) {
			status = http.StatusUnsupportedMediaType
		}
		writeError(w, status, err.Error())
		return
	}

	// ім'я для каталогу: поле name або ім'я завантаженого файлу
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		name = hdr.Filename
		name = name[strings.LastIndexAny(name, `/\`)+1:]
	}
	name, ok = cleanName(name)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid file name")
		return
	}
	if filepath.Ext(name) == "" {
		name += allowedTypes[contentType]
	}

	if s.mq == nil {
		writeError(w, http.StatusServiceUnavailable, "catalog messaging is unavailable")
		return
	}
	allowed, err := s.mq.CheckPath(r.Context(), uid, folderPath, "")
	if err != nil {
		log.Printf("check catalog folder path: %v", err)
		writeError(w, http.StatusServiceUnavailable, "cannot verify folder path")
		return
	}
	if !allowed {
		writeError(w, http.StatusNotFound, "folder path not found")
		return
	}

	// 2. шифрування й збереження
	id, err := newID()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	key := uid + "/" + id
	sagaID, err := newID()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if s.store == nil {
		writeError(w, http.StatusServiceUnavailable, "saga database is unavailable")
		return
	}
	if err := s.store.CreateSaga(r.Context(), sagaID, id, uid, key); err != nil {
		log.Printf("create saga %s: %v", sagaID, err)
		writeError(w, http.StatusInternalServerError, "cannot initialize upload")
		return
	}
	sealed, err := s.cipher.Seal(data, key)
	if err != nil {
		log.Printf("seal: %v", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if err := s.blobs.Put(r.Context(), key, sealed); err != nil {
		log.Printf("put %s: %v", key, err)
		writeError(w, http.StatusInternalServerError, "cannot store file")
		return
	}

	// 3. Подія записується в outbox в одній транзакції зі станом саги.
	event := imageUploaded{
		ID: id, UserID: uid, FolderPath: folderPath, Name: name,
		ContentType: contentType, Size: int64(len(data)), StorageKey: key,
		SagaID: sagaID,
	}
	if err := s.store.ActivateSaga(r.Context(), sagaID, s.sagaTimeout, "image.uploaded", event); err != nil {
		log.Printf("activate saga %s: %v", sagaID, err)
		_ = s.blobs.Delete(r.Context(), key)
		writeError(w, http.StatusServiceUnavailable, "cannot record upload event")
		return
	}

	w.Header().Set("X-Saga-Id", sagaID)
	writeJSON(w, http.StatusCreated, map[string]any{
		"id":              id,
		"name":            name,
		"content_type":    contentType,
		"size":            len(data),
		"folder_path":     folderPath,
		"storage_key":     key,
		"saga_id":         sagaID,
		"event_published": false,
	})
}

// view: перевіряє шлях і належність елемента в Catalog, а потім віддає зображення.
func (s *Server) view(w http.ResponseWriter, r *http.Request, uid string) {
	if r.PathValue("user_id") != uid || !uidPattern.MatchString(uid) {
		writeError(w, http.StatusForbidden, "access denied")
		return
	}
	parts := strings.Split(r.PathValue("path"), "/")
	if len(parts) < 2 || parts[len(parts)-2] != "images" {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	id := parts[len(parts)-1]
	if !idPattern.MatchString(id) {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	folderPath, ok := buildFolderPath(uid, parts[:len(parts)-2])
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid folder path")
		return
	}
	if s.mq == nil {
		writeError(w, http.StatusServiceUnavailable, "catalog messaging is unavailable")
		return
	}
	allowed, err := s.mq.CheckPath(r.Context(), uid, folderPath, id)
	if err != nil {
		log.Printf("check catalog item path: %v", err)
		writeError(w, http.StatusServiceUnavailable, "cannot verify image access")
		return
	}
	if !allowed {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	key := uid + "/" + id

	sealed, err := s.blobs.Get(r.Context(), key)
	if errors.Is(err, ErrBlobNotFound) {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	if err != nil {
		log.Printf("get %s: %v", key, err)
		writeError(w, http.StatusInternalServerError, "cannot read file")
		return
	}
	plain, err := s.cipher.Open(sealed, key)
	if err != nil {
		log.Printf("open %s: %v", key, err)
		writeError(w, http.StatusInternalServerError, "cannot decrypt file")
		return
	}

	contentType := http.DetectContentType(plain)
	if _, ok := allowedTypes[contentType]; !ok {
		contentType = "application/octet-stream"
	}
	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("Content-Length", strconv.Itoa(len(plain)))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'")
	h.Set("Cache-Control", "private, no-store")
	w.Write(plain)
}

func buildFolderPath(uid string, folders []string) (string, bool) {
	if !uidPattern.MatchString(uid) {
		return "", false
	}
	parts := make([]string, 0, len(folders)+1)
	parts = append(parts, uid)
	for _, folder := range folders {
		name, ok := cleanName(folder)
		if !ok || name != folder || strings.EqualFold(folder, "item") {
			return "", false
		}
		parts = append(parts, folder)
	}
	return strings.Join(parts, "/"), true
}

// remove: видаляє файл і повідомляє Catalog (image.deleted).
func (s *Server) remove(w http.ResponseWriter, r *http.Request, uid string) {
	if r.PathValue("user_id") != uid || !uidPattern.MatchString(uid) {
		writeError(w, http.StatusForbidden, "access denied")
		return
	}
	parts := strings.Split(r.PathValue("path"), "/")
	if len(parts) < 2 || parts[len(parts)-2] != "images" {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	id := parts[len(parts)-1]
	if !idPattern.MatchString(id) {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	folderPath, ok := buildFolderPath(uid, parts[:len(parts)-2])
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid folder path")
		return
	}
	if s.mq == nil {
		writeError(w, http.StatusServiceUnavailable, "catalog messaging is unavailable")
		return
	}
	allowed, err := s.mq.CheckPath(r.Context(), uid, folderPath, id)
	if err != nil {
		log.Printf("check catalog item path: %v", err)
		writeError(w, http.StatusServiceUnavailable, "cannot verify image access")
		return
	}
	if !allowed {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	key := uid + "/" + id

	exists, err := s.blobs.Exists(r.Context(), key)
	if err != nil {
		log.Printf("exists %s: %v", key, err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if !exists {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	if err := s.blobs.Delete(r.Context(), key); err != nil {
		log.Printf("delete %s: %v", key, err)
		writeError(w, http.StatusInternalServerError, "cannot delete file")
		return
	}
	if err := s.mq.Publish(r.Context(), "image.deleted", imageDeleted{ID: id, UserID: uid}); err != nil {
		log.Printf("publish image.deleted: %v", err)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) getSaga(w http.ResponseWriter, r *http.Request, uid string) {
	sagaID := r.PathValue("saga_id")
	if !idPattern.MatchString(sagaID) {
		writeError(w, http.StatusBadRequest, "invalid saga_id")
		return
	}
	if s.store == nil {
		writeError(w, http.StatusServiceUnavailable, "saga database unavailable")
		return
	}
	saga, err := s.store.GetSaga(r.Context(), sagaID, uid)
	if err != nil {
		writeError(w, http.StatusNotFound, "saga not found")
		return
	}
	writeJSON(w, http.StatusOK, saga)
}

func (s *Server) listSagas(w http.ResponseWriter, r *http.Request, uid string) {
	if s.store == nil {
		writeError(w, http.StatusServiceUnavailable, "saga database unavailable")
		return
	}
	sagas, err := s.store.ListSagas(r.Context(), uid, r.URL.Query().Get("status"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "cannot read sagas")
		return
	}
	writeJSON(w, http.StatusOK, sagas)
}

// ---- автентифікація ----

func (s *Server) auth(next func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		uid, ok := s.authenticate(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		next(w, r, uid)
	}
}

// authenticate визначає користувача: через IAM /verify або (за gateway) із заголовка X-User-ID.
// Ідентифікатор іде в ключ об'єкта, тому дозволені лише безпечні символи.
func (s *Server) authenticate(r *http.Request) (string, bool) {
	if s.verifyURL == "" {
		uid := strings.TrimSpace(r.Header.Get("X-User-ID"))
		return uid, uidPattern.MatchString(uid)
	}

	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, s.verifyURL, nil)
	if err != nil {
		return "", false
	}
	req.Header.Set("Authorization", r.Header.Get("Authorization"))
	resp, err := s.client.Do(req)
	if err != nil {
		log.Printf("iam verify: %v", err)
		return "", false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return "", false
	}
	uid := resp.Header.Get("X-User-ID")
	return uid, uidPattern.MatchString(uid)
}

// ---- допоміжні функції ----

func cleanName(s string) (string, bool) {
	s = strings.TrimSpace(s)
	n := utf8.RuneCountInString(s)
	if n == 0 || n > 255 || strings.ContainsAny(s, `/\`) || s == "." || s == ".." {
		return "", false
	}
	return s, true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		log.Printf("%s %s %d %s", r.Method, r.URL.Path, rec.status, time.Since(start))
	})
}
