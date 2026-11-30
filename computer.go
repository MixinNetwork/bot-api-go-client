package bot

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"time"

	"github.com/gofrs/uuid/v5"
)

const (
	OperationTypeAddUser     = 1
	OperationTypeSystemCall  = 2
	OperationTypeUserDeposit = 3

	computerUri = "https://computer.mixin.one"
)

var computerClient = &http.Client{Timeout: 10 * time.Second}

type ComputerInfoResponse struct {
	ObserverId string `json:"observer"`
	Payer      string `json:"payer"`
	Height     int64  `json:"height"`
	Members    struct {
		AppId     string   `json:"app_id"`
		Members   []string `json:"members"`
		Threshold int      `json:"threshold"`
	} `json:"members"`
	Params struct {
		Operation struct {
			Asset string `json:"asset"`
			Price string `json:"price"`
		} `json:"operation"`
	} `json:"params"`

	Error `json:"error"`
}

type ComputerUserResponse struct {
	ID           string `json:"id"`
	ChainAddress string `json:"chain_address"`
	MixAddress   string `json:"mix_address"`

	Error `json:"error"`
}

type ComputerDeployedAsset struct {
	AssetID  string `json:"asset_id"`
	ChainID  string `json:"chain_id"`
	Address  string `json:"address"`
	Name     string `json:"name"`
	Symbol   string `json:"symbol"`
	Decimals int64  `json:"decimals"`
	PriceUsd string `json:"price_usd"`
	IconURL  string `json:"uri"`
}

type ComputerSystemCall struct {
	ID           string `json:"id"`
	Type         string `json:"type"`
	UserID       string `json:"user_id"`
	NonceAccount string `json:"nonce_account"`
	Raw          string `json:"raw"`
	State        string `json:"state"`
	Hash         string `json:"hash"`
}

type ComputerSystemCallResponse struct {
	ComputerSystemCall
	Reason       string               `json:"reason"`
	SubCalls     []ComputerSystemCall `json:"subs"`
	RefundTraces []string             `json:"refund_traces"`

	Error `json:"error"`
}

type ComputerNonceAccountResponse struct {
	Mix          string `json:"mix"`
	NonceAddress string `json:"nonce_address"`
	NonceHash    string `json:"nonce_hash"`

	Error `json:"error"`
}

type ComputerNonceAccount struct {
	Address string `json:"address"`
	CallID  string `json:"call_id"`
}

type ComputerFeeResponse struct {
	FeeID     string `json:"fee_id"`
	XINAmount string `json:"xin_amount"`

	Error `json:"error"`
}

// Computer uses the HTTP status and an error field that can be a string
// or a JSON-encoded Go error. A Go error with no exported fields becomes {}.
func computerResponseError(status int, detail json.RawMessage) Error {
	apiErr := Error{Status: status, Code: status, Description: http.StatusText(status)}
	var message string
	if json.Unmarshal(detail, &message) == nil && message != "" {
		apiErr.Description = message
	} else if len(detail) > 0 && detail[0] == '{' {
		var nested Error
		if json.Unmarshal(detail, &nested) == nil && nested.Code != 0 {
			nested.Status = status
			return nested
		}
		if len(bytes.TrimSpace(detail[1:len(detail)-1])) > 0 {
			apiErr.Description = string(detail)
		}
	}
	return apiErr
}

func readComputerResponse(ctx context.Context, method, path string, body []byte, dst any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, method, computerUri+path, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := computerClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, ServerError(ctx, err)
	}
	defer resp.Body.Close()
	return resp.StatusCode, decodeComputerResponse(ctx, resp, dst)
}

func decodeComputerResponse(ctx context.Context, resp *http.Response, dst any) error {
	var envelope struct {
		Error *json.RawMessage `json:"error"`
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Keep the HTTP status even when a proxy sends a non-JSON error page.
		if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&envelope); err == nil && envelope.Error != nil {
			return computerResponseError(resp.StatusCode, *envelope.Error)
		}
		return computerResponseError(resp.StatusCode, nil)
	}

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ServerError(ctx, err)
	}
	data = bytes.TrimSpace(data)
	if len(data) > 0 && data[0] == '{' {
		if err := json.Unmarshal(data, &envelope); err != nil {
			return BadDataError(ctx)
		}
		// Preserve the SDK's support for structured errors in a 2xx response.
		if envelope.Error != nil {
			var legacy Error
			if err := json.Unmarshal(*envelope.Error, &legacy); err != nil || (dst == nil && legacy.Code == 0) {
				return fmt.Errorf("computer request returned an error: %s", *envelope.Error)
			}
			if legacy.Code != 0 {
				if legacy.Status == 0 {
					legacy.Status = resp.StatusCode
				}
				return legacy
			}
		}
		if dst == nil {
			return nil
		}
	}
	if dst == nil {
		if len(data) == 0 || json.Valid(data) {
			return nil
		}
		return BadDataError(ctx)
	}
	if err := json.Unmarshal(data, dst); err != nil {
		return BadDataError(ctx)
	}
	return nil
}

func computerNotFound(status int, err error) bool {
	var e Error
	return status == http.StatusNotFound ||
		(status >= 200 && status < 300 && errors.As(err, &e) && e.Code == http.StatusNotFound)
}

func getComputerObject[T any](ctx context.Context, method, path string, body []byte, allowNotFound bool) (*T, error) {
	var result *T
	status, err := readComputerResponse(ctx, method, path, body, &result)
	if err != nil {
		if allowNotFound && computerNotFound(status, err) {
			return nil, nil
		}
		return nil, err
	}
	if result == nil {
		return nil, BadDataError(ctx)
	}
	return result, nil
}

