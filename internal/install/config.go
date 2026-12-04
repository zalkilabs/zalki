// Package install plans and applies zalki's native client configuration edits,
// tracks installation ownership and writes reviewable setup drafts. Plugin
// source builds and plugin journal commits belong to plugins and pluginfeed.
package install

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ConfigFile declares one client configuration file an adapter owns.
type ConfigFile struct {
	Path  string
	Draft string
	JSON  map[string]any
	TOML  string
	// Text is the whole content of a file zalki owns as a whole; see model.ConfigDeclaration.
	Text string
	// OwnedFolder: the folder of a Text file belongs to zalki; see model.ConfigDeclaration.
	OwnedFolder bool
	// ConfigRootEnv relocates this file below the client's root (its path under the first folder of Path); Path remains its stable ownership key.
	ConfigRootEnv string
	// OwnedEntry is the top-level key whose value zalki owns as a whole; JSON is
	// then exactly {OwnedEntry: entry}. See model.ConfigDeclaration.
	OwnedEntry string
	// Client, ClientLabel and Executable name the client the file belongs to (see
	// model.ConfigDeclaration). An empty Client means the file is always configured.
	Client, ClientLabel, Executable string
}

func (file ConfigFile) target(home string) (string, error) {
	root := os.Getenv(file.ConfigRootEnv)
	if err := checkClientRoot(file.ConfigRootEnv, root); err != nil {
		return "", err
	}
	if file.ConfigRootEnv == "" || strings.TrimSpace(root) == "" {
		return filepath.Join(home, file.Path), nil
	}
	if !filepath.IsAbs(root) {
		return "", fmt.Errorf("%s must be an absolute configuration directory", file.ConfigRootEnv)
	}
	return filepath.Join(root, relocated(file.Path)), nil
}

// relocated is the part of a client file path that moves with the client's root: the path below its
// first folder (hooks/zalki.json for .grok/hooks/zalki.json), or the file name when there is no folder.
func relocated(path string) string {
	if _, below, ok := strings.Cut(path, "/"); ok {
		return filepath.FromSlash(below)
	}
	return filepath.Base(path)
}

func backupStamp() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}
