package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	bot "github.com/MixinNetwork/bot-api-go-client/v4"
	"github.com/MixinNetwork/mixin/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v2"
)

func TestClaimMintDistribution(t *testing.T) {
	account := common.NewAddressFromSeed(bytes.Repeat([]byte{1}, 64))
	other := common.NewAddressFromSeed(bytes.Repeat([]byte{2}, 64))
	keyFile := filepath.Join(t.TempDir(), "keys.json")
	data, err := json.Marshal(bot.SafeUser{SpendPrivateKey: account.PrivateSpendKey.String()})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(keyFile, data, 0600))
	mint := common.NewTransactionV5(common.XINAssetId)
	mint.AddUniversalMintInput(1707, common.NewInteger(3))
	mint.AddScriptOutput([]*common.Address{&other}, common.NewThresholdScript(1), common.NewInteger(2), bytes.Repeat([]byte{3}, 64))
	mint.AddScriptOutput([]*common.Address{&account}, common.NewThresholdScript(1), common.NewInteger(1), bytes.Repeat([]byte{4}, 64))
	parent := mint.AsVersioned()
	transfer := common.NewTransactionV5(common.XINAssetId)
	transfer.AddInput(parent.PayloadHash(), 0)
	transfer.AddScriptOutput([]*common.Address{&account}, common.NewThresholdScript(1), common.NewInteger(2), bytes.Repeat([]byte{5}, 64))
	distribution := transfer.AsVersioned()
	for _, tc := range []struct {
		name          string
		outputs, want string
	}{
		{"claim", other.String() + ":10000", ""},
		{"no distribution", "", "no mint distribution"},
		{"missing lock", "", "no safe distribution"},
		{"excess shares", other.String() + ":10000," + other.String() + ":1", "exceeds"},
		{"incomplete shares", other.String() + ":5000", "undistributed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var submitted atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					Method string
					Params []json.RawMessage
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
					w.WriteHeader(400)
					return
				}
				var result any
				switch request.Method {
				case "listmintdistributions":
					result = []any{map[string]any{"transaction": parent.PayloadHash(), "batch": 1707, "amount": parent.Inputs[0].Mint.Amount.String()}}
					if tc.name == "no distribution" {
						result = []any{}
					}
				case "gettransaction":
					var hash string
					if !assert.Len(t, request.Params, 1) {
						return
					}
					assert.NoError(t, json.Unmarshal(request.Params[0], &hash))
					tx := parent
					if hash == distribution.PayloadHash().String() {
						tx = distribution
					} else {
						assert.Equal(t, parent.PayloadHash().String(), hash)
					}
					result = map[string]string{"hex": hex.EncodeToString(tx.Marshal())}
				case "getutxo":
					if !assert.Len(t, request.Params, 2) {
						return
					}
					var hash string
					var index int
					assert.NoError(t, json.Unmarshal(request.Params[0], &hash))
					assert.NoError(t, json.Unmarshal(request.Params[1], &index))
					switch {
					case hash == parent.PayloadHash().String() && index == 0:
						if tc.name != "missing lock" {
							result = map[string]any{"lock": distribution.PayloadHash()}
						}
					case hash == parent.PayloadHash().String() && index == 1:
						result = mint.Outputs[1]
					case hash == distribution.PayloadHash().String() && index == 0:
						result = transfer.Outputs[0]
					default:
						t.Errorf("unexpected input %s#%d", hash, index)
					}
				case "sendrawtransaction":
					submitted.Add(1)
					var raw string
					if !assert.Len(t, request.Params, 1) {
						return
					}
					assert.NoError(t, json.Unmarshal(request.Params[0], &raw))
					b, err := hex.DecodeString(raw)
					if !assert.NoError(t, err) {
						return
					}
					tx, err := common.UnmarshalVersionedTransaction(b)
					if !assert.NoError(t, err) || !assert.Len(t, tx.Outputs, 1) || !assert.Len(t, tx.SignaturesMap, 2) {
						return
					}
					assert.Equal(t, common.NewInteger(3), tx.Outputs[0].Amount)
					assert.Equal(t, "MINT 1707", string(tx.Extra))
					for i, prev := range []*common.Output{mint.Outputs[1], transfer.Outputs[0]} {
						if sig := tx.SignaturesMap[i][0]; assert.NotNil(t, sig) {
							assert.True(t, prev.Keys[0].Verify(tx.PayloadHash(), *sig))
						}
					}
					result = map[string]any{"hash": tx.PayloadHash()}
				default:
					t.Errorf("unexpected RPC method %s", request.Method)
				}
				assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"data": result}))
			}))
			t.Cleanup(server.Close)
			flags := flag.NewFlagSet("claim", flag.ContinueOnError)
			flags.String("outputs", tc.outputs, "")
			flags.String("keystore", keyFile, "")
			flags.String("view", account.PrivateViewKey.String(), "")
			flags.String("spend", account.PrivateSpendKey.String(), "")
			flags.Uint64("batch", 1707, "")
			c := cli.NewContext(newApp(), flags, nil)
			err := claimMintDistribution(c, server.URL)
			if tc.want != "" {
				require.ErrorContains(t, err, tc.want)
				require.Zero(t, submitted.Load())
				return
			}
			require.NoError(t, err)
			require.EqualValues(t, 1, submitted.Load())
		})
	}
}

func TestSpendKernelUTXOsRejectsInvalidParameters(t *testing.T) {
	account := common.NewAddressFromSeed(bytes.Repeat([]byte{7}, 64))
	keyFile := filepath.Join(t.TempDir(), "keys.json")
	keys, err := json.Marshal(bot.SafeUser{SpendPrivateKey: account.PrivateSpendKey.String()})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(keyFile, keys, 0600))
	hash := common.XINAssetId.String()
	for _, tc := range []struct{ name, input, output, view, want string }{
		{"negative index", hash + ":-1", account.String() + ":1", account.PrivateViewKey.String(), "invalid syntax"},
		{"large index", hash + ":1025", account.String() + ":1", account.PrivateViewKey.String(), "invalid input index"},
		{"invalid amount", hash + ":0", account.String() + ":bad", account.PrivateViewKey.String(), "invalid recipient amount"},
		{"invalid account", hash + ":0", "MIXbad:1", account.PrivateViewKey.String(), "invalid address"},
		{"invalid view scalar", hash + ":0", account.String() + ":1", strings.Repeat("ff", 32), "invalid view private key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := newApp().Run([]string{"bot", "spendkernelutxos", "-k", keyFile, "--view", tc.view, "--spend", account.PrivateSpendKey.String(), "--asset", hash, "--inputs", tc.input, "--outputs", tc.output})
			require.ErrorContains(t, err, tc.want)
		})
	}
}
