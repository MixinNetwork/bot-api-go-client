//go:build !js

package bot

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBlazeLoopCancelsDial(t *testing.T) {
	oldURI := blazeUri
	t.Cleanup(func() { blazeUri = oldURI })
	synctest.Test(t, func(t *testing.T) {
		user, _ := newTestSafeUser(t.Name())
		client := NewBlazeClientWithSafeUser(user)
		started := make(chan struct{})
		dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
			close(started)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		client.SetDialOptions(&websocket.DialOptions{HTTPClient: &http.Client{Transport: &http.Transport{DialContext: dial}}})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- client.Loop(ctx, blazeTestListener(func(MessageView) error { return nil })) }()
		<-started
		cancel()
		synctest.Wait()
		select {
		case err := <-done:
			assert.ErrorIs(t, err, context.Canceled)
		default:
			t.Error("dial continued after the loop context was canceled")
			<-done
		}
	})
}

func TestBlazeLoopCancelsHandshake(t *testing.T) {
	started := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)
	client := blazeClientForTestServer(t, server)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- client.Loop(ctx, blazeTestListener(func(MessageView) error { return nil })) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("WebSocket handshake did not start")
	}
	cancel()
	select {
	case err := <-done:
		assert.ErrorIs(t, err, context.Canceled)
	case <-time.After(time.Second):
		t.Error("WebSocket handshake continued after cancellation")
		server.CloseClientConnections()
		<-done
	}
}

func TestBlazeLoopCancelsIdleConnection(t *testing.T) {
	client, closeConnections := newBlazeLoopTestClient(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- client.Loop(ctx, blazeTestListener(func(MessageView) error {
			close(ready)
			return nil
		}))
	}()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("loop ended before receiving a message: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("loop did not receive a message")
	}
	cancel()
	select {
	case err := <-done:
		assert.ErrorIs(t, err, context.Canceled)
	case <-time.After(time.Second):
		t.Error("idle loop did not stop after cancellation")
		closeConnections()
		<-done
	}
}

func TestBlazeLoopReconnectAfterListenerError(t *testing.T) {
	client, _ := newBlazeLoopTestClient(t)
	wantErr := errors.New("listener stopped")
	for range 5 {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		err := client.Loop(ctx, blazeTestListener(func(MessageView) error { return wantErr }))
		cancel()
		require.ErrorIs(t, err, wantErr, "shutdown from a previous loop must not terminate a new connection")
	}
}

func TestParseBlazeMessageCancelsBlockedDelivery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mc := testMessageContext()
		mc.readBuffer <- MessageView{MessageId: "queued"}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		message := BlazeMessage{Action: createMessageAction, Data: mustJSON(t, MessageView{MessageId: "incoming"})}
		raw := gzipBlazeMessage(t, message)
		done := make(chan error, 1)
		go func() { done <- parseMessage(ctx, mc, raw) }()
		synctest.Wait()
		cancel()
		synctest.Wait()
		select {
		case err := <-done:
			assert.ErrorIs(t, err, context.Canceled)
		default:
			t.Error("reader remained blocked on a full message buffer after cancellation")
			<-done
		}
	})
}

type blazeTestListener func(MessageView) error

func (f blazeTestListener) OnMessage(_ context.Context, message MessageView, _ string) error {
	return f(message)
}

func (f blazeTestListener) OnAckReceipt(_ context.Context, message MessageView, _ string) error {
	return f(message)
}

func (blazeTestListener) SyncAck() bool { return false }

func blazeClientForTestServer(t *testing.T, server *httptest.Server) *BlazeClient {
	t.Helper()
	oldURI := blazeUri
	blazeUri = strings.TrimPrefix(server.URL, "https://")
	t.Cleanup(func() { blazeUri = oldURI })
	user, _ := newTestSafeUser(t.Name())
	client := NewBlazeClientWithSafeUser(user)
	client.SetDialOptions(&websocket.DialOptions{HTTPClient: server.Client()})
	return client
}

