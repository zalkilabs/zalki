package scripts

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func nativeSmokeArch() string {
	if runtime.GOARCH == "arm64" {
		return "arm64"
	}
	return "amd64"
}

// fakeBinary is a shell script that answers like a packaged zalki.
func fakeBinary(version, help string, versionExit int) string {
	return fakeBinaryExits(version, help, versionExit, 0)
}

// fakeBinaryExits also sets the exit code of --help.
func fakeBinaryExits(version, help string, versionExit, helpExit int) string {
	return fmt.Sprintf("#!/bin/sh\ncase \"$1\" in\nversion) printf '%s\\n'; exit %d;;\n--help) printf '%s\\n'; exit %d;;\n*) exit 1;;\nesac\n", version, versionExit, help, helpExit)
}

// smokeDist holds one packaged archive for this machine's architecture.
func smokeDist(t *testing.T, binary string) string {
	t.Helper()
	for _, tool := range []string{"sh", "tar"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("package smoke fixture requires %s: %v", tool, err)
		}
	}
	dir := t.TempDir()
	archive(t, filepath.Join(dir, "zalki_"+fixtureVersion+"_darwin_"+nativeSmokeArch()+".tar.gz"), map[string]string{"zalki": binary})
	return dir
}

func runSmoke(t *testing.T, args ...string) (string, error) {
	t.Helper()
	output, err := exec.CommandContext(t.Context(), "sh", append([]string{"package-smoke.sh"}, args...)...).CombinedOutput()
	return string(output), err
}

// runSmokeAs runs the script as if uname said the given system and machine.
func runSmokeAs(t *testing.T, system, machine string, args ...string) (string, error) {
	t.Helper()
	shim := t.TempDir()
	script := "#!/bin/sh\ncase \"$1\" in\n-s) echo " + system + ";;\n-m) echo " + machine + ";;\n*) exit 1;;\nesac\n"
	if err := os.WriteFile(filepath.Join(shim, "uname"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "sh", append([]string{"package-smoke.sh"}, args...)...)
	cmd.Env = append(os.Environ(), "PATH="+shim+string(os.PathListSeparator)+os.Getenv("PATH"))
	output, err := cmd.CombinedOutput()
	return string(output), err
}

func requireMacOS(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("the packaged darwin binary runs only on macOS")
	}
}

func TestPackageSmokeRunsThePackagedBinary(t *testing.T) {
	requireMacOS(t)
	dir := smokeDist(t, fakeBinary(fixtureVersion+"+fixture", "Local messaging for agents", 0))
	for name, args := range map[string][]string{"version from the archive name": {dir}, "version given": {dir, fixtureVersion}} {
		t.Run(name, func(t *testing.T) {
			output, err := runSmoke(t, args...)
			if err != nil || !strings.Contains(output, "package smoke check passed.") {
				t.Fatalf("smoke failed: %v\n%s", err, output)
			}
		})
	}
}

func TestPackageSmokeRefusesABrokenBinary(t *testing.T) {
	requireMacOS(t)
	for name, binary := range map[string]string{
		"wrong version":            fakeBinary("9.9.9+fixture", "Local messaging", 0),
		"version that is a prefix": fakeBinary(fixtureVersion+"x", "Local messaging", 0),
		"help text is missing":     fakeBinary(fixtureVersion, "Something else", 0),
		"version command fails":    fakeBinary(fixtureVersion, "Local messaging", 1),
	} {
		t.Run(name, func(t *testing.T) {
			dir := smokeDist(t, binary)
			if output, err := runSmoke(t, dir, fixtureVersion); err == nil || strings.Contains(output, "passed") {
				t.Fatalf("a broken binary passed: %v\n%s", err, output)
			}
		})
	}
}

func TestPackageSmokeFailsWithoutTheArchive(t *testing.T) {
	requireMacOS(t)
	empty := t.TempDir()
	for name, args := range map[string][]string{"no version given": {empty}, "version given": {empty, fixtureVersion}, "folder is missing": {filepath.Join(empty, "nothing")}} {
		t.Run(name, func(t *testing.T) {
			if output, err := runSmoke(t, args...); err == nil {
				t.Fatalf("a missing archive passed:\n%s", output)
			}
		})
	}
}

func TestPackageSmokeSaysWhenItIsSkipped(t *testing.T) {
	output, err := runSmokeAs(t, "Linux", "x86_64", t.TempDir())
	if err != nil || strings.TrimSpace(output) != "Native macOS package smoke check skipped: this is not macOS." {
		t.Fatalf("skip line = %q, err %v", output, err)
	}
}

func TestPackageSmokeRefusesAMachineItCannotRun(t *testing.T) {
	output, err := runSmokeAs(t, "Darwin", "mips", t.TempDir())
	if err == nil || !strings.Contains(output, "Unsupported macOS test architecture") {
		t.Fatalf("unknown machine: %q, err %v", output, err)
	}
}

func TestPackageSmokeNeedsAFolder(t *testing.T) {
	if _, err := runSmoke(t); err == nil {
		t.Fatal("no arguments were accepted")
	}
	if _, err := runSmoke(t, "a", "b", "c"); err == nil {
		t.Fatal("three arguments were accepted")
	}
}

