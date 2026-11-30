package bot

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestComputerAPIEndpoints(t *testing.T) {
	oldClient := computerClient
	t.Cleanup(func() { computerClient = oldClient })
	requests := 0
	computerClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests++
		status := http.StatusOK
		var response string
		switch r.URL.Path {
		case "/":
			response = `{"observer":"observer","height":42,"members":{"app_id":"app","members":["member"],"threshold":1},"params":{"operation":{"asset":"asset","price":"1"}}}`
		case "/users/mix":
			response = `{"id":"1","mix_address":"mix","chain_address":"chain"}`
		case "/users/missing":
			status = http.StatusNotFound
			response = `{"error":"user"}`
		case "/deployed_assets":
			if r.Method == http.MethodPost {
				body, err := io.ReadAll(r.Body)
				require.NoError(t, err)
				assert.JSONEq(t, `{"assets":["asset"]}`, string(body))
				response = `{"assets":[{"asset_id":"asset"}]}`
			} else {
				response = `[{"asset_id":"asset","address":"address"}]`
			}
		case "/system_calls/call":
			response = `{"id":"call","state":"done"}`
		case "/system_calls/missing":
			status = http.StatusNotFound
			response = `{"error":"404"}`
		case "/nonce_accounts/mix":
			require.Equal(t, http.MethodGet, r.Method)
			response = `[{"address":"account","call_id":"call"}]`
		case "/nonce_accounts":
			require.Equal(t, http.MethodPost, r.Method)
			body, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			require.JSONEq(t, `{"mix":"mix"}`, string(body))
			response = `{"mix":"mix","nonce_address":"nonce"}`
		case "/fee":
			require.Equal(t, http.MethodPost, r.Method)
			body, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			require.JSONEq(t, `{"sol_amount":"1"}`, string(body))
			response = `{"fee_id":"fee","xin_amount":"2"}`
		default:
			t.Fatalf("unexpected computer request %s %s", r.Method, r.URL.Path)
		}
		return &http.Response{
			StatusCode: status,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(response)),
			Request:    r,
		}, nil
	})}
	ctx := context.Background()

	info, err := GetComputerInfo(ctx)
	require.NoError(t, err)
	assert.Equal(t, "observer", info.ObserverId)
	user, err := GetComputerUser(ctx, "mix")
	require.NoError(t, err)
	assert.Equal(t, "chain", user.ChainAddress)
	user, err = GetComputerUser(ctx, "missing")
	require.NoError(t, err)
	assert.Nil(t, user)
	assets, err := GetComputerDeployedAssets(ctx)
	require.NoError(t, err)
	require.Len(t, assets, 1)
	assert.Equal(t, "asset", assets[0].AssetID)
	call, err := GetComputerSystemCall(ctx, "call")
	require.NoError(t, err)
	assert.Equal(t, "done", call.State)
	call, err = GetComputerSystemCall(ctx, "missing")
	require.NoError(t, err)
	assert.Nil(t, call)
	require.NoError(t, ComputerDeployExternalAsset(ctx, []string{"asset"}))
	beforeRejected := requests
	err = ComputerDeployExternalAsset(ctx, []string{SolanaChainId})
	require.Error(t, err)
	assert.Equal(t, beforeRejected, requests)
	nonce, err := LockComputerNonceAccount(ctx, "mix")
	require.NoError(t, err)
	assert.Equal(t, "nonce", nonce.NonceAddress)
	accounts, err := GetComputerNonceAccounts(ctx, "mix")
	require.NoError(t, err)
	require.Equal(t, []*ComputerNonceAccount{{Address: "account", CallID: "call"}}, accounts)
	fee, err := GetFeeOnXINBasedOnSOL(ctx, "1")
	require.NoError(t, err)
	assert.Equal(t, "2", fee.XINAmount)
	assert.Equal(t, UniqueObjectId(SolanaChainId, "address"), assets[0].GetSolanaAssetId())
}

