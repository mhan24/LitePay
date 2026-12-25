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
		"docker": `if [ -n "${DOCKER_TEST_LOG:-}" ]; then
  printf '%s|%s\n' "${DOCKER_CONTEXT-}" "$*" >> "$DOCKER_TEST_LOG"
fi
if [ "$1 $2" = "context inspect" ] && [ "${AUTO_CONTEXT:-}" = 1 ]; then exit 0; fi
case "$1 $2" in
  "image save") cat "$3"; exit 0 ;;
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
if [ -z "$dest" ]; then
  while [ "$1" != -t ]; do shift; done
  echo "image-$STEP" > "$2"
  exit 0
fi
mkdir -p "$dest"
echo db > "$dest/litepay-db"
[ "$STEP" = checksum ] || echo sync > "$dest/litepay-cancel-sync"`,
		"mv": `case "$STEP:$1:$2" in
  publish:*:dist/|publish-checksum:*.sha256:dist/) exit 1 ;;
  overlap:*.sha256:dist/)
    STEP=second bash "$SCRIPT" image arm64 >second.log 2>&1 || : ;;
esac
exec /bin/mv "$@"`,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nset -eu\n"+body+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("SCRIPT", script)
	return script
}

func TestOverlappingImageReleasesKeepTheTestedArchiveAndChecksum(t *testing.T) {
	for _, tc := range []struct{ name, mode, step string }{
		{"same archive between moves", "image", "overlap"},
		{"other local platform between build and save", "image-local", "local"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := releaseFixture(t)
			if err := os.Mkdir("scripts", 0700); err != nil {
				t.Fatal(err)
			}
			// Run the competing process at a fixed point instead of relying on sleeps.
			probe := `[ "${2:-}" = aabbccddeeff0011 ] || exit 1
if [ "$STEP" = local ]; then
  STEP=second bash "$SCRIPT" image-local amd64 >second.log 2>&1 || :
fi`
			if err := os.WriteFile("scripts/test_container.sh", []byte(probe), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("STEP", tc.step)
			if out, err := exec.Command("bash", script, tc.mode, "arm64").CombinedOutput(); err != nil {
				t.Fatalf("release: %s: %v", out, err)
			}
			if _, err := os.Stat("second.log"); err != nil {
				t.Fatal("competing release did not run", err)
			}
			const archive = "litepay-aabbccddeeff-linux-arm64.image.tar.gz"
			verify := exec.Command("shasum", "-a", "256", "-c", archive+".sha256")
			verify.Dir = "dist"
			if out, err := verify.CombinedOutput(); err != nil {
				t.Errorf("mismatched archive and checksum: %s, %v", out, err)
			}
			if got, err := exec.Command("gzip", "-dc", "dist/"+archive).Output(); err != nil || string(got) != "image-"+tc.step+"\n" {
				t.Errorf("saved a different image: %q, %v", got, err)
			}
		})
	}
}

func TestReleaseLeavesDockerContextAndBuildxBuilderIndependent(t *testing.T) {
	for _, tc := range []struct {
		name, context, auto, wantContext string
	}{
		{name: "auto configured context is not selected", auto: "1", wantContext: ""},
		{name: "explicit context is not reused as a builder", context: "user-context", wantContext: "user-context"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := releaseFixture(t)
			log := filepath.Join(t.TempDir(), "docker.log")
			t.Setenv("DOCKER_TEST_LOG", log)
			t.Setenv("DOCKER_CONTEXT", tc.context)
			t.Setenv("AUTO_CONTEXT", tc.auto)
			t.Setenv("STEP", "success")
			if out, err := exec.Command("bash", script, "tools", "arm64").CombinedOutput(); err != nil {
				t.Fatalf("release: %s: %v", out, err)
			}
			data, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			line := ""
			for _, candidate := range strings.Split(string(data), "\n") {
				if strings.Contains(candidate, "|buildx build ") {
					line = candidate
					break
				}
			}
			if line == "" {
				t.Fatalf("missing buildx invocation: %s", data)
			}
			if !strings.HasPrefix(line, tc.wantContext+"|") || strings.Contains(line, " --builder ") {
				t.Fatalf("docker context and builder were coupled: %s", line)
			}
		})
	}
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

func TestRejectedConcurrentReleaseCleansItsStagingDirectory(t *testing.T) {
	script := releaseFixture(t)
	const lock = "dist/.litepay-tools-aabbccddeeff-arm64.lock"
	if err := os.MkdirAll(lock, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STEP", "success")
	if out, err := exec.Command("bash", script, "tools", "arm64").CombinedOutput(); err == nil {
		t.Fatalf("release unexpectedly acquired an existing lock: %s", out)
	}
	entries, err := os.ReadDir("dist")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != ".litepay-tools-aabbccddeeff-arm64.lock" {
		t.Fatalf("rejected release leaked staging output: %v", entries)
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

func TestReleaseRejectsOutputTypeConflicts(t *testing.T) {
	for _, tc := range []struct {
		name, mode, arch, dest string
		targetDirectory        bool
	}{
		{
			name: "archive replaces directory", mode: "image-local", arch: "arm64",
			dest: "litepay-aabbccddeeff-linux-arm64.image.tar.gz", targetDirectory: true,
		},
		{
			name: "tools directory replaces file", mode: "tools", arch: "arm64",
			dest: "litepay-tools-aabbccddeeff-linux-arm64",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := releaseFixture(t)
			if tc.mode == "image-local" {
				if err := os.Mkdir("scripts", 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile("scripts/test_container.sh", []byte("exit 0\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			target := filepath.Join("dist", tc.dest)
			if err := os.MkdirAll("dist", 0700); err != nil {
				t.Fatal(err)
			}
			if tc.targetDirectory {
				if err := os.MkdirAll(target, 0700); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(target, []byte("previous\n"), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("STEP", "success")
			out, err := exec.Command("bash", script, tc.mode, tc.arch).CombinedOutput()
			if err == nil || !strings.Contains(string(out), "type conflicts") {
				t.Fatalf("release did not reject the output type conflict: %v: %s", err, out)
			}
			info, err := os.Stat(target)
			if err != nil || info.IsDir() != tc.targetDirectory {
				t.Fatalf("release replaced the conflicting output: %v, %v", info, err)
			}
			if !tc.targetDirectory {
				if body, err := os.ReadFile(target); err != nil || string(body) != "previous\n" {
					t.Fatalf("release changed the conflicting file: %q, %v", body, err)
				}
			}
			if entries, err := os.ReadDir("dist"); err != nil || len(entries) != 1 {
				t.Fatalf("failed release leaked staging output: %v, %v", entries, err)
			}
		})
	}
}
