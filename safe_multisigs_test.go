package bot

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/MixinNetwork/mixin/common"
	"github.com/MixinNetwork/mixin/crypto"
	"github.com/stretchr/testify/require"
)

func TestCreateMultisigRawTx(t *testing.T) {
	user, _ := newTestSafeUser(t.Name())
	senders := []string{user.UserId, user.SessionId}
	receivers := []string{user.UserId}
	key := crypto.NewKeyFromSeed(bytes.Repeat([]byte{2}, 64)).Public()
	payment := &GhostKeys{Keys: []string{key.String()}, Mask: key.String()}
	change := &GhostKeys{Keys: []string{key.String(), crypto.NewKeyFromSeed(bytes.Repeat([]byte{3}, 64)).Public().String()}, Mask: key.String()}
	for _, tc := range []struct {
		name        string
		keys        []*GhostKeys
		inputAmount int
		extra       string
		want        string
	}{
		{"exact", []*GhostKeys{payment, change}, 2, "memo", ""},
		{"change", []*GhostKeys{payment, change}, 3, "memo", ""},
		{"insufficient", []*GhostKeys{payment, change}, 1, "", "insufficient"},
		{"extra limit", []*GhostKeys{payment, change}, 2, strings.Repeat("a", 513), "extra"},
		{"incomplete response", []*GhostKeys{payment}, 2, "", "two sets"},
		{"null keys", []*GhostKeys{nil, change}, 2, "", "ghost keys"},
		{"invalid change mask", []*GhostKeys{payment, {Keys: change.Keys, Mask: "invalid"}}, 3, "", "mask"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			interceptTestRequests(t, func(r *http.Request) *http.Response {
				require.Equal(t, "/safe/keys", r.URL.Path)
				var req []GhostKeyRequest
				require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
				require.Equal(t, []GhostKeyRequest{
					{Receivers: receivers, Index: 0, Hint: UniqueObjectId("trace", "OUTPUT", "0")},
					{Receivers: senders, Index: 1, Hint: UniqueObjectId("trace", "OUTPUT", "1")},
				}, req)
				return jsonTestResponse(t, map[string]any{"data": tc.keys})
			})
			input := &common.UTXO{}
			input.Hash = crypto.Sha256Hash([]byte("input"))
			input.Amount = common.NewInteger(uint64(tc.inputAmount))
			raw, err := CreateMultisigRawTx(t.Context(), common.XINAssetId, senders, receivers, 2, []*common.UTXO{input}, common.NewInteger(2), "trace", tc.extra, user)
			if tc.want != "" {
				require.ErrorContains(t, err, tc.want)
				require.Empty(t, raw)
				return
			}
			require.NoError(t, err)
			tx := decodeTestTransaction(t, raw)
			require.Len(t, tx.Inputs, 1)
			require.Equal(t, input.Hash, tx.Inputs[0].Hash)
			require.Equal(t, []byte(tc.extra), tx.Extra)
			require.Equal(t, common.NewInteger(2), tx.Outputs[0].Amount)
			require.Equal(t, common.NewThresholdScript(1), tx.Outputs[0].Script)
			if tc.inputAmount == 2 {
				require.Len(t, tx.Outputs, 1)
			} else {
				require.Len(t, tx.Outputs, 2)
				require.Equal(t, common.NewInteger(1), tx.Outputs[1].Amount)
				require.Equal(t, common.NewThresholdScript(2), tx.Outputs[1].Script)
				require.Len(t, tx.Outputs[1].Keys, 2)
			}
		})
	}
}
