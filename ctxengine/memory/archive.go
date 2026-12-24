/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package memory

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"go.bison9.com/agent/ctxengine/internal/iox"
	"go.bison9.com/agent/spawnllm"
)

// ErrArchiveUnavailable is returned when the ArchiveStore failed to open and
// all subsequent operations are no-ops or empty returns. Exported so callers
// can distinguish graceful-degradation failures from real errors.
var ErrArchiveUnavailable = errors.New("memory: archive unavailable")

// ErrKeyCollision matches (errors.Is) every *KeyCollisionError.
var ErrKeyCollision = errors.New("memory: session file holds another session")

// KeyCollisionError is returned when a session's file already holds a
// different session: two keys that SanitizeSessionKey maps to one file name
// (a:b, a/b and a_b), or that a case-insensitive file system treats as one.
// Nothing is read from or written to the file beyond opening it and reading
// its key, and its stored key is kept.
type KeyCollisionError struct {
	Requested string // the key the caller asked for
	Stored    string // the key the file holds
	Path      string // the session file
}

// Error names the requested key and the file, not the key the file holds:
// that belongs to another session and the message may reach a user or a
// model.
func (e *KeyCollisionError) Error() string {
	return fmt.Sprintf("memory: session %q cannot use %s: the file holds another session",
		e.Requested, filepath.Base(e.Path))
}

// Is reports whether target is ErrKeyCollision.
func (e *KeyCollisionError) Is(target error) bool { return target == ErrKeyCollision }

// archiveSchema is the whole per-session database: the all-time message
// archive with its FTS index, the summary checkpoints, the live window the
// model is shown (window.seq shares the messages.seq space; created_at is unix
// nanoseconds, see StoredMessage) and the single session_state row that used
// to live in <key>.meta.json (timestamps in unix nanoseconds). Truncating the
// window deletes rows; there is no skip offset.
const archiveSchema = `
CREATE TABLE IF NOT EXISTS messages (
    seq          INTEGER PRIMARY KEY,
    role         TEXT    NOT NULL,
    payload      TEXT    NOT NULL,
    text         TEXT    NOT NULL,
    created_at   INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_created_at ON messages(created_at);
CREATE VIRTUAL TABLE IF NOT EXISTS messages_fts USING fts5(
    text,
    content='messages',
    content_rowid='seq'
);
CREATE TRIGGER IF NOT EXISTS messages_ai AFTER INSERT ON messages BEGIN
    INSERT INTO messages_fts(rowid, text) VALUES (new.seq, new.text);
END;
CREATE TRIGGER IF NOT EXISTS messages_ad AFTER DELETE ON messages BEGIN
    INSERT INTO messages_fts(messages_fts, rowid, text) VALUES ('delete', old.seq, old.text);
END;
CREATE TABLE IF NOT EXISTS summaries (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    generated_at      INTEGER NOT NULL,
    model             TEXT,
    profile           TEXT,
    source_seq_start  INTEGER,
    source_seq_end    INTEGER,
    covered_seq_start INTEGER,
    covered_seq_end   INTEGER,
    summary           TEXT    NOT NULL
);
CREATE TABLE IF NOT EXISTS window (
    seq        INTEGER PRIMARY KEY,
    role       TEXT    NOT NULL,
    payload    TEXT    NOT NULL,
    created_at INTEGER NOT NULL,
    meta       TEXT    NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS session_state (
    id                             INTEGER PRIMARY KEY CHECK (id = 1),
    key                            TEXT    NOT NULL,
    summary                        TEXT    NOT NULL DEFAULT '',
    next_seq                       INTEGER NOT NULL DEFAULT 0,
    created_at                     INTEGER NOT NULL DEFAULT 0,
    updated_at                     INTEGER NOT NULL DEFAULT 0,
    meaningful_count               INTEGER NOT NULL DEFAULT 0,
    compressed_at_meaningful_count INTEGER NOT NULL DEFAULT 0,
    cooling                        INTEGER NOT NULL DEFAULT 0,
    cooling_since_count            INTEGER NOT NULL DEFAULT 0,
    summary_generated_at           INTEGER NOT NULL DEFAULT 0,
    summary_model                  TEXT    NOT NULL DEFAULT '',
    active_model_index             INTEGER NOT NULL DEFAULT 0,
    expose_reasoning               INTEGER NOT NULL DEFAULT 0,
    show_tool_activity             INTEGER NOT NULL DEFAULT 0,
    pending_turn                   INTEGER NOT NULL DEFAULT 0,
    billing_code                   TEXT    NOT NULL DEFAULT ''
);
`

// addedColumn is a column added to a table after the table was first
// released, with its definition.
type addedColumn struct{ table, name, def string }

// addedColumns are the columns added since their tables were first released:
// a writable open adds those a file lacks (addMissingColumns).
var addedColumns = []addedColumn{
	{"session_state", "billing_code", "TEXT NOT NULL DEFAULT ''"},
	{"window", "meta", "TEXT NOT NULL DEFAULT ''"},
}

