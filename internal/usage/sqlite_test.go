package usage

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestOpenReadOnlySQLiteReadsWindowsPath(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "ro.sqlite")
	w, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("create db: %v", err)
	}
	if _, err := w.Exec(`CREATE TABLE t (v INTEGER); INSERT INTO t VALUES (42);`); err != nil {
		w.Close()
		t.Fatalf("seed db: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}

	ro, err := openReadOnlySQLite(dbPath)
	if err != nil {
		t.Fatalf("open read-only: %v", err)
	}
	defer ro.Close()

	var v int
	if err := ro.QueryRow(`SELECT v FROM t`).Scan(&v); err != nil {
		t.Fatalf("query read-only: %v", err)
	}
	if v != 42 {
		t.Fatalf("expected 42, got %d", v)
	}
	if _, err := ro.Exec(`INSERT INTO t VALUES (1)`); err == nil {
		t.Fatal("write should fail on a read-only connection")
	}
}
