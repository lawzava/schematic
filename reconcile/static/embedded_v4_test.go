package static

import (
	"net/netip"
	"os"
	"path/filepath"
	"testing"
)

// IPv6 forms that embed an IPv4 address route to that address on hosts with
// NAT64, 6to4 or Teredo; they must not pass the policy as global unicast.
func TestM13NetworkRejectsEmbeddedIPv4(t *testing.T) {
	a := &Adapter{}
	for _, s := range []string{
		"64:ff9b::7f00:1",      // NAT64 well-known prefix -> 127.0.0.1
		"64:ff9b:1::a9fe:a9fe", // local-use NAT64 -> 169.254.169.254
		"2002:7f00:1::1",       // 6to4 -> 127.0.0.1
		"2001:0:1:2::3",        // Teredo
	} {
		if err := a.checkIP(netip.MustParseAddr(s)); err == nil {
			t.Errorf("%s accepted, want refused", s)
		}
	}
	if err := a.checkIP(netip.MustParseAddr("2606:4700::1111")); err != nil {
		t.Errorf("ordinary global IPv6 refused: %v", err)
	}
}

// Observing an environment that was never deployed must not create it.
func TestObserveUnknownEnvironmentHasNoSideEffects(t *testing.T) {
	root := t.TempDir()
	a, err := New(Options{RootDir: root, ArtifactsDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Observe(t.Context(), "draft"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "draft")); !os.IsNotExist(err) {
		t.Fatalf("Observe created %s (err=%v)", filepath.Join(root, "draft"), err)
	}
}