func mockComputerResponse(t *testing.T, status int, body string) {
	t.Helper()
	previous := computerClient
	t.Cleanup(func() { computerClient = previous })
	computerClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})}
}

// Failure fixtures follow solana/http.go at MixinNetwork/computer@82f5ff3
// and the RenderError implementation in MixinNetwork/safe v0.30.0.
func TestComputerHTTPErrorResponses(t *testing.T) {
	lock := func(t *testing.T) error {
		v, err := LockComputerNonceAccount(t.Context(), "mix")
		require.Nil(t, v)
		return err
	}
	fee := func(t *testing.T) error {
		v, err := GetFeeOnXINBasedOnSOL(t.Context(), "1")
		require.Nil(t, v)
		return err
	}
	deploy := func(t *testing.T) error { return ComputerDeployExternalAsset(t.Context(), []string{XINAssetId}) }
	tests := []struct {
		name              string
		call              func(*testing.T) error
		status            int
		body, description string
	}{
		{"invalid deployment ID", deploy, 400, `{"error":"invalid id"}`, "invalid id"},
		{"Solana asset deployment", deploy, 400, `{"error":"chain"}`, "chain"},
		{"empty Go error object", fee, 400, `{"error":{}}`, "Bad Request"},
		{"Go error with fields", deploy, 400, `{"error":{"Offset":11}}`, `{"Offset":11}`},
		{"deployment store error followed by another write", deploy, 400, `{"error":{}}{"assets":[]}`, "Bad Request"},
		{"unknown nonce user", lock, 404, `{"error":"user"}`, "user"},
		{"no spare nonce", lock, 404, `{"error":"nonce"}`, "nonce"},
		{"nonce limit", lock, 429, `{"error":"nonce limit"}`, "nonce limit"},
		{"missing fee", fee, 404, `{"error":"fee"}`, "fee"},
		{"empty nonce list address", func(t *testing.T) error {
			v, err := GetComputerNonceAccounts(t.Context(), "")
			require.Nil(t, v)
			return err
		}, 405, "", "Method Not Allowed"},
		{"list store failure", func(t *testing.T) error {
			v, err := GetComputerDeployedAssets(t.Context())
			require.Nil(t, v)
			return err
		}, 500, `{"error":"500"}`, "500"},
		{"deployment server failure", deploy, 500, `{"error":"500"}`, "500"},
		{"non-JSON gateway failure", deploy, 502, "bad gateway", "Bad Gateway"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mockComputerResponse(t, tc.status, tc.body)
			var e Error
			require.ErrorAs(t, tc.call(t), &e)
			require.Equal(t, tc.status, e.Status)
			require.Equal(t, tc.status, e.Code)
			require.Equal(t, tc.description, e.Description)
		})
	}
}

func TestComputerDeployExternalAssetResponses(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		body     string
		wantCode int
		wantText string
	}{
		{"error in a success response", 200, `{"error":"chain"}`, 0, "chain"},
		{"invalid JSON", 200, "{", 10002, ""},
		{"multiple success documents", 200, `{} {"error":"failed"}`, 10002, ""},
		{"empty success", 204, "", 0, ""},
		{"null success", 200, " null\n", 0, ""},
		{"array success", 200, `["asset"]`, 0, ""},
		{"scalar success", 200, `true`, 0, ""},
		{"trailing data after null", 200, `null {}`, 10002, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mockComputerResponse(t, tc.status, tc.body)
			err := ComputerDeployExternalAsset(t.Context(), []string{XINAssetId})
			switch {
			case tc.wantCode != 0:
				var e Error
				require.ErrorAs(t, err, &e)
				require.Equal(t, tc.wantCode, e.Code)
			case tc.wantText != "":
				require.ErrorContains(t, err, tc.wantText)
			default:
				require.NoError(t, err)
			}
		})
	}
}

func TestComputerRequestHonorsContext(t *testing.T) {
	oldClient := computerClient
	t.Cleanup(func() { computerClient = oldClient })
	computerClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := GetComputerInfo(ctx)
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorIs(t, ComputerDeployExternalAsset(ctx, []string{XINAssetId}), context.Canceled)
}

