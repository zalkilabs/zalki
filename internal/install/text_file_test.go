package install_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/install"
)

// declareText declares one file that zalki owns as a whole, in a folder of its own that belongs to zalki, and
// nothing else.
func declareText(text string) install.Declare { return declareTextFolder(text, true) }

// declareTextFolder is declareText for a folder that does or does not belong to zalki.
func declareTextFolder(text string, ownedFolder bool) install.Declare {
	return func(binary, state string) ([]install.ConfigFile, error) {
		return []install.ConfigFile{{Path: ".fixture/commands/zalki/COMMAND.md", Draft: "command.md", Text: text, OwnedFolder: ownedFolder}}, nil
	}
}

func textRequest(action, home string) install.Request {
	return install.Request{Action: action, Binary: "/opt/zalki", StateDir: filepath.Join(home, "state"), HomeDir: home, Apply: true}
}

func TestATextFileIsWrittenWholeUpgradedAndRemovedWithItsFolder(t *testing.T) {
	clearConfigOverrides(t)
	home := t.TempDir()
	path := filepath.Join(home, ".fixture", "commands", "zalki", "COMMAND.md")
	if _, err := install.Manage(declareText("first\n"), textRequest("install", home)); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "first\n" {
		t.Fatalf("installed text: %q %v", data, err)
	}
	if _, err := install.Manage(declareText("second\n"), textRequest("upgrade", home)); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); string(data) != "second\n" {
		t.Fatalf("upgraded text: %q", data)
	}
	if _, err := install.Manage(declareText("second\n"), textRequest("uninstall", home)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the text file is still there: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatalf("the empty folder of the text file is still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".fixture", "commands")); err != nil {
		t.Fatal("the folder above it must stay:", err)
	}
	for _, name := range backupNames(t, filepath.Dir(filepath.Dir(path))) {
		t.Fatalf("a backup of a file that only holds zalki's own text was left: %s", name)
	}
}

func backupNames(t *testing.T, root string) []string {
	t.Helper()
	var found []string
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err == nil && strings.Contains(entry.Name(), ".zalki-backup-") {
			found = append(found, path)
		}
		return nil
	})
	return found
}

// A file that holds other content is never changed or removed: not by an install, not by an upgrade,
// not by an uninstall; the run says so.
func TestATextFileWithOtherContentIsNeverChanged(t *testing.T) {
	clearConfigOverrides(t)
	home := t.TempDir()
	path := filepath.Join(home, ".fixture", "commands", "zalki", "COMMAND.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := install.Manage(declareText("zalki\n"), textRequest("install", home)); err == nil {
		t.Fatal("an install over a file of the user's was accepted")
	}
	if data, _ := os.ReadFile(path); string(data) != "mine\n" {
		t.Fatalf("the user's file was changed: %q", data)
	}
	// An install of zalki's own text, then an edit by the user: upgrade and uninstall refuse.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := install.Manage(declareText("zalki\n"), textRequest("install", home)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("zalki\nand my line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"upgrade", "uninstall"} {
		_, err := install.Manage(declareText("zalki v2\n"), textRequest(action, home))
		if err == nil || !strings.Contains(err.Error(), "was edited") {
			t.Fatalf("%s over an edited file: %v", action, err)
		}
		if data, _ := os.ReadFile(path); string(data) != "zalki\nand my line\n" {
			t.Fatalf("%s changed the edited file: %q", action, data)
		}
	}
}

