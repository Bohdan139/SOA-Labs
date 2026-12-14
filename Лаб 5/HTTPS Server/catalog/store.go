package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

var (
	ErrNotFound = errors.New("not found")
	ErrConflict = errors.New("an entry with this name or id already exists")
	ErrRoot     = errors.New("the root folder cannot be changed or deleted")
	ErrCycle    = errors.New("a folder cannot be moved into itself or its descendants")
	ErrInvalid  = errors.New("invalid request")
)

type Folder struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"createdAt"`
}

type Item struct {
	ID          string    `json:"id"`
	FolderID    string    `json:"folderId,omitempty"`
	FolderPath  string    `json:"folderPath,omitempty"`
	Name        string    `json:"name"`
	ContentType string    `json:"contentType,omitempty"`
	Size        int64     `json:"size"`
	StorageKey  string    `json:"storageKey,omitempty"`
	StorageURL  string    `json:"storageUrl,omitempty"` // заповнює обробник: де Storage віддає байти зображення
	UploadedBy  string    `json:"uploadedBy"`
	UploadedAt  time.Time `json:"uploadedAt"`
}

// Listing: вміст папки. Names (шлях від кореня без кореня) не потрапляє в JSON:
// обробник будує з нього рядок path.
type Listing struct {
	Folder  Folder   `json:"folder"`
	Path    string   `json:"path"`
	Folders []Folder `json:"folders"`
	Items   []Item   `json:"items"`
	Names   []string `json:"-"`
}

type NewItem struct {
	ID          string
	FolderPath  string
	Name        string
	ContentType string
	Size        int64
	StorageKey  string
	UploadedBy  string
}

type CatalogOutbox struct {
	ID         string
	SagaID     string
	RoutingKey string
	Payload    map[string]any
	Status     string
	Attempts   int
	Version    int64
}

// Запити, що перевіряють належність вузла дереву користувача:
// (User)-[:OWNS]->(кореневий Folder)-[:CONTAINS*]->(вузол)
const (
	ownedFolder = `MATCH (:User {id: $uid})-[:OWNS]->(:Folder)-[:CONTAINS*0..]->(f:Folder {id: $fid})`
	ownedItem   = `MATCH (:User {id: $uid})-[:OWNS]->(:Folder)-[:CONTAINS*1..]->(i:Item {id: $iid})`
)

type Store struct {
	driver neo4j.DriverWithContext
	db     string
}

func NewStore(ctx context.Context, uri, user, password, database string) (*Store, error) {
	driver, err := neo4j.NewDriverWithContext(uri, neo4j.BasicAuth(user, password, ""))
	if err != nil {
		return nil, err
	}
	if err := driver.VerifyConnectivity(ctx); err != nil {
		driver.Close(ctx)
		return nil, err
	}
	s := &Store{driver: driver, db: database}
	if err := s.initSchema(ctx); err != nil {
		driver.Close(ctx)
		return nil, err
	}
	return s, nil
}

func (s *Store) Close(ctx context.Context)      { s.driver.Close(ctx) }
func (s *Store) Ping(ctx context.Context) error { return s.driver.VerifyConnectivity(ctx) }

func (s *Store) initSchema(ctx context.Context) error {
	session := s.driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: s.db})
	defer session.Close(ctx)

	queries := []string{
		`CREATE CONSTRAINT user_id IF NOT EXISTS FOR (u:User) REQUIRE u.id IS UNIQUE`,
		`CREATE CONSTRAINT folder_id IF NOT EXISTS FOR (f:Folder) REQUIRE f.id IS UNIQUE`,
		`CREATE CONSTRAINT item_id IF NOT EXISTS FOR (i:Item) REQUIRE i.id IS UNIQUE`,
		`CREATE CONSTRAINT inbox_message_id IF NOT EXISTS FOR (m:InboxMessage) REQUIRE m.id IS UNIQUE`,
		`CREATE CONSTRAINT outbox_message_id IF NOT EXISTS FOR (m:OutboxMessage) REQUIRE m.id IS UNIQUE`,
		`MATCH p=(root:Folder {isRoot: true})-[:CONTAINS*1..]->(i:Item)
		 WHERE i.folderPath IS NULL
		 SET i.folderPath = reduce(acc = substring(root.id, 5), folder IN nodes(p)[1..-1] | acc + '/' + folder.name)`,
	}
	for _, q := range queries {
		res, err := session.Run(ctx, q, nil)
		if err != nil {
			return err
		}
		if _, err := res.Consume(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) write(ctx context.Context, fn func(tx neo4j.ManagedTransaction) (any, error)) (any, error) {
	session := s.driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: s.db})
	defer session.Close(ctx)
	return session.ExecuteWrite(ctx, fn)
}

func (s *Store) read(ctx context.Context, fn func(tx neo4j.ManagedTransaction) (any, error)) (any, error) {
	session := s.driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: s.db})
	defer session.Close(ctx)
	return session.ExecuteRead(ctx, fn)
}

// ---- допоміжні функції для роботи з результатами ----

func run(ctx context.Context, tx neo4j.ManagedTransaction, q string, p map[string]any) ([]*neo4j.Record, error) {
	res, err := tx.Run(ctx, q, p)
	if err != nil {
		return nil, err
	}
	return res.Collect(ctx)
}

func exec(ctx context.Context, tx neo4j.ManagedTransaction, q string, p map[string]any) error {
	res, err := tx.Run(ctx, q, p)
	if err != nil {
		return err
	}
	_, err = res.Consume(ctx)
	return err
}

func str(r *neo4j.Record, key string) string {
	v, _ := r.Get(key)
	s, _ := v.(string)
	return s
}

func num(r *neo4j.Record, key string) int64 {
	v, _ := r.Get(key)
	n, _ := v.(int64)
	return n
}

func flag(r *neo4j.Record, key string) bool {
	v, _ := r.Get(key)
	b, _ := v.(bool)
	return b
}

func ts(r *neo4j.Record, key string) time.Time {
	return time.UnixMilli(num(r, key)).UTC()
}

func newID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:]), nil
}

func itemFromRecord(r *neo4j.Record) Item {
	return Item{
		ID:          str(r, "id"),
		FolderID:    str(r, "folder_id"),
		FolderPath:  str(r, "folder_path"),
		Name:        str(r, "name"),
		ContentType: str(r, "content_type"),
		Size:        num(r, "size"),
		StorageKey:  str(r, "storage_key"),
		UploadedBy:  str(r, "uploaded_by"),
		UploadedAt:  ts(r, "uploaded_at"),
	}
}

func ownsFolder(ctx context.Context, tx neo4j.ManagedTransaction, uid, fid string) (bool, error) {
	recs, err := run(ctx, tx, ownedFolder+` RETURN f.id AS id`, map[string]any{"uid": uid, "fid": fid})
	return len(recs) > 0, err
}

// nameTaken перевіряє унікальність імені серед дітей папки (без урахування регістру).
func nameTaken(ctx context.Context, tx neo4j.ManagedTransaction, parentID, name, exceptID string) (bool, error) {
	recs, err := run(ctx, tx, `
		MATCH (:Folder {id: $pid})-[:CONTAINS]->(c)
		WHERE toLower(c.name) = toLower($name) AND c.id <> $except
		RETURN count(c) AS n`,
		map[string]any{"pid": parentID, "name": name, "except": exceptID})
	if err != nil || len(recs) == 0 {
		return false, err
	}
	return num(recs[0], "n") > 0, nil
}

func countOf(ctx context.Context, tx neo4j.ManagedTransaction, q string, p map[string]any) (int64, error) {
	recs, err := run(ctx, tx, q, p)
	if err != nil || len(recs) == 0 {
		return 0, err
	}
	return num(recs[0], "n"), nil
}

// ---- кореневі папки ----

func RootID(uid string) string { return "root-" + uid }

// EnsureRoot створює (якщо потрібно) вузол користувача та його кореневу папку.
func (s *Store) EnsureRoot(ctx context.Context, uid string) (string, error) {
	rid := RootID(uid)
	_, err := s.write(ctx, func(tx neo4j.ManagedTransaction) (any, error) {
		return nil, exec(ctx, tx, `
			MERGE (u:User {id: $uid})
			MERGE (r:Folder {id: $rid})
			  ON CREATE SET r.name = 'root', r.isRoot = true, r.createdAt = $now
			MERGE (u)-[:OWNS]->(r)`,
			map[string]any{"uid": uid, "rid": rid, "now": time.Now().UnixMilli()})
	})
	return rid, err
}

// ResolveFolder перетворює псевдонім "root" (або порожній id) на id кореневої папки.
func (s *Store) ResolveFolder(ctx context.Context, uid, raw string) (string, error) {
	if raw == "" || raw == "root" {
		return s.EnsureRoot(ctx, uid)
	}
	return raw, nil
}

// ---- шляхи у стилі файлової системи ----

const maxPathDepth = 32

func folderPathParts(uid, folderPath string) ([]string, error) {
	parts := strings.Split(folderPath, "/")
	if uid == "" || len(parts) == 0 || parts[0] != uid || len(parts)-1 > maxPathDepth {
		return nil, ErrInvalid
	}
	names := parts[1:]
	for _, part := range names {
		name, ok := cleanFolderName(part)
		if !ok || name != part {
			return nil, ErrInvalid
		}
	}
	return names, nil
}

// ResolvePath знаходить папку за ланцюжком імен від кореня користувача:
// [A, B, C] означає /A/B/C. Порожній шлях означає кореневу папку.
// Імена порівнюються без урахування регістру; обхід виконується одним запитом.
func (s *Store) ResolvePath(ctx context.Context, uid string, names []string) (string, error) {
	if len(names) == 0 {
		return s.EnsureRoot(ctx, uid)
	}
	if len(names) > maxPathDepth {
		return "", ErrNotFound
	}

	res, err := s.read(ctx, func(tx neo4j.ManagedTransaction) (any, error) {
		return resolvePathTx(ctx, tx, uid, names)
	})
	if err != nil {
		return "", err
	}
	return res.(string), nil
}

func resolvePathTx(ctx context.Context, tx neo4j.ManagedTransaction, uid string, names []string) (string, error) {
	if len(names) == 0 {
		return RootID(uid), nil
	}
	if len(names) > maxPathDepth {
		return "", ErrNotFound
	}
	params := map[string]any{"root": RootID(uid)}
	var q strings.Builder
	var conds []string
	q.WriteString("MATCH (:Folder {id: $root})")
	for i, n := range names {
		fmt.Fprintf(&q, "-[:CONTAINS]->(f%d:Folder)", i)
		params[fmt.Sprintf("n%d", i)] = n
		conds = append(conds, fmt.Sprintf("toLower(f%d.name) = toLower($n%d)", i, i))
	}
	fmt.Fprintf(&q, " WHERE %s RETURN f%d.id AS id", strings.Join(conds, " AND "), len(names)-1)
	recs, err := run(ctx, tx, q.String(), params)
	if err != nil {
		return "", err
	}
	if len(recs) == 0 {
		return "", ErrNotFound
	}
	return str(recs[0], "id"), nil
}

// GetItemInFolder повертає елемент лише якщо він лежить саме в цій папці
// (як файл за повним шляхом: той самий id в іншій папці не підходить).
func (s *Store) GetItemInFolder(ctx context.Context, uid, fid, iid string) (*Item, error) {
	it, err := s.GetItem(ctx, uid, iid)
	if err != nil {
		return nil, err
	}
	if it.FolderID != fid {
		return nil, ErrNotFound
	}
	return it, nil
}

// ---- папки ----

func (s *Store) ListFolder(ctx context.Context, uid, fid string) (*Listing, error) {
	res, err := s.read(ctx, func(tx neo4j.ManagedTransaction) (any, error) {
		params := map[string]any{"uid": uid, "fid": fid, "rid": RootID(uid)}

		recs, err := run(ctx, tx,
			ownedFolder+` RETURN f.id AS id, f.name AS name, f.createdAt AS created_at`, params)
		if err != nil {
			return nil, err
		}
		if len(recs) == 0 {
			return nil, ErrNotFound
		}
		l := &Listing{
			Folder:  Folder{ID: str(recs[0], "id"), Name: str(recs[0], "name"), CreatedAt: ts(recs[0], "created_at")},
			Names:   []string{},
			Folders: []Folder{},
			Items:   []Item{},
		}

		kids, err := run(ctx, tx, `
			MATCH (:Folder {id: $fid})-[:CONTAINS]->(c)
			RETURN labels(c)[0] AS kind, c.id AS id, c.name AS name, c.createdAt AS created_at,
			       c.contentType AS content_type, c.size AS size, c.storageKey AS storage_key,
			       c.folderPath AS folder_path, c.uploadedBy AS uploaded_by, c.uploadedAt AS uploaded_at
			ORDER BY kind, toLower(name)`, params)
		if err != nil {
			return nil, err
		}
		for _, k := range kids {
			if str(k, "kind") == "Folder" {
				l.Folders = append(l.Folders, Folder{ID: str(k, "id"), Name: str(k, "name"), CreatedAt: ts(k, "created_at")})
			} else {
				l.Items = append(l.Items, itemFromRecord(k))
			}
		}

		// хлібні крихти: шлях від кореня до папки
		paths, err := run(ctx, tx, `
			MATCH p = (:Folder {id: $rid})-[:CONTAINS*0..]->(:Folder {id: $fid})
			RETURN [n IN nodes(p) | {id: n.id, name: n.name}] AS path`, params)
		if err != nil {
			return nil, err
		}
		if len(paths) > 0 {
			raw, _ := paths[0].Get("path")
			list, _ := raw.([]any)
			for i, e := range list {
				if i == 0 {
					continue // коренева папка в шлях не входить
				}
				m, _ := e.(map[string]any)
				name, _ := m["name"].(string)
				l.Names = append(l.Names, name)
			}
		}
		return l, nil
	})
	if err != nil {
		return nil, err
	}
	return res.(*Listing), nil
}

func (s *Store) CreateFolder(ctx context.Context, uid, parentID, name string) (*Folder, error) {
	id, err := newID()
	if err != nil {
		return nil, err
	}
	now := time.Now().UnixMilli()

	res, err := s.write(ctx, func(tx neo4j.ManagedTransaction) (any, error) {
		ok, err := ownsFolder(ctx, tx, uid, parentID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrNotFound
		}
		taken, err := nameTaken(ctx, tx, parentID, name, "")
		if err != nil {
			return nil, err
		}
		if taken {
			return nil, ErrConflict
		}
		err = exec(ctx, tx, `
			MATCH (p:Folder {id: $pid})
			CREATE (p)-[:CONTAINS]->(:Folder {id: $id, name: $name, createdAt: $now})`,
			map[string]any{"pid": parentID, "id": id, "name": name, "now": now})
		if err != nil {
			return nil, err
		}
		return &Folder{ID: id, Name: name, CreatedAt: time.UnixMilli(now).UTC()}, nil
	})
	if err != nil {
		return nil, err
	}
	return res.(*Folder), nil
}

// UpdateFolder перейменовує папку та/або переміщує її в іншу папку.
func (s *Store) UpdateFolder(ctx context.Context, uid, fid string, newName, newParent *string) (*Folder, error) {
	res, err := s.write(ctx, func(tx neo4j.ManagedTransaction) (any, error) {
		recs, err := run(ctx, tx, ownedFolder+`
			OPTIONAL MATCH (p:Folder)-[:CONTAINS]->(f)
			RETURN f.name AS name, f.isRoot AS is_root, f.createdAt AS created_at, p.id AS parent_id`,
			map[string]any{"uid": uid, "fid": fid})
		if err != nil {
			return nil, err
		}
		if len(recs) == 0 {
			return nil, ErrNotFound
		}
		cur := recs[0]
		if flag(cur, "is_root") {
			return nil, ErrRoot
		}
		curName, curParent := str(cur, "name"), str(cur, "parent_id")

		targetParent := curParent
		if newParent != nil && *newParent != curParent {
			ok, err := ownsFolder(ctx, tx, uid, *newParent)
			if err != nil {
				return nil, err
			}
			if !ok {
				return nil, ErrNotFound
			}
			// захист від циклу: нова батьківська папка не може бути нащадком переміщуваної
			n, err := countOf(ctx, tx, `
				MATCH (:Folder {id: $fid})-[:CONTAINS*0..]->(np:Folder {id: $np})
				RETURN count(np) AS n`, map[string]any{"fid": fid, "np": *newParent})
			if err != nil {
				return nil, err
			}
			if n > 0 {
				return nil, ErrCycle
			}
			targetParent = *newParent
		}

		targetName := curName
		if newName != nil {
			targetName = *newName
		}
		taken, err := nameTaken(ctx, tx, targetParent, targetName, fid)
		if err != nil {
			return nil, err
		}
		if taken {
			return nil, ErrConflict
		}

		if targetParent != curParent {
			err = exec(ctx, tx, `
				MATCH (:Folder)-[r:CONTAINS]->(f:Folder {id: $fid})
				MATCH (np:Folder {id: $np})
				DELETE r
				CREATE (np)-[:CONTAINS]->(f)`, map[string]any{"fid": fid, "np": targetParent})
			if err != nil {
				return nil, err
			}
		}
		if targetName != curName {
			err = exec(ctx, tx, `MATCH (f:Folder {id: $fid}) SET f.name = $name`,
				map[string]any{"fid": fid, "name": targetName})
			if err != nil {
				return nil, err
			}
		}
		if err := refreshItemFolderPaths(ctx, tx, uid); err != nil {
			return nil, err
		}
		return &Folder{ID: fid, Name: targetName, CreatedAt: ts(cur, "created_at")}, nil
	})
	if err != nil {
		return nil, err
	}
	return res.(*Folder), nil
}

func refreshItemFolderPaths(ctx context.Context, tx neo4j.ManagedTransaction, uid string) error {
	return exec(ctx, tx, `
		MATCH p=(:Folder {id: $rid})-[:CONTAINS*1..]->(i:Item)
		SET i.folderPath = reduce(acc = $uid, folder IN nodes(p)[1..-1] | acc + '/' + folder.name)`,
		map[string]any{"rid": RootID(uid), "uid": uid})
}

// DeleteFolder видаляє папку разом з усіма вкладеними папками й елементами.
// Повертає storage_key видалених елементів, щоб Storage міг прибрати файли.
func (s *Store) DeleteFolder(ctx context.Context, uid, fid string) ([]string, error) {
	res, err := s.write(ctx, func(tx neo4j.ManagedTransaction) (any, error) {
		params := map[string]any{"uid": uid, "fid": fid}

		recs, err := run(ctx, tx, ownedFolder+` RETURN f.isRoot AS is_root`, params)
		if err != nil {
			return nil, err
		}
		if len(recs) == 0 {
			return nil, ErrNotFound
		}
		if flag(recs[0], "is_root") {
			return nil, ErrRoot
		}

		keysRecs, err := run(ctx, tx, `
			MATCH (:Folder {id: $fid})-[:CONTAINS*1..]->(i:Item)
			RETURN i.storageKey AS key`, params)
		if err != nil {
			return nil, err
		}
		keys := []string{}
		for _, r := range keysRecs {
			if k := str(r, "key"); k != "" {
				keys = append(keys, k)
			}
		}

		err = exec(ctx, tx, `
			MATCH (f:Folder {id: $fid})
			OPTIONAL MATCH (f)-[:CONTAINS*1..]->(d)
			DETACH DELETE d, f`, params)
		if err != nil {
			return nil, err
		}
		return keys, nil
	})
	if err != nil {
		return nil, err
	}
	return res.([]string), nil
}

// ---- елементи (зображення) ----

func (s *Store) CreateItem(ctx context.Context, uid, folderID string, in NewItem) (*Item, error) {
	if in.ID == "" {
		id, err := newID()
		if err != nil {
			return nil, err
		}
		in.ID = id
	}
	if in.UploadedBy == "" {
		in.UploadedBy = uid
	}
	now := time.Now().UnixMilli()

	res, err := s.write(ctx, func(tx neo4j.ManagedTransaction) (any, error) {
		ok, err := ownsFolder(ctx, tx, uid, folderID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrNotFound
		}
		exists, err := countOf(ctx, tx, `MATCH (i:Item {id: $id}) RETURN count(i) AS n`, map[string]any{"id": in.ID})
		if err != nil {
			return nil, err
		}
		if exists > 0 {
			return nil, ErrConflict
		}
		taken, err := nameTaken(ctx, tx, folderID, in.Name, "")
		if err != nil {
			return nil, err
		}
		if taken {
			return nil, ErrConflict
		}
		err = exec(ctx, tx, `
			MATCH (p:Folder {id: $pid})
			CREATE (p)-[:CONTAINS]->(:Item {
				id: $id, name: $name, contentType: $ct, size: $size, folderPath: $folder_path,
				storageKey: $key, uploadedBy: $by, uploadedAt: $now
			})`,
			map[string]any{
				"pid": folderID, "id": in.ID, "name": in.Name, "ct": in.ContentType,
				"size": in.Size, "key": in.StorageKey, "by": in.UploadedBy, "now": now,
				"folder_path": in.FolderPath,
			})
		if err != nil {
			return nil, err
		}
		return &Item{
			ID: in.ID, FolderID: folderID, FolderPath: in.FolderPath, Name: in.Name, ContentType: in.ContentType,
			Size: in.Size, StorageKey: in.StorageKey, UploadedBy: in.UploadedBy,
			UploadedAt: time.UnixMilli(now).UTC(),
		}, nil
	})
	if err != nil {
		return nil, err
	}
	return res.(*Item), nil
}

// CheckPathAccess confirms that the user owns folderPath and, if imageID is
// provided, contains that image at the requested path.
func (s *Store) CheckPathAccess(ctx context.Context, uid, folderPath, imageID string) (bool, error) {
	names, err := folderPathParts(uid, folderPath)
	if err != nil {
		return false, nil
	}
	fid, err := s.ResolvePath(ctx, uid, names)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if imageID == "" {
		return true, nil
	}
	_, err = s.GetItemInFolder(ctx, uid, fid, imageID)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

func getItemTx(ctx context.Context, tx neo4j.ManagedTransaction, uid, iid string) (*Item, error) {
	recs, err := run(ctx, tx, ownedItem+`
		MATCH (p:Folder)-[:CONTAINS]->(i)
		RETURN i.id AS id, p.id AS folder_id, i.name AS name, i.contentType AS content_type,
		       i.size AS size, i.storageKey AS storage_key, i.uploadedBy AS uploaded_by,
		       i.folderPath AS folder_path, i.uploadedAt AS uploaded_at`,
		map[string]any{"uid": uid, "iid": iid})
	if err != nil {
		return nil, err
	}
	if len(recs) == 0 {
		return nil, ErrNotFound
	}
	it := itemFromRecord(recs[0])
	return &it, nil
}

func (s *Store) GetItem(ctx context.Context, uid, iid string) (*Item, error) {
	res, err := s.read(ctx, func(tx neo4j.ManagedTransaction) (any, error) {
		return getItemTx(ctx, tx, uid, iid)
	})
	if err != nil {
		return nil, err
	}
	return res.(*Item), nil
}

func (s *Store) RenameItem(ctx context.Context, uid, iid, name string) (*Item, error) {
	res, err := s.write(ctx, func(tx neo4j.ManagedTransaction) (any, error) {
		it, err := getItemTx(ctx, tx, uid, iid)
		if err != nil {
			return nil, err
		}
		taken, err := nameTaken(ctx, tx, it.FolderID, name, iid)
		if err != nil {
			return nil, err
		}
		if taken {
			return nil, ErrConflict
		}
		err = exec(ctx, tx, `MATCH (i:Item {id: $iid}) SET i.name = $name`,
			map[string]any{"iid": iid, "name": name})
		if err != nil {
			return nil, err
		}
		it.Name = name
		return it, nil
	})
	if err != nil {
		return nil, err
	}
	return res.(*Item), nil
}

// DeleteItem видаляє елемент і повертає його storage_key.
func (s *Store) ProcessUploaded(ctx context.Context, messageID, sagaID string, in NewItem) (bool, error) {
	res, err := s.write(ctx, func(tx neo4j.ManagedTransaction) (any, error) {
		recs, err := run(ctx, tx, `OPTIONAL MATCH (m:InboxMessage {id:$id}) RETURN m.id AS id`, map[string]any{"id": messageID})
		if err != nil {
			return nil, err
		}
		if len(recs) > 0 {
			if v, _ := recs[0].Get("id"); v != nil {
				return false, nil
			}
		}
		if err := exec(ctx, tx, `MERGE (m:InboxMessage {id:$id}) ON CREATE SET m.receivedAt=$now`,
			map[string]any{"id": messageID, "now": time.Now().UnixMilli()}); err != nil {
			return nil, err
		}

		folderNames, err := folderPathParts(in.UploadedBy, in.FolderPath)
		if err != nil {
			return nil, fmt.Errorf("%w: bad image.uploaded folder_path", ErrInvalid)
		}
		folderID, err := resolvePathTx(ctx, tx, in.UploadedBy, folderNames)
		if err != nil {
			return nil, err
		}
		ok, err := ownsFolder(ctx, tx, in.UploadedBy, folderID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrNotFound
		}
		exists, err := countOf(ctx, tx, `MATCH (i:Item {id:$id}) RETURN count(i) AS n`, map[string]any{"id": in.ID})
		if err != nil {
			return nil, err
		}
		if exists > 0 {
			return false, nil
		}
		taken, err := nameTaken(ctx, tx, folderID, in.Name, "")
		if err != nil {
			return nil, err
		}
		if taken {
			return nil, ErrConflict
		}
		now := time.Now().UnixMilli()
		if err := exec(ctx, tx, `
			MATCH (p:Folder {id:$pid})
			CREATE (p)-[:CONTAINS]->(:Item {id:$id,name:$name,contentType:$ct,size:$size,folderPath:$folder_path,storageKey:$key,uploadedBy:$by,uploadedAt:$now})`,
			map[string]any{"pid": folderID, "id": in.ID, "name": in.Name, "ct": in.ContentType, "size": in.Size, "folder_path": in.FolderPath, "key": in.StorageKey, "by": in.UploadedBy, "now": now}); err != nil {
			return nil, err
		}
		payload := map[string]any{"saga_id": sagaID, "message_id": messageID, "image_id": in.ID, "user_id": in.UploadedBy, "storage_key": in.StorageKey}
		payloadJSON, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		if err := exec(ctx, tx, `
			CREATE (:OutboxMessage {id:$id,sagaId:$saga,routingKey:'image.registered',payload:$payload,status:'PENDING',attempts:0,version:1,createdAt:$now})`,
			map[string]any{"id": messageID + "-registered", "saga": sagaID, "payload": string(payloadJSON), "now": now}); err != nil {
			return nil, err
		}
		return true, nil
	})
	if err != nil {
		return false, err
	}
	return res.(bool), nil
}

func (s *Store) ReadyOutbox(ctx context.Context, limit int) ([]CatalogOutbox, error) {
	recs, err := s.write(ctx, func(tx neo4j.ManagedTransaction) (any, error) {
		return run(ctx, tx, `MATCH (m:OutboxMessage) WHERE m.status='PENDING'
 WITH m ORDER BY m.createdAt LIMIT $limit
 SET m.status='CLAIMED',m.version=coalesce(m.version,0)+1
 RETURN m.id AS id,m.sagaId AS saga,m.routingKey AS routing,m.payload AS payload,m.status AS status,m.attempts AS attempts,m.version AS version`,
			map[string]any{"limit": limit})
	})
	if err != nil {
		return nil, err
	}
	out := []CatalogOutbox{}
	for _, r := range recs.([]*neo4j.Record) {
		payload, _ := r.Get("payload")
		pm, _ := payload.(map[string]any)
		if payloadString, ok := payload.(string); ok {
			pm = map[string]any{}
			if err := json.Unmarshal([]byte(payloadString), &pm); err != nil {
				return nil, err
			}
		}
		out = append(out, CatalogOutbox{ID: str(r, "id"), SagaID: str(r, "saga"), RoutingKey: str(r, "routing"), Payload: pm, Status: str(r, "status"), Attempts: int(num(r, "attempts")), Version: num(r, "version")})
	}
	return out, nil
}

func (s *Store) PublishOutboxSuccess(ctx context.Context, id string) error {
	_, err := s.write(ctx, func(tx neo4j.ManagedTransaction) (any, error) {
		return nil, exec(ctx, tx, `MATCH (m:OutboxMessage {id:$id}) WHERE m.status='CLAIMED' SET m.status='PUBLISHED',m.publishedAt=$now`,
			map[string]any{"id": id, "now": time.Now().UnixMilli()})
	})
	return err
}

func (s *Store) PublishOutboxFailed(ctx context.Context, id string, delay time.Duration) error {
	_, err := s.write(ctx, func(tx neo4j.ManagedTransaction) (any, error) {
		return nil, exec(ctx, tx, `MATCH (m:OutboxMessage {id:$id}) WHERE m.status='CLAIMED'
 SET m.status='PENDING',m.attempts=coalesce(m.attempts,0)+1,m.nextAttemptAt=$next`,
			map[string]any{"id": id, "next": time.Now().Add(delay).UnixMilli()})
	})
	return err
}

func (s *Store) DeleteItem(ctx context.Context, uid, iid string) (string, error) {
	res, err := s.write(ctx, func(tx neo4j.ManagedTransaction) (any, error) {
		it, err := getItemTx(ctx, tx, uid, iid)
		if err != nil {
			return nil, err
		}
		err = exec(ctx, tx, `MATCH (i:Item {id: $iid}) DETACH DELETE i`, map[string]any{"iid": iid})
		if err != nil {
			return nil, err
		}
		return it.StorageKey, nil
	})
	if err != nil {
		return "", err
	}
	return res.(string), nil
}
