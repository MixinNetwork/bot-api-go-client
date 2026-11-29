//go:build !js

package bot

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/coder/websocket"
)

func (b *BlazeClient) connectMixinBlaze(ctx context.Context) (*websocket.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "wss", Host: blazeUri, Path: "/"}
	options := b.dialOptions
	header := make(http.Header, len(options.HTTPHeader))
	for key, values := range options.HTTPHeader {
		for _, value := range values {
			header.Add(key, value)
		}
	}
	header.Del("Sec-WebSocket-Extensions") // negotiated by Coder's CompressionMode
	header.Set(requestIDHeader, UuidNewV4().String())
	header.Set("User-Agent", userAgent)
	user := NewSafeUser(b.uid, b.sid, b.key)
	if err := signRequestHeaders(header, http.MethodGet, u.RequestURI(), nil, user); err != nil {
		return nil, err
	}
	warnDefaultUserAgent(userAgent)
	options.HTTPClient = blazeHandshakeClient(options.HTTPClient)
	options.HTTPHeader = header
	options.Subprotocols = []string{blazeSubprotocol}
	conn, _, err := websocket.Dial(ctx, u.String(), &options)
	if err != nil {
		// net/http may keep a pending dial for reuse after its request ends.
		// Release it on our private transport when the upgrade fails.
		if tr, ok := options.HTTPClient.Transport.(*http.Transport); ok {
			tr.CloseIdleConnections()
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		_ = conn.CloseNow()
		return nil, err
	}
	// Blaze streams gzip envelopes, including batches larger than Coder's
	// default 32 KiB limit. The previous transport accepted these messages.
	conn.SetReadLimit(-1)
	return conn, nil
}

func blazeHandshakeClient(client *http.Client) *http.Client {
	if client == nil {
		client = &http.Client{Transport: &http.Transport{}}
	}
	c := *client
	if c.Timeout == 0 {
		c.Timeout = 5 * time.Second
	}
	if c.Transport == nil {
		c.Transport = http.DefaultTransport
	}
	if tr, ok := c.Transport.(*http.Transport); ok {
		c.Transport = tr.Clone()
	}
	// Redirects change the request URI covered by the Blaze signature.
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c
}
