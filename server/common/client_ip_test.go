package common

import (
	"net"
	"testing"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/network"
	"github.com/stretchr/testify/require"
)

type fakeConn struct {
	network.Conn
	remote net.Addr
}

func (f fakeConn) RemoteAddr() net.Addr {
	return f.remote
}

func newTestClientIPContext(remoteIP string, headers map[string]string) *app.RequestContext {
	c := app.NewContext(0)
	if remoteIP != "" {
		c.SetConn(fakeConn{remote: &net.TCPAddr{IP: net.ParseIP(remoteIP), Port: 12345}})
	}
	for k, v := range headers {
		c.Request.Header.Set(k, v)
	}
	return c
}

func TestNewClientIPResolver(t *testing.T) {
	t.Run("no trusted proxies ignores all forwarding headers", func(t *testing.T) {
		resolve, err := NewClientIPResolver(nil, "")
		require.NoError(t, err)

		c := newTestClientIPContext("203.0.113.10", map[string]string{
			"X-Forwarded-For":  "198.51.100.1",
			"X-Real-IP":        "198.51.100.2",
			"CF-Connecting-IP": "198.51.100.3",
		})
		require.Equal(t, "203.0.113.10", resolve(c))
	})

	t.Run("untrusted peer ignores forwarding headers", func(t *testing.T) {
		resolve, err := NewClientIPResolver([]string{"10.0.0.0/8", "127.0.0.1"}, "CF-Connecting-IP")
		require.NoError(t, err)

		c := newTestClientIPContext("203.0.113.20", map[string]string{
			"CF-Connecting-IP": "198.51.100.99",
			"X-Forwarded-For":  "198.51.100.88",
		})
		require.Equal(t, "203.0.113.20", resolve(c))
	})

	t.Run("single reverse proxy walks X-Forwarded-For right to left", func(t *testing.T) {
		resolve, err := NewClientIPResolver([]string{"127.0.0.1/32"}, "")
		require.NoError(t, err)

		c := newTestClientIPContext("127.0.0.1", map[string]string{
			"X-Forwarded-For": "198.51.100.1, 203.0.113.55",
		})
		require.Equal(t, "203.0.113.55", resolve(c))
	})

	t.Run("multi-hop CDN and reverse proxy skips all trusted hops", func(t *testing.T) {
		resolve, err := NewClientIPResolver([]string{"10.0.0.0/8, 172.16.0.0/12"}, "")
		require.NoError(t, err)

		c := newTestClientIPContext("10.0.0.5", map[string]string{
			"X-Forwarded-For": "198.51.100.1, 203.0.113.42, 172.16.1.10",
		})
		require.Equal(t, "203.0.113.42", resolve(c))
	})

	t.Run("explicit CF-Connecting-IP header from trusted peer", func(t *testing.T) {
		resolve, err := NewClientIPResolver([]string{"10.0.0.0/8"}, "CF-Connecting-IP")
		require.NoError(t, err)

		c := newTestClientIPContext("10.0.0.2", map[string]string{
			"CF-Connecting-IP": "198.51.100.77",
			"X-Forwarded-For":  "203.0.113.99",
		})
		require.Equal(t, "198.51.100.77", resolve(c))
	})

	t.Run("explicit header ignores spoofed fallback when missing or invalid", func(t *testing.T) {
		resolve, err := NewClientIPResolver([]string{"10.0.0.0/8"}, "CF-Connecting-IP")
		require.NoError(t, err)

		c := newTestClientIPContext("10.0.0.2", map[string]string{
			"CF-Connecting-IP": "not-an-ip",
			"X-Forwarded-For":  "203.0.113.99",
		})
		require.Equal(t, "10.0.0.2", resolve(c))
	})

	t.Run("falls back to X-Real-IP when X-Forwarded-For is absent", func(t *testing.T) {
		resolve, err := NewClientIPResolver([]string{"127.0.0.1"}, "")
		require.NoError(t, err)

		c := newTestClientIPContext("127.0.0.1", map[string]string{
			"X-Real-IP": "203.0.113.7",
		})
		require.Equal(t, "203.0.113.7", resolve(c))
	})

	t.Run("does not trust CF-Connecting-IP without explicit header config", func(t *testing.T) {
		resolve, err := NewClientIPResolver([]string{"127.0.0.1"}, "")
		require.NoError(t, err)

		c := newTestClientIPContext("127.0.0.1", map[string]string{
			"CF-Connecting-IP": "198.51.100.5",
		})
		require.Equal(t, "127.0.0.1", resolve(c))
	})

	t.Run("supports IPv6 trusted proxy CIDR", func(t *testing.T) {
		resolve, err := NewClientIPResolver([]string{"2400:cb00::/32"}, "CF-Connecting-IP")
		require.NoError(t, err)

		c := newTestClientIPContext("2400:cb00:2048:1::c629:d7a2", map[string]string{
			"CF-Connecting-IP": "2001:db8::42",
		})
		require.Equal(t, "2001:db8::42", resolve(c))
	})

	t.Run("invalid trusted proxy entry returns error", func(t *testing.T) {
		_, err := NewClientIPResolver([]string{"not-a-cidr"}, "")
		require.Error(t, err)
	})
}
