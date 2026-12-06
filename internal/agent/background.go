package agent

// BackgroundServerAdapter is implemented by an adapter whose client starts the
// Zalki servers of its chats from a background process, which keeps running when
// the client's windows are closed.
type BackgroundServerAdapter interface {
	// BackgroundServer reads the client's own record of that process. The second
	// result is false when no such process is recorded as running.
	BackgroundServer() (BackgroundServer, bool)
}

// BackgroundServer is a client's background process.
type BackgroundServer struct {
	// PID is the process, confirmed to be this user's running server. It is 0
	// when the client records a server that cannot be confirmed.
	PID int
	// Program is the executable name of such a server.
	Program string
	// Restart is the command that restarts it. Resume is the command the user
	// runs to open a chat again afterwards.
	Restart []string
	Resume  string
}
