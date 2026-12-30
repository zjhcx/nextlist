package common

import (
	"fmt"
	"net"
	"net/netip"
	"strings"

	"github.com/cloudwego/hertz/pkg/app"
)

// ParseTrustedProxies parses CIDR blocks and single IP addresses (including
// comma-separated items) into normalized netip.Prefix entries.
func ParseTrustedProxies(entries []string) ([]netip.Prefix, error) {
	var prefixes []netip.Prefix
	for _, entry := range entries {
		for part := range strings.SplitSeq(entry, ",") {
			s := strings.TrimSpace(part)
			if s == "" {
				continue
			}
			if strings.Contains(s, "/") {
				p, err := netip.ParsePrefix(s)
				if err != nil {
					return nil, fmt.Errorf("invalid trusted proxy CIDR %q: %w", s, err)
				}
				prefixes = append(prefixes, p.Masked())
				continue
			}
			addr, err := netip.ParseAddr(s)
			if err != nil {
				return nil, fmt.Errorf("invalid trusted proxy IP %q: %w", s, err)
			}
			addr = addr.Unmap()
			prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
		}
	}
	return prefixes, nil
}

// NewClientIPResolver returns a Hertz ClientIP resolver that only trusts
// forwarding headers when the immediate peer IP belongs to trustedProxies.
//
// Resolution order when the peer is trusted:
//   - If ipHeader is explicitly configured (e.g. "CF-Connecting-IP",
//     "True-Client-IP", "X-Real-IP", or "X-Forwarded-For"), only that header is
//     inspected (right-to-left for X-Forwarded-For).
//   - Otherwise, X-Forwarded-For is walked from right to left skipping trusted
//     proxies, then X-Real-IP is checked.
//
// If the peer is untrusted (including when trustedProxies is empty) or no valid
// forwarded IP is found, the direct remote peer IP is returned.
func NewClientIPResolver(trustedProxies []string, ipHeader string) (app.ClientIP, error) {
	prefixes, err := ParseTrustedProxies(trustedProxies)
	if err != nil {
		return nil, err
	}
	header := strings.TrimSpace(ipHeader)
	return func(c *app.RequestContext) string {
		peerAddr, hasPeer := parsePeerAddr(c.RemoteAddr())
		peerStr := ""
		if hasPeer {
			peerStr = peerAddr.String()
		}
		if len(prefixes) == 0 || !hasPeer || !isTrustedAddr(peerAddr, prefixes) {
			return peerStr
		}
		if header != "" {
			if strings.EqualFold(header, "X-Forwarded-For") {
				if ip := parseXForwardedFor(string(c.GetHeader("X-Forwarded-For")), prefixes); ip != "" {
					return ip
				}
			} else if ip, ok := parseSingleIP(string(c.GetHeader(header))); ok {
				return ip.String()
			}
			return peerStr
		}
		if ip := parseXForwardedFor(string(c.GetHeader("X-Forwarded-For")), prefixes); ip != "" {
			return ip
		}
		if ip, ok := parseSingleIP(string(c.GetHeader("X-Real-IP"))); ok {
			return ip.String()
		}
		return peerStr
	}, nil
}

func parsePeerAddr(addr net.Addr) (netip.Addr, bool) {
	if addr == nil {
		return netip.Addr{}, false
	}
	raw := strings.TrimSpace(addr.String())
	if raw == "" {
		return netip.Addr{}, false
	}
	host := raw
	if h, _, err := net.SplitHostPort(raw); err == nil {
		host = h
	}
	return parseSingleIP(host)
}

func parseSingleIP(s string) (netip.Addr, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return netip.Addr{}, false
	}
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

func isTrustedAddr(addr netip.Addr, prefixes []netip.Prefix) bool {
	for _, p := range prefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// parseXForwardedFor walks X-Forwarded-For from right to left, skipping trusted
// proxy hops so clients cannot spoof the leftmost entry.
func parseXForwardedFor(header string, trusted []netip.Prefix) string {
	if header == "" {
		return ""
	}
	parts := strings.Split(header, ",")
	var leftmostValid string
	for i := len(parts) - 1; i >= 0; i-- {
		addr, ok := parseSingleIP(parts[i])
		if !ok {
			continue
		}
		ip := addr.String()
		leftmostValid = ip
		if !isTrustedAddr(addr, trusted) {
			return ip
		}
	}
	return leftmostValid
}
