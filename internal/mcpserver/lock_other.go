//go:build !unix

package mcpserver

// shortcut: no cross-process lock off Unix, so a web UI edit made while
// maintain-combos runs can be overwritten by it; add LockFileEx if that bites.
func lockState(string, bool) (func(), error) { return func() {}, nil }
