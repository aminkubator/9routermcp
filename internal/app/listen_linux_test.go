package app

import "testing"

// 192.0.2.1 (TEST-NET-1) is never a local address: a plain bind fails with
// "cannot assign requested address", as 172.17.0.1 does before docker0 exists.
func TestListenBeforeAddressExists(t *testing.T) {
	ln, err := listen("192.0.2.1:0")
	if err != nil {
		t.Fatalf("listen on a not-yet-existing address: %v", err)
	}
	ln.Close()
}
