package music

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"golang.org/x/net/proxy"
)

// A route is pinned from URL resolution through download. Changing the SSH
// configuration cannot send a previously issued URL through another exit.
type domesticRoute struct {
	proxy     string
	transport *http.Transport
	dial      func(context.Context, string, string) (net.Conn, error)
}
type domesticRouteKey struct{}
type domesticRouteState struct {
	mu    sync.Mutex
	route *domesticRoute
}

func domesticProviderName(name string) bool {
	switch name {
	case "kuwo", "qq", "kugou", "bilibili":
		return true
	}
	return false
}

func (c *Catalog) domesticRoute(ctx context.Context) (*domesticRoute, error) {
	if route, ok := ctx.Value(domesticRouteKey{}).(*domesticRoute); ok {
		return route, nil
	}
	raw := ""
	if c.DomesticProxy != nil {
		var err error
		raw, err = c.DomesticProxy(ctx)
		if err != nil {
			return nil, fmt.Errorf("国内 SSH 转发不可用：%w", err)
		}
	}
	c.domesticNetwork.mu.Lock()
	defer c.domesticNetwork.mu.Unlock()
	if r := c.domesticNetwork.route; r != nil && r.proxy == raw {
		return r, nil
	}
	route, err := newDomesticRoute(raw)
	if err != nil {
		return nil, err
	}
	if previous := c.domesticNetwork.route; previous != nil {
		previous.transport.CloseIdleConnections()
	}
	c.domesticNetwork.route = route
	return route, nil
}

func newDomesticRoute(raw string) (*domesticRoute, error) {
	dial := publicAudioDial
	if raw != "" {
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "socks5" && u.Scheme != "socks5h") || u.Host == "" {
			return nil, errors.New("国内转发需要 SOCKS5 地址")
		}
		d, err := proxy.FromURL(u, &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second})
		if err != nil {
			return nil, err
		}
		pd, ok := d.(proxy.ContextDialer)
		if !ok {
			return nil, errors.New("国内转发不支持超时取消")
		}
		// Resolve through the same exit, then connect only to verified public IPs.
		// SOCKS remote DNS alone cannot protect CDN redirects to private networks.
		resolver := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return pd.DialContext(ctx, "tcp", "223.5.5.5:53")
		}}
		dial = func(ctx context.Context, network, address string) (net.Conn, error) {
			ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			ips, err := resolver.LookupNetIP(ctx, "ip4", host)
			if err != nil {
				return nil, fmt.Errorf("国内出口 DNS 解析失败：%w", err)
			}
			if len(ips) == 0 {
				return nil, errors.New("国内出口未解析到音源地址")
			}
			for _, ip := range ips {
				if !publicAudioIP(ip) {
					return nil, errors.New("音源地址指向本地或保留网络")
				}
			}
			var last error
			for _, ip := range ips {
				conn, err := pd.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
				if err == nil {
					return conn, nil
				}
				last = err
			}
			return nil, last
		}
	}
	transport := domesticTransport.Clone()
	transport.DialContext = dial
	transport.Proxy = nil
	return &domesticRoute{proxy: raw, transport: transport, dial: dial}, nil
}

func (c *Catalog) pinDomesticRoute(ctx context.Context) (context.Context, *domesticRoute, error) {
	route, err := c.domesticRoute(ctx)
	if err != nil {
		return ctx, nil, err
	}
	return context.WithValue(ctx, domesticRouteKey{}, route), route, nil
}

type catalogDomesticTransport struct{ catalog *Catalog }

func (t catalogDomesticTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	route, err := t.catalog.domesticRoute(r.Context())
	if err != nil {
		return nil, err
	}
	return route.transport.RoundTrip(r)
}

func (c *Catalog) domesticDial(ctx context.Context, network, address string) (net.Conn, error) {
	route, err := c.domesticRoute(ctx)
	if err != nil {
		return nil, err
	}
	return route.dial(ctx, network, address)
}

func (c *Catalog) Close() {
	c.domesticNetwork.mu.Lock()
	defer c.domesticNetwork.mu.Unlock()
	if route := c.domesticNetwork.route; route != nil {
		route.transport.CloseIdleConnections()
	}
}