func newBlazeLoopTestClient(t *testing.T) (*BlazeClient, func()) {
	t.Helper()
	var mu sync.Mutex
	var connections []*websocket.Conn
	closeConnections := func() {
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range connections {
			_ = conn.CloseNow()
		}
	}
	options := &websocket.AcceptOptions{Subprotocols: []string{blazeSubprotocol}}
	user, privateKey := newTestSafeUser(t.Name())
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertTestRequestAuthentication(t, r, nil, user, privateKey.Public().(ed25519.PublicKey))
		conn, err := websocket.Accept(w, r, options)
		if !assert.NoError(t, err) {
			return
		}
		defer conn.CloseNow()
		mu.Lock()
		connections = append(connections, conn)
		mu.Unlock()
		for {
			_, reader, err := conn.Reader(t.Context())
			if err != nil {
				return
			}
			var request BlazeMessage
			if !assert.NoError(t, decodeBlazeMessage(reader, &request)) {
				return
			}
			response := BlazeMessage{Id: request.Id, Action: request.Action}
			if writeBlazeTestMessage(t, conn, response) != nil {
				return
			}
			if request.Action == "LIST_PENDING_MESSAGES" {
				incoming := BlazeMessage{Action: createMessageAction, Data: mustJSON(t, MessageView{MessageId: UuidNewV4().String()})}
				if writeBlazeTestMessage(t, conn, incoming) != nil {
					return
				}
			}
		}
	}))
	t.Cleanup(func() {
		closeConnections()
		server.Close()
	})
	return blazeClientForTestServer(t, server), closeConnections
}

func writeBlazeTestMessage(t *testing.T, conn *websocket.Conn, m BlazeMessage) error {
	t.Helper()
	w, err := conn.Writer(t.Context(), websocket.MessageBinary)
	if err != nil {
		return err
	}
	packet := gzipBlazeMessage(t, m)
	// Split large gzip payloads into continuation frames.
	var part [1024]byte
	for packet.Len() > 0 {
		n, _ := packet.Read(part[:])
		if _, err := w.Write(part[:n]); err != nil {
			return err
		}
	}
	return w.Close()
}

func TestBlazeHandshakeDialOptions(t *testing.T) {
	oldUA := userAgent
	SetUserAgent("blaze-test/1.0")
	t.Cleanup(func() { SetUserAgent(oldUA) })

	got := make(chan http.Header, 2)
	options := &websocket.AcceptOptions{Subprotocols: []string{blazeSubprotocol}}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- r.Header.Clone()
		conn, err := websocket.Accept(w, r, options)
		if err == nil {
			_ = conn.CloseNow()
		}
	}))
	defer server.Close()

	client := blazeClientForTestServer(t, server)
	headers := http.Header{
		"user-agent": {"stale"}, "authorization": {"stale"}, "x-request-id": {"stale"},
		"X-Application": {"one", "two"},
	}
	client.SetDialOptions(&websocket.DialOptions{
		HTTPClient: server.Client(), HTTPHeader: headers,
		Subprotocols: []string{"unused"}, CompressionMode: websocket.CompressionNoContextTakeover,
	})
	var previousID string
	for range 2 {
		conn, err := client.connectMixinBlaze(t.Context())
		require.NoError(t, err)
		assert.Equal(t, blazeSubprotocol, conn.Subprotocol())
		_ = conn.CloseNow()
		h := <-got
		assert.Equal(t, []string{"one", "two"}, h.Values("X-Application"))
		assert.Equal(t, []string{"blaze-test/1.0"}, h.Values("User-Agent"))
		assert.Len(t, h.Values("Authorization"), 1)
		assert.True(t, strings.HasPrefix(h.Get("Authorization"), "Bearer "))
		assert.Len(t, h.Values(requestIDHeader), 1)
		assert.NotEqual(t, "stale", h.Get(requestIDHeader))
		assert.NotEqual(t, previousID, h.Get(requestIDHeader))
		previousID = h.Get(requestIDHeader)
		assert.Contains(t, h.Get("Sec-WebSocket-Extensions"), "permessage-deflate")
	}
	assert.Equal(t, []string{"stale"}, headers["authorization"])
	assert.Zero(t, server.Client().Timeout)
	client.SetDialOptions(nil)
	assert.Equal(t, 5*time.Second, blazeHandshakeClient(client.dialOptions.HTTPClient).Timeout)
}

