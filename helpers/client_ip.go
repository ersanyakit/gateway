package helpers

import (
	"bytes"
	"net/netip"
	"os"
	"slices"
	"strings"

	"github.com/gofiber/fiber/v3"
)

// ClientIP returns the socket peer unless CHECKOUT_TRUSTED_PROXY_CIDRS lists it
// as a trusted proxy. Trusted proxies must append their peer to X-Forwarded-For or
// remove that header and overwrite X-Real-IP. An invalid address means the
// origin is unknown.
func ClientIP(c fiber.Ctx) netip.Addr {
	peer, _ := netip.AddrFromSlice(c.RequestCtx().RemoteIP())
	peer = peer.Unmap()
	if !peer.IsGlobalUnicast() && !peer.IsLoopback() {
		return netip.Addr{}
	}
	config := strings.TrimSpace(os.Getenv("CHECKOUT_TRUSTED_PROXY_CIDRS"))
	if config == "" {
		return peer
	}
	var prefixes []netip.Prefix
	for part := range strings.SplitSeq(config, ",") {
		prefix, err := netip.ParsePrefix(strings.TrimSpace(part))
		if err != nil {
			return netip.Addr{}
		}
		if prefix.Addr().Is4In6() && prefix.Bits() >= 96 {
			prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96)
		}
		prefixes = append(prefixes, prefix)
	}
	trusted := func(ip netip.Addr) bool {
		for _, prefix := range prefixes {
			if prefix.Contains(ip) {
				return true
			}
		}
		return false
	}
	if !trusted(peer) {
		return peer
	}

	headers := &c.Request().Header
	values := headers.PeekAll("X-Forwarded-For")
	if len(values) == 0 {
		values = headers.PeekAll("X-Real-IP")
		if len(values) != 1 || bytes.IndexByte(values[0], ',') >= 0 {
			return netip.Addr{}
		}
	}
	// Repeated header lines are one chain. Anything left of its first
	// untrusted hop can have been supplied by the client.
	for _, value := range slices.Backward(values) {
		for _, part := range slices.Backward(strings.Split(string(value), ",")) {
			addr, err := netip.ParseAddr(strings.TrimSpace(part))
			addr = addr.Unmap()
			if err != nil || addr.Zone() != "" {
				return netip.Addr{}
			}
			if addr.IsLoopback() && trusted(addr) {
				continue
			}
			if !addr.IsGlobalUnicast() {
				return netip.Addr{}
			}
			if !trusted(addr) {
				return addr
			}
		}
	}
	return netip.Addr{}
}

// ClientIPString identifies the caller for rate limits and IP allowlists. When
// a trusted proxy sends no usable address it returns the proxy's own, which no
// merchant allowlist should contain.
func ClientIPString(c fiber.Ctx) string {
	if addr := ClientIP(c); addr.IsValid() {
		return addr.String()
	}
	return c.IP()
}
