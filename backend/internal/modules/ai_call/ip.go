package ai_call

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

const (
	directSource     = "direct"
	cloudflareSource = "cloudflare"
)

type sourceIPs struct{ Direct, Cloudflare string }

func allowedIP(raw string) string {
	ip, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil || ip.Zone() != "" {
		return ""
	}
	ip = ip.Unmap()
	// The loopback address identifies the origin proxy, not a remote AI client.
	if ip.IsUnspecified() || ip.IsMulticast() || ip.IsLoopback() {
		return ""
	}
	return ip.String()
}

// Direct deployments use the TCP peer. Cloudflare Tunnel deployments trust the
// single CF-Connecting-IP header only on the server's own loopback connection.
func sourceIP(r *http.Request) sourceIPs {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return sourceIPs{}
	}
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return sourceIPs{}
	}
	if !peer.Unmap().IsLoopback() {
		return sourceIPs{Direct: allowedIP(host)}
	}
	headers := r.Header.Values("CF-Connecting-IP")
	if len(headers) != 1 {
		return sourceIPs{}
	}
	return sourceIPs{Cloudflare: allowedIP(headers[0])}
}

func (ips sourceIPs) address() string {
	if ips.Direct != "" {
		return ips.Direct
	}
	return ips.Cloudflare
}
