package scripts_test

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestAssetManifestCoversAllBuildInputsAndBothOutputs(t *testing.T) {
	script, err := os.ReadFile("../ui/check-assets.sh")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("ui/check-assets.sh", string(script))
	var entries []string
	for _, path := range []string{"ui/build.ts", "ui/package.json", "ui/package-lock.json", "ui/tsconfig.json",
		"ui/src/page.tsx", "ui/src/sub dir/shared.ts", "ui/src/styles.css", "internal/server/static/app/app.css", "internal/server/static/app/app.js"} {
		write(path, path)
		entries = append(entries, fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(path)), path))
	}
	check := func(name, manifest string, want bool) {
		t.Helper()
		write("ui/assets.sha256", manifest)
		out, err := exec.Command("sh", "ui/check-assets.sh").CombinedOutput()
		if (err == nil) != want {
			t.Errorf("%s: got %v, want success=%t: %s", name, err, want, out)
		}
	}
	all := strings.Join(entries, "")
	check("complete", all, true)
	check("truncated output", strings.TrimSuffix(all, entries[8]), false)
	check("omitted lockfile", strings.Replace(all, entries[2], "", 1), false)
	check("duplicate hides missing input", strings.Replace(all, entries[4], entries[5], 1), false)
	write("ui/src/new.tsx", "new")
	check("new source", all, false)
}

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestNativeRelease(t *testing.T) {
	script := readFile(t, "build-release")
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("PATH", dir+"/mock:"+os.Getenv("PATH"))
	writeFile(t, "scripts/build-release", script, 0700)
	writeFile(t, "ui/check-assets.sh", "exit 0", 0600)
	for _, name := range []string{"ui/assets.sha256", "config.example.yaml", "config.production.yaml", "README.md", "scripts/litepay.service", "scripts/litepay-cancel-sync.service.example", "scripts/local_init.sh", "scripts/test_binary.sh", "config.yaml", "master.key"} {
		writeFile(t, name, name, 0600)
	}
	writeFile(t, "mock/go", `#!/bin/sh
set -eu
[ "$GOOS/$GOARCH/$CGO_ENABLED" = linux/arm64/0 ]
while [ "$1" != -o ]; do shift; done
for cmd in litepay litepay-db litepay-cancel-sync; do echo "$cmd" >"$2/$cmd"; done
`, 0700)
	run := func(ok bool) {
		t.Helper()
		out, err := exec.Command("scripts/build-release", "--worktree", "arm64").CombinedOutput()
		if (err == nil) != ok {
			t.Fatalf("release: %v %s", err, out)
		}
	}
	const name = "litepay-worktree-linux-arm64"
	const archive = "dist/" + name + ".tar.gz"
	lock := "dist/." + name + ".lock"
	if err := os.MkdirAll(lock, 0700); err != nil {
		t.Fatal(err)
	}
	run(false)
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(archive, 0700); err != nil {
		t.Fatal(err)
	}
	run(false)
	if err := os.Remove(archive); err != nil {
		t.Fatal(err)
	}
	run(true)
	sum := fmt.Sprintf("%x  %s.tar.gz\n", sha256.Sum256([]byte(readFile(t, archive))), name)
	if readFile(t, archive+".sha256") != sum {
		t.Fatal("checksum mismatch")
	}
	list, err := exec.Command("tar", "-tzf", archive).CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"bin/litepay", "bin/litepay-db", "bin/litepay-cancel-sync", "scripts/litepay.service", "scripts/test_binary.sh", "ui/assets.sha256", "README.md", "config.production.yaml"} {
		if !strings.Contains(string(list), name+"/"+path+"\n") {
			t.Errorf("missing %s", path)
		}
	}
	if strings.Contains(string(list), "/master.key") || strings.Contains(string(list), "/config.yaml") {
		t.Fatal("private file packaged")
	}
	writeFile(t, archive, "previous", 0600)
	writeFile(t, archive+".sha256", "previous checksum", 0600)
	writeFile(t, "mock/mv", `#!/bin/sh
case "$2" in *.sha256) exit 1;; esac
exec /bin/mv "$@"
`, 0700)
	run(false)
	if readFile(t, archive) != "previous" || readFile(t, archive+".sha256") != "previous checksum" {
		t.Fatal("rollback failed")
	}
	if err := os.Remove("mock/mv"); err != nil {
		t.Fatal(err)
	}
	run(true)
}
