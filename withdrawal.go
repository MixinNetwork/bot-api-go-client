package bot

import (
	"context"
	"encoding/hex"
	"fmt"
	"slices"

	"github.com/MixinNetwork/mixin/common"
	"github.com/MixinNetwork/mixin/crypto"
)

const (
	MixinFeeUserId = "674d6776-d600-4346-af46-58e77d8df185"
)

// SendWithdrawal sends a withdrawal request to the Mixin Network.
// preferAssetFeeOverChainFee is used to determine whether to use the asset fee or the chain fee.
func SendWithdrawal(ctx context.Context, assetId, destination, tag, amount, traceId string, preferAssetFeeOverChainFee bool, memo string, u *SafeUser) ([]*SequencerTransactionRequest, error) {
	asset, err := ReadAsset(ctx, assetId, u)
	if err != nil {
		return nil, err
	}
	if asset == nil {
		return nil, fmt.Errorf("missing withdrawal asset %s", assetId)
	}

	fees, err := ReadAssetFee(ctx, assetId, destination, u)
	if err != nil {
		return nil, err
	}
	preferred, alternate := asset.ChainID, assetId
	if preferAssetFeeOverChainFee {
		preferred, alternate = alternate, preferred
	}
	var fee *AssetFee
	for _, quote := range fees {
		if quote == nil || quote.AssetID == "" {
			continue
		}
		if quote.AssetID == preferred {
			fee = quote
			break
		}
		if fee == nil || (fee.AssetID != alternate && quote.AssetID == alternate) {
			fee = quote
		}
	}
	if fee == nil {
		return nil, fmt.Errorf("no withdrawal fee available for %s", assetId)
	}

	return withdrawalTransaction(ctx, traceId, MixinFeeUserId, fee.AssetID, fee.Amount, assetId, destination, tag, memo, amount, nil, nil, u)
}

// WithdrawalWithUtxos uses the supplied outputs to fund a withdrawal. When the
// fee and withdrawal use the same asset, both lists fund one transaction. Each
// distinct input is spent once. Two empty lists enable automatic selection.
func WithdrawalWithUtxos(ctx context.Context, traceId, feeAssetId, feeAmount, assetId, destination, tag, memo, amount string, utxos, feeUtxos []*Output, u *SafeUser) ([]*SequencerTransactionRequest, error) {
	return withdrawalTransaction(ctx, traceId, MixinFeeUserId, feeAssetId, feeAmount, assetId, destination, tag, memo, amount, utxos, feeUtxos, u)
}

