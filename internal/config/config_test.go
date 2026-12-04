package config

import (
	"io"
	"testing"
)

func TestUIAddrLoopbackOnly(t *testing.T) {
	env := func(string) string { return "" }
	for addr, ok := range map[string]bool{
		"127.0.0.1:8094": true, "localhost:8094": true, "[::1]:8094": true,
		"0.0.0.0:8094": false, "172.17.0.1:8094": false, ":8094": false, "10.0.0.5:8094": false,
	} {
		_, err := Parse([]string{"-ui-addr", addr}, env, io.Discard)
		if (err == nil) != ok {
			t.Errorf("%s: err=%v, want ok=%v", addr, err, ok)
		}
	}
}