func TestPackageSmokeScriptHasNoOtherCopy(t *testing.T) {
	raw, err := os.ReadFile("check-release.sh")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "Local messaging") || !strings.Contains(string(raw), "\nsh \"$repo_root/scripts/package-smoke.sh\" \"$release_dir\" \"$release_version\"\n") {
		t.Fatal("check-release.sh must call package-smoke.sh with the release folder and version and hold no copy of the smoke check")
	}
}

// The release check runs the native smoke through the same script, so a broken
// packaged binary still fails the release.
func TestReleaseCheckRunsTheNativeSmoke(t *testing.T) {
	requireMacOS(t)
	dir := fixture(t)
	archive(t, filepath.Join(dir, "zalki_"+fixtureVersion+"_darwin_"+nativeSmokeArch()+".tar.gz"), func() map[string]string {
		files := binaryFiles()
		files["zalki"] = fakeBinary("9.9.9", "Local messaging", 0)
		return files
	}())
	checksums(t, dir)
	output, err := runCheck(t, dir, fixtureVersion)
	if err == nil || !strings.Contains(output, "Packaged binary reports the wrong version") {
		t.Fatalf("a broken packaged binary passed the release check: %v\n%s", err, output)
	}
}

// jobText is the part of a workflow file that belongs to one job.
func jobText(t *testing.T, workflow, job string) string {
	t.Helper()
	_, rest, found := strings.Cut(workflow, "\n  "+job+":\n")
	if !found {
		t.Fatalf("job %s is missing", job)
	}
	for i, line := range strings.Split(rest, "\n") {
		if line != "" && !strings.HasPrefix(line, "   ") && !strings.HasPrefix(line, "#") && i > 0 {
			return strings.Join(strings.Split(rest, "\n")[:i], "\n")
		}
	}
	return rest
}

// Packaging runs on Linux and keeps the macOS archive; the macOS test job
// downloads it by the same name, and only on macOS, and runs the one script.
func TestCIWorkflowCarriesThePackageSmoke(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	workflow := string(raw)
	packaging, test := jobText(t, workflow, "packaging"), jobText(t, workflow, "test")
	for name, check := range map[string]bool{
		"packaging keeps its name":                                      strings.Contains(packaging, "    name: Packaging\n"),
		"packaging runs on Linux":                                       strings.Contains(packaging, "    runs-on: ubuntu-latest\n"),
		"packaging uploads the archive":                                 strings.Contains(packaging, "actions/upload-artifact@") && strings.Contains(packaging, "name: package-smoke\n") && strings.Contains(packaging, "path: dist/zalki_*_darwin_arm64.tar.gz\n"),
		"the archive is kept three days and may be replaced on a rerun": strings.Contains(packaging, "retention-days: 3\n") && strings.Contains(packaging, "overwrite: true\n"),
		"a missing archive fails the upload":                            strings.Contains(packaging, "if-no-files-found: error\n"),
		"test waits for packaging":                                      strings.Contains(test, "needs: [test-alias, windows-vet, unraced-linux, unraced-darwin, fault-controls-linux, fault-controls-darwin, packaging]\n"),
		"test downloads the same archive":                               strings.Contains(test, "actions/download-artifact@") && strings.Contains(test, "name: package-smoke\n"),
		"test runs the one script":                                      strings.Contains(test, `run: sh scripts/package-smoke.sh "$PACKAGE_SMOKE_DIR"`),
		"the cask check and both smoke steps run on macOS only":         strings.Count(test, "        if: runner.os == 'macOS'\n") == 3,
		"the smoke does not hide behind a skip":                         !strings.Contains(test, "needs.packaging.result") && !strings.Contains(test, "continue-on-error"),
	} {
		if !check {
			t.Errorf("ci.yml: %s", name)
		}
	}
}

// Two packaged archives for this machine are a broken folder, whether or not a
// version is given; a given version must be the version of the archive.
func TestPackageSmokeRefusesAFolderWithTwoArchives(t *testing.T) {
	requireMacOS(t)
	dir := smokeDist(t, fakeBinary(fixtureVersion, "Local messaging", 0))
	archive(t, filepath.Join(dir, "zalki_9.9.9_darwin_"+nativeSmokeArch()+".tar.gz"), map[string]string{"zalki": fakeBinary("9.9.9", "Local messaging", 0)})
	for name, args := range map[string][]string{"no version": {dir}, "version of the first": {dir, fixtureVersion}, "version of the second": {dir, "9.9.9"}} {
		t.Run(name, func(t *testing.T) {
			if output, err := runSmoke(t, args...); err == nil || !strings.Contains(output, "Expected exactly one packaged darwin") {
				t.Fatalf("two archives passed: %v\n%s", err, output)
			}
		})
	}
}

func TestPackageSmokeRefusesAVersionThatIsNotTheArchiveVersion(t *testing.T) {
	requireMacOS(t)
	dir := smokeDist(t, fakeBinary(fixtureVersion, "Local messaging", 0))
	if output, err := runSmoke(t, dir, "9.9.9"); err == nil || !strings.Contains(output, "does not match the release version") {
		t.Fatalf("a different version passed: %v\n%s", err, output)
	}
}

// A --help that fails fails the check even when it prints the expected text.
func TestPackageSmokeRefusesAHelpThatFails(t *testing.T) {
	requireMacOS(t)
	dir := smokeDist(t, fakeBinaryExits(fixtureVersion, "Local messaging", 0, 1))
	if output, err := runSmoke(t, dir, fixtureVersion); err == nil || strings.Contains(output, "passed") {
		t.Fatalf("a failing --help passed: %v\n%s", err, output)
	}
}
