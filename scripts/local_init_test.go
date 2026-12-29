package scripts_test

import (
	"encoding/hex"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func initFixture(t *testing.T) {
	t.Helper()
	script := readFile(t, "local_init.sh")
	t.Setenv("LITEPAY_MASTER_KEY", "")
	t.Setenv("LITEPAY_MASTER_KEY_FILE", "")
	t.Chdir(t.TempDir())
	writeFile(t, "init.sh", script, 0600)
	writeFile(t, "config.example.yaml", "template", 0644)
}

func TestConcurrentLocalInit(t *testing.T) {
	initFixture(t)
	var cmds []*exec.Cmd
	for range 6 {
		cmd := exec.Command("sh", "init.sh")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, cmd)
	}
	for _, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
	}
	key := readFile(t, "master.key")
	b, err := hex.DecodeString(strings.TrimSpace(key))
	if err != nil || len(b) != 32 || readFile(t, "config.yaml") != "template" {
		t.Fatal("invalid credentials or config")
	}
	for _, name := range []string{"master.key", "config.yaml"} {
		info, err := os.Stat(name)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("unsafe permissions: %s", name)
		}
	}
	if err := os.Chmod("master.key", 0400); err != nil {
		t.Fatal(err)
	}
	writeFile(t, "config.yaml", "edited", 0600)
	if out, err := exec.Command("sh", "init.sh").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if readFile(t, "master.key") != key || readFile(t, "config.yaml") != "edited" {
		t.Fatal("existing files replaced")
	}
}

func TestLocalInitRefusesUnsafeState(t *testing.T) {
	for _, name := range []string{"data", "config.yaml", ".env.litepay-local", "insecure", "empty", "symlink", "external"} {
		t.Run(name, func(t *testing.T) {
			initFixture(t)
			switch name {
			case "insecure":
				writeFile(t, "master.key", "bad", 0644)
				if err := os.Chmod("master.key", 0644); err != nil {
					t.Fatal(err)
				}
			case "empty":
				writeFile(t, "master.key", "", 0600)
			case "symlink":
				if err := os.Symlink("missing", "master.key"); err != nil {
					t.Fatal(err)
				}
			case "external":
				t.Setenv("LITEPAY_MASTER_KEY_FILE", "key")
			default:
				writeFile(t, name, "existing", 0600)
			}
			if err := exec.Command("sh", "init.sh").Run(); err == nil {
				t.Fatal("unexpected success")
			}
			if info, err := os.Lstat("master.key"); err == nil && info.Size() >= 64 {
				t.Fatal("replacement key created")
			}
		})
	}
}
