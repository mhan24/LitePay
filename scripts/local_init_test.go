package scripts_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestLocalInitProtectsVolumeAndKey(t *testing.T) {
	script, err := filepath.Abs("local_init.sh")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	mock := `#!/bin/sh
case "$1 $2" in
    "compose config") echo '{"services":{"litepay":{"image":"litepay:test","volumes":[{"type":"volume","target":"/app/data","source":"data"}]}},"volumes":{"data":{"name":"restored_data"}}}' ;;
    "volume ls") echo "$MOCK_VOLUMES"; exit "$MOCK_LIST_STATUS" ;;
    "run --rm") case "$*" in *"--pull never"*"src=restored_data,dst=/app/data,readonly,volume-nocopy"*) exit "$MOCK_EMPTY_STATUS";; esac; exit 3 ;;
    *) exit 3 ;;
esac`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(mock), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("MOCK_VOLUMES", "restored_data")
	t.Setenv("MOCK_LIST_STATUS", "0")
	t.Setenv("MOCK_EMPTY_STATUS", "0")
	t.Chdir(t.TempDir())
	const key = ".env.litepay-local"
	run := func() ([]byte, error) { return exec.Command("sh", script).CombinedOutput() }
	for _, tc := range []struct{ list, check string }{{"1", "0"}, {"0", "1"}, {"0", "125"}} {
		t.Setenv("MOCK_LIST_STATUS", tc.list)
		t.Setenv("MOCK_EMPTY_STATUS", tc.check)
		if _, err := run(); err == nil {
			t.Fatal("generated a key before proving the volume empty")
		}
		if _, err := os.Stat(key); !os.IsNotExist(err) {
			t.Fatal("unexpected key file", err)
		}
	}
	t.Setenv("MOCK_LIST_STATUS", "0")
	t.Setenv("MOCK_EMPTY_STATUS", "0")
	if output, err := run(); err != nil {
		t.Fatalf("%s: %v", output, err)
	}
	got, err := os.ReadFile(key)
	if err != nil || !regexp.MustCompile(`^LITEPAY_MASTER_KEY=[0-9a-f]{64}\n$`).Match(got) {
		t.Fatal("invalid generated key")
	}
	info, err := os.Stat(key)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("key permissions")
	}
	t.Setenv("MOCK_LIST_STATUS", "1")
	if output, err := run(); err != nil || len(output) != 0 {
		t.Fatal("existing private key was not reused", err)
	}
	after, err := os.ReadFile(key)
	if err != nil || !bytes.Equal(got, after) {
		t.Fatal("existing key changed")
	}

	if err := os.Rename(key, "restored.env"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("restored.env", key); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []os.FileMode{0640, 0604, 0600} {
		if err := os.Chmod("restored.env", mode); err != nil {
			t.Fatal(err)
		}
		output, err := run()
		if err != nil || (strings.Contains(string(output), "0600") != (mode != 0600)) || bytes.Contains(output, got[19:50]) {
			t.Fatal("incorrect or sensitive permissions notice")
		}
		info, err := os.Stat("restored.env")
		if err != nil || info.Mode().Perm() != mode {
			t.Fatal("changed symlink target permissions")
		}
	}

	// Two first starts against a fresh volume must publish one complete key.
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MOCK_VOLUMES", "restored_data_other")
	t.Setenv("MOCK_LIST_STATUS", "0")
	t.Setenv("MOCK_EMPTY_STATUS", "125")
	starts := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := run()
			starts <- err
		}()
	}
	for range 2 {
		if err := <-starts; err != nil {
			t.Fatal(err)
		}
	}
	fresh, err := os.ReadFile(key)
	if err != nil || !regexp.MustCompile(`^LITEPAY_MASTER_KEY=[0-9a-f]{64}\n$`).Match(fresh) || bytes.Equal(fresh, got) {
		t.Fatal("fresh volume did not get a complete new key")
	}
	leftovers, err := filepath.Glob(key + ".*")
	if err != nil || len(leftovers) != 0 {
		t.Fatal("key staging files left behind")
	}
}
