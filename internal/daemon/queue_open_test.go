package daemon

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenQueueWarnsWhenAutoVacuumConversionFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "queue.db")
	_ = openTiny(t, path).Close()

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	ctx := context.Background()
	// Put the database back into the mode older releases left it in, then hold
	// the write lock so the conversion cannot run.
	for _, s := range []string{"PRAGMA auto_vacuum=NONE", "VACUUM", "BEGIN IMMEDIATE"} {
		if _, err := db.ExecContext(ctx, s); err != nil {
			t.Fatal(err)
		}
	}

	var logs bytes.Buffer
	q, err := openQueue(path, slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = q.Close() }()
	for _, want := range []string{"level=WARN", "auto_vacuum", "locked"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("warning missing %q: %s", want, logs.String())
		}
	}
}
