package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/MixinNetwork/mixin/common"
	"github.com/MixinNetwork/mixin/crypto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCallRPC(t *testing.T) {
	for _, tc := range []struct {
		name             string
		status           int
		body, want, fail string
	}{
		{"large integer", 200, `{"data":{"sequence":9007199254740993},"error":null}`, `{"sequence":9007199254740993}`, ""},
		{"null result", 200, `{"data":null}`, "null", ""},
		{"RPC error", 200, `{"error":{"code":23,"message":"bad index"}}`, "", "bad index"},
		{"HTTP error", 503, `{"data":{}}`, "", "503"},
		{"missing result", 200, `{}`, "", "no data"},
		{"bad JSON", 200, `{`, "", "EOF"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "POST", r.Method)
				assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
				var request struct {
					Method string
					Params []string
				}
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&request))
				assert.Equal(t, "method", request.Method)
				assert.Equal(t, []string{"id"}, request.Params)
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			t.Cleanup(server.Close)
			data, err := CallRPC(server.URL, "method", []any{"id"})
			if tc.fail != "" {
				require.ErrorContains(t, err, tc.fail)
				require.Nil(t, data)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, string(data))
		})
	}
	_, err := CallRPC("", "method", []any{make(chan int)})
	require.Error(t, err)
}

func TestSignTransactionRaw(t *testing.T) {
	account := common.NewAddressFromSeed(bytes.Repeat([]byte{1}, 64))
	prev := common.NewTransactionV5(common.XINAssetId)
	prev.AddScriptOutput([]*common.Address{&account}, common.NewThresholdScript(1), common.NewInteger(2), bytes.Repeat([]byte{2}, 64))
	hash := prev.AsVersioned().PayloadHash()
	out := prev.Outputs[0]
	for _, local := range []bool{true, false} {
		t.Run(fmt.Sprintf("cached=%t", local), func(t *testing.T) {
			var lookups atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					Method string
					Params json.RawMessage
				}
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&request))
				assert.Equal(t, "getutxo", request.Method)
				assert.JSONEq(t, fmt.Sprintf(`["%s",0]`, hash), string(request.Params))
				lookups.Add(1)
				assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"data": out}))
			}))
			t.Cleanup(server.Close)
			input := map[string]any{"hash": hash, "index": 0}
			if local {
				input["keys"] = out.Keys
				input["mask"] = out.Mask
			}
			other := common.NewAddressFromSeed(bytes.Repeat([]byte{3}, 64))
			raw, err := json.Marshal(map[string]any{
				"asset": prev.Asset, "inputs": []any{input}, "extra": "6869",
				"outputs": []any{
					map[string]any{"keys": []*crypto.Key{&account.PublicSpendKey, &other.PublicSpendKey}, "mask": out.Mask, "script": "fffe02", "amount": "1"},
					map[string]any{"accounts": []string{account.String()}, "script": "fffe01", "amount": "1"},
				},
			})
			require.NoError(t, err)
			encoded, err := SignTransactionRaw(server.URL, account, string(raw))
			require.NoError(t, err)
			b, err := hex.DecodeString(encoded)
			require.NoError(t, err)
			tx, err := common.UnmarshalVersionedTransaction(b)
			require.NoError(t, err)
			require.Len(t, tx.Outputs, 2)
			require.Equal(t, common.NewThresholdScript(2), tx.Outputs[0].Script)
			require.Equal(t, out.Mask, tx.Outputs[0].Mask)
			require.Equal(t, []byte("hi"), tx.Extra)
			require.Len(t, tx.SignaturesMap, 1)
			require.NotNil(t, tx.SignaturesMap[0][0])
			require.True(t, out.Keys[0].Verify(tx.PayloadHash(), *tx.SignaturesMap[0][0]))
			if local {
				require.Zero(t, lookups.Load())
			} else {
				require.EqualValues(t, 1, lookups.Load())
			}
		})
	}
}

func TestSignTransactionRawRejectsInvalidRecipients(t *testing.T) {
	account := common.NewAddressFromSeed(bytes.Repeat([]byte{1}, 64))
	for _, tc := range []struct{ name, output, want string }{
		{"neither", `{"amount":"1"}`, "output needs accounts or keys"},
		{"both", fmt.Sprintf(`{"amount":"1","accounts":[%q],"keys":[%q]}`, account.String(), account.PublicSpendKey.String()), "output specifies both accounts and keys"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := SignTransactionRaw("", account, fmt.Sprintf(`{"outputs":[%s]}`, tc.output))
			require.EqualError(t, err, tc.want)
			require.Empty(t, raw)
		})
	}
}

func TestSendRawTransaction(t *testing.T) {
	hash := crypto.Blake3Hash([]byte("transaction")).String()
	for _, tc := range []struct {
		body string
		ok   bool
	}{
		{fmt.Sprintf(`{"data":{"hash":%q}}`, hash), true},
		{`{"data":{"hash":"wrong"}}`, false},
		{`{"error":"transaction rejected"}`, false},
		{`{"data":null}`, false},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var request struct {
				Method string
				Params []string
			}
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&request))
			assert.Equal(t, "sendrawtransaction", request.Method)
			assert.Equal(t, []string{"raw"}, request.Params)
			fmt.Fprint(w, tc.body)
		}))
		t.Cleanup(server.Close)
		got, err := SendRawTransaction(server.URL, "raw")
		if tc.ok {
			require.NoError(t, err)
			require.Equal(t, hash, got)
		} else {
			require.Error(t, err)
			require.Empty(t, got)
		}
	}
}
