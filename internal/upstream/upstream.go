// Package upstream provides the Zen HTTP client with optional egress through
// a forward proxy (v6pool). With UPSTREAM_PROXY set, every request dials a
// fresh connection (DisableKeepAlives), so each request gets a new CONNECT
// tunnel and the pool hands out a new egress IPv6 — every request looks like
// a fresh anonymous IP and Zen's per-IP daily quotas never bind.
package upstream

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"time"
)

type ctxKey int

// SessionKey carries the per-client session id used to pin the egress IP when
// sticky mode is enabled (username becomes <user>-session-<id>, which v6pool
// resolves to a fixed IPv6).
const SessionKey ctxKey = 1

type Client struct {
	hc       *http.Client
	proxyURL *url.URL
	sticky   bool
}

func New(proxyRaw string, sticky bool) (*Client, error) {
	c := &Client{sticky: sticky}
	tr := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
		ForceAttemptHTTP2:   true,
	}
	if proxyRaw != "" {
		u, err := url.Parse(proxyRaw)
		if err != nil {
			return nil, fmt.Errorf("UPSTREAM_PROXY: %w", err)
		}
		if u.User == nil || u.User.Username() == "" {
			return nil, errors.New("UPSTREAM_PROXY: expected http://user:pass@host:port")
		}
		c.proxyURL = u
		tr.Proxy = c.proxy
		// Fresh connection per request: guarantees a new CONNECT (and thus a
		// new egress IP pick) for every upstream call.
		tr.DisableKeepAlives = true
	}
	c.hc = &http.Client{Transport: tr}
	return c, nil
}

func (c *Client) HasProxy() bool { return c.proxyURL != nil }
func (c *Client) Sticky() bool   { return c.sticky }
func (c *Client) HTTPClient() *http.Client {
	return c.hc
}

// WithSession attaches the session id used for sticky egress.
func WithSession(ctx context.Context, session string) context.Context {
	return context.WithValue(ctx, SessionKey, session)
}

func (c *Client) Do(req *http.Request) (*http.Response, error) {
	return c.hc.Do(req)
}

func (c *Client) proxy(req *http.Request) (*url.URL, error) {
	u := c.proxyURL
	if u == nil {
		return nil, nil
	}
	if !c.sticky {
		return u, nil
	}
	if s, ok := req.Context().Value(SessionKey).(string); ok && s != "" {
		user := u.User.Username()
		pass, _ := u.User.Password()
		return &url.URL{
			Scheme: u.Scheme,
			Host:   u.Host,
			User:   url.UserPassword(user+"-session-"+s, pass),
		}, nil
	}
	return u, nil
}

// secondsUntilUtcMidnight mirrors the TS Retry-After fallback.
func SecondsUntilUtcMidnight() int64 {
	now := time.Now().UTC()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 24, 0, 0, 0, time.UTC)
	return int64(midnight.Sub(now).Seconds() + 0.999)
}
