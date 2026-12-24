/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package memory

import (
	"database/sql"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"go.bison9.com/agent/spawnllm"
)

// oldWindowFile writes a session file as a version without the window's meta
// column left it: one window message, then the column dropped.
func oldWindowFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "alice.archive.db")
	a, err := Open(path)
	noErr(t, err)
	noErr(t, appendWindow(a, NewStoredMessageAt(1, spawnllm.Message{Role: "user", Content: "[From: Bob]\nhello"}, time.Unix(10, 0)), SessionState{Key: "k"}))
	noErr(t, a.Close())
	db, err := sql.Open("sqlite", archiveDSN(path, ""))
	noErr(t, err)
	if _, err := db.Exec("ALTER TABLE window DROP COLUMN meta"); err != nil {
		t.Fatal(err)
	}
	noErr(t, db.Close())
	return path
}

// An old file opened read-only reads its window without metadata; opened
// writable it gains the column, keeps its messages (still without
// metadata), and stores metadata from then on.
func TestWindowMetaColumn_OldSchema(t *testing.T) {
	path := oldWindowFile(t)

	ro, err := OpenReadOnly(path, nil)
	noErr(t, err)
	w, err := ro.Window()
	noErr(t, err)
	if len(w) != 1 || w[0].Content != "[From: Bob]\nhello" || w[0].Meta != nil {
		t.Fatalf("read-only window = %+v", w)
	}

	a, err := Open(path)
	noErr(t, err)
	meta := map[string]string{"run": "r2"}
	reply := spawnllm.Message{Role: "assistant", Content: "hi"}
	noErr(t, appendWindow(a, StoredMessage{Seq: 2, CreatedAt: time.Unix(20, 0), Meta: meta, Message: reply}, SessionState{Key: "k"}))
	w, err = a.Window()
	noErr(t, err)
	if len(w) != 2 || w[0].Meta != nil || !reflect.DeepEqual(w[1].Meta, meta) {
		t.Fatalf("window after upgrade = %+v", w)
	}
	noErr(t, a.Close())

	// Opened again, nothing is added twice and the metadata is still there.
	a, err = Open(path)
	noErr(t, err)
	w, err = a.Window()
	noErr(t, err)
	noErr(t, a.Close())
	if len(w) != 2 || !reflect.DeepEqual(w[1].Meta, meta) {
		t.Fatalf("window reopened = %+v", w)
	}
}

// Metadata is kept in the window only: the archive copy of a message has
// none.
func TestWindowMeta_NotArchived(t *testing.T) {
	a, err := Open(filepath.Join(t.TempDir(), "bob.archive.db"))
	noErr(t, err)
	defer func() { noErr(t, a.Close()) }()
	msg := spawnllm.Message{Role: "user", Content: "hello"}
	noErr(t, appendWindow(a, StoredMessage{Seq: 1, CreatedAt: time.Unix(10, 0), Meta: map[string]string{"run": "r1"}, Message: msg}, SessionState{Key: "k"}))
	noErr(t, a.Append(1, msg, time.Unix(10, 0)))
	got, err := a.QueryRange(1, 1)
	noErr(t, err)
	if len(got) != 1 || got[0].Meta != nil {
		t.Fatalf("archived = %+v, want one message without meta", got)
	}
}

// A meta column that does not decode fails the read rather than dropping
// the metadata unseen.
func TestWindowMeta_Corrupt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bob.archive.db")
	a, err := Open(path)
	noErr(t, err)
	defer func() { noErr(t, a.Close()) }()
	noErr(t, appendWindow(a, NewStoredMessage(1, spawnllm.Message{Role: "user", Content: "hello"}), SessionState{Key: "k"}))
	noErr(t, a.write(func(ex execer) error {
		_, err := ex.Exec(`UPDATE window SET meta = 'not json'`)
		return err
	}))
	if _, err := a.Window(); err == nil {
		t.Fatal("Window read a meta column that is not JSON")
	}
}
