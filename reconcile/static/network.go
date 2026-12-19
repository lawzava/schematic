package static

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

var sharedNetwork = netip.MustParsePrefix("100.64.0.0/10")

// embeddedIPv4 lists IPv6 ranges that carry an IPv4 address (NAT64, 6to4,
// Teredo). Hosts with those gateways route them to the embedded address, so
// they would bypass the IPv4 checks; they are refused outright.
var embeddedIPv4 = []netip.Prefix{
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("2001::/32"),
}

func (a *Adapter) checkIP(ip netip.Addr) error {
	ip = ip.Unmap()
	if a.testIPPolicy != nil {
		return a.testIPPolicy(ip)
	}
	if !ip.IsValid() || !ip.IsGlobalUnicast() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return fmt.Errorf("static: forbidden network address %s", ip)
	}
	for _, p := range embeddedIPv4 {
		if p.Contains(ip) {
			return fmt.Errorf("static: forbidden network address %s (embeds IPv4)", ip)
		}
	}
	if !a.opts.AllowPrivateNetworks && (ip.IsPrivate() || sharedNetwork.Contains(ip)) {
		return fmt.Errorf("static: private network address %s", ip)
	}
	return nil
}

// Control receives the numeric address chosen by net.Dialer after resolution.
// Checking this address, rather than an earlier DNS lookup, prevents rebinding.
func (a *Adapter) networkControl(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return err
	}
	return a.checkIP(ip)
}

func (a *Adapter) networkTransport() (*http.Transport, error) {
	base := a.opts.HTTPClient.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	tr, ok := base.(*http.Transport)
	if !ok {
		return nil, fmt.Errorf("static: HTTP client requires an http.Transport")
	}
	tr = tr.Clone()
	// Proxies can resolve CONNECT targets themselves and bypass the IP policy.
	tr.Proxy = nil
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Control: a.networkControl}
	tr.DialContext = dialer.DialContext
	tr.Dial = nil
	tr.DialTLS = nil
	tr.DialTLSContext = nil
	return tr, nil
}
