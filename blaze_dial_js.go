package bot

import (
	"context"
	"errors"

	"github.com/coder/websocket"
)

func (b *BlazeClient) connectMixinBlaze(ctx context.Context) (*websocket.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nil, errors.New("Blaze requires signed HTTP headers, which the browser WebSocket API cannot send")
}
