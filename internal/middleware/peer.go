package middleware

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// TrustedPeer accepts forwarded addresses only from configured proxies and
// stops at the first untrusted hop, reading the chain from right to left.
func TrustedPeer(raw string) (func(http.Handler) http.Handler, error) {
	var prefixes []netip.Prefix
	for _, item := range strings.Split(raw, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		prefix, err := netip.ParsePrefix(item)
		if err != nil || prefix.Bits() == 0 {
			return nil, fmt.Errorf("invalid trusted proxy CIDR")
		}
		prefixes = append(prefixes, prefix)
	}

	trusted := func(addr netip.Addr) bool {
		for _, prefix := range prefixes {
			if prefix.Contains(addr.Unmap()) {
				return true
			}
		}
		return false
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			host, _, err := net.SplitHostPort(r.RemoteAddr)
			if err != nil {
				host = r.RemoteAddr
			}
			if peer, err := netip.ParseAddr(host); err == nil {
				forwarded := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
				for i := len(forwarded) - 1; i >= 0 && trusted(peer); i-- {
					hop, err := netip.ParseAddr(strings.TrimSpace(forwarded[i]))
					if err != nil {
						break
					}
					peer = hop
				}
				r.RemoteAddr = peer.Unmap().String()
			}
			r.Header.Del("X-Forwarded-For")
			r.Header.Del("X-Real-IP")
			next.ServeHTTP(w, r)
		})
	}, nil
}

func LimitBodies(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const jsonLimit = 256 << 10
		const uploadLimit = 21 << 20
		limit := int64(jsonLimit)
		if r.URL.Path == "/api/prices/import" {
			limit = 3 << 20
		}
		if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "multipart/form-data") {
			limit = uploadLimit
		}
		if r.ContentLength > limit {
			http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		next.ServeHTTP(w, r)
	})
}
