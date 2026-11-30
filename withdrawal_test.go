package bot

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/MixinNetwork/mixin/common"
	"github.com/MixinNetwork/mixin/crypto"
	"github.com/stretchr/testify/require"
)

func mockTransactionAPI(t *testing.T, available []*Output) {
	t.Helper()
	view := (crypto.Key{}).String()
	old := httpClient
	t.Cleanup(func() { httpClient = old })
	httpClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var data any
		switch r.URL.Path {
		case "/safe/outputs":
			require.NotNil(t, available, "unexpected wallet input lookup")
			data = available
		case "/safe/keys":
			var requests []GhostKeyRequest
			require.NoError(t, json.NewDecoder(r.Body).Decode(&requests))
			keys := make([]GhostKeys, len(requests))
			for i := range keys {
				key := crypto.NewKeyFromSeed(bytes.Repeat([]byte{byte(i + 1)}, 64)).Public().String()
				keys[i] = GhostKeys{Mask: key, Keys: []string{key}}
			}
			data = keys
		case "/safe/transaction/requests", "/safe/transactions":
			var batch []KernelTransactionRequestCreateRequest
			require.NoError(t, json.NewDecoder(r.Body).Decode(&batch))
			var results []SequencerTransactionRequest
			for _, req := range batch {
				tx := decodeTestTransaction(t, req.Raw)
				views := make([]string, len(tx.Inputs))
				for i := range views {
					views[i] = view
				}
				results = append(results, SequencerTransactionRequest{
					RequestID: req.RequestID, State: "unspent", Views: views, RawTransaction: req.Raw,
				})
			}
			data = results
		default:
			t.Fatalf("unexpected withdrawal request %s", r.URL.Path)
		}
		w := httptest.NewRecorder()
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{"data": data}))
		return w.Result(), nil
	})}
}

func decodeTestTransaction(t *testing.T, raw string) *common.VersionedTransaction {
	t.Helper()
	b, err := hex.DecodeString(raw)
	require.NoError(t, err)
	tx, err := common.UnmarshalVersionedTransaction(b)
	require.NoError(t, err)
	return tx
}

func TestWithdrawalFeeInputSelection(t *testing.T) {
	user, _ := newTestSafeUser(t.Name())
	user.SpendPrivateKey = user.SessionPrivateKey
	const trace = "00000000-0000-4000-a000-000000000001"
	mockTransactionAPI(t, nil)
	feeHash := crypto.Sha256Hash([]byte("fee inputs")).String()
	feeInputs := []*Output{
		{OutputID: "fee-0", TransactionHash: feeHash, OutputIndex: 0, Amount: "1"},
		{OutputID: "fee-1", TransactionHash: feeHash, OutputIndex: 1, Amount: "1.25"},
		{OutputID: "fee-2", TransactionHash: feeHash, OutputIndex: 2, Amount: "3"},
	}
	for _, amount := range []string{"0.1", "10"} {
		t.Run("withdraw_"+amount, func(t *testing.T) {
			inputs := []*Output{{OutputID: "principal", TransactionHash: crypto.Sha256Hash([]byte("principal")).String(), Amount: amount}}
			result, err := WithdrawalWithUtxos(t.Context(), trace, ETH, "2", BTC, "destination", "", "", amount, inputs, feeInputs, user)
			require.NoError(t, err)
			require.Len(t, result, 2)
			require.Equal(t, UniqueObjectId(trace, "FEE"), result[1].RequestID)
			fee := decodeTestTransaction(t, result[1].RawTransaction)
			require.Len(t, fee.Inputs, 2)
			require.EqualValues(t, 0, fee.Inputs[0].Index)
			require.EqualValues(t, 1, fee.Inputs[1].Index)
			require.Len(t, fee.Outputs, 2)
			require.Equal(t, common.NewIntegerFromString("2"), fee.Outputs[0].Amount)
			require.Equal(t, common.NewIntegerFromString("0.25"), fee.Outputs[1].Amount)
		})
	}
}

