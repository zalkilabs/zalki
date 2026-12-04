package model

// ConfigDeclaration is one client configuration file that an adapter owns, as
// the adapter declares it. The registry validates declarations; the command
// line converts them for the installer, which decides where and how to write.
//
// Exactly one of JSON, TOML and Text is set. The declaration owns its JSON map: no
// code between the adapter and the installer copies it.
type ConfigDeclaration struct {
	// Path is the file's path relative to the home directory. It is the stable
	// ownership key even when ConfigRootEnv moves the file.
	Path string
	// Draft is the file name of the reviewable draft written by setup.
	Draft string
	// JSON is the patch merged into a JSON settings file.
	JSON map[string]any
	// TOML is the fragment added to a TOML settings file.
	TOML string
	// Text is the whole content of a file that zalki owns as a whole (a command file of a client): it
	// is written when the file is not there and removed again only while it still holds exactly this
	// text or an earlier text of zalki's. A file with other content is never changed.
	Text string
	// OwnedFolder says that the folder that holds a Text file is named for zalki and belongs to it: uninstall
	// removes that folder after the file when it is a real folder (not a link) and empty. Any other folder
	// (the client's own folders above it, a link, a folder with other files) is never removed.
	OwnedFolder bool
	// ConfigRootEnv names an environment variable holding a directory that
	// relocates the file's base name. It is empty when the file cannot move.
	ConfigRootEnv string
	// OwnedEntry names the one top-level key of this JSON file whose value is an
	// entry zalki owns as a whole. The JSON patch is then exactly
	// {OwnedEntry: entry}. Every other top-level key of the file stays the
	// user's, or another tool's, and is never read as zalki's. It is empty for a
	// file whose patch is merged by the rules of the built-in settings keys.
	OwnedEntry string
	// Client, ClientLabel and Executable say which client the file belongs to: its
	// kind, its display name and the command that starts it. The registry sets
	// them from the adapter's descriptor; an adapter does not. The installer uses
	// them to configure a client only when it is present, and to say which client
	// it skipped.
	Client, ClientLabel, Executable string
}