func TestComputerResponseErrors(t *testing.T) {
	for _, tc := range []struct {
		name, body           string
		wantCode, wantStatus int
	}{
		{"null object", "null", 10002, http.StatusAccepted},
		{"bad JSON", "{", 10002, http.StatusAccepted},
		{"legacy API error without status", `{"error":{"code":123,"description":"bad"}}`, 123, http.StatusOK},
		{"legacy API error with status", `{"error":{"status":503,"code":7000,"description":"busy"}}`, 7000, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mockComputerResponse(t, http.StatusOK, tc.body)
			info, err := GetComputerInfo(t.Context())
			var e Error
			require.ErrorAs(t, err, &e)
			require.Equal(t, tc.wantCode, e.Code)
			require.Equal(t, tc.wantStatus, e.Status)
			require.Nil(t, info)
		})
	}
}

func TestComputerLookupErrorStatus(t *testing.T) {
	const nested = `{"error":{"status":202,"code":404,"description":"unknown asset"}}`
	for _, tc := range []struct {
		name, body                   string
		status, wantStatus, wantCode int
	}{
		{"legacy missing lookup", nested, 200, 0, 0},
		{"legacy missing lookup with a 4xx status", `{"error":{"status":400,"code":404}}`, 200, 0, 0},
		{"legacy error with a 404 status", `{"error":{"status":404,"code":123,"description":"unknown asset"}}`, 200, 404, 123},
		{"upstream HTTP rejection", nested, 400, 400, 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mockComputerResponse(t, tc.status, tc.body)
			call, err := GetComputerSystemCall(t.Context(), "id")
			require.Nil(t, call)
			if tc.wantCode == 0 {
				require.NoError(t, err)
				return
			}
			var e Error
			require.ErrorAs(t, err, &e)
			require.Equal(t, tc.wantCode, e.Code)
			require.Equal(t, tc.wantStatus, e.Status)
			require.Equal(t, "unknown asset", e.Description)
		})
	}
}

func TestComputerEncodingHelpers(t *testing.T) {
	encoded, err := ComputerUserIDToBytes("281474976710657")
	require.NoError(t, err)
	assert.Equal(t, "0001000000000001", hex.EncodeToString(encoded))
	for _, invalid := range []string{"", "-1", "18446744073709551616"} {
		_, err := ComputerUserIDToBytes(invalid)
		assert.Error(t, err)
	}

	const appID = "0acfe278-714f-4cfc-ae52-70ce34e3eb11"
	const contractID = "ded9e592-111a-4272-a5b7-9e18e627ba3c"
	const functionID = "1055985c-5759-3839-b5b5-977915ac424d"
	extra, err := BuildSystemCallExtra("281474976710657", contractID, true, functionID)
	require.NoError(t, err)
	assert.Equal(t, byte(1), extra[24])
	_, err = BuildSystemCallExtra("bad", contractID, false, functionID)
	assert.Error(t, err)
	_, err = BuildSystemCallExtra("1", "bad", false, functionID)
	assert.Error(t, err)
	_, err = BuildSystemCallExtra("1", contractID, false, "bad")
	assert.Error(t, err)

	operation := EncodeOperationMemo(OperationTypeSystemCall, extra)
	assert.Equal(t, byte(OperationTypeSystemCall), operation[0])
	memo := EncodeMtgExtra(appID, operation)
	decodedAppID, decoded := DecodeComputerExtraBase64(memo)
	assert.Equal(t, appID, decodedAppID)
	assert.Equal(t, operation, decoded)
	id, rest := DecodeComputerExtraBase64("bad")
	assert.Empty(t, id)
	assert.Nil(t, rest)
	short := base64.RawURLEncoding.EncodeToString([]byte("short"))
	id, rest = DecodeComputerExtraBase64(short)
	assert.Empty(t, id)
	assert.Nil(t, rest)
}