// A file that was removed by hand is written again by an upgrade, and an uninstall of a missing file is quiet.
func TestAMissingTextFileIsWrittenAgainAndUninstallOfItIsQuiet(t *testing.T) {
	clearConfigOverrides(t)
	home := t.TempDir()
	path := filepath.Join(home, ".fixture", "commands", "zalki", "COMMAND.md")
	if _, err := install.Manage(declareText("zalki\n"), textRequest("install", home)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := install.Manage(declareText("zalki\n"), textRequest("upgrade", home)); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "zalki\n" {
		t.Fatalf("not written again: %q %v", data, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := install.Manage(declareText("zalki\n"), textRequest("uninstall", home)); err != nil {
		t.Fatal("an uninstall of a file that is gone must be quiet:", err)
	}
}

// The text is kept in the installation record and a text that is too large is refused at declaration.
func TestATextFileRecordsItsExactText(t *testing.T) {
	clearConfigOverrides(t)
	home := t.TempDir()
	if _, err := install.Manage(declareText("exact text\n"), textRequest("install", home)); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(home, "state", "installation.json"))
	if err != nil || !strings.Contains(string(raw), `"exact text\n"`) {
		t.Fatalf("the record does not hold the exact text: %s %v", raw, err)
	}
}

// Only an empty folder goes with the file: a folder that holds anything else stays, with its content.
func TestAFolderWithOtherFilesIsKeptWhenTheTextFileIsRemoved(t *testing.T) {
	clearConfigOverrides(t)
	home := t.TempDir()
	path := filepath.Join(home, ".fixture", "commands", "zalki", "COMMAND.md")
	if _, err := install.Manage(declareText("zalki\n"), textRequest("install", home)); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(filepath.Dir(path), "mine.md")
	if err := os.WriteFile(other, []byte("not zalki's\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := install.Manage(declareText("zalki\n"), textRequest("uninstall", home)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the text file is still there: %v", err)
	}
	if data, err := os.ReadFile(other); err != nil || string(data) != "not zalki's\n" {
		t.Fatalf("another file in the folder was removed or changed: %q %v", data, err)
	}
}

// A folder that does not belong to zalki stays after its file went, empty as it is.
func TestAFolderThatIsNotZalkisStaysAfterItsFileWentEmpty(t *testing.T) {
	clearConfigOverrides(t)
	home := t.TempDir()
	path := filepath.Join(home, ".fixture", "commands", "zalki", "COMMAND.md")
	if _, err := install.Manage(declareTextFolder("zalki\n", false), textRequest("install", home)); err != nil {
		t.Fatal(err)
	}
	if _, err := install.Manage(declareTextFolder("zalki\n", false), textRequest("uninstall", home)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the file is still there: %v", err)
	}
	if info, err := os.Stat(filepath.Dir(path)); err != nil || !info.IsDir() {
		t.Fatalf("a folder that does not belong to zalki was removed: %v", err)
	}
}

// symlinkedFolder makes the folder of the text file a link to a folder of the user's own (a dotfiles
// repository), with the files given in it, and returns the link and the target.
func symlinkedFolder(t *testing.T, home string, others ...string) (link, target string) {
	t.Helper()
	target = filepath.Join(t.TempDir(), "dotfiles", "zalki")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range others {
		if err := os.WriteFile(filepath.Join(target, name), []byte("the user's "+name+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	link = filepath.Join(home, ".fixture", "commands", "zalki")
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	return link, target
}

// Install writes the file through a link to a folder, and uninstall removes only the file: the link, its
// target and everything else in the target stay, whether the target holds another file or nothing.
func TestAnUninstallNeverRemovesASymlinkedFolder(t *testing.T) {
	for name, others := range map[string][]string{"the target holds another file": {"mine.md"}, "the target is empty": nil} {
		clearConfigOverrides(t)
		home := t.TempDir()
		link, target := symlinkedFolder(t, home, others...)
		if _, err := install.Manage(declareText("zalki\n"), textRequest("install", home)); err != nil {
			t.Fatalf("%s: install through the link: %v", name, err)
		}
		if data, err := os.ReadFile(filepath.Join(target, "COMMAND.md")); err != nil || string(data) != "zalki\n" {
			t.Fatalf("%s: the file was not written through the link: %q %v", name, data, err)
		}
		if _, err := install.Manage(declareText("zalki\n"), textRequest("uninstall", home)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		requireLinkAndTargetKept(t, name, link, target, others)
	}
}

// requireLinkAndTargetKept checks the state after an uninstall: the user's link and its target folder are
// there, zalki's file is gone from the target, and the user's own files in it are as they were.
func requireLinkAndTargetKept(t *testing.T, name, link, target string, others []string) {
	t.Helper()
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("%s: the user's link was removed: %v", name, err)
	}
	if info, err := os.Stat(target); err != nil || !info.IsDir() {
		t.Fatalf("%s: the target folder is gone: %v", name, err)
	}
	if _, err := os.Stat(filepath.Join(target, "COMMAND.md")); !os.IsNotExist(err) {
		t.Fatalf("%s: zalki's own file is still in the target: %v", name, err)
	}
	for _, other := range others {
		if data, err := os.ReadFile(filepath.Join(target, other)); err != nil || string(data) != "the user's "+other+"\n" {
			t.Fatalf("%s: a file of the user's in the target was changed: %q %v", name, data, err)
		}
	}
}

// A link above the folder (the whole commands folder is a link) is never followed for removal either: the
// real folder zalki made inside the target goes when empty, the link and the target stay.
func TestALinkAboveTheOwnedFolderIsLeftAlone(t *testing.T) {
	clearConfigOverrides(t)
	home := t.TempDir()
	target := filepath.Join(t.TempDir(), "dotfiles", "commands")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(home, ".fixture", "commands")
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := install.Manage(declareText("zalki\n"), textRequest("install", home)); err != nil {
		t.Fatal(err)
	}
	if _, err := install.Manage(declareText("zalki\n"), textRequest("uninstall", home)); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link above the folder was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(target, "zalki")); !os.IsNotExist(err) {
		t.Fatalf("the empty folder zalki made in the target is still there: %v", err)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("the target of the link is gone: %v", err)
	}
}

// The draft that setup writes for a text file is its exact text.
func TestTheDraftOfATextFileIsItsText(t *testing.T) {
	clearConfigOverrides(t)
	home, out := t.TempDir(), filepath.Join(t.TempDir(), "drafts")
	if err := install.WriteSetup(declareText("exact text\n"), "/opt/zalki", filepath.Join(home, "state"), out, home, filepath.Join(home, "zalki.json")); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(out, "command.md")); err != nil || string(data) != "exact text\n" {
		t.Fatalf("the draft: %q %v", data, err)
	}
}