func withdrawalTransaction(ctx context.Context, traceId, feeReceiverId string, feeAssetId string, feeAmount, assetId, destination, tag, memo, amount string, utxos, feeUtxos []*Output, u *SafeUser) ([]*SequencerTransactionRequest, error) {
	if feeAssetId == assetId {
		recipients := []*TransactionRecipient{{
			Amount:      amount,
			Destination: destination,
			Tag:         tag,
		}, {
			Amount:     feeAmount,
			MixAddress: NewUUIDMixAddress([]string{feeReceiverId}, 1),
		}}
		inputs, err := sameAssetWithdrawalInputs(utxos, feeUtxos)
		if err != nil {
			return nil, err
		}
		var tx *SequencerTransactionRequest
		if len(inputs) > 0 {
			tx, err = SendTransactionWithOutputs(ctx, assetId, recipients, inputs, traceId, []byte(memo), nil, u)
		} else {
			tx, err = SendTransaction(ctx, assetId, recipients, traceId, []byte(memo), nil, u)
		}
		if err != nil {
			return nil, err
		}
		return []*SequencerTransactionRequest{tx}, nil
	}

	asset := crypto.Sha256Hash([]byte(assetId))
	feeTraceId := UniqueObjectId(traceId, "FEE")
	feeAsset := crypto.Sha256Hash([]byte(feeAssetId))

	membersHash := HashMembers([]string{u.UserId})
	recipients := []*TransactionRecipient{{
		Amount:      amount,
		Destination: destination,
		Tag:         tag,
	}}
	totalOutput, err := recipientAmount(recipients[0])
	if err != nil {
		return nil, err
	}
	if len(utxos) < 1 {
		utxos, err = ListOutputs(ctx, membersHash, 1, assetId, OutputStateUnspent, 0, 250, u)
		if err != nil {
			return nil, err
		}
	}

	seen := make(map[withdrawalOutpoint]bool)
	unspentOutputs, totalInput, err := selectWithdrawalInputs(utxos, totalOutput, seen)
	if err != nil {
		return nil, err
	}
	change := totalInput.Sub(totalOutput)

	if change.Sign() > 0 {
		recipients = append(recipients, &TransactionRecipient{
			Amount:     change.String(),
			MixAddress: NewUUIDMixAddress([]string{u.UserId}, 1),
		})
	}

	feeRecipients := []*TransactionRecipient{{
		Amount:     feeAmount,
		MixAddress: NewUUIDMixAddress([]string{feeReceiverId}, 1),
	}}

	if len(feeUtxos) < 1 {
		feeUtxos, err = ListOutputs(ctx, membersHash, 1, feeAssetId, OutputStateUnspent, 0, 250, u)
		if err != nil {
			return nil, err
		}
	}

	totalFeeOutput, err := recipientAmount(feeRecipients[0])
	if err != nil {
		return nil, err
	}
	unspentFeeOutputs, totalFeeInput, err := selectWithdrawalInputs(feeUtxos, totalFeeOutput, seen)
	if err != nil {
		return nil, err
	}
	feeChange := totalFeeInput.Sub(totalFeeOutput)

	if feeChange.Sign() > 0 {
		feeRecipients = append(feeRecipients, &TransactionRecipient{
			Amount:     feeChange.String(),
			MixAddress: NewUUIDMixAddress([]string{u.UserId}, 1),
		})
	}

	transaction, err := BuildRawTransaction(ctx, asset, unspentOutputs, recipients, []byte(memo), nil, traceId, u)
	if err != nil {
		return nil, fmt.Errorf("BuildRawTransaction(%s): %w", asset, err)
	}
	ver := transaction.AsVersioned()
	feeTransaction, err := BuildRawTransaction(ctx, feeAsset, unspentFeeOutputs, feeRecipients, []byte(memo), []string{crypto.Blake3Hash(ver.Marshal()).String()}, feeTraceId, u)
	if err != nil {
		return nil, fmt.Errorf("buildFeeRawTransaction(%s): %w", feeAsset, err)
	}
	feeVer := feeTransaction.AsVersioned()

	requests, err := VerifyRawTransaction(ctx, []*KernelTransactionRequestCreateRequest{{
		RequestID: traceId,
		Raw:       hex.EncodeToString(ver.Marshal()),
	}, {
		RequestID: feeTraceId,
		Raw:       hex.EncodeToString(feeVer.Marshal()),
	}}, u)
	if err != nil {
		return nil, err
	} else if len(requests) != 2 {
		return nil, fmt.Errorf("invalid requests count %d", len(requests))
	}
	var str *SequencerTransactionRequest
	var feeStr *SequencerTransactionRequest
	for _, r := range requests {
		if r == nil {
			return nil, fmt.Errorf("missing verified withdrawal request")
		}
		if r.State != "unspent" {
			return nil, fmt.Errorf("invalid transaction state %s for %s", r.State, r.RequestID)
		}
		switch r.RequestID {
		case traceId:
			str = r
		case feeTraceId:
			feeStr = r
		}
	}
	if str == nil || feeStr == nil {
		return nil, fmt.Errorf("invalid sequencer transaction requests")
	}
	if len(str.Views) != len(ver.Inputs) {
		return nil, fmt.Errorf("invalid inputs count %d/%d", len(str.Views), len(ver.Inputs))
	}
	if len(feeStr.Views) != len(feeVer.Inputs) {
		return nil, fmt.Errorf("invalid fee inputs count %d/%d", len(feeStr.Views), len(feeVer.Inputs))
	}

	ver, err = signRawTransaction(ver, str.Views, u.SpendPrivateKey, u.IsSpendPrivateSum)
	if err != nil {
		return nil, fmt.Errorf("signRawTransaction(%s): %w", asset, err)
	}
	feeVer, err = signRawTransaction(feeVer, feeStr.Views, u.SpendPrivateKey, u.IsSpendPrivateSum)
	if err != nil {
		return nil, fmt.Errorf("signFeeRawTransaction(%s): %w", feeAsset, err)
	}
	results, err := submitSignedTransactions(ctx, []*KernelTransactionRequestCreateRequest{{
		RequestID: traceId,
		Raw:       hex.EncodeToString(ver.Marshal()),
	}, {
		RequestID: feeTraceId,
		Raw:       hex.EncodeToString(feeVer.Marshal()),
	}}, u)
	if err != nil {
		return nil, fmt.Errorf("SendRawTransaction(%s): %w", traceId, err)
	}
	return results, nil
}

type withdrawalOutpoint struct {
	hash  crypto.Hash
	index uint
}

func withdrawalInputID(out *Output) (withdrawalOutpoint, error) {
	if out == nil {
		return withdrawalOutpoint{}, fmt.Errorf("nil withdrawal input")
	}
	hash, err := crypto.HashFromString(out.TransactionHash)
	if err != nil {
		return withdrawalOutpoint{}, fmt.Errorf("invalid withdrawal input transaction hash: %w", err)
	}
	return withdrawalOutpoint{hash, out.OutputIndex}, nil
}

func selectWithdrawalInputs(outputs []*Output, required common.Integer, seen map[withdrawalOutpoint]bool) ([]*Output, common.Integer, error) {
	var selected []*Output
	var total common.Integer
	for _, out := range outputs {
		key, err := withdrawalInputID(out)
		if err != nil {
			return nil, total, err
		}
		if seen[key] {
			continue
		}
		amount, err := inputAmount(out)
		if err != nil {
			return nil, total, err
		}
		seen[key] = true
		selected = append(selected, out)
		total = total.Add(amount)
		if total.Cmp(required) >= 0 {
			return selected, total, nil
		}
	}
	return nil, total, &UtxoInsufficientError{TotalInput: total, TotalOutput: required, OutputSize: len(outputs)}
}

func sameAssetWithdrawalInputs(utxos, feeUtxos []*Output) ([]*Output, error) {
	seen := make(map[withdrawalOutpoint]bool)
	var inputs []*Output
	for _, out := range slices.Concat(utxos, feeUtxos) {
		key, err := withdrawalInputID(out)
		if err != nil {
			return nil, err
		}
		if !seen[key] {
			seen[key] = true
			inputs = append(inputs, out)
		}
	}
	return inputs, nil
}
