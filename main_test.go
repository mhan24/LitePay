package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"flag"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"litepay/internal/store"
)

func TestRotationExitCodeDistinguishesUnfinishedCleanup(t *testing.T) {
	if failureExitCode(errors.New("before commit")) != 1 || failureExitCode(errors.Join(store.ErrRotationCleanupPending, errors.New("busy"))) != 3 {
		t.Fatal("maintenance callers cannot tell whether the key changed")
	}
}

func TestRotateMasterKeyCommandExitsAfterAtomicRotation(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "litepay.db")
	oldFile, newFile := filepath.Join(dir, "old.key"), filepath.Join(dir, "new.key")
	oldHex, newHex := strings.Repeat("83", 32), strings.Repeat("91", 32)
	for file, key := range map[string]string{oldFile: oldHex, newFile: newHex} {
		if err := os.WriteFile(file, []byte(key), 0400); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	oldKey, _ := store.ParseMasterKey(oldHex)
	if err := st.SetMasterKey(oldKey); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveSettingPayload(context.Background(), `{"binance_api_secret":"cli-rotation-secret"}`, "test"); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	// Use the production configuration, with its explicit startup prerequisites.
	raw, err := os.ReadFile("config.production.yaml")
	if err != nil {
		t.Fatal(err)
	}
	configText := strings.ReplaceAll(string(raw), `base_url: ""`, `base_url: "https://pay.example.com"`)
	configText = strings.ReplaceAll(configText, `notify_hosts: []`, `notify_hosts: ["shop.example.com"]`)
	configText = strings.ReplaceAll(configText, `"/var/lib/litepay/litepay.db"`, `"`+dbPath+`"`)
	configFile := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(configFile, []byte(configText), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LITEPAY_MASTER_KEY_FILE", newFile)
	previousFlags, previousArgs := flag.CommandLine, os.Args
	t.Cleanup(func() { flag.CommandLine, os.Args = previousFlags, previousArgs })
	flag.CommandLine = flag.NewFlagSet("litepay", flag.ContinueOnError)
	os.Args = []string{"litepay", "-config", configFile, "-rotate-master-key-from", oldFile}
	if err := run(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	newKey, _ := store.ParseMasterKey(newHex)
	if err := reopened.SetMasterKey(newKey); err != nil {
		t.Fatal(err)
	}
	payload, err := reopened.LoadSettingPayload(context.Background())
	if err != nil || !strings.Contains(payload, "cli-rotation-secret") {
		t.Fatal(payload, err)
	}
	if err := reopened.SetMasterKey(oldKey); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.LoadSettingPayload(context.Background()); err == nil {
		t.Fatal("old key still works after CLI rotation")
	}
}

func TestOfflineRotationDoesNotRunStartupMigrations(t *testing.T) {
	for _, tc := range []struct {
		name     string
		old, new string
		success  bool
		legacy   bool
	}{
		{"missing old file", "", "92", false, false},
		{"missing new file", "81", "", false, false},
		{"wrong old key", "73", "92", false, false},
		{"identical keys", "81", "81", false, false},
		{"valid rotation", "81", "92", true, false},
		{"legacy wrong key", "73", "92", false, true},
		{"legacy rotation", "81", "92", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "previous.db")
			oldFile, newFile := filepath.Join(dir, "old.key"), filepath.Join(dir, "new.key")
			for file, value := range map[string]string{oldFile: tc.old, newFile: tc.new} {
				if value != "" {
					if err := os.WriteFile(file, []byte(strings.Repeat(value, 32)), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			st, err := store.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			key, _ := store.ParseMasterKey(strings.Repeat("81", 32))
			if err := st.SetMasterKey(key); err != nil {
				t.Fatal(err)
			}
			if err := st.SaveSettingPayload(t.Context(), `{"binance_api_secret":"saved"}`, "test"); err != nil {
				t.Fatal(err)
			}
			// Leave work for a normal startup. Rotation must not perform it.
			version := 16
			queries := []string{"PRAGMA user_version=16", "DELETE FROM gateway_recoveries", "DROP INDEX idx_tx_unclaimed_match"}
			if tc.legacy {
				version = 9
				queries = append(queries, "PRAGMA user_version=9", "DROP TABLE signing_keys", "PRAGMA journal_mode=DELETE")
			}
			for _, q := range queries {
				if err := st.DB().Exec(q).Error; err != nil {
					t.Fatal(err)
				}
			}
			if err := st.Close(); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			configPath := filepath.Join(dir, "config.yaml")
			if err := os.WriteFile(configPath, []byte("server:\n  production: false\ndatabase:\n  path: "+path+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("LITEPAY_MASTER_KEY_FILE", newFile)
			previousFlags, previousArgs := flag.CommandLine, os.Args
			t.Cleanup(func() { flag.CommandLine, os.Args = previousFlags, previousArgs })
			flag.CommandLine = flag.NewFlagSet("litepay", flag.ContinueOnError)
			os.Args = []string{"litepay", "-config", configPath, "-rotate-master-key-from", oldFile}
			if err := run(); (err == nil) != tc.success {
				t.Fatalf("rotation success=%v, err=%v", tc.success, err)
			}
			if !tc.success {
				if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
					t.Fatalf("failed rotation changed the closed database: %v", err)
				}
			}
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var got, recoveries, indexes int
			if err := db.QueryRow(`SELECT user_version,(SELECT count(*) FROM gateway_recoveries),
				(SELECT count(*) FROM sqlite_master WHERE name='idx_tx_unclaimed_match') FROM pragma_user_version`).Scan(&got, &recoveries, &indexes); err != nil {
				t.Fatal(err)
			}
			if got != version || recoveries != 0 || indexes != 0 {
				t.Fatalf("rotation ran startup repairs: version=%d recoveries=%d indexes=%d", got, recoveries, indexes)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := store.OpenExisting(path)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			if tc.success {
				key, _ = store.ParseMasterKey(strings.Repeat(tc.new, 32))
			}
			if err := reopened.SetMasterKey(key); err != nil {
				t.Fatal(err)
			}
			if payload, err := reopened.LoadSettingPayload(t.Context()); err != nil || !strings.Contains(payload, "saved") {
				t.Fatalf("unable to read setting after rotation: %v", err)
			}
		})
	}
}

func TestRotateAndRecoverFlagsAreMutuallyExclusive(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "litepay.db")
	oldFile := filepath.Join(dir, "old.key")
	if err := os.WriteFile(oldFile, []byte(strings.Repeat("83", 32)), 0400); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("config.production.yaml")
	if err != nil {
		t.Fatal(err)
	}
	configText := strings.ReplaceAll(string(raw), `base_url: ""`, `base_url: "https://pay.example.com"`)
	configText = strings.ReplaceAll(configText, `notify_hosts: []`, `notify_hosts: ["shop.example.com"]`)
	configText = strings.ReplaceAll(configText, `"/var/lib/litepay/litepay.db"`, `"`+dbPath+`"`)
	configFile := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(configFile, []byte(configText), 0600); err != nil {
		t.Fatal(err)
	}
	previousFlags, previousArgs := flag.CommandLine, os.Args
	t.Cleanup(func() { flag.CommandLine, os.Args = previousFlags, previousArgs })
	flag.CommandLine = flag.NewFlagSet("litepay", flag.ContinueOnError)
	os.Args = []string{"litepay", "-config", configFile, "-rotate-master-key-from", oldFile, "-recover-reason", "manual copy"}
	if err := run(); err == nil || !strings.Contains(err.Error(), "不能同时使用") {
		t.Fatalf("expected mutually exclusive flag error, got: %v", err)
	}
	if _, statErr := os.Stat(dbPath); !os.IsNotExist(statErr) {
		t.Fatalf("mutually exclusive CLI flags should fail before opening/creating DB, statErr=%v", statErr)
	}
}

func TestMaintenanceCommandsRequireExistingDatabase(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "absent.db")
	configPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(configPath, []byte("server:\n  production: false\n  addr: invalid-listen-address\ndatabase:\n  path: "+dbPath+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	previousFlags, previousArgs := flag.CommandLine, os.Args
	t.Cleanup(func() { flag.CommandLine, os.Args = previousFlags, previousArgs })
	for _, option := range []string{"-rotate-master-key-from", "-recover-reason"} {
		flag.CommandLine = flag.NewFlagSet("litepay", flag.ContinueOnError)
		os.Args = []string{"litepay", "-config", configPath, option, "test"}
		if err := run(); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: expected missing database error, got %v", option, err)
		}
		if _, err := os.Stat(dbPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s created a database at %s", option, dbPath)
		}
	}
}

func TestRunRejectsAmbiguousMaintenanceArgumentsBeforeOpeningDatabase(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "absent.db")
	configPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(configPath, []byte("server:\n  production: false\n  addr: invalid-listen-address\ndatabase:\n  path: "+dbPath+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	previousFlags, previousArgs := flag.CommandLine, os.Args
	t.Cleanup(func() { flag.CommandLine, os.Args = previousFlags, previousArgs })
	for _, args := range [][]string{
		{"-recover-reason", " "},
		{"-rotate-master-key-from="},
		{"restore", "-recover-reason", "cold copy"},
	} {
		flag.CommandLine = flag.NewFlagSet("litepay", flag.ContinueOnError)
		os.Args = append([]string{"litepay", "-config", configPath}, args...)
		if err := run(); err == nil {
			t.Fatalf("accepted ambiguous command %q", args)
		}
		if _, err := os.Stat(dbPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("command %q opened the database: %v", args, err)
		}
	}
}

func TestRunFailsFastOnOccupiedPortBeforeStartingWorkers(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "litepay.db")
	configFile := filepath.Join(dir, "config.yaml")
	configText := "server:\n  production: false\n  addr: \"" + ln.Addr().String() + "\"\ndatabase:\n  path: \"" + dbPath + "\"\n"
	if err := os.WriteFile(configFile, []byte(configText), 0600); err != nil {
		t.Fatal(err)
	}

	previousFlags, previousArgs := flag.CommandLine, os.Args
	t.Cleanup(func() { flag.CommandLine, os.Args = previousFlags, previousArgs })
	flag.CommandLine = flag.NewFlagSet("litepay", flag.ContinueOnError)
	os.Args = []string{"litepay", "-config", configFile}
	if err := run(); err == nil {
		t.Fatal("expected run() to fail when server.addr is already occupied")
	}
}
