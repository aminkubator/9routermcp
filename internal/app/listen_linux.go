package app

import (
	"context"
	"net"
	"syscall"
)

// listen binds with IP_FREEBIND: the address may not exist yet. At boot the
// server starts before Docker creates docker0 (172.17.0.1); without this it
// fails, restarts later and can lose the race with the MCP clients that start
// together with Docker, which then never reconnect.
func listen(addr string) (net.Listener, error) {
	lc := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
		var err error
		if cerr := c.Control(func(fd uintptr) {
			err = syscall.SetsockoptInt(int(fd), syscall.SOL_IP, syscall.IP_FREEBIND, 1)
		}); cerr != nil {
			return cerr
		}
		return err
	}}
	return lc.Listen(context.Background(), "tcp", addr)
}
