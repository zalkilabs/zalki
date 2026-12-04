package agent_test

import (
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

func textDeclaration(mutate func(*model.ConfigDeclaration)) model.ConfigDeclaration {
	file := model.ConfigDeclaration{Path: ".client/commands/zalki/COMMAND.md", Draft: "command.md", Text: "the command\n"}
	if mutate != nil {
		mutate(&file)
	}
	return file
}

func declarationError(t *testing.T, file model.ConfigDeclaration) error {
	t.Helper()
	registry, err := agent.NewRegistry(configAdapter{
		plainAdapter: plainAdapter{descriptor: agent.AdapterDescriptor{Kind: "app", Label: "App"}},
		files:        []model.ConfigDeclaration{file},
	})
	if err != nil {
		return err
	}
	_, err = registry.Configuration("/zalki", nil)
	return err
}

// A declared text file is one of three kinds, at most 16 KiB, without a NUL byte; an owned folder needs a text
// file that sits in a folder.
func TestADeclaredTextFileIsChecked(t *testing.T) {
	for name, file := range map[string]model.ConfigDeclaration{
		"a text file":                    textDeclaration(nil),
		"a text file of exactly 16 KiB":  textDeclaration(func(f *model.ConfigDeclaration) { f.Text = strings.Repeat("x", 16*1024) }),
		"a text file in an owned folder": textDeclaration(func(f *model.ConfigDeclaration) { f.OwnedFolder = true }),
	} {
		if err := declarationError(t, file); err != nil {
			t.Errorf("%s was refused: %v", name, err)
		}
	}
	const kinds = "configuration must declare exactly one JSON patch, TOML fragment or text file"
	const size = "configuration text file is too large or holds a NUL byte"
	const folder = "an owned folder needs a text file in a folder of its own"
	for name, test := range map[string]struct {
		file model.ConfigDeclaration
		want string
	}{
		"JSON and text":              {textDeclaration(func(f *model.ConfigDeclaration) { f.JSON = map[string]any{"a": 1} }), kinds},
		"TOML and text":              {textDeclaration(func(f *model.ConfigDeclaration) { f.TOML = "a = 1" }), kinds},
		"no kind":                    {textDeclaration(func(f *model.ConfigDeclaration) { f.Text = "" }), kinds},
		"one byte over 16 KiB":       {textDeclaration(func(f *model.ConfigDeclaration) { f.Text = strings.Repeat("x", 16*1024+1) }), size},
		"a NUL byte":                 {textDeclaration(func(f *model.ConfigDeclaration) { f.Text = "a\x00b" }), size},
		"an owned folder, no text":   {textDeclaration(func(f *model.ConfigDeclaration) { f.Text = ""; f.TOML = "a = 1"; f.OwnedFolder = true }), folder},
		"an owned folder, no folder": {textDeclaration(func(f *model.ConfigDeclaration) { f.Path = "one.md"; f.OwnedFolder = true }), folder},
	} {
		if err := declarationError(t, test.file); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: %v, want %q", name, err, test.want)
		}
	}
}
