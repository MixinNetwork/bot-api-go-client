package bot

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/MixinNetwork/mixin/crypto"
)

type SafeUser struct {
	// this is the app children user uuid or the app uuid of messenger api
	// user id can never change
	UserId string `json:"app_id"`

	// session id could be rotated by the app owner
	SessionId string `json:"session_id"`

	// session private key rotates with the session id
	// this key is used for all authentication of messenger api
	SessionPrivateKey string `json:"session_private_key"` // hex

	// server public key rotates with the session id
	// server public key is used to verify signature of server response
	// could also be used to do ecdh with session private key
	ServerPublicKey string `json:"server_public_key"` // hex

	// spend private key is used to query or send money
	// this is the mixin kernel spend private key
	// spend private key can never change
	SpendPrivateKey string `json:"spend_private_key"` // hex

	// for some legacy private key already hash sum
	IsSpendPrivateSum bool `json:"-"`
}

type GhostKeys struct {
	Type string   `json:"type"`
	Mask string   `json:"mask"`
	Keys []string `json:"keys"`
}

type GhostKeyRequest struct {
	Receivers []string `json:"receivers"`
	Index     uint     `json:"index"`
	Hint      string   `json:"hint"`
}

func NewSafeUser(userId, sessionId, sessionPrivateKey string) *SafeUser {
	return &SafeUser{
		UserId:            userId,
		SessionId:         sessionId,
		SessionPrivateKey: sessionPrivateKey,
	}
}

func RequestSafeGhostKeys(ctx context.Context, gkr []*GhostKeyRequest, user *SafeUser) ([]*GhostKeys, error) {
	data, err := json.Marshal(gkr)
	if err != nil {
		return nil, err
	}
	method, path := "POST", "/safe/keys"
	req, err := newSignedRequest(ctx, method, path, data, user)
	if err != nil {
		return nil, err
	}
	body, err := doRequest(req)
	if err != nil {
		return nil, ServerError(ctx, err)
	}
	var resp struct {
		Data  []*GhostKeys `json:"data"`
		Error Error        `json:"error"`
	}
	err = json.Unmarshal(body, &resp)
	if err != nil {
		return nil, BadDataError(ctx)
	}
	if resp.Error.Code > 0 {
		return nil, resp.Error
	}
	return resp.Data, nil
}

func (g GhostKeys) KeysSlice() []*crypto.Key {
	keys := make([]*crypto.Key, len(g.Keys))
	for i, k := range g.Keys {
		key, err := crypto.KeyFromString(k)
		if err != nil {
			panic(k)
		}
		keys[i] = &key
	}
	return keys
}

func (g *GhostKeys) outputKeys(count int) ([]*crypto.Key, crypto.Key, error) {
	if g == nil || count == 0 || len(g.Keys) != count {
		return nil, crypto.Key{}, fmt.Errorf("expected %d ghost keys", count)
	}
	mask, err := crypto.KeyFromString(g.Mask)
	if err != nil || !mask.CheckPublicKey() {
		return nil, crypto.Key{}, fmt.Errorf("invalid ghost mask")
	}
	keys := make([]*crypto.Key, count)
	for i, k := range g.Keys {
		key, err := crypto.KeyFromString(k)
		if err != nil || !key.CheckPublicKey() {
			return nil, crypto.Key{}, fmt.Errorf("invalid ghost key at index %d", i)
		}
		keys[i] = &key
	}
	return keys, mask, nil
}
