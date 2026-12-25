package scripts_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func releaseFixture(t *testing.T) string {
	t.Helper()
	script, err := filepath.Abs("build-release")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for name, body := range map[string]string{
		"git": `case "$1 $2" in
  "rev-parse --show-toplevel") pwd ;;
  "rev-parse HEAD") echo aabbccddeeff0011 ;;
  "archive "*) echo source ;;
  *) exit 2 ;;
esac`,
		"docker": `case "$1 $2" in
  "image save") echo "image-$STEP"; exit 0 ;;
  "image tag") [ "$STEP" != tag ]; exit ;;
  "buildx build") ;;
  *) exit 1 ;;
esac
cat >/dev/null
[ "$STEP" != build ] || exit 1
dest=
for arg in "$@"; do
  case "$arg" in type=local,dest=*) dest=${arg#*=local,dest=} ;; esac
done
[ -n "$dest" ] || exit 0
mkdir -p "$dest"
echo db > "$dest/litepay-db"
[ "$STEP" = checksum ] || echo sync > "$dest/litepay-cancel-sync"`,
		"mv": `case "$STEP:$1:$2" in
  publish:*:dist/|publish-checksum:*.sha256:dist/) exit 1 ;;
esac
exec /bin/mv "$@"`,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nset -eu\n"+body+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return script
}

func TestToolReleasePreservesPreviousBuildOnFailure(t *testing.T) {
	script := releaseFixture(t)
	const dest = "dist/litepay-tools-aabbccddeeff-linux-arm64"
	if err := os.MkdirAll(dest, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest+"/litepay-db", []byte("previous"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, step := range []string{"build", "checksum", "publish", "success"} {
		t.Setenv("STEP", step)
		out, err := exec.Command("bash", script, "tools", "arm64").CombinedOutput()
		if (err == nil) != (step == "success") {
			t.Fatalf("%s: %s, %v", step, out, err)
		}
		want := "previous"
		if step == "success" {
			want = "db\n"
			checksums, err := os.ReadFile(dest + "/SHA256SUMS")
			if err != nil || !strings.Contains(string(checksums), "litepay-cancel-sync") || !strings.Contains(string(checksums), "litepay-db") {
				t.Fatal("missing checksums", err)
			}
		}
		if got, err := os.ReadFile(dest + "/litepay-db"); err != nil || string(got) != want {
			t.Fatalf("%s: tool = %q, %v", step, got, err)
		}
		if entries, err := os.ReadDir("dist"); err != nil || len(entries) != 1 {
			t.Fatalf("%s: staging leaked: %v, %v", step, entries, err)
		}
	}
}

func TestImageReleaseRollsBackArchiveWithChecksum(t *testing.T) {
	script := releaseFixture(t)
	if err := os.Mkdir("scripts", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("scripts/test_container.sh", []byte("exit 0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	const archive = "litepay-aabbccddeeff-linux-arm64.image.tar.gz"
	for _, step := range []string{"initial", "tag", "publish-checksum", "success"} {
		t.Setenv("STEP", step)
		out, err := exec.Command("bash", script, "image-local", "arm64").CombinedOutput()
		if (err == nil) != (step == "initial" || step == "success") {
			t.Fatalf("%s: %s, %v", step, out, err)
		}
		check := exec.Command("shasum", "-a", "256", "-c", archive+".sha256")
		check.Dir = "dist"
		if out, err := check.CombinedOutput(); err != nil {
			t.Fatalf("%s: mismatched archive and checksum: %s, %v", step, out, err)
		}
		want := "image-initial\n"
		if step == "success" {
			want = "image-success\n"
		}
		if got, err := exec.Command("gzip", "-dc", "dist/"+archive).Output(); err != nil || string(got) != want {
			t.Fatalf("%s: archive = %q, %v", step, got, err)
		}
		if entries, err := os.ReadDir("dist"); err != nil || len(entries) != 2 {
			t.Fatalf("%s: unexpected output: %v, %v", step, entries, err)
		}
	}
}
