package main

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

type Server struct {
	store      *Store
	mq         *Messaging // може бути nil, якщо RabbitMQ не налаштований
	verifyURL  string     // якщо задано, токен перевіряється викликом IAM /verify
	storageURL string     // префікс, за яким клієнт отримує байти зображення зі Storage
	client     *http.Client
}

// routes реєструє шляхи у стилі файлової системи:
//
//	/{user_id}/{folder1}/{folder2}/.../{folderN}        папка
//	/{user_id}/{folder1}/.../{folderN}/item             елемент (зображення) у цій папці
//
// Дію визначає HTTP-метод: GET читає, POST створює, PATCH змінює, DELETE видаляє.
func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)

	mux.HandleFunc("GET /{user_id}", s.auth(s.get))
	mux.HandleFunc("GET /{user_id}/{folders...}", s.auth(s.get))
	mux.HandleFunc("POST /{user_id}", s.auth(s.post))
	mux.HandleFunc("POST /{user_id}/{folders...}", s.auth(s.post))
	mux.HandleFunc("PATCH /{user_id}", s.auth(s.patch))
	mux.HandleFunc("PATCH /{user_id}/{folders...}", s.auth(s.patch))
	mux.HandleFunc("DELETE /{user_id}", s.auth(s.remove))
	mux.HandleFunc("DELETE /{user_id}/{folders...}", s.auth(s.remove))
	mux.HandleFunc("GET /metrics", metricsHandler)
	return observedHandler("catalog", observeHTTP("catalog", mux))
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	if err := s.store.Ping(r.Context()); err != nil {
		writeError(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// ---- розбір шляху ----

type target struct {
	folders []string // імена папок від кореня користувача
	isItem  bool     // шлях закінчується на /item
}

func parseTarget(r *http.Request) target {
	segs := splitPath(r.PathValue("folders"))
	t := target{folders: segs}
	if n := len(segs); n > 0 && strings.EqualFold(segs[n-1], "item") {
		t.isItem = true
		t.folders = segs[:n-1]
	}
	return t
}

// splitPath ділить "A/B/C" на сегменти, пропускаючи порожні (подвійні й кінцеві слеші).
func splitPath(p string) []string {
	parts := strings.Split(p, "/")
	out := parts[:0]
	for _, s := range parts {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// resolve перевіряє, що шлях належить поточному користувачу, і повертає id папки.
func (s *Server) resolve(w http.ResponseWriter, r *http.Request, uid string, folders []string) (string, bool) {
	if r.PathValue("user_id") != uid {
		writeError(w, http.StatusForbidden, "access denied")
		return "", false
	}
	fid, err := s.store.ResolvePath(r.Context(), uid, folders)
	if err != nil {
		s.fail(w, err)
		return "", false
	}
	return fid, true
}

// ---- GET ----

func (s *Server) get(w http.ResponseWriter, r *http.Request, uid string) {
	t := parseTarget(r)
	fid, ok := s.resolve(w, r, uid, t.folders)
	if !ok {
		return
	}
	if t.isItem {
		s.getItem(w, r, uid, fid, t.folders)
		return
	}

	listing, err := s.store.ListFolder(r.Context(), uid, fid)
	if err != nil {
		s.fail(w, err)
		return
	}
	listing.Path = displayPath(uid, listing.Names)
	for i := range listing.Items {
		if listing.Items[i].FolderPath == "" {
			listing.Items[i].FolderPath = folderPath(uid, listing.Names)
		}
		s.decorate(&listing.Items[i])
	}
	writeJSON(w, http.StatusOK, listing)
}

// getItem: GET /{user_id}/.../{folderN}/item з тілом {"itemId": "..."}.
func (s *Server) getItem(w http.ResponseWriter, r *http.Request, uid, fid string, folders []string) {
	iid, ok := itemID(w, r)
	if !ok {
		return
	}
	item, err := s.store.GetItemInFolder(r.Context(), uid, fid, iid)
	if err != nil {
		s.fail(w, err)
		return
	}
	if item.FolderPath == "" {
		item.FolderPath = folderPath(uid, folders)
	}
	s.decorate(item)
	writeJSON(w, http.StatusOK, item)
}

// ---- POST ----

func (s *Server) post(w http.ResponseWriter, r *http.Request, uid string) {
	t := parseTarget(r)
	fid, ok := s.resolve(w, r, uid, t.folders)
	if !ok {
		return
	}
	if t.isItem {
		s.createItem(w, r, uid, fid, folderPath(uid, t.folders))
		return
	}
	s.createFolder(w, r, uid, fid)
}

// createFolder: POST /{user_id}/{path} з тілом {"name": "..."} створює підпапку.
func (s *Server) createFolder(w http.ResponseWriter, r *http.Request, uid, parentID string) {
	var req struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	name, ok := cleanFolderName(req.Name)
	if !ok {
		writeError(w, http.StatusBadRequest, `invalid folder name ("item" is reserved)`)
		return
	}
	folder, err := s.store.CreateFolder(r.Context(), uid, parentID, name)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, folder)
}

// createItem: POST /{user_id}/{path}/item додає запис про зображення в папку.
func (s *Server) createItem(w http.ResponseWriter, r *http.Request, uid, fid, folderPath string) {
	var req struct {
		ItemID      string `json:"itemId"`
		Name        string `json:"name"`
		ContentType string `json:"contentType"`
		Size        int64  `json:"size"`
		StorageKey  string `json:"storageKey"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	name, ok := cleanName(req.Name)
	if !ok || req.Size < 0 || len(req.ItemID) > 64 {
		writeError(w, http.StatusBadRequest, "invalid item name, size or itemId")
		return
	}
	item, err := s.store.CreateItem(r.Context(), uid, fid, NewItem{
		ID: strings.TrimSpace(req.ItemID), FolderPath: folderPath, Name: name, ContentType: req.ContentType,
		Size: req.Size, StorageKey: req.StorageKey, UploadedBy: uid,
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	s.decorate(item)
	writeJSON(w, http.StatusCreated, item)
}

// ---- PATCH ----

func (s *Server) patch(w http.ResponseWriter, r *http.Request, uid string) {
	t := parseTarget(r)
	fid, ok := s.resolve(w, r, uid, t.folders)
	if !ok {
		return
	}
	if t.isItem {
		s.renameItem(w, r, uid, fid)
		return
	}
	s.updateFolder(w, r, uid, fid)
}

// updateFolder: PATCH /{user_id}/{path} з {"name": "..."} перейменовує,
// з {"parentPath": "A/B"} переміщує папку (шлях відраховується від кореня користувача).
func (s *Server) updateFolder(w http.ResponseWriter, r *http.Request, uid, fid string) {
	var req struct {
		Name       *string `json:"name"`
		ParentPath *string `json:"parentPath"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Name == nil && req.ParentPath == nil {
		writeError(w, http.StatusBadRequest, `provide "name" and/or "parentPath"`)
		return
	}

	var name *string
	if req.Name != nil {
		n, ok := cleanFolderName(*req.Name)
		if !ok {
			writeError(w, http.StatusBadRequest, `invalid folder name ("item" is reserved)`)
			return
		}
		name = &n
	}
	var parent *string
	if req.ParentPath != nil {
		pid, err := s.store.ResolvePath(r.Context(), uid, splitPath(*req.ParentPath))
		if err != nil {
			s.fail(w, err)
			return
		}
		parent = &pid
	}

	folder, err := s.store.UpdateFolder(r.Context(), uid, fid, name, parent)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, folder)
}

// renameItem: PATCH /{user_id}/{path}/item з {"itemId": "...", "name": "..."}.
func (s *Server) renameItem(w http.ResponseWriter, r *http.Request, uid, fid string) {
	var req struct {
		ItemID string `json:"itemId"`
		Name   string `json:"name"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	iid := strings.TrimSpace(req.ItemID)
	name, ok := cleanName(req.Name)
	if iid == "" || !ok {
		writeError(w, http.StatusBadRequest, `"itemId" and a valid "name" are required`)
		return
	}
	if _, err := s.store.GetItemInFolder(r.Context(), uid, fid, iid); err != nil {
		s.fail(w, err)
		return
	}
	item, err := s.store.RenameItem(r.Context(), uid, iid, name)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.decorate(item)
	writeJSON(w, http.StatusOK, item)
}

// ---- DELETE ----

func (s *Server) remove(w http.ResponseWriter, r *http.Request, uid string) {
	t := parseTarget(r)
	fid, ok := s.resolve(w, r, uid, t.folders)
	if !ok {
		return
	}
	if t.isItem {
		s.removeItem(w, r, uid, fid)
		return
	}

	keys, err := s.store.DeleteFolder(r.Context(), uid, fid)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.publishRemoved(r, uid, keys)
	writeJSON(w, http.StatusOK, map[string]int{"removedItems": len(keys)})
}

// removeItem: DELETE /{user_id}/{path}/item з тілом {"itemId": "..."}.
func (s *Server) removeItem(w http.ResponseWriter, r *http.Request, uid, fid string) {
	iid, ok := itemID(w, r)
	if !ok {
		return
	}
	if _, err := s.store.GetItemInFolder(r.Context(), uid, fid, iid); err != nil {
		s.fail(w, err)
		return
	}
	key, err := s.store.DeleteItem(r.Context(), uid, iid)
	if err != nil {
		s.fail(w, err)
		return
	}
	if key != "" {
		s.publishRemoved(r, uid, []string{key})
	}
	w.WriteHeader(http.StatusNoContent)
}

// publishRemoved повідомляє Storage, які файли більше не потрібні.
func (s *Server) publishRemoved(r *http.Request, uid string, keys []string) {
	if len(keys) == 0 {
		return
	}
	err := s.mq.Publish(r.Context(), "catalog.items.removed", itemsRemoved{UserID: uid, StorageKeys: keys})
	if err != nil {
		log.Printf("publish catalog.items.removed: %v", err)
	}
}

// ---- автентифікація ----

// auth визначає користувача: або через IAM /verify, або (за gateway) із заголовка X-User-ID.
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

func (s *Server) authenticate(r *http.Request) (string, bool) {
	if s.verifyURL == "" {
		// режим «за gateway»: сервіс не має бути доступний напряму ззовні
		uid := strings.TrimSpace(r.Header.Get("X-User-ID"))
		return uid, uid != "" && len(uid) <= 64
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
	return uid, uid != "" && len(uid) <= 64
}

// ---- допоміжні функції ----

// itemID читає ідентифікатор елемента: з JSON-тіла {"itemId": "..."}
// або (для клієнтів, які не вміють надсилати тіло в GET) з параметра ?itemId=.
func itemID(w http.ResponseWriter, r *http.Request) (string, bool) {
	if id := strings.TrimSpace(r.URL.Query().Get("itemId")); id != "" {
		return id, true
	}
	var req struct {
		ItemID string `json:"itemId"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.ItemID) == "" {
		writeError(w, http.StatusBadRequest, `JSON body {"itemId": "..."} is required`)
		return "", false
	}
	return strings.TrimSpace(req.ItemID), true
}

// decorate додає до елемента посилання на Storage, де лежать байти зображення.
func (s *Server) decorate(it *Item) {
	if s.storageURL != "" {
		parts := strings.Split(it.FolderPath, "/")
		for i := range parts {
			parts[i] = url.PathEscape(parts[i])
		}
		parts = append(parts, "images", url.PathEscape(it.ID))
		it.StorageURL = s.storageURL + "/" + strings.Join(parts, "/")
	}
}

func folderPath(uid string, names []string) string {
	path := uid
	if len(names) != 0 {
		path += "/" + strings.Join(names, "/")
	}
	return path
}

func displayPath(uid string, names []string) string {
	p := "/" + uid
	for _, n := range names {
		p += "/" + n
	}
	return p
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusNotFound, "not found")
	case errors.Is(err, ErrConflict):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, ErrRoot), errors.Is(err, ErrCycle), errors.Is(err, ErrInvalid):
		writeError(w, http.StatusBadRequest, err.Error())
	default:
		log.Printf("internal error: %v", err)
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}

// cleanName обрізає пробіли й перевіряє ім'я папки чи файлу.
func cleanName(s string) (string, bool) {
	s = strings.TrimSpace(s)
	n := utf8.RuneCountInString(s)
	if n == 0 || n > 255 || strings.ContainsAny(s, `/\`) || s == "." || s == ".." {
		return "", false
	}
	return s, true
}

// cleanFolderName додатково резервує ім'я "item": ним закінчується шлях до елемента.
func cleanFolderName(s string) (string, bool) {
	name, ok := cleanName(s)
	if !ok || strings.EqualFold(name, "item") {
		return "", false
	}
	return name, true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func readJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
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
