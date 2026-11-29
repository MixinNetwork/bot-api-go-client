package bot

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/require"
)

func TestOauthWS(t *testing.T) {
	requireLiveAPI(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	conn, _, err := websocket.Dial(ctx, "wss://blaze.mixin.one", &websocket.DialOptions{
		Subprotocols: []string{"Mixin-OAuth-1"},
	})
	require.NoError(t, err)
	defer conn.CloseNow()

	id := UuidNewV4().String()
	payload := mustJSON(t, BlazeMessage{
		Id:     id,
		Action: "REFRESH_OAUTH_CODE",
		Params: map[string]any{
			"client_id": "67a87828-18f5-46a1-b6cc-c72a97a77c43",
			"scope":     "PROFILE:READ",
		},
	})
	require.NoError(t, writeGzipToConn(ctx, conn, payload))
	for {
		typ, data, err := conn.Read(ctx)
		require.NoError(t, err)
		require.Equal(t, websocket.MessageBinary, typ)
		var reply BlazeMessage
		err = decodeBlazeMessage(bytes.NewReader(data), &reply)
		require.NoError(t, err)
		if reply.Id == id {
			require.Nil(t, reply.Error)
			return
		}
	}
}
