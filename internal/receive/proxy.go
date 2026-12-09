package receive

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"
)

const (
	proxyTTL   = 15 * time.Second
	proxyRetry = 5 * time.Second
)

type proxyCache struct {
	mu                  sync.Mutex
	addresses           map[netip.Addr]bool
	expires, retryAfter time.Time
	refreshing          bool
}

func (api *API) trusted(ip netip.Addr) bool {
	ip = ip.Unmap()
	if slices.ContainsFunc(api.TrustedProxies, func(p netip.Prefix) bool { return p.Contains(ip) }) {
		return true
	}
	if len(api.TrustedProxyHosts) == 0 {
		return false
	}
	c := &api.proxyCache
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	matched := now.Before(c.expires) && c.addresses[ip]
	// Refresh early on steady traffic, or on a miss after a proxy restart.
	if (!matched || c.expires.Sub(now) <= proxyRetry) && !c.refreshing && !now.Before(c.retryAfter) {
		c.refreshing = true
		go api.refreshProxyHosts()
	}
	return matched
}

// Warm the cache before serving requests. Subsequent refreshes run off the request path.
func (api *API) refreshProxyHosts() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	lookup := api.LookupIP
	if lookup == nil {
		lookup = net.DefaultResolver.LookupNetIP
	}
	addresses := make(map[netip.Addr]bool)
	for _, host := range api.TrustedProxyHosts {
		ips, err := lookup(ctx, "ip", host)
		if err != nil {
			continue
		}
		for _, ip := range ips {
			addresses[ip.Unmap()] = true
		}
	}
	c := &api.proxyCache
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	c.addresses = addresses
	c.expires = now.Add(proxyTTL)
	c.retryAfter = now.Add(proxyRetry)
	c.refreshing = false
}
