package bot

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/MixinNetwork/mixin/common"
	"github.com/MixinNetwork/mixin/crypto"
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

func TestTIPTransaction(t *testing.T) {
	user, _ := newTestSafeUser(t.Name())
	_, server := newTestSafeUser("TIP test server")
	user.ServerPublicKey = hex.EncodeToString(server.Public().(ed25519.PublicKey))
	user.SpendPrivateKey = user.SessionPrivateKey
	hash := crypto.Sha256Hash([]byte("TIP input")).String()
	mockTransactionAPI(t, []*Output{{TransactionHash: hash, Amount: "1"}})
	interceptTestRequests(t, func(r *http.Request) *http.Response {
		switch r.URL.Path {
		case "/safe/me":
			require.Equal(t, "GET", r.Method)
		case "/pin/verify":
			require.Equal(t, "POST", r.Method)
			var body struct {
				PIN       string `json:"pin_base64"`
				Timestamp int64  `json:"timestamp"`
			}
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			require.NotEmpty(t, body.PIN)
			require.Positive(t, body.Timestamp)
		default:
			return nil
		}
		return jsonTestResponse(t, map[string]any{"data": map[string]string{"user_id": user.UserId}})
	})
	me, err := RequestUserMe(t.Context(), user)
	require.NoError(t, err)
	require.Equal(t, user.UserId, me.UserId)
	verified, err := VerifyPINTip(t.Context(), user)
	require.NoError(t, err)
	require.Equal(t, me.UserId, verified.UserId)
	inputs, err := ListUnspentOutputs(t.Context(), HashMembers([]string{me.UserId}), 1, BTC, user)
	require.NoError(t, err)
	require.Len(t, inputs, 1)
	result, err := SendTransferTransactionWithOutputs(t.Context(), BTC, user.UserId, "0.013", inputs, "tip-trace", []byte("test-memo"), user)
	require.NoError(t, err)
	tx := decodeTestTransaction(t, result.RawTransaction)
	require.Equal(t, []byte("test-memo"), tx.Extra)
	require.Len(t, tx.Outputs, 2)
	require.Equal(t, common.NewIntegerFromString("0.013"), tx.Outputs[0].Amount)
	require.Equal(t, common.NewIntegerFromString("0.987"), tx.Outputs[1].Amount)
}

func TestBuildRawTransactionInvalidData(t *testing.T) {
	user, _ := newTestSafeUser(t.Name())
	user.SpendPrivateKey = user.SessionPrivateKey
	recipient := &TransactionRecipient{MixAddress: NewUUIDMixAddress([]string{user.UserId}, 1), Amount: "1"}
	key := crypto.NewKeyFromSeed(bytes.Repeat([]byte{1}, 64)).Public().String()
	for _, tc := range []struct {
		name     string
		response []*GhostKeys
		want     string
	}{
		{"missing set", nil, "ghost key sets"},
		{"extra set", []*GhostKeys{{}, {}}, "ghost key sets"},
		{"null set", []*GhostKeys{nil}, "missing ghost keys"},
		{"wrong number of keys", []*GhostKeys{{Mask: key}}, "expected 1 ghost keys"},
		{"invalid mask", []*GhostKeys{{Mask: "bad", Keys: []string{key}}}, "invalid ghost mask"},
		{"invalid key", []*GhostKeys{{Mask: key, Keys: []string{"bad"}}}, "invalid ghost key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			interceptTestRequests(t, func(r *http.Request) *http.Response {
				require.Equal(t, "/safe/keys", r.URL.Path)
				return jsonTestResponse(t, map[string]any{"data": tc.response})
			})
			tx, err := BuildRawTransaction(t.Context(), common.BitcoinAssetId, nil, []*TransactionRecipient{recipient}, nil, nil, "trace", user)
			require.Nil(t, tx)
			require.ErrorContains(t, err, tc.want)
		})
	}
	for _, tc := range []struct {
		name      string
		outputs   []*Output
		refs      []string
		recipient *TransactionRecipient
	}{
		{"nil input", []*Output{nil}, nil, recipient},
		{"bad hash", []*Output{{TransactionHash: "bad"}}, nil, recipient},
		{"bad reference", nil, []string{"bad"}, recipient},
		{"nil recipient", nil, nil, nil},
		{"missing destination", nil, nil, &TransactionRecipient{Amount: "1"}},
		{"invalid amount", nil, nil, &TransactionRecipient{Destination: "destination", Amount: "wrong"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := BuildRawTransaction(t.Context(), common.BitcoinAssetId, tc.outputs, []*TransactionRecipient{tc.recipient}, nil, tc.refs, "trace", user)
			require.Error(t, err)
			require.Nil(t, tx)
		})
	}
}

