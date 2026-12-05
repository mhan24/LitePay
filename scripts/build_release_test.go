package scripts_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestReleaseBuildGuardsAndVerifiedArchive(t *testing.T) {
	script, err := filepath.Abs("build-release")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	for _, dir := range []string{bin, filepath.Join(root, "scripts")} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write("bin/git", `#!/bin/sh
case "$*" in
    'rev-parse --show-toplevel') pwd ;;
    'rev-parse HEAD') printf '%s\n' 123456789abc123456789abc123456789abc1234 ;;
    'status --porcelain') printf '%s' "$TEST_RELEASE_DIRTY" ;;
    'ls-remote --exit-code origin refs/heads/main') printf '%s\trefs/heads/main\n' "$TEST_RELEASE_ORIGIN" ;;
    'archive --format=tar '*) printf '%s' committed-source ;;
    *) exit 9 ;;
esac
`)
	write("bin/docker", `#!/bin/sh
printf '%s\n' "$*" >> docker.log
case "$1 $2" in
    'context inspect') printf '%s\n' "$TEST_RELEASE_SOCKET" ;;
    'buildx inspect') printf 'Driver: docker\nEndpoint: %s\n' "$DOCKER_CONTEXT" ;;
    'buildx build') [ "$(cat)" = committed-source ] ;;
    'image save') printf '%s' sample-image ;;
    'image tag') : ;;
    *) exit 9 ;;
esac
`)
	write("scripts/test_container.sh", `#!/bin/sh
printf 'verify %s\n' "$1" >> docker.log
[ "$TEST_RELEASE_VERIFY" = yes ]
`)
	t.Chdir(root)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DOCKER_CONTEXT", "colima-litepay")
	run := func() ([]byte, error) { return exec.Command("bash", script, "image-local", "arm64").CombinedOutput() }
	t.Setenv("TEST_RELEASE_DIRTY", "new file")
	if output, err := run(); err == nil || !strings.Contains(string(output), "clean checkout") {
		t.Fatalf("dirty checkout: %v, %s", err, output)
	}
	t.Setenv("TEST_RELEASE_DIRTY", "")
	t.Setenv("TEST_RELEASE_ORIGIN", "previous-commit")
	if output, err := run(); err == nil || !strings.Contains(string(output), "origin/main") {
		t.Fatalf("unpublished commit: %v, %s", err, output)
	}
	if _, err := os.Stat("docker.log"); !os.IsNotExist(err) {
		t.Fatalf("an unreleasable commit reached Docker: %v", err)
	}
	t.Setenv("TEST_RELEASE_ORIGIN", "123456789abc123456789abc123456789abc1234")
	t.Setenv("TEST_RELEASE_SOCKET", "ssh://remote.example")
	if output, err := run(); err == nil || !strings.Contains(string(output), "local LitePay Docker socket") {
		t.Fatalf("remote context: %v, %s", err, output)
	}
	t.Setenv("TEST_RELEASE_SOCKET", "unix://"+os.Getenv("HOME")+"/.colima/litepay/docker.sock")
	t.Setenv("TEST_RELEASE_VERIFY", "no")
	if _, err := run(); err == nil {
		t.Fatal("failed container verification was accepted")
	}
	const archive = "litepay-123456789abc-linux-arm64.image.tar.gz"
	if _, err := os.Stat(filepath.Join("dist", archive)); !os.IsNotExist(err) {
		t.Fatalf("failed verification published an archive: %v", err)
	}
	t.Setenv("TEST_RELEASE_VERIFY", "yes")
	if output, err := run(); err != nil {
		t.Fatalf("release failed: %v, %s", err, output)
	}
	check := exec.Command("shasum", "-a", "256", "-c", archive+".sha256")
	check.Dir = "dist"
	if output, err := check.CombinedOutput(); err != nil {
		t.Fatalf("archive checksum did not verify: %v, %s", err, output)
	}
	if _, err := run(); err == nil {
		t.Fatal("existing release archive was overwritten")
	}
}