func TestSameAssetWithdrawalInputs(t *testing.T) {
	user, _ := newTestSafeUser(t.Name())
	user.SpendPrivateKey = user.SessionPrivateKey
	hash := crypto.Sha256Hash([]byte("funding transaction")).String()
	principal := &Output{TransactionHash: hash, OutputIndex: 0, Amount: "4"}
	fee := &Output{TransactionHash: hash, OutputIndex: 1, Amount: "1.5"}
	combined := &Output{TransactionHash: hash, OutputIndex: 2, Amount: "5.5"}
	overlap := *principal
	for _, tc := range []struct {
		name           string
		principal, fee []*Output
		available      []*Output
		want           []*Output
	}{
		{"principal only", []*Output{combined}, nil, nil, []*Output{combined}},
		{"fee only", nil, []*Output{combined}, nil, []*Output{combined}},
		{"overlapping lists", []*Output{principal}, []*Output{&overlap, fee}, nil, []*Output{principal, fee}},
		{"automatic", nil, nil, []*Output{combined}, []*Output{combined}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mockTransactionAPI(t, tc.available)
			result, err := WithdrawalWithUtxos(t.Context(), "trace", BTC, "1", BTC, "destination", "tag", "memo", "4", tc.principal, tc.fee, user)
			require.NoError(t, err)
			require.Len(t, result, 1)
			tx := decodeTestTransaction(t, result[0].RawTransaction)
			require.Len(t, tx.Inputs, len(tc.want))
			for i, out := range tc.want {
				require.Equal(t, out.TransactionHash, tx.Inputs[i].Hash.String())
				require.Equal(t, out.OutputIndex, tx.Inputs[i].Index)
			}
			require.Len(t, tx.Outputs, 3)
			require.Equal(t, common.NewIntegerFromString("4"), tx.Outputs[0].Amount)
			require.Equal(t, common.NewIntegerFromString("1"), tx.Outputs[1].Amount)
			require.Equal(t, common.NewIntegerFromString("0.5"), tx.Outputs[2].Amount)
		})
	}

	t.Run("insufficient explicit funds", func(t *testing.T) {
		mockTransactionAPI(t, nil)
		result, err := WithdrawalWithUtxos(t.Context(), "trace", BTC, "1", BTC, "destination", "", "", "5", []*Output{principal}, []*Output{&overlap, fee}, user)
		require.Nil(t, result)
		var insufficient *UtxoInsufficientError
		require.ErrorAs(t, err, &insufficient)
		require.Equal(t, common.NewIntegerFromString("5.5"), insufficient.TotalInput)
		require.Equal(t, common.NewIntegerFromString("6"), insufficient.TotalOutput)
		require.Equal(t, 2, insufficient.OutputSize)
	})
}

func TestSendWithdrawalFeeQuotes(t *testing.T) {
	user, _ := newTestSafeUser(t.Name())
	user.SpendPrivateKey = user.SessionPrivateKey
	const trace = "00000000-0000-4000-a000-000000000001"
	asset := &AssetFee{AssetID: BTC, Amount: "0.1"}
	chain := &AssetFee{AssetID: ETH, Amount: "0.25"}
	other := &AssetFee{AssetID: XINAssetId, Amount: "0.5"}
	for _, tc := range []struct {
		name        string
		preferAsset bool
		quotes      []*AssetFee
		want        *AssetFee
	}{
		{"prefer chain", false, []*AssetFee{chain, asset}, chain},
		{"prefer asset", true, []*AssetFee{other, chain, asset}, asset},
		{"only chain available", true, []*AssetFee{nil, other, chain}, chain},
		{"only asset available", false, []*AssetFee{asset}, asset},
		{"alternative fee asset", true, []*AssetFee{other}, other},
		{"no quotes", false, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mockTransactionAPI(t, nil)
			interceptTestRequests(t, func(r *http.Request) *http.Response {
				var data any
				switch r.URL.Path {
				case "/network/assets/" + BTC:
					data = &AssetNetwork{AssetID: BTC, ChainID: ETH}
				case "/safe/assets/" + BTC + "/fees":
					require.Equal(t, "address", r.URL.Query().Get("destination"))
					data = tc.quotes
				case "/safe/outputs":
					require.NotNil(t, tc.want)
					id := r.URL.Query().Get("asset")
					data = []*Output{{TransactionHash: crypto.Sha256Hash([]byte(id)).String(), Amount: "8"}}
				default:
					return nil
				}
				return jsonTestResponse(t, map[string]any{"data": data})
			})
			txs, err := SendWithdrawal(t.Context(), BTC, "address", "tag", "2", trace, tc.preferAsset, "memo", user)
			if tc.want == nil {
				require.ErrorContains(t, err, "no withdrawal fee")
				require.Empty(t, txs)
				return
			}
			require.NoError(t, err)
			if tc.want.AssetID == BTC {
				require.Len(t, txs, 1)
				tx := decodeTestTransaction(t, txs[0].RawTransaction)
				require.Equal(t, common.NewIntegerFromString(tc.want.Amount), tx.Outputs[1].Amount)
			} else {
				require.Len(t, txs, 2)
				principal := decodeTestTransaction(t, txs[0].RawTransaction)
				fee := decodeTestTransaction(t, txs[1].RawTransaction)
				require.Equal(t, crypto.Sha256Hash([]byte(tc.want.AssetID)), fee.Asset)
				require.Equal(t, common.NewIntegerFromString(tc.want.Amount), fee.Outputs[0].Amount)
				require.Equal(t, []crypto.Hash{principal.PayloadHash()}, fee.References)
			}
		})
	}
}

