package bot

import (
	"context"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/big"
	"strconv"
	"time"

	"filippo.io/edwards25519"
	"github.com/MixinNetwork/mixin/common"
	"github.com/MixinNetwork/mixin/crypto"
	"github.com/gofrs/uuid/v5"
)

type TransactionRecipient struct {
	MixAddress *MixAddress
	Amount     string

	Destination string
	Tag         string
}

type TransactionReceiver struct {
	Members        []string `json:"members"`
	MembersHash    string   `json:"members_hash"`
	Threshold      uint8    `json:"threshold"`
	Destination    string   `json:"destination"`
	Tag            string   `json:"tag"`
	WithdrawalHash string   `json:"withdrawal_hash"`
}

type SequencerTransactionRequest struct {
	RequestID        string                 `json:"request_id"`
	TransactionHash  string                 `json:"transaction_hash"`
	Asset            string                 `json:"asset"`
	Amount           string                 `json:"amount"`
	Extra            string                 `json:"extra"`
	Receivers        []*TransactionReceiver `json:"receivers"`
	Senders          []string               `json:"senders"`
	SendersHash      string                 `json:"senders_hash"`
	SendersThreshold uint8                  `json:"senders_threshold"`
	Signers          []string               `json:"signers"`
	State            string                 `json:"state"`
	RawTransaction   string                 `json:"raw_transaction"`
	CreatedAt        time.Time              `json:"created_at"`
	UpdatedAt        time.Time              `json:"updated_at"`
	SnapshotID       string                 `json:"snapshot_id"`
	SnapshotHash     string                 `json:"snapshot_hash"`
	SnapshotAt       time.Time              `json:"snapshot_at"`

	Views []string `json:"views"`
}

type UtxoInsufficientError struct {
	TotalInput  common.Integer
	TotalOutput common.Integer
	OutputSize  int
}

func (ue *UtxoInsufficientError) Error() string {
	return fmt.Sprintf("insufficient outputs %s@%d %s", ue.TotalInput, ue.OutputSize, ue.TotalOutput)
}

func SendTransferTransaction(ctx context.Context, assetId, receiver, amount, traceId string, extra []byte, u *SafeUser) (*SequencerTransactionRequest, error) {
	if uuid.FromStringOrNil(receiver).String() != receiver {
		return nil, fmt.Errorf("invalid receiver %s", receiver)
	}
	ma := NewUUIDMixAddress([]string{receiver}, 1)
	tr := &TransactionRecipient{
		MixAddress: ma,
		Amount:     amount,
	}
	return SendTransaction(ctx, assetId, []*TransactionRecipient{tr}, traceId, extra, nil, u)
}

func SendTransferTransactionWithOutputs(ctx context.Context, assetId, receiver, amount string, utxos []*Output, traceId string, extra []byte, u *SafeUser) (*SequencerTransactionRequest, error) {
	if uuid.FromStringOrNil(receiver).String() != receiver {
		return nil, fmt.Errorf("invalid receiver %s", receiver)
	}
	ma := NewUUIDMixAddress([]string{receiver}, 1)
	tr := &TransactionRecipient{
		MixAddress: ma,
		Amount:     amount,
	}
	return SendTransactionWithOutputs(ctx, assetId, []*TransactionRecipient{tr}, utxos, traceId, extra, nil, u)
}