// SummaryCheckpoint is one record of the legacy <base>.summaries.jsonl
// checkpoint log, imported into the summaries table when an archive is opened.
type SummaryCheckpoint struct {
	ID              int       `json:"id"`
	GeneratedAt     time.Time `json:"generated_at"`
	Model           string    `json:"model,omitempty"`
	SourceSeqStart  int64     `json:"source_seq_start"`
	SourceSeqEnd    int64     `json:"source_seq_end"`
	CoveredSeqStart int64     `json:"covered_seq_start"`
	CoveredSeqEnd   int64     `json:"covered_seq_end"`
	PrevHash        string    `json:"prev_hash,omitempty"`
	SummaryHash     string    `json:"summary_hash"`
	Summary         string    `json:"summary"`
}

// SearchResult holds one result from an ArchiveStore.Search call.
// It pairs the archive sequence number and timestamp with the deserialized message.
type SearchResult struct {
	Seq       int64
	CreatedAt time.Time
	Message   spawnllm.Message
}

// SummaryRecord is the full stored representation of a context-summary
// checkpoint, including the marshaled summary body.
type SummaryRecord struct {
	ID              int64
	GeneratedAt     time.Time
	Model           string
	Profile         string
	SourceSeqStart  int64
	SourceSeqEnd    int64
	CoveredSeqStart int64
	CoveredSeqEnd   int64
	Summary         string
}

// SummaryMeta is the metadata-only view of a stored summary (no body). Returned
// by ListSummaries so callers can enumerate checkpoints cheaply.
type SummaryMeta struct {
	ID              int64
	GeneratedAt     time.Time
	Model           string
	Profile         string
	SourceSeqStart  int64
	SourceSeqEnd    int64
	CoveredSeqStart int64
	CoveredSeqEnd   int64
}

// ArchiveStore is an append-only SQLite store for session message archives.
// It supports FTS5 full-text search and efficient seq-range retrieval.
//
// The caller (ContextManager) is the sole writer. Readers open separate
// read-only connections (openReadOnly); WAL mode lets them read while the
// writer writes, and the busy timeout in their DSN makes them wait out the
// locks WAL does not exempt them from rather than fail at once.
type ArchiveStore struct {
	db          *sql.DB
	path        string
	key         string       // the session key the file is opened for; "" when opened by path
	mu          sync.Mutex   // held only for writes (Append, Delete)
	unavailable bool         // set true when Open fails; all ops are no-ops
	log         *slog.Logger // tagged with the component "memory"; nil discards
}

// logger returns the store's logger, or one that discards when it has none.
func (a *ArchiveStore) logger() *slog.Logger {
	if a.log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return a.log
}

// OpenReadOnly creates a read-only ArchiveStore for an existing archive at path.
// Only QueryRange, Search, and Bounds are valid on the returned store; each
// opens its own short-lived read-only SQLite connection. No write connection,
// WAL pragma, or schema creation is performed.
// Returns ErrArchiveUnavailable if the file does not exist or is unreadable.
// The store logs to log, tagged with the component "memory"; nil discards.
func OpenReadOnly(path string, log *slog.Logger) (*ArchiveStore, error) {
	// Verify the file exists before returning the store.
	if _, err := os.Stat(path); err != nil {
		return &ArchiveStore{path: path, unavailable: true}, ErrArchiveUnavailable
	}
	return &ArchiveStore{path: path, log: componentLog(log)}, nil
}

// OpenSessionReadOnly is OpenReadOnly for the session key's file under dir
// (ArchivePath). When the file holds a different session it returns a
// *KeyCollisionError and an unavailable store, having read nothing else. A
// file Open has created but not yet initialised (it is opening it at this
// moment) is ErrArchiveUnavailable, as a missing one is.
func OpenSessionReadOnly(dir, key string, log *slog.Logger) (*ArchiveStore, error) {
	a, err := OpenReadOnly(ArchivePath(dir, key), log)
	if err != nil {
		return a, err
	}
	unavailable := &ArchiveStore{path: a.path, unavailable: true}
	db, done, err := a.openRead()
	if err != nil {
		return unavailable, err
	}
	defer done()
	err = retryBusy(time.Now(), func() error {
		ok, tableErr := hasTable(db, "messages")
		if tableErr != nil {
			return tableErr
		}
		if !ok {
			return ErrArchiveUnavailable
		}
		return checkKey(db, a.path, key)
	})
	if err != nil {
		return unavailable, err
	}
	a.key = key
	return a, nil
}

// busyTimeoutMillis is how long a connection waits for a lock before failing
// with SQLITE_BUSY. Writers and readers both carry it in their DSN, so a
// connection the pool opens to replace a discarded one has it too.
const busyTimeoutMillis = 2000

