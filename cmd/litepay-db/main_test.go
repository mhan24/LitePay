package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLI(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	fixture, err := os.ReadFile("../../internal/paymentdb/testdata/legacy.sql")
	if err != nil {
		t.Fatal(err)
	}
	first, _, _ := strings.Cut(string(fixture), "\n\n")
	if _, err = db.Exec(first); err != nil {
		t.Fatal(err)
	}
	runCommand := func(want int, message string, args ...string) {
		t.Helper()
		var out, diagnostic bytes.Buffer
		code := run(t.Context(), args, &out, &diagnostic)
		if code != want || !strings.Contains(diagnostic.String(), message) {
			t.Fatalf("%v: code %d, stderr %q", args, code, &diagnostic)
		}
		if strings.Contains(diagnostic.String(), "private_credential") {
			t.Fatal("diagnostic exposed a value from the database")
		}
		if code == 0 && message == "" && !json.Valid(out.Bytes()) {
			t.Fatal("missing JSON result")
		}
	}
	archive := filepath.Join(t.TempDir(), "backup.db")
	runCommand(0, "", "--database", path, "check")
	runCommand(0, "", "backup", "--database="+path, "--output", archive)
	runCommand(0, "", "--output", filepath.Join(t.TempDir(), "new.db"), "restore", "--database", archive)
	runCommand(0, "", "drill", "--database", archive)
	runCommand(2, "usage", "check", "--database", path, "--output", archive)
	runCommand(2, "usage", "--output", archive, "drill", "--database", path)
	runCommand(2, "usage", "restore", "--database", archive)
	runCommand(0, "usage", "--help")
	runCommand(0, "usage", "check", "--help")
	if err = os.WriteFile(archive+".json", []byte("[]"), 0600); err != nil {
		t.Fatal(err)
	}
	runCommand(1, "invalid backup manifest", "check", "--database", archive)
	if _, err = db.Exec("ALTER TABLE orders RENAME TO original_orders; CREATE VIEW orders AS SELECT private_credential()"); err != nil {
		t.Fatal(err)
	}
	runCommand(1, "SQLite operation failed", "check", "--database", path)
}