func SendTransactionUntilSufficient(ctx context.Context, assetId, receiver, amount, traceId string, extra []byte, u *SafeUser) (*SequencerTransactionRequest, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		str, err := SendTransferTransaction(ctx, assetId, receiver, amount, traceId, extra, u)
		if err == nil {
			return str, nil
		}
		var insufficient *UtxoInsufficientError
		if !errors.As(err, &insufficient) {
			return nil, err
		}
		log.Println(insufficient)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// parseKernelAmount uses the kernel's decimal precision and size limits.
func parseKernelAmount(value string) (common.Integer, error) {
	var amount common.Integer
	err := amount.UnmarshalJSON([]byte(strconv.Quote(value)))
	return amount, err
}

func recipientAmount(r *TransactionRecipient) (common.Integer, error) {
	if r == nil {
		return common.Integer{}, errors.New("nil transaction recipient")
	}
	amount, err := parseKernelAmount(r.Amount)
	if err != nil || amount.Sign() <= 0 {
		return common.Integer{}, fmt.Errorf("invalid recipient amount %q", r.Amount)
	}
	return amount, nil
}

func inputAmount(out *Output) (common.Integer, error) {
	if out == nil {
		return common.Integer{}, errors.New("nil transaction input")
	}
	amount, err := parseKernelAmount(out.Amount)
	if err != nil || amount.Sign() <= 0 {
		return common.Integer{}, fmt.Errorf("invalid input amount %q", out.Amount)
	}
	return amount, nil
}

func SendTransactionWithChangeOutputs(ctx context.Context, assetId string, recipients []*TransactionRecipient, traceId string, extra []byte, references []string, splitAmount string, splitCount int, u *SafeUser) (*SequencerTransactionRequest, error) {
	return SendTransactionWithUtxosAndChangeOutputs(ctx, assetId, recipients, traceId, extra, references, splitAmount, splitCount, nil, common.Integer{}, u)
}

func SendTransactionWithUtxosAndChangeOutputs(ctx context.Context, assetId string, recipients []*TransactionRecipient, traceId string, extra []byte, references []string, splitAmount string, splitCount int, outputs []*Output, changeAmount common.Integer, u *SafeUser) (*SequencerTransactionRequest, error) {
	splitAmt, err := parseKernelAmount(splitAmount)
	if err != nil {
		return nil, fmt.Errorf("invalid split amount: %w", err)
	}
	if uuid.FromStringOrNil(assetId).String() == assetId {
		assetId = crypto.Sha256Hash([]byte(assetId)).String()
	}
	asset, err := crypto.HashFromString(assetId)
	if err != nil {
		return nil, fmt.Errorf("invalid asset id %s", assetId)
	}
	if len(references) > 2 {
		return nil, fmt.Errorf("too many references %d", len(references))
	}

	if len(outputs) <= 0 {
		// get unspent outputs for asset and may return insufficient outputs error
		outputs, changeAmount, err = requestUnspentOutputsForRecipients(ctx, assetId, recipients, u)
		if err != nil {
			return nil, fmt.Errorf("requestUnspentOutputsForRecipients(%s) => %w", assetId, err)
		}
	}
	// change to the sender
	if changeAmount.Sign() > 0 {
		ma := NewUUIDMixAddress([]string{u.UserId}, 1)
		if splitCount > 0 && splitAmt.Sign() > 0 && changeAmount.Cmp(splitAmt) > 0 {
			if splitCount > (256 - len(recipients)) {
				return nil, fmt.Errorf("invalid split count %d", splitCount)
			}
			if splitCount%2 != 0 {
				return nil, fmt.Errorf("invalid split count %d", splitCount)
			}

			var rs []*TransactionRecipient
			var totalAmount common.Integer
			for i := range splitCount {
				var amount common.Integer
				if totalAmount.Add(splitAmt).Cmp(changeAmount) <= 0 && i < splitCount-1 {
					amount = splitAmt
				} else {
					amount = changeAmount.Sub(totalAmount)
				}
				recipient := &TransactionRecipient{
					MixAddress: ma,
					Amount:     amount.String(),
				}
				rs = append(rs, recipient)
				totalAmount = totalAmount.Add(amount)
				if totalAmount.Cmp(changeAmount) >= 0 {
					break
				}
			}
			// validate change amount
			var validateAmount common.Integer
			for _, r := range rs {
				validateAmount = validateAmount.Add(common.NewIntegerFromString(r.Amount))
			}
			if validateAmount.Cmp(changeAmount) != 0 {
				return nil, fmt.Errorf("invalid split change amount %s != %s", validateAmount, changeAmount)
			}
			recipients = append(recipients, rs...)
		} else {
			recipients = append(recipients, &TransactionRecipient{
				MixAddress: ma,
				Amount:     changeAmount.String(),
			})
		}
	}
	return sendTransaction(ctx, asset, outputs, recipients, traceId, extra, references, u)
}

func SendTransaction(ctx context.Context, assetId string, recipients []*TransactionRecipient, traceId string, extra []byte, references []string, u *SafeUser) (*SequencerTransactionRequest, error) {
	return SendTransactionWithChangeOutputs(ctx, assetId, recipients, traceId, extra, references, "0", 0, u)
}

func SendTransactionWithOutputs(ctx context.Context, assetId string, recipients []*TransactionRecipient, utxos []*Output, traceId string, extra []byte, references []string, u *SafeUser) (*SequencerTransactionRequest, error) {
	if uuid.FromStringOrNil(assetId).String() == assetId {
		assetId = crypto.Sha256Hash([]byte(assetId)).String()
	}
	asset, err := crypto.HashFromString(assetId)
	if err != nil {
		return nil, fmt.Errorf("invalid asset id %s", assetId)
	}
	if len(references) > 2 {
		return nil, fmt.Errorf("too many references %d", len(references))
	}

	var totalOutput common.Integer
	for _, r := range recipients {
		amt, err := recipientAmount(r)
		if err != nil {
			return nil, err
		}
		totalOutput = totalOutput.Add(amt)
	}
	var totalInput common.Integer
	for _, in := range utxos {
		amt, err := inputAmount(in)
		if err != nil {
			return nil, err
		}
		totalInput = totalInput.Add(amt)
	}
	if totalInput.Cmp(totalOutput) < 0 {
		return nil, &UtxoInsufficientError{
			TotalInput:  totalInput,
			TotalOutput: totalOutput,
			OutputSize:  len(utxos),
		}
	}
	changeAmount := totalInput.Sub(totalOutput)
	if changeAmount.Sign() > 0 {
		ma := NewUUIDMixAddress([]string{u.UserId}, 1)
		recipients = append(recipients, &TransactionRecipient{
			MixAddress: ma,
			Amount:     changeAmount.String(),
		})
	}
	return sendTransaction(ctx, asset, utxos, recipients, traceId, extra, references, u)
}

func GetTransactionById(ctx context.Context, requestId string, su *SafeUser) (*SequencerTransactionRequest, error) {
	method, path := "GET", fmt.Sprintf("/safe/transactions/%s", requestId)
	body, err := doSignedRequest(ctx, method, path, nil, su)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Data  *SequencerTransactionRequest `json:"data"`
		Error Error                        `json:"error"`
	}
	err = json.Unmarshal(body, &resp)
	if err != nil {
		return nil, err
	}
	if resp.Error.Code == 404 {
		return nil, nil
	} else if resp.Error.Code > 0 {
		return nil, resp.Error
	}
	return resp.Data, nil
}