// openReadOnly opens a short-lived read-only connection to the database at
// path. The busy timeout rides in the DSN so every connection the pool opens
// has it, not only one that ran a PRAGMA. Without it a reader that meets a
// lock — the writer switching journal mode on open, WAL recovery after a
// crash, a checkpoint that needs the file, or a database still in rollback
// mode — fails at once with "database is locked" instead of waiting for it
// to clear. journal_mode is a property of the file the writer sets once, so
// a reader does not set it.
func openReadOnly(path string) (*sql.DB, error) {
	return sql.Open("sqlite", archiveDSN(path, fmt.Sprintf("mode=ro&_pragma=busy_timeout(%d)", busyTimeoutMillis)))
}

// uriPathEscaper escapes the characters that end or change the path of a
// SQLite file: URI. Every other character, the separators included, reaches
// SQLite as it is, so the file opened is the file named.
var uriPathEscaper = strings.NewReplacer("%", "%25", "?", "%3F", "#", "%23")

// archiveDSN returns the file: URI for the database at path with the query
// params. Without the escaping a '?' in the path would end it (a key "a?b"
// opening the file "a"), and a '#' or '%' would change it.
func archiveDSN(path, params string) string {
	return "file:" + uriPathEscaper.Replace(path) + "?" + params
}

// initRetryInterval is how long Open waits before it retries an
// initialisation step another connection's initialisation made busy.
const initRetryInterval = 10 * time.Millisecond

// retryBusy runs fn, an idempotent step of opening an archive, until it
// succeeds, fails with anything but SQLITE_BUSY, or the busy timeout has
// passed since start. It covers what the busy handler does not: SQLite
// answers SQLITE_BUSY at once, without waiting, when a connection holding a
// read lock asks for the write lock, as switching a new file to WAL does, so
// two connections opening one new file at the same moment would otherwise
// have one of them fail.
func retryBusy(start time.Time, fn func() error) error {
	deadline := start.Add(busyTimeoutMillis * time.Millisecond)
	for {
		err := fn()
		if err == nil || !isBusy(err) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(initRetryInterval)
	}
}

// isBusy reports whether err is SQLITE_BUSY, extended codes included.
func isBusy(err error) bool {
	var se *sqlite.Error
	return errors.As(err, &se) && se.Code()&0xff == sqlite3.SQLITE_BUSY
}

// storedKey returns the session key the database holds: "" when it has no
// session_state table (an archive that predates it, or one a read-only
// connection meets before the writer has created it) or no row yet.
func storedKey(q rowQuerier) (string, error) {
	if ok, err := hasTable(q, "session_state"); err != nil || !ok {
		return "", err
	}
	var key string
	err := q.QueryRow(`SELECT key FROM session_state WHERE id = 1`).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return key, err
}

// rowQuerier is the subset of *sql.DB, *sql.Tx and txConn the key check
// uses.
type rowQuerier interface {
	QueryRow(query string, args ...any) *sql.Row
}

// hasTable reports whether the database has the table name.
func hasTable(q rowQuerier, name string) (bool, error) {
	var n int
	err := q.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&n)
	return n > 0, err
}