func TestWithdrawalRejectsUnverifiedFee(t *testing.T) {
	user, _ := newTestSafeUser(t.Name())
	user.SpendPrivateKey = user.SessionPrivateKey
	const trace = "trace"
	feeTrace := UniqueObjectId(trace, "FEE")
	for _, records := range [][]*SequencerTransactionRequest{
		{{RequestID: trace, State: "unspent"}, {RequestID: feeTrace, State: "spent"}},
		{{RequestID: feeTrace, State: "spent"}, {RequestID: trace, State: "unspent"}},
		{{RequestID: trace, State: "unspent"}, nil},
	} {
		t.Run("invalid verification", func(t *testing.T) {
			mockTransactionAPI(t, nil)
			interceptTestRequests(t, func(r *http.Request) *http.Response {
				switch r.URL.Path {
				case "/safe/transaction/requests":
					return jsonTestResponse(t, map[string]any{"data": records})
				case "/safe/transactions":
					t.Fatal("submitted after failed verification")
				}
				return nil
			})
			hash := crypto.Sha256Hash([]byte("inputs")).String()
			principal := &Output{TransactionHash: hash, Amount: "2"}
			fee := &Output{TransactionHash: hash, OutputIndex: 1, Amount: "1"}
			got, err := WithdrawalWithUtxos(t.Context(), trace, ETH, "1", BTC, "address", "", "", "2", []*Output{principal}, []*Output{principal, fee}, user)
			require.Error(t, err)
			require.Nil(t, got)
		})
	}
}

func TestSignedBatchResponse(t *testing.T) {
	user, _ := newTestSafeUser(t.Name())
	requests := []*KernelTransactionRequestCreateRequest{{RequestID: "principal", Raw: "aa"}, {RequestID: "fee", Raw: "bb"}}
	principal := &SequencerTransactionRequest{RequestID: "principal", RawTransaction: "aa"}
	fee := &SequencerTransactionRequest{RequestID: "fee", RawTransaction: "bb"}
	for _, tc := range []struct {
		name    string
		results []*SequencerTransactionRequest
		ok      bool
	}{
		{"reversed", []*SequencerTransactionRequest{fee, principal}, true},
		{"missing fee", []*SequencerTransactionRequest{principal}, false},
		{"repeated principal", []*SequencerTransactionRequest{principal, principal}, false},
		{"fee bytes differ", []*SequencerTransactionRequest{principal, {RequestID: "fee", RawTransaction: "cc"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			interceptTestRequests(t, func(r *http.Request) *http.Response {
				require.Equal(t, "/safe/transactions", r.URL.Path)
				return jsonTestResponse(t, map[string]any{"data": tc.results})
			})
			got, err := submitSignedTransactions(t.Context(), requests, user)
			if tc.ok {
				require.NoError(t, err)
				require.Equal(t, tc.results, got)
			} else {
				require.Error(t, err)
				require.Nil(t, got)
			}
		})
	}
}