func sendTransaction(ctx context.Context, asset crypto.Hash, utxos []*Output, recipients []*TransactionRecipient, traceId string, extra []byte, references []string, u *SafeUser) (*SequencerTransactionRequest, error) {
	// build the unsigned raw transaction
	tx, err := BuildRawTransaction(ctx, asset, utxos, recipients, extra, references, traceId, u)
	if err != nil {
		return nil, fmt.Errorf("BuildRawTransaction(%s) => %w", asset, err)
	}
	ver := tx.AsVersioned()
	// verify the raw transaction, the same trace id may have been signed already
	str, err := verifyRawTransactionBySequencer(ctx, traceId, ver, u)
	if err != nil {
		return nil, fmt.Errorf("verifyRawTransactionBySequencer(%s): %w", traceId, err)
	}
	if str.State != "unspent" {
		return str, fmt.Errorf("transaction %s has state %q", traceId, str.State)
	}

	// sign the raw transaction with user private spend key
	if len(str.Views) != len(ver.Inputs) {
		return nil, fmt.Errorf("invalid view keys count %d %d", len(str.Views), len(ver.Inputs))
	}
	ver, err = signRawTransaction(ver, str.Views, u.SpendPrivateKey, u.IsSpendPrivateSum)
	if err != nil {
		return nil, fmt.Errorf("signRawTransaction(%s): %w", traceId, err)
	}

	// send the raw transaction to the sequencer api
	results, err := submitSignedTransactions(ctx, []*KernelTransactionRequestCreateRequest{{
		RequestID: traceId, Raw: hex.EncodeToString(ver.Marshal()),
	}}, u)
	if err != nil {
		return nil, fmt.Errorf("submit transaction %s: %w", traceId, err)
	}
	return results[0], nil
}