func GetComputerInfo(ctx context.Context) (*ComputerInfoResponse, error) {
	return getComputerObject[ComputerInfoResponse](ctx, "GET", "/", nil, false)
}

func GetComputerUser(ctx context.Context, addr string) (*ComputerUserResponse, error) {
	return getComputerObject[ComputerUserResponse](ctx, "GET", "/users/"+addr, nil, true)
}

func (c ComputerDeployedAsset) GetSolanaAssetId() string {
	return UniqueObjectId(SolanaChainId, c.Address)
}

func GetComputerDeployedAssets(ctx context.Context) ([]*ComputerDeployedAsset, error) {
	var assets []*ComputerDeployedAsset
	_, err := readComputerResponse(ctx, "GET", "/deployed_assets", nil, &assets)
	if err != nil {
		return nil, err
	}
	return assets, nil
}

func GetComputerSystemCall(ctx context.Context, id string) (*ComputerSystemCallResponse, error) {
	return getComputerObject[ComputerSystemCallResponse](ctx, "GET", "/system_calls/"+id, nil, true)
}

func ComputerDeployExternalAsset(ctx context.Context, assets []string) error {
	for _, asset := range assets {
		if asset != SolanaChainId {
			continue
		}
		return fmt.Errorf("cannot deploy asset from Solana: %s", asset)
	}
	data, err := json.Marshal(map[string][]string{"assets": assets})
	if err != nil {
		return err
	}
	_, err = readComputerResponse(ctx, http.MethodPost, "/deployed_assets", data, nil)
	return err
}

func LockComputerNonceAccount(ctx context.Context, mix string) (*ComputerNonceAccountResponse, error) {
	data, err := json.Marshal(map[string]string{
		"mix": mix,
	})
	if err != nil {
		return nil, err
	}
	return getComputerObject[ComputerNonceAccountResponse](ctx, "POST", "/nonce_accounts", data, false)
}

func GetComputerNonceAccounts(ctx context.Context, mixAddress string) ([]*ComputerNonceAccount, error) {
	var accounts []*ComputerNonceAccount
	_, err := readComputerResponse(ctx, "GET", "/nonce_accounts/"+mixAddress, nil, &accounts)
	if err != nil {
		return nil, err
	}
	return accounts, nil
}

func GetFeeOnXINBasedOnSOL(ctx context.Context, solAmount string) (*ComputerFeeResponse, error) {
	data, err := json.Marshal(map[string]string{
		"sol_amount": solAmount,
	})
	if err != nil {
		return nil, err
	}
	return getComputerObject[ComputerFeeResponse](ctx, "POST", "/fee", data, false)
}

func RegisterComputer(ctx context.Context, su *SafeUser) (*SequencerTransactionRequest, error) {
	info, err := GetComputerInfo(ctx)
	if err != nil {
		return nil, err
	}
	mix := NewUUIDMixAddress([]string{su.UserId}, 1).String()
	memo := EncodeMtgExtra(info.Members.AppId, EncodeOperationMemo(OperationTypeAddUser, []byte(mix)))

	trace := UniqueObjectId(mix, "computer_register")
	rs := []*TransactionRecipient{
		{
			MixAddress: NewUUIDMixAddress(info.Members.Members, byte(info.Members.Threshold)),
			Amount:     info.Params.Operation.Price,
		},
	}
	return SendTransaction(ctx, info.Params.Operation.Asset, rs, trace, []byte(memo), nil, su)
}

func ComputerUserIDToBytes(id string) ([]byte, error) {
	bid, ok := new(big.Int).SetString(id, 10)
	if !ok || bid.Sign() < 0 || bid.BitLen() > 64 {
		return nil, fmt.Errorf("invalid user id: %s", id)
	}
	data := make([]byte, 8)
	data = bid.FillBytes(data)
	return data, nil
}

func BuildSystemCallExtra(uid, cid string, skipProcess bool, fid string) ([]byte, error) {
	extra, err := ComputerUserIDToBytes(uid)
	if err != nil {
		return nil, err
	}
	contractID, err := uuid.FromString(cid)
	if err != nil {
		return nil, fmt.Errorf("invalid contract id %q: %w", cid, err)
	}
	extra = append(extra, contractID.Bytes()...)
	flag := 0
	if skipProcess {
		flag = 1
	}
	extra = append(extra, byte(flag))
	if fid != "" {
		functionID, err := uuid.FromString(fid)
		if err != nil {
			return nil, fmt.Errorf("invalid function id %q: %w", fid, err)
		}
		extra = append(extra, functionID.Bytes()...)
	}
	return extra, nil
}

func EncodeOperationMemo(operation byte, extra []byte) []byte {
	memo := []byte{operation}
	memo = append(memo, extra...)
	return memo
}

func EncodeMtgExtra(appID string, extra []byte) string {
	data := uuid.Must(uuid.FromString(appID)).Bytes()
	data = append(data, extra...)
	return base64.RawURLEncoding.EncodeToString(data)
}

func DecodeComputerExtraBase64(extra string) (string, []byte) {
	data, err := base64.RawURLEncoding.DecodeString(extra)
	if err != nil || len(data) < 16 {
		return "", nil
	}
	aid := uuid.FromBytesOrNil(data[0:16])
	return aid.String(), data[16:]
}