// querier is what a read runs its queries on: a database, or a read
// transaction on one.
type querier interface {
	queryRower
	rowQuerier
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// readFrom returns what a read on db runs its queries on. On a store opened
// by path that is db itself. On one opened for a session key it is a read
// transaction that has checked the file still holds that key or none, so the
// check and the read see one snapshot and a file another session took after
// the open is not read; it returns a *KeyCollisionError for such a file.
// end ends the transaction.
func (a *ArchiveStore) readFrom(db *sql.DB) (q querier, end func(), err error) {
	if a.key == "" {
		return db, func() {}, nil
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, nil, err
	}
	end = func() {
		if err := tx.Rollback(); err != nil {
			a.logger().Debug("archive read transaction end failed",
				"path", a.path, "error", err.Error())
		}
	}
	if err := checkKey(tx, a.path, a.key); err != nil {
		end()
		return nil, nil, err
	}
	return tx, end, nil
}

// openRead opens a short-lived read-only connection and returns what to
// query on it (readFrom); done ends the read and closes the connection.
func (a *ArchiveStore) openRead() (q querier, done func(), err error) {
	db, err := openReadOnly(a.path)
	if err != nil {
		return nil, nil, err
	}
	q, end, err := a.readFrom(db)
	if err != nil {
		iox.CloseQuietly(a.logger(), db)
		return nil, nil, err
	}
	return q, func() {
		end()
		iox.CloseQuietly(a.logger(), db)
	}, nil
}

// checkKey returns a *KeyCollisionError when the database at path holds a
// session other than key. A database that holds no key yet belongs to the
// first key that writes one. Keys are compared exactly: neither the store nor
// the migration changes a key before storing it.
func checkKey(q rowQuerier, path, key string) error {
	stored, err := storedKey(q)
	if err != nil {
		return fmt.Errorf("memory: read session key: %w", err)
	}
	if stored != "" && stored != key {
		return &KeyCollisionError{Requested: key, Stored: stored, Path: path}
	}
	return nil
}

// Open opens (or creates) an archive database at path.
// Enables WAL mode, creates schema, and runs an FTS5 integrity check.
// A missing parent directory and database file are created with the modes
// set by opts (DefaultFolderPermissions, DefaultFilePermissions), and an
// existing database and its -wal and -shm files are changed to the file mode.
// On failure it returns a store with unavailable=true plus ErrArchiveUnavailable.
//
// Two connections may open one new file at the same moment: each step of the
// initialisation is idempotent and waits, up to the busy timeout, for the
// other connection's.
func Open(path string, opts ...OpenOption) (*ArchiveStore, error) {
	return openArchive(path, "", opts)
}

// OpenSession is Open for the session key's file under dir (ArchivePath).
// When the file holds a different session it returns a *KeyCollisionError
// and an unavailable store, having written nothing to it. The returned
// store checks the key again in every read and write, inside the
// transaction, so a file another handle gave to a different session in the
// meantime is neither read nor written. Its first write to a file that holds
// no key yet (an archive Append as much as an Update) stores the key, so the
// file is claimed even when nothing else writes the session's state.
func OpenSession(dir, key string, opts ...OpenOption) (*ArchiveStore, error) {
	return openArchive(ArchivePath(dir, key), key, opts)
}

// openArchive opens the archive at path for key ("" when opened by path).
func openArchive(path, key string, opts []OpenOption) (*ArchiveStore, error) {
	cfg := openConfig{folderPerm: DefaultFolderPermissions, filePerm: DefaultFilePermissions}
	for _, o := range opts {
		o(&cfg)
	}
	log := componentLog(cfg.logger)
	if err := prepareArchiveFiles(path, cfg); err != nil {
		log.Warn("archive create failed",
			"path", path, "error", err.Error())
		return &ArchiveStore{path: path, unavailable: true}, ErrArchiveUnavailable
	}

	db, err := sql.Open("sqlite", archiveDSN(path, fmt.Sprintf("_pragma=busy_timeout(%d)", busyTimeoutMillis)))
	if err != nil {
		log.Warn("archive open failed",
			"path", path, "error", err.Error())
		return &ArchiveStore{path: path, unavailable: true}, ErrArchiveUnavailable
	}

	// Single writer connection; no connection pooling needed.
	db.SetMaxOpenConns(1)

	start := time.Now()
	exec := func(query string) error {
		return retryBusy(start, func() error {
			_, err := db.Exec(query)
			return err
		})
	}

	// Enable WAL mode for concurrent reader support.
	if err := exec("PRAGMA journal_mode=WAL"); err != nil {
		iox.CloseQuietly(log, db)
		log.Warn("archive WAL failed",
			"path", path, "error", err.Error())
		return &ArchiveStore{path: path, unavailable: true}, ErrArchiveUnavailable
	}

	// Refuse a file that holds another session before the schema, the FTS
	// check and the legacy summaries import, all of which can write to it.
	// storedKey reads a file without session_state as holding no key.
	if key != "" {
		if err := retryBusy(start, func() error { return checkKey(db, path, key) }); err != nil {
			iox.CloseQuietly(log, db)
			log.Warn("archive refused",
				"path", path, "error", err.Error())
			return &ArchiveStore{path: path, unavailable: true}, err
		}
	}

	// Create schema in one transaction, so a reader sees all of it or none.
	// A failed attempt is rolled back so a retry can begin again.
	if err := retryBusy(start, func() error {
		_, err := db.Exec("BEGIN IMMEDIATE;" + archiveSchema + "COMMIT;")
		if err != nil {
			if _, rbErr := db.Exec("ROLLBACK"); rbErr != nil {
				log.Debug("archive schema rollback", "path", path, "error", rbErr.Error())
			}
		}
		return err
	}); err != nil {
		iox.CloseQuietly(log, db)
		log.Warn("archive schema failed",
			"path", path, "error", err.Error())
		return &ArchiveStore{path: path, unavailable: true}, ErrArchiveUnavailable
	}

	// Columns added since the file was made: checked and added in one
	// transaction, so two connections opening the file do not both add one.
	if err := retryBusy(start, func() error { return addMissingColumns(db) }); err != nil {
		iox.CloseQuietly(log, db)
		log.Warn("archive schema upgrade failed",
			"path", path, "error", err.Error())
		return &ArchiveStore{path: path, unavailable: true}, ErrArchiveUnavailable
	}

	// FTS5 integrity check; rebuild if needed.
	if err := exec("INSERT INTO messages_fts(messages_fts) VALUES ('integrity-check')"); err != nil {
		log.Warn("archive FTS5 integrity check failed, rebuilding",
			"path", path, "error", err.Error())
		if rebuildErr := exec("INSERT INTO messages_fts(messages_fts) VALUES ('rebuild')"); rebuildErr != nil {
			iox.CloseQuietly(log, db)
			log.Warn("archive FTS5 rebuild failed",
				"path", path, "error", rebuildErr.Error())
			return &ArchiveStore{path: path, unavailable: true}, ErrArchiveUnavailable
		}
	}

	store := &ArchiveStore{db: db, path: path, key: key, log: log}

	// One-time import of legacy <base>.summaries.jsonl checkpoints into the
	// summaries table. Best-effort: a failure logs and is ignored so it never
	// blocks archive open.
	store.importLegacySummaries()

	return store, nil
}

// addMissingColumns adds each of addedColumns its table lacks, in one write
// transaction (db has a single connection).
func addMissingColumns(db *sql.DB) (err error) {
	if _, err = db.Exec("BEGIN IMMEDIATE"); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_, _ = db.Exec("ROLLBACK") //nolint:errcheck // the first error is the one returned
		}
	}()
	for _, c := range addedColumns {
		var ok bool
		if ok, err = hasColumn(db, c.table, c.name); err != nil {
			return err
		}
		if !ok {
			if _, err = db.Exec("ALTER TABLE " + c.table + " ADD COLUMN " + c.name + " " + c.def); err != nil {
				return err
			}
		}
	}
	_, err = db.Exec("COMMIT")
	return err
}