func BuildRawTransaction(ctx context.Context, asset crypto.Hash, utxos []*Output, recipients []*TransactionRecipient, extra []byte, references []string, traceId string, u *SafeUser) (*common.Transaction, error) {
	tx := common.NewTransactionV5(asset)
	for _, in := range utxos {
		if in == nil {
			return nil, errors.New("nil transaction input")
		}
		h, err := crypto.HashFromString(in.TransactionHash)
		if err != nil {
			return nil, fmt.Errorf("invalid input transaction hash: %w", err)
		}
		if in.OutputIndex > common.InputIndexLimit {
			return nil, fmt.Errorf("invalid input index %d", in.OutputIndex)
		}
		tx.AddInput(h, in.OutputIndex)
	}
	for _, r := range references {
		rh, err := crypto.HashFromString(r)
		if err != nil {
			return nil, fmt.Errorf("invalid reference: %w", err)
		}
		tx.References = append(tx.References, rh)
	}

	gkm, err := RequestGhostRecipientsWithTraceId(ctx, recipients, traceId, u)
	if err != nil {
		return nil, err
	}
	for i, r := range recipients {
		amount, err := recipientAmount(r)
		if err != nil {
			return nil, err
		}
		if r.Destination != "" {
			tx.Outputs = append(tx.Outputs, &common.Output{
				Type:   common.OutputTypeWithdrawalSubmit,
				Amount: amount,
				Withdrawal: &common.WithdrawalData{
					Address: r.Destination,
					Tag:     r.Tag,
				},
			})
			continue
		}

		keys, mask, err := gkm[i].outputKeys(len(r.MixAddress.uuidMembers) + len(r.MixAddress.xinMembers))
		if err != nil {
			return nil, fmt.Errorf("recipient %d: %w", i, err)
		}
		tx.Outputs = append(tx.Outputs, &common.Output{
			Type:   common.OutputTypeScript,
			Amount: amount,
			Script: common.NewThresholdScript(r.MixAddress.Threshold),
			Keys:   keys,
			Mask:   mask,
		})
	}

	if limit := tx.AsVersioned().GetExtraLimit(); len(extra) > limit {
		return nil, fmt.Errorf("large extra %d > %d", len(extra), limit)
	}
	tx.Extra = extra
	return tx, nil
}

type KernelTransactionRequestCreateRequest struct {
	RequestID string `json:"request_id"`
	Raw       string `json:"raw"`
}

