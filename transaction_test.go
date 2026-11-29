package bot

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/MixinNetwork/mixin/common"
	"github.com/MixinNetwork/mixin/crypto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildRawTransactionExtraLimit(t *testing.T) {
	user, _ := newTestSafeUser(t.Name())
	user.SpendPrivateKey = user.SessionPrivateKey
	for _, tc := range []struct {
		name      string
		asset     crypto.Hash
		recipient *TransactionRecipient
		limit     int
	}{
		{"ordinary", common.BitcoinAssetId, &TransactionRecipient{Destination: "destination", Amount: "1"}, common.ExtraSizeGeneralLimit},
		{"storage", common.XINAssetId, &TransactionRecipient{MixAddress: StorageRecipient(), Amount: common.ExtraStoragePriceStep}, common.ExtraSizeStorageStep},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recipients := []*TransactionRecipient{tc.recipient}
			extra := bytes.Repeat([]byte{1}, tc.limit)
			tx, err := BuildRawTransaction(t.Context(), tc.asset, nil, recipients, extra, nil, "trace", user)
			require.NoError(t, err)
			require.Equal(t, extra, tx.Extra)
			tx, err = BuildRawTransaction(t.Context(), tc.asset, nil, recipients, append(extra, 1), nil, "trace", user)
			require.ErrorContains(t, err, "large extra")
			require.Nil(t, tx)
		})
	}
}

func TestSendTransactionUntilSufficient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		user, _ := newTestSafeUser(t.Name())
		user.SpendPrivateKey = user.SessionPrivateKey
		hash := crypto.Sha256Hash([]byte("input")).String()
		const trace = "00000000-0000-4000-a000-000000000001"
		old := httpClient
		t.Cleanup(func() { httpClient = old })
		var paths []string
		httpClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			paths = append(paths, r.URL.Path)
			var data any
			switch r.URL.Path {
			case "/safe/outputs":
				data = []*Output{}
				if len(paths) > 1 {
					data = []*Output{{TransactionHash: hash, Amount: "1"}}
				}
			case "/safe/keys":
				key := crypto.NewKeyFromSeed(bytes.Repeat([]byte{1}, 64)).Public().String()
				data = []*GhostKeys{{Mask: key, Keys: []string{key}}}
			case "/safe/transaction/requests", "/safe/transactions":
				var requests []KernelTransactionRequestCreateRequest
				require.NoError(t, json.NewDecoder(r.Body).Decode(&requests))
				require.Len(t, requests, 1)
				require.Equal(t, trace, requests[0].RequestID)
				data = []*SequencerTransactionRequest{{
					RequestID: trace, RawTransaction: requests[0].Raw, State: "unspent", Views: []string{(crypto.Key{}).String()},
				}}
			default:
				t.Fatalf("unexpected transaction request %s", r.URL.Path)
			}
			response := httptest.NewRecorder()
			require.NoError(t, json.NewEncoder(response).Encode(map[string]any{"data": data}))
			return response.Result(), nil
		})}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		start := time.Now()
		tx, err := SendTransactionUntilSufficient(ctx, BTC, user.UserId, "1", trace, nil, user)
		require.NoError(t, err)
		require.Equal(t, trace, tx.RequestID)
		require.Equal(t, 2*time.Second, time.Since(start))
		require.Equal(t, []string{"/safe/outputs", "/safe/outputs", "/safe/keys", "/safe/transaction/requests", "/safe/transactions"}, paths)
	})
}

func TestSendTransactionUntilSufficientStopsWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		user, _ := newTestSafeUser(t.Name())
		old := httpClient
		t.Cleanup(func() { httpClient = old })
		var calls int
		body := `{"data":[]}`
		httpClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			w := httptest.NewRecorder()
			w.WriteString(body)
			return w.Result(), nil
		})}
		ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer cancel()
		start := time.Now()
		_, err := SendTransactionUntilSufficient(ctx, BTC, user.UserId, "1", "trace", nil, user)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Equal(t, time.Millisecond, time.Since(start))
		require.Equal(t, 1, calls)

		body = `{"error":{"code":403}}`
		_, err = SendTransactionUntilSufficient(t.Context(), BTC, user.UserId, "1", "trace", nil, user)
		var rejection Error
		require.ErrorAs(t, err, &rejection)
		require.Equal(t, 403, rejection.Code)
		require.Equal(t, 2, calls)
	})
}

type BotTest struct {
	Pin        string `json:"pin"`
	ClientID   string `json:"client_id"`
	SessionID  string `json:"session_id"`
	PinToken   string `json:"pin_token"`
	PrivateKey string `json:"private_key"`
}

func TestTIPTransaction(t *testing.T) {
	requireLiveAPI(t)
	assert := assert.New(t)
	ctx := context.Background()

	var bot BotTest
	err := json.Unmarshal([]byte(botData), &bot)
	assert.Nil(err)
	if bot.Pin == "" || bot.SessionID == "" || bot.PrivateKey == "" {
		t.Skip("live TIP credentials are not configured")
	}
	su := &SafeUser{
		UserId:            bot.ClientID,
		SessionId:         bot.SessionID,
		SessionPrivateKey: bot.PrivateKey,
		SpendPrivateKey:   bot.Pin[:64],
	}

	me, err := RequestUserMe(ctx, su)
	assert.Nil(err)
	assert.NotNil(me)
	log.Printf("%#v", me)

	um, err := VerifyPINTip(ctx, su)
	assert.Nil(err)
	assert.NotNil(um)

	members := HashMembers([]string{bot.ClientID})
	asset := "f3bed3e0f6738938c8988eb8853c5647baa263901deb217ee53586d5de831f3b" // candy
	outputs, err := ListUnspentOutputs(ctx, members, 1, asset, su)
	assert.Nil(err)
	assert.Len(outputs, 1)

	ma := NewUUIDMixAddress([]string{"e9e5b807-fa8b-455a-8dfa-b189d28310ff"}, 1)
	tr := &TransactionRecipient{MixAddress: ma, Amount: "0.013"}
	trace := UuidNewV4().String()
	log.Println("trace:", trace)
	tx, err := SendTransaction(ctx, asset, []*TransactionRecipient{tr}, trace, []byte("test-memo"), nil, su)
	assert.Nil(err)
	assert.NotNil(tx)

	/*
	 user, err := RegisterSafe(ctx, bot.ClientID, bot.Pin[64:], bot.Pin[:64], bot.ClientID, bot.SessionID, bot.PrivateKey, bot.Pin, bot.PinToken)
	 assert.Nil(err)
	 assert.NotNil(user)

	 me, err = RequestUserMe(ctx, su)
	 assert.Nil(err)
	 assert.NotNil(me)
	 log.Printf("%#v", me)
	*/
}

const botData = `{
  "pin": "",
  "client_id": "8291d1bb-440c-4557-b69f-91dda17876d1",
  "session_id": "",
  "pin_token": "",
  "private_key": ""
}`