// legacySummariesPath derives the sibling <base>.summaries.jsonl path from the
// archive's own .archive.db path. Returns "" if the path does not end in the
// expected suffix.
func (a *ArchiveStore) legacySummariesPath() string {
	const suffix = ".archive.db"
	if !strings.HasSuffix(a.path, suffix) {
		return ""
	}
	base := strings.TrimSuffix(a.path, suffix)
	return base + ".summaries.jsonl"
}

// importLegacySummaries performs a one-time import of the legacy
// <base>.summaries.jsonl checkpoint log into the summaries table. It runs only
// when the summaries table is empty (the idempotency guard) and the legacy file
// exists. Each JSONL line is parsed as a SummaryCheckpoint; the hash fields are
// dropped and profile is set to "" (the legacy log carried no profile column).
// Order is preserved. Any failure is logged and otherwise ignored so it never
// breaks archive open.
func (a *ArchiveStore) importLegacySummaries() {
	// Idempotency guard: only import when the table is empty.
	var count int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM summaries`).Scan(&count); err != nil {
		a.logger().Warn("archive summaries count failed",
			"path", a.path, "error", err.Error())
		return
	}
	if count > 0 {
		return
	}

	legacyPath := a.legacySummariesPath()
	if legacyPath == "" {
		return
	}
	f, err := os.Open(legacyPath) //nolint:gosec // G304: derived from the archive's own path
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		a.logger().Warn("archive legacy summaries open failed",
			"path", legacyPath, "error", err.Error())
		return
	}
	defer iox.CloseQuietly(a.logger(), f)

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 10*1024*1024)
	imported := 0
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var cp SummaryCheckpoint
		if err := json.Unmarshal(line, &cp); err != nil {
			a.logger().Warn("archive legacy summaries skip corrupt line",
				"path", legacyPath, "error", err.Error())
			continue
		}
		if _, err := a.AppendSummary(SummaryRecord{
			GeneratedAt:     cp.GeneratedAt,
			Model:           cp.Model,
			Profile:         "",
			SourceSeqStart:  cp.SourceSeqStart,
			SourceSeqEnd:    cp.SourceSeqEnd,
			CoveredSeqStart: cp.CoveredSeqStart,
			CoveredSeqEnd:   cp.CoveredSeqEnd,
			Summary:         cp.Summary,
		}); err != nil {
			a.logger().Warn("archive legacy summaries import failed",
				"path", legacyPath, "error", err.Error())
			return
		}
		imported++
	}
	if err := scanner.Err(); err != nil {
		a.logger().Warn("archive legacy summaries scan failed",
			"path", legacyPath, "error", err.Error())
	}
	if imported > 0 {
		a.logger().Info("archive imported legacy summary checkpoints",
			"count", imported, "path", filepath.Base(legacyPath))
	}
}

// Append writes one message to the archive.
// msg is serialized as JSON payload; searchable text is derived from
// msg.Content plus any ToolCalls arguments.
// Acquires the write mutex; no-op if unavailable.
func (a *ArchiveStore) Append(seq int64, msg spawnllm.Message, createdAt time.Time) error {
	if a.unavailable {
		return nil
	}

	payload, err := json.Marshal(msg)
	if err != nil {
		return err
	}

	text := deriveArchiveText(msg)

	return a.write(func(ex execer) error {
		_, err := ex.Exec(
			`INSERT OR REPLACE INTO messages (seq, role, payload, text, created_at) VALUES (?, ?, ?, ?, ?)`,
			seq, msg.Role, string(payload), text, createdAt.Unix(),
		)
		return err
	})
}

// PruneMessagesToCount deletes all but the newest n messages by seq. The
// messages_ad AFTER DELETE trigger keeps the external-content messages_fts table
// in sync, so search results never reference pruned rows. No-op when n <= 0 or
// the store is unavailable. Acquires the write mutex.
func (a *ArchiveStore) PruneMessagesToCount(n int) error {
	if a.unavailable || a.db == nil || n <= 0 {
		return nil
	}

	return a.write(func(ex execer) error {
		_, err := ex.Exec(
			`DELETE FROM messages WHERE seq <= (SELECT COALESCE(MAX(seq), 0) FROM messages) - ?`,
			n,
		)
		return err
	})
}

// PruneMessagesBefore deletes messages older than cutoff (created_at <
// cutoff.Unix()). The messages_ad AFTER DELETE trigger keeps messages_fts in
// sync. No-op when the store is unavailable. Acquires the write mutex.
func (a *ArchiveStore) PruneMessagesBefore(cutoff time.Time) error {
	if a.unavailable || a.db == nil {
		return nil
	}

	return a.write(func(ex execer) error {
		_, err := ex.Exec(
			`DELETE FROM messages WHERE created_at < ?`,
			cutoff.Unix(),
		)
		return err
	})
}

// PruneSummariesToCount deletes all but the newest n summaries by id. No-op when
// n <= 0 or the store is unavailable. Acquires the write mutex.
func (a *ArchiveStore) PruneSummariesToCount(n int) error {
	if a.unavailable || a.db == nil || n <= 0 {
		return nil
	}

	return a.write(func(ex execer) error {
		_, err := ex.Exec(
			`DELETE FROM summaries WHERE id <= (SELECT COALESCE(MAX(id), 0) FROM summaries) - ?`,
			n,
		)
		return err
	})
}

// PruneSummariesBefore deletes summaries older than cutoff (generated_at <
// cutoff.Unix()). No-op when the store is unavailable. Acquires the write mutex.
func (a *ArchiveStore) PruneSummariesBefore(cutoff time.Time) error {
	if a.unavailable || a.db == nil {
		return nil
	}

	return a.write(func(ex execer) error {
		_, err := ex.Exec(
			`DELETE FROM summaries WHERE generated_at < ?`,
			cutoff.Unix(),
		)
		return err
	})
}

// AppendSummary inserts one context-summary checkpoint and returns its new id.
// generated_at is stored as a unix timestamp, matching messages.created_at.
// Acquires the write mutex; no-op (returns 0) if unavailable.
func (a *ArchiveStore) AppendSummary(rec SummaryRecord) (int64, error) {
	if a.unavailable || a.db == nil {
		return 0, nil
	}

	var id int64
	err := a.write(func(ex execer) error {
		var err error
		id, err = insertSummary(ex, rec)
		return err
	})
	return id, err
}

// insertSummary inserts one summaries row and returns its id. A zero
// GeneratedAt is stamped now.
func insertSummary(ex execer, rec SummaryRecord) (int64, error) {
	genAt := rec.GeneratedAt
	if genAt.IsZero() {
		genAt = time.Now()
	}
	res, err := ex.Exec(
		`INSERT INTO summaries
		    (generated_at, model, profile, source_seq_start, source_seq_end, covered_seq_start, covered_seq_end, summary)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		genAt.Unix(), rec.Model, rec.Profile,
		rec.SourceSeqStart, rec.SourceSeqEnd,
		rec.CoveredSeqStart, rec.CoveredSeqEnd, rec.Summary,
	)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// ListSummaries returns metadata for all stored summaries (no body), ordered by
