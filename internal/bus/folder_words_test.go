package bus

import (
	"os"
	"path/filepath"
	"testing"
)

func TestShortFolder(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	insideLink := filepath.Join(home, "link-out")
	if err := os.Symlink(root, insideLink); err != nil {
		t.Fatal(err)
	}
	outsideLink := filepath.Join(root, "link-in")
	if err := os.Symlink(home, outsideLink); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, home, cwd, want string
	}{
		{"child", "/home/alex", "/home/alex/dev/code", "~/dev/code"},
		{"home", "/home/alex", "/home/alex", "~"},
		{"temporary", "/home/alex", "/tmp/work", "/tmp/work"},
		{"mounted", "/home/alex", "/Volumes/work", "/Volumes/work"},
		{"other user", "/home/alex", "/home/sam/code", "/home/sam/code"},
		{"shared prefix", "/home/alex", "/home/alex2/dev", "/home/alex2/dev"},
		{"recorded link path", home, insideLink, "~/link-out"},
		{"outside link path", home, outsideLink, outsideLink},
		{"unknown home", "", "/home/alex/dev", "/home/alex/dev"},
		{"relative home", "home", "home/dev", "home/dev"},
		{"relative home with a dot", ".", "dev", "dev"},
		{"home with a trailing slash", "/home/alex/", "/home/alex/dev", "~/dev"},
		{"home with a trailing slash, in the home folder", "/home/alex/", "/home/alex", "~"},
		{"folder with a trailing slash", "/home/alex", "/home/alex/dev/", "~/dev"},
		{"home folder with a trailing slash", "/home/alex", "/home/alex/", "~"},
		{"no folder recorded", "/home/alex", "", ""},
		{"root as home keeps its rule", "/", "/dev", "~/dev"},
		{"no folder recorded, root as home", "/", "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := ShortFolder(test.cwd, test.home); got != test.want {
				t.Errorf("ShortFolder(%q, %q) = %q, want %q", test.cwd, test.home, got, test.want)
			}
		})
	}
}