func TestBlazeLoopFragmentedMessagesAndPeerClose(t *testing.T) {
	raw := make([]byte, 64<<10)
	_, err := rand.Read(raw)
	require.NoError(t, err)
	body := base64.RawURLEncoding.EncodeToString(raw)
	options := &websocket.AcceptOptions{Subprotocols: []string{blazeSubprotocol}}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, options)
		if !assert.NoError(t, err) {
			return
		}
		defer conn.CloseNow()
		for _, action := range []string{"LIST_PENDING_MESSAGES", "ACKNOWLEDGE_MESSAGE_RECEIPT", "ACKNOWLEDGE_MESSAGE_RECEIPT"} {
			typ, reader, err := conn.Reader(t.Context())
			if !assert.NoError(t, err) || !assert.Equal(t, websocket.MessageBinary, typ) {
				return
			}
			var req BlazeMessage
			if !assert.NoError(t, decodeBlazeMessage(reader, &req)) || !assert.Equal(t, action, req.Action) {
				return
			}
			if !assert.NoError(t, writeBlazeTestMessage(t, conn, BlazeMessage{Id: req.Id})) {
				return
			}
			if action == "LIST_PENDING_MESSAGES" {
				for _, m := range []MessageView{{MessageId: "large", DataBase64: body}, {MessageId: "next"}} {
					incoming := BlazeMessage{Action: createMessageAction, Data: mustJSON(t, m)}
					if !assert.NoError(t, writeBlazeTestMessage(t, conn, incoming)) {
						return
					}
				}
			}
		}
		assert.NoError(t, conn.Close(websocket.StatusGoingAway, "restart"))
	}))
	defer server.Close()
	client := blazeClientForTestServer(t, server)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var received []MessageView
	err = client.Loop(ctx, ackingBlazeListener{func(m MessageView) error {
		received = append(received, m)
		return nil
	}})
	require.Equal(t, websocket.StatusGoingAway, websocket.CloseStatus(err), "%v", err)
	require.Equal(t, []MessageView{{MessageId: "large", DataBase64: body}, {MessageId: "next"}}, received)
}

type ackingBlazeListener struct{ blazeTestListener }

func (ackingBlazeListener) SyncAck() bool { return true }

func TestBlazeHeartbeatRequiresPong(t *testing.T) {
	var pings atomic.Int32
	options := &websocket.AcceptOptions{
		Subprotocols:   []string{blazeSubprotocol},
		OnPingReceived: func(context.Context, []byte) bool { return pings.Add(1) == 1 },
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, options)
		if !assert.NoError(t, err) {
			return
		}
		defer conn.CloseNow()
		_, _, _ = conn.Reader(t.Context())
	}))
	defer server.Close()
	client := blazeClientForTestServer(t, server)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	conn, err := client.connectMixinBlaze(ctx)
	require.NoError(t, err)
	defer conn.CloseNow()
	readDone := make(chan error, 1)
	go func() { readDone <- readPump(ctx, conn, client.mc) }()
	err = blazeHeartbeat(ctx, conn, 5*time.Millisecond, 350*time.Millisecond)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.NoError(t, ctx.Err())
	assert.EqualValues(t, 2, pings.Load())
	_ = conn.CloseNow()
	<-readDone
}

func TestBlazeHandshakeRefusesRedirect(t *testing.T) {
	calls := 0
	user, _ := newTestSafeUser(t.Name())
	client := NewBlazeClientWithSafeUser(user)
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": []string{"/other"}},
			Body: http.NoBody, Request: r}, nil
	})
	client.SetDialOptions(&websocket.DialOptions{HTTPClient: &http.Client{Transport: transport}})
	_, err := client.connectMixinBlaze(context.Background())
	require.Error(t, err)
	assert.Equal(t, 1, calls)
}

func TestBlazeSubscribesBeforeWaitingApplicationSend(t *testing.T) {
	options := &websocket.AcceptOptions{Subprotocols: []string{blazeSubprotocol}}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, options)
		if !assert.NoError(t, err) {
			return
		}
		defer conn.CloseNow()
		_, reader, err := conn.Reader(t.Context())
		var request BlazeMessage
		if !assert.NoError(t, err) || !assert.NoError(t, decodeBlazeMessage(reader, &request)) {
			return
		}
		assert.Equal(t, "LIST_PENDING_MESSAGES", request.Action)
		reply := BlazeMessage{Id: request.Id, Error: &Error{Code: 403}}
		if assert.NoError(t, writeBlazeTestMessage(t, conn, reply)) {
			_, _, _ = conn.Reader(t.Context())
		}
	}))
	defer server.Close()
	client := blazeClientForTestServer(t, server)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- client.SendPlainText(ctx, MessageView{}, "queued before connect") }()
	require.Eventually(t, func() bool {
		m := client.mc.transactions
		m.mutex.Lock()
		defer m.mutex.Unlock()
		return len(m.m) == 1
	}, time.Second, time.Millisecond)
	err := client.Loop(ctx, blazeTestListener(func(MessageView) error { return nil }))
	var rejected Error
	require.ErrorAs(t, err, &rejected)
	assert.Equal(t, 403, rejected.Code)
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
}