// id ascending. Uses a read-only connection opened and closed per call so it
// works against a read-only-opened archive.
// Returns (nil, ErrArchiveUnavailable) if the store is unavailable.
func (a *ArchiveStore) ListSummaries() ([]SummaryMeta, error) {
	if a.unavailable {
		return nil, ErrArchiveUnavailable
	}

	db, done, err := a.openRead()
	if err != nil {
		return nil, err
	}
	defer done()

	rows, err := db.QueryContext(context.Background(),
		`SELECT id, generated_at, model, profile, source_seq_start, source_seq_end, covered_seq_start, covered_seq_end
		 FROM summaries ORDER BY id ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			a.logger().Debug("rows close failed", "error", closeErr.Error())
		}
	}()

	var metas []SummaryMeta
	for rows.Next() {
		var (
			m       SummaryMeta
			genUnix int64
			model   sql.NullString
			profile sql.NullString
		)
		if err := rows.Scan(&m.ID, &genUnix, &model, &profile,
			&m.SourceSeqStart, &m.SourceSeqEnd, &m.CoveredSeqStart, &m.CoveredSeqEnd); err != nil {
			return nil, err
		}
		m.GeneratedAt = time.Unix(genUnix, 0).UTC()
		m.Model = model.String
		m.Profile = profile.String
		metas = append(metas, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return metas, nil
}

// GetSummary returns the full summary record for id, including the body.
// ok is false if no row exists with that id. Uses a read-only connection opened
// and closed per call so it works against a read-only-opened archive.
// Returns (SummaryRecord{}, false, ErrArchiveUnavailable) if the store is unavailable.
func (a *ArchiveStore) GetSummary(id int64) (SummaryRecord, bool, error) {
	if a.unavailable {
		return SummaryRecord{}, false, ErrArchiveUnavailable
	}

	db, done, err := a.openRead()
	if err != nil {
		return SummaryRecord{}, false, err
	}
	defer done()

	var (
		rec     SummaryRecord
		genUnix int64
		model   sql.NullString
		profile sql.NullString
	)
	row := db.QueryRowContext(context.Background(),
		`SELECT id, generated_at, model, profile, source_seq_start, source_seq_end, covered_seq_start, covered_seq_end, summary
		 FROM summaries WHERE id = ?`,
		id,
	)
	err = row.Scan(&rec.ID, &genUnix, &model, &profile,
		&rec.SourceSeqStart, &rec.SourceSeqEnd, &rec.CoveredSeqStart, &rec.CoveredSeqEnd, &rec.Summary)
	if errors.Is(err, sql.ErrNoRows) {
		return SummaryRecord{}, false, nil
	}
	if err != nil {
		return SummaryRecord{}, false, err
	}
	rec.GeneratedAt = time.Unix(genUnix, 0).UTC()
	rec.Model = model.String
	rec.Profile = profile.String
	return rec, true, nil
}

// MaxSeq returns the current maximum sequence number using the write connection.
// Avoids the WAL visibility gap that affects read-only connections opened with a
// separate URI. Returns 0 if no messages exist or the store is unavailable.
func (a *ArchiveStore) MaxSeq() int64 {
	if a.unavailable || a.db == nil {
		return 0
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	q, end, err := a.readFrom(a.db)
	if err != nil {
		return 0
	}
	defer end()
	var maxSeq int64
	row := q.QueryRowContext(context.Background(), `SELECT COALESCE(MAX(seq), 0) FROM messages`)
	if err := row.Scan(&maxSeq); err != nil {
		return 0
	}
	return maxSeq
}

// QueryRange returns messages with seq in [minSeq, maxSeq] inclusive.
// Uses a read-only connection opened and closed per call.
// Returns (nil, ErrArchiveUnavailable) if the store is unavailable.
func (a *ArchiveStore) QueryRange(minSeq, maxSeq int64) ([]StoredMessage, error) {
	if a.unavailable {
		return nil, ErrArchiveUnavailable
	}

	db, done, err := a.openRead()
	if err != nil {
		return nil, err
	}
	defer done()

	rows, err := db.QueryContext(context.Background(),
		`SELECT seq, payload, created_at FROM messages WHERE seq BETWEEN ? AND ? ORDER BY seq`,
		minSeq, maxSeq,
	)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			a.logger().Debug("rows close failed", "error", closeErr.Error())
		}
	}()

	return scanStoredMessages(rows)
}

// Search runs an FTS5 full-text query and returns matching messages with their
// archive sequence numbers.
// query must not exceed 500 characters.
// role is an optional filter ("user"/"assistant"/"tool"); empty = all roles.
// limit is clamped to [1, 100].
// Uses a read-only connection opened and closed per call.
// Returns (nil, ErrArchiveUnavailable) if the store is unavailable.
// FTS5 parse errors are returned as regular errors (not panics); callers should
// surface them as tool errors.
func (a *ArchiveStore) Search(ctx context.Context, query, role string, limit int) ([]SearchResult, error) {
	if a.unavailable {
		return nil, ErrArchiveUnavailable
	}
	if len(query) > 500 {
		return nil, errors.New("memory: archive search query exceeds 500 characters")
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 100 {
		limit = 100
	}

	db, done, err := a.openRead()
	if err != nil {
		return nil, err
	}
	defer done()

	rows, err := db.QueryContext(ctx,
		`SELECT m.seq, m.payload, m.created_at
		 FROM   messages_fts
		 JOIN   messages m ON m.seq = messages_fts.rowid
		 WHERE  messages_fts MATCH ?
		   AND  (? = '' OR m.role = ?)
		 ORDER  BY rank
		 LIMIT  ?`,
		query, role, role, limit,
	)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			a.logger().DebugContext(ctx, "rows close failed", "error", closeErr.Error())
		}
	}()

	return scanSearchResults(rows)
}

// Bounds returns the inclusive [minSeq, maxSeq] of stored messages.
// Returns (0, 0, nil) if no messages exist.
// Uses a read-only connection opened and closed per call.
func (a *ArchiveStore) Bounds() (minSeq, maxSeq int64, err error) {
	if a.unavailable {
		return 0, 0, ErrArchiveUnavailable
	}

	db, done, err := a.openRead()
	if err != nil {
		return 0, 0, err
	}
	defer done()

	row := db.QueryRowContext(context.Background(),
		`SELECT COALESCE(MIN(seq), 0), COALESCE(MAX(seq), 0) FROM messages`,
	)
	err = row.Scan(&minSeq, &maxSeq)
	return minSeq, maxSeq, err
}

// Stats returns the total message count and the first/last created_at
// timestamps stored in the archive in one round-trip.
// Returns (0, zero, zero, nil) if no messages exist.
// Uses a read-only connection opened and closed per call.
func (a *ArchiveStore) Stats() (count int, first, last time.Time, err error) {
	if a.unavailable {
		return 0, time.Time{}, time.Time{}, ErrArchiveUnavailable
	}

	db, done, err := a.openRead()
	if err != nil {
		return 0, time.Time{}, time.Time{}, err
	}
	defer done()

	var firstUnix, lastUnix int64
	row := db.QueryRowContext(context.Background(),
		`SELECT COUNT(*), COALESCE(MIN(created_at), 0), COALESCE(MAX(created_at), 0) FROM messages`,
	)
	if err = row.Scan(&count, &firstUnix, &lastUnix); err != nil {
		return 0, time.Time{}, time.Time{}, err
	}
	if firstUnix > 0 {
		first = time.Unix(firstUnix, 0)
	}
	if lastUnix > 0 {
		last = time.Unix(lastUnix, 0)
	}
	return count, first, last, nil
}

// MinSeqAfter returns the smallest seq with created_at >= t.Unix().
// Returns (0, nil) if no messages exist at or after that time or the store is unavailable.
// Uses a read-only connection opened and closed per call.
func (a *ArchiveStore) MinSeqAfter(t time.Time) (int64, error) {
	if a.unavailable {
		return 0, ErrArchiveUnavailable
	}

	db, done, err := a.openRead()
	if err != nil {
		return 0, err
	}
	defer done()

	var minSeq int64
	row := db.QueryRowContext(context.Background(),
		`SELECT COALESCE(MIN(seq), 0) FROM messages WHERE created_at >= ?`,
		t.Unix(),
	)
	if err := row.Scan(&minSeq); err != nil {
		return 0, err
	}
	return minSeq, nil
}

// Close closes the write connection. Safe to call multiple times.
func (a *ArchiveStore) Close() error {
	if a.unavailable || a.db == nil {
		return nil
	}
	err := a.db.Close()
	a.db = nil
	return err
}

// Delete closes the connection and removes the .db file.
func (a *ArchiveStore) Delete() error {
	if err := a.Close(); err != nil {
		return err
	}
	if a.path == "" {
		return nil
	}
	err := os.Remove(a.path)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// deriveArchiveText produces the FTS-indexed text for a message:
// msg.Content followed by any ToolCalls arguments serialized as JSON.
func deriveArchiveText(msg spawnllm.Message) string {
	text := msg.Content
	if len(msg.ToolCalls) > 0 {
		if b, err := json.Marshal(msg.ToolCalls); err == nil {
			if text != "" {
				text += " "
			}
			text += string(b)
		}
	}
	return text
}

// scanStoredMessages reads (seq, payload, created_at) rows and deserializes each into a StoredMessage.
func scanStoredMessages(rows *sql.Rows) ([]StoredMessage, error) {
	var msgs []StoredMessage
	for rows.Next() {
		var seq int64
		var payload string
		var createdAtUnix int64
		if err := rows.Scan(&seq, &payload, &createdAtUnix); err != nil {
			return nil, err
		}
		var msg spawnllm.Message
		if err := json.Unmarshal([]byte(payload), &msg); err != nil {
			return nil, err
		}
		msgs = append(msgs, NewStoredMessageAt(seq, msg, time.Unix(createdAtUnix, 0).UTC()))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return msgs, nil
}

// scanSearchResults reads (seq, payload, created_at) rows and deserializes each into a SearchResult.
func scanSearchResults(rows *sql.Rows) ([]SearchResult, error) {
	var results []SearchResult
	for rows.Next() {
		var seq int64
		var payload string
		var createdAtUnix int64
		if err := rows.Scan(&seq, &payload, &createdAtUnix); err != nil {
			return nil, err
		}
		var msg spawnllm.Message
		if err := json.Unmarshal([]byte(payload), &msg); err != nil {
			return nil, err
		}
		results = append(results, SearchResult{
			Seq:       seq,
			CreatedAt: time.Unix(createdAtUnix, 0).UTC(),
			Message:   msg,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return results, nil
}