func TestSendTransactionSequencerFailures(t *testing.T) {
	user, _ := newTestSafeUser(t.Name())
	user.SpendPrivateKey = user.SessionPrivateKey
	for _, tc := range []struct {
		name, path string
		reply      any
		want       string
	}{
		{"verification rejected", "/safe/transaction/requests", map[string]any{"error": Error{Code: 403}}, "403"},
		{"null verification", "/safe/transaction/requests", map[string]any{"data": []any{nil}}, "response"},
		{"spent", "/safe/transaction/requests", map[string]any{"data": []any{map[string]string{"request_id": "trace", "state": "spent"}}}, "spent"},
		{"unknown verification ID", "/safe/transaction/requests", map[string]any{"data": []any{map[string]string{"request_id": "other", "state": "unspent"}}}, "verification request ID"},
		{"unknown submission ID", "/safe/transactions", map[string]any{"data": []any{map[string]string{"request_id": "other"}}}, "submission request ID"},
		{"null submission", "/safe/transactions", map[string]any{"data": []any{nil}}, "response"},
		{"different signed bytes", "/safe/transactions", map[string]any{"data": []any{map[string]string{"request_id": "trace", "raw_transaction": "different"}}}, "different raw transaction"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mockTransactionAPI(t, nil)
			interceptTestRequests(t, func(r *http.Request) *http.Response {
				if r.URL.Path == tc.path {
					return jsonTestResponse(t, tc.reply)
				}
				if tc.path == "/safe/transaction/requests" && r.URL.Path == "/safe/transactions" {
					t.Fatal("submitted after failed verification")
				}
				return nil
			})
			input := &Output{TransactionHash: crypto.Sha256Hash([]byte("input")).String(), Amount: "1"}
			got, err := SendTransactionWithOutputs(t.Context(), BTC, []*TransactionRecipient{{Destination: "address", Amount: "1"}}, []*Output{input}, "trace", nil, nil, user)
			require.ErrorContains(t, err, tc.want)
			if tc.name == "spent" {
				require.NotNil(t, got)
				require.Equal(t, "spent", got.State)
			} else {
				require.Nil(t, got)
			}
			if tc.name == "verification rejected" {
				var rejection Error
				require.ErrorAs(t, err, &rejection)
				require.Equal(t, 403, rejection.Code)
			}
		})
	}
}

func TestSplitTransactionChange(t *testing.T) {
	user, _ := newTestSafeUser(t.Name())
	user.SpendPrivateKey = user.SessionPrivateKey
	utxo := &Output{TransactionHash: crypto.Sha256Hash([]byte("split change")).String(), Amount: "5.5"}
	for _, tc := range []struct {
		name  string
		split string
		count int
		want  []string
	}{
		{"split to limit", "1", 2, []string{"1", "3.5"}},
		{"last fractional output", "2", 4, []string{"2", "2", "0.5"}},
		{"smaller than split", "6", 2, []string{"4.5"}},
		{"bad split amount", "invalid", 2, nil},
		{"odd count", "1", 3, nil},
		{"too many outputs", "1", 256, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mockTransactionAPI(t, []*Output{utxo})
			recipient := &TransactionRecipient{Destination: "address", Amount: "1"}
			got, err := SendTransactionWithChangeOutputs(t.Context(), BTC, []*TransactionRecipient{recipient}, "trace", nil, nil, tc.split, tc.count, user)
			if tc.want == nil {
				require.Error(t, err)
				require.Nil(t, got)
				return
			}
			require.NoError(t, err)
			tx := decodeTestTransaction(t, got.RawTransaction)
			require.Len(t, tx.Outputs, len(tc.want)+1)
			require.Equal(t, "address", tx.Outputs[0].Withdrawal.Address)
			for i, amount := range tc.want {
				out := tx.Outputs[i+1]
				require.Equal(t, common.OutputTypeScript, int(out.Type))
				require.Equal(t, common.NewIntegerFromString(amount), out.Amount)
			}
		})
	}
}
