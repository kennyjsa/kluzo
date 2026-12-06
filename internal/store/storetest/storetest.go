// Package storetest builds databases of older schema versions for tests.
package storetest

import (
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"

	_ "modernc.org/sqlite" // the driver; store and its test helpers may import it

	"github.com/kennyjsa/kluzo/internal/store"
)

// OldSchema creates the database at path by applying only the migrations up
// to version, and journals events in it without projecting them (the way
// an older binary left them: store.Open migrates and rebuilds them).
func OldSchema(t testing.TB, path string, version int, events []store.Event) {
	t.Helper()
	_, here, _, _ := runtime.Caller(0)
	dir := filepath.Join(filepath.Dir(here), "..", "migrations")
	files, err := filepath.Glob(filepath.Join(dir, "*.sql"))
	if err != nil || len(files) == 0 {
		t.Fatalf("migrations in %s: %v", dir, err)
	}
	sort.Strings(files)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err = db.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY)`)
	must(err)
	for _, f := range files {
		n, err := strconv.Atoi(strings.SplitN(filepath.Base(f), "_", 2)[0])
		must(err)
		if n > version {
			continue
		}
		body, err := os.ReadFile(f)
		must(err)
		_, err = db.Exec(string(body))
		must(err)
		_, err = db.Exec(`INSERT INTO schema_migrations (version) VALUES (?)`, n)
		must(err)
	}
	for _, e := range events {
		_, err = db.Exec(`INSERT INTO events (id, ts, kind, node_id, session_id, payload) VALUES (?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), ?)`,
			e.ID, e.TS.UTC().Format("2006-01-02T15:04:05.000Z"), e.Kind, e.NodeID, e.SessionID, string(e.Payload))
		must(err)
	}
}

// AddMigration marks the database at path as written by a newer binary, at version.
func AddMigration(t testing.TB, path string, version int) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`INSERT INTO schema_migrations (version) VALUES (?)`, version); err != nil {
		t.Fatal(err)
	}
}