func VerifyRawTransaction(ctx context.Context, requests []*KernelTransactionRequestCreateRequest, u *SafeUser) ([]*SequencerTransactionRequest, error) {
	data, err := json.Marshal(requests)
	if err != nil {
		return nil, err
	}
	method, path := "POST", "/safe/transaction/requests"
	req, err := newSignedRequest(ctx, method, path, data, u)
	if err != nil {
		return nil, err
	}
	body, err := doRequest(req)
	if err != nil {
		return nil, ServerError(ctx, err)
	}
	var resp struct {
		Data  []*SequencerTransactionRequest `json:"data"`
		Error Error                          `json:"error"`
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

func verifyRawTransactionBySequencer(ctx context.Context, traceId string, ver *common.VersionedTransaction, u *SafeUser) (*SequencerTransactionRequest, error) {
	requests := []*KernelTransactionRequestCreateRequest{{
		RequestID: traceId,
		Raw:       hex.EncodeToString(ver.Marshal()),
	}}
	verified, err := VerifyRawTransaction(ctx, requests, u)
	if err != nil {
		return nil, err
	}

	if len(verified) != 1 || verified[0] == nil {
		return nil, errors.New("invalid response size")
	}
	if verified[0].RequestID != traceId {
		return nil, fmt.Errorf("unexpected verification request ID %q", verified[0].RequestID)
	}
	return verified[0], nil
}

func signRawTransaction(ver *common.VersionedTransaction, views []string, spendKey string, isSumAlready bool) (*common.VersionedTransaction, error) {
	msg := ver.PayloadHash()
	spent, err := crypto.KeyFromString(spendKey)
	if err != nil {
		return nil, err
	}
	var y *edwards25519.Scalar
	if isSumAlready {
		y, err = edwards25519.NewScalar().SetCanonicalBytes(spent[:])
		if err != nil {
			return nil, err
		}
	} else {
		spenty := sha512.Sum512(spent[:])
		y, err = edwards25519.NewScalar().SetBytesWithClamping(spenty[:32])
		if err != nil {
			return nil, err
		}
	}
	signaturesMap := make([]map[uint16]*crypto.Signature, len(ver.Inputs))
	for i := range ver.Inputs {
		viewBytes, err := crypto.KeyFromString(views[i])
		if err != nil {
			return nil, err
		}
		x, err := edwards25519.NewScalar().SetCanonicalBytes(viewBytes[:])
		if err != nil {
			return nil, err
		}
		t := edwards25519.NewScalar().Add(x, y)
		var key crypto.Key
		copy(key[:], t.Bytes())
		sig := key.Sign(msg)
		sigs := make(map[uint16]*crypto.Signature)
		sigs[0] = &sig // for 1/1 bot transaction
		signaturesMap[i] = sigs
	}
	ver.SignaturesMap = signaturesMap
	return ver, nil
}

func SendRawTransaction(ctx context.Context, requests []*KernelTransactionRequestCreateRequest, u *SafeUser) ([]*SequencerTransactionRequest, error) {
	data, err := json.Marshal(requests)
	if err != nil {
		return nil, err
	}
	method, path := "POST", "/safe/transactions"
	req, err := newSignedRequest(ctx, method, path, data, u)
	if err != nil {
		return nil, err
	}
	body, err := doRequest(req)
	if err != nil {
		return nil, ServerError(ctx, err)
	}
	var resp struct {
		Data  []*SequencerTransactionRequest `json:"data"`
		Error Error                          `json:"error"`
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

func submitSignedTransactions(ctx context.Context, requests []*KernelTransactionRequestCreateRequest, u *SafeUser) ([]*SequencerTransactionRequest, error) {
	results, err := SendRawTransaction(ctx, requests, u)
	if err != nil {
		return nil, err
	}
	if len(results) != len(requests) {
		return nil, fmt.Errorf("received %d submission results for %d requests", len(results), len(requests))
	}
	pending := make(map[string]string, len(requests))
	for _, req := range requests {
		pending[req.RequestID] = req.Raw
	}
	for _, result := range results {
		if result == nil {
			return nil, errors.New("null submission response")
		}
		raw, ok := pending[result.RequestID]
		if !ok {
			return nil, fmt.Errorf("unexpected submission request ID %q", result.RequestID)
		}
		if raw != result.RawTransaction {
			return nil, fmt.Errorf("sequencer returned a different raw transaction for %s", result.RequestID)
		}
		delete(pending, result.RequestID)
	}
	return results, nil
}

func requestUnspentOutputsForRecipients(ctx context.Context, assetId string, recipients []*TransactionRecipient, u *SafeUser) ([]*Output, common.Integer, error) {
	var totalOutput common.Integer
	for _, r := range recipients {
		amt, err := recipientAmount(r)
		if err != nil {
			return nil, common.Integer{}, err
		}
		totalOutput = totalOutput.Add(amt)
	}

	membersHash := HashMembers([]string{u.UserId})
	unspentOutputs, err := ListOutputs(ctx, membersHash, 1, assetId, "unspent", 0, 250, u)
	if err != nil {
		return nil, common.Integer{}, err
	}
	if len(unspentOutputs) == 0 {
		return nil, common.Integer{}, &UtxoInsufficientError{
			TotalInput:  common.Integer{},
			TotalOutput: totalOutput,
			OutputSize:  0,
		}
	}

	var totalInput common.Integer
	for i, o := range unspentOutputs {
		amt, err := inputAmount(o)
		if err != nil {
			return nil, common.Integer{}, err
		}
		totalInput = totalInput.Add(amt)
		if totalInput.Cmp(totalOutput) < 0 {
			continue
		}
		return unspentOutputs[:i+1], totalInput.Sub(totalOutput), nil
	}
	return nil, common.Integer{}, &UtxoInsufficientError{
		TotalInput:  totalInput,
		TotalOutput: totalOutput,
		OutputSize:  len(unspentOutputs),
	}
}

func RequestGhostRecipientsWithTraceId(ctx context.Context, recipients []*TransactionRecipient, traceId string, u *SafeUser) (map[int]*GhostKeys, error) {
	traceHash := crypto.Blake3Hash([]byte(traceId))
	if u == nil {
		return nil, errors.New("missing transaction user")
	}
	privSpend, err := crypto.KeyFromString(u.SpendPrivateKey)
	if err != nil {
		return nil, errors.New("invalid spend private key")
	}
	gkm := make(map[int]*GhostKeys, len(recipients))
	var uuidGkrs []*GhostKeyRequest
	for i, r := range recipients {
		if r == nil || (r.Destination == "" && r.MixAddress == nil) {
			return nil, fmt.Errorf("missing address for recipient %d", i)
		}
		if r.Destination != "" {
			continue
		}
		ma := r.MixAddress
		seedHash := crypto.Blake3Hash(append(traceHash[:], big.NewInt(int64(i)).Bytes()...))
		if len(ma.xinMembers) > 0 {
			privHash := crypto.Blake3Hash(append(seedHash[:], privSpend[:]...))
			r := crypto.NewKeyFromSeed(append(traceHash[:], privHash[:]...))
			gk := &GhostKeys{
				Mask: r.Public().String(),
				Keys: make([]string, len(ma.xinMembers)),
			}
			for j, a := range ma.xinMembers {
				k := crypto.DeriveGhostPublicKey(&r, &a.PublicViewKey, &a.PublicSpendKey, uint64(i))
				gk.Keys[j] = k.String()
			}
			gkm[i] = gk
		} else {
			hint := UniqueObjectId(traceHash.String(), seedHash.String())
			uuidGkrs = append(uuidGkrs, &GhostKeyRequest{
				Receivers: ma.Members(),
				Index:     uint(i),
				Hint:      hint,
			})
		}
	}
	if len(uuidGkrs) > 0 {
		uuidGks, err := RequestSafeGhostKeys(ctx, uuidGkrs, u)
		if err != nil {
			return nil, err
		}
		if len(uuidGks) != len(uuidGkrs) {
			return nil, fmt.Errorf("received %d ghost key sets for %d outputs", len(uuidGks), len(uuidGkrs))
		}
		for i, g := range uuidGks {
			if g == nil {
				return nil, fmt.Errorf("missing ghost keys for output %d", uuidGkrs[i].Index)
			}
			index := uuidGkrs[i].Index
			gkm[int(index)] = g
		}
	}
	return gkm, nil
}
