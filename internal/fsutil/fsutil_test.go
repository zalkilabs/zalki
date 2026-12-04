package fsutil_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/zalkilabs/zalki/internal/fsutil"
)

func TestSafeRelativePath(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{
		{"a", true},
		{"a/b", true},
		{".claude/settings.json", true},
		{".claude.json", true},
		{".hidden/x", true},
		{"..x", true},
		{"a..b/c", true},
		{"", false},
		{".", false},
		{"..", false},
		{"../x", false},
		{"../../x", false},
		{"a/..", false},
		{"a/../b", false},
		{"a/./b", false},
		{"./a", false},
		{"a//b", false},
		{"a/", false},
		{"/", false},
		{"/abs", false},
		{"/abs/file.json", false},
	}
	for _, test := range tests {
		t.Run(test.path, func(t *testing.T) {
			if got := fsutil.SafeRelativePath(test.path); got != test.want {
				t.Fatalf("SafeRelativePath(%q) = %v, want %v", test.path, got, test.want)
			}
		})
	}
}

func TestCheckPrivateDir(t *testing.T) {
	root := t.TempDir()
	private := filepath.Join(root, "private")
	open := filepath.Join(root, "open")
	file := filepath.Join(root, "file")
	link := filepath.Join(root, "link")
	for _, dir := range []string{private, open} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(open, 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(private, link); err != nil {
		t.Fatal(err)
	}
	if err := fsutil.CheckPrivateDir(private); err != nil {
		t.Fatal("private directory refused", err)
	}
	for _, path := range []string{open, file, link} {
		if err := fsutil.CheckPrivateDir(path); err == nil || err.Error() != "state directory must be a private directory owned by you: "+path {
			t.Error("accepted", path, err)
		}
	}
	if err := fsutil.CheckPrivateDirOwner(private, os.Getuid()+1); err == nil {
		t.Error("accepted a directory owned by another uid")
	}
	missing := filepath.Join(root, "missing")
	if err := fsutil.CheckPrivateDir(missing); !errors.Is(err, os.ErrNotExist) {
		t.Error("missing directory", err)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Error("check created the directory", err)
	}
}

// linkedDirFixture makes a private directory, a directory that is not private, a file, and three
// links: to the private directory, to the file and to nothing.
type linkedDirFixture struct{ root, private, open, file, link, fileLink, brokenLink string }

func newLinkedDirFixture(t *testing.T) linkedDirFixture {
	t.Helper()
	root := t.TempDir()
	f := linkedDirFixture{root: root, private: filepath.Join(root, "private"), open: filepath.Join(root, "open"), file: filepath.Join(root, "file"),
		link: filepath.Join(root, "link"), fileLink: filepath.Join(root, "file-link"), brokenLink: filepath.Join(root, "broken-link")}
	for _, dir := range []string{f.private, f.open} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(f.open, 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for target, name := range map[string]string{f.private: f.link, f.file: f.fileLink, filepath.Join(root, "nowhere"): f.brokenLink} {
		if err := os.Symlink(target, name); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// The state directory that is a link gets words that name the real directory.
func TestCheckPrivateStateDirNamesALinkedDirectory(t *testing.T) {
	f := newLinkedDirFixture(t)
	if err := fsutil.CheckPrivateStateDir(f.private); err != nil {
		t.Fatal("private directory refused", err)
	}
	resolved, err := filepath.EvalSymlinks(f.private)
	if err != nil {
		t.Fatal(err)
	}
	var linked *fsutil.LinkedDirError
	want := "state directory is a symbolic link: " + f.link + "; use its real path " + resolved + " with --state or ZALKI_STATE"
	if err := fsutil.CheckPrivateStateDir(f.link); !errors.As(err, &linked) || err.Error() != want || linked.Path != f.link || linked.Real != resolved {
		t.Errorf("a link to a private directory: %v, want %q", err, want)
	}
	if err := fsutil.CheckPrivateStateDir(filepath.Join(f.root, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Error("missing directory", err)
	}
}

// Every other refusal keeps the words of CheckPrivateDir, also a link that points to a file or to nothing.
func TestCheckPrivateStateDirKeepsThePlainAnswerForEverythingElse(t *testing.T) {
	f := newLinkedDirFixture(t)
	var linked *fsutil.LinkedDirError
	for _, path := range []string{f.open, f.file, f.fileLink, f.brokenLink} {
		if err := fsutil.CheckPrivateStateDir(path); err == nil || errors.As(err, &linked) || err.Error() != "state directory must be a private directory owned by you: "+path {
			t.Error("the plain answer changed for", path, err)
		}
	}
}

// The same link, checked as a folder inside the state directory, keeps the plain answer.
func TestCheckPrivateDirKeepsThePlainAnswerForALink(t *testing.T) {
	f := newLinkedDirFixture(t)
	var linked *fsutil.LinkedDirError
	if err := fsutil.CheckPrivateDir(f.link); err == nil || errors.As(err, &linked) || err.Error() != "state directory must be a private directory owned by you: "+f.link {
		t.Error("CheckPrivateDir changed for a link", err)
	}
}
