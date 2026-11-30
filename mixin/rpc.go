package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/MixinNetwork/mixin/common"
	"github.com/MixinNetwork/mixin/crypto"
)

var httpClient = &http.Client{Timeout: 30 * time.Second}

func CallRPC(node, method string, params []any) ([]byte, error) {
	body, err := json.Marshal(map[string]any{
		"method": method,
		"params": params,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest("POST", node, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}

	req.Header.Set("Content-Type", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var result struct {
		Data  json.RawMessage `json:"data"`
		Error json.RawMessage `json:"error"`
	}
	err = json.NewDecoder(resp.Body).Decode(&result)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%s returned HTTP %d: %s", method, resp.StatusCode, result.Error)
	}
	if err != nil {
		return nil, err
	}
	if result.Error != nil && string(result.Error) != "null" {
		return nil, fmt.Errorf("%s: %s", method, result.Error)
	}
	if result.Data == nil {
		return nil, fmt.Errorf("%s returned no data field", method)
	}
	return result.Data, nil
}

type signerInput struct {
	Inputs []struct {
		Hash    crypto.Hash         `json:"hash"`
		Index   uint                `json:"index"`
		Deposit *common.DepositData `json:"deposit,omitempty"`
		Keys    []*crypto.Key       `json:"keys"`
		Mask    crypto.Key          `json:"mask"`
	} `json:"inputs"`
	Outputs []struct {
		Type     uint8             `json:"type"`
		Script   common.Script     `json:"script"`
		Accounts []*common.Address `json:"accounts,omitempty"`
		Keys     []*crypto.Key     `json:"keys,omitempty"`
		Mask     crypto.Key        `json:"mask,omitempty"`
		Amount   common.Integer    `json:"amount"`
	}
	Asset crypto.Hash `json:"asset"`
	Extra string      `json:"extra"`
	Node  string      `json:"-"`
}

func (raw signerInput) ReadUTXOKeys(hash crypto.Hash, index uint) (*common.UTXOKeys, error) {
	utxo := &common.UTXOKeys{}

	for _, in := range raw.Inputs {
		if in.Hash == hash && in.Index == index && len(in.Keys) > 0 {
			utxo.Keys = in.Keys
			utxo.Mask = in.Mask
			return utxo, nil
		}
	}

	data, err := CallRPC(raw.Node, "getutxo", []any{hash.String(), index})
	if err != nil {
		return nil, err
	}
	var out common.UTXOWithLock
	err = json.Unmarshal(data, &out)
	if err != nil {
		return nil, err
	}
	if out.Amount.Sign() == 0 {
		return nil, fmt.Errorf("invalid input %s#%d", hash.String(), index)
	}
	utxo.Keys = out.Keys
	utxo.Mask = out.Mask
	return utxo, nil
}

func (raw signerInput) CheckDepositInput(deposit *common.DepositData, tx crypto.Hash) error {
	return nil
}

func (raw signerInput) ReadLastMintDistribution(group string) (*common.MintDistribution, error) {
	return nil, nil
}

func SignTransaction(account common.Address, raw signerInput) (*common.SignedTransaction, error) {
	tx := common.NewTransactionV5(raw.Asset)
	for _, in := range raw.Inputs {
		if in.Deposit != nil {
			tx.AddDepositInput(in.Deposit)
		} else {
			tx.AddInput(in.Hash, in.Index)
		}
	}

	for _, out := range raw.Outputs {
		if out.Type != common.OutputTypeScript {
			return nil, fmt.Errorf("invalid output type %d", out.Type)
		}

		hasAccounts := len(out.Accounts) > 0
		hasKeys := len(out.Keys) > 0
		switch {
		case hasAccounts && hasKeys:
			return nil, fmt.Errorf("output specifies both accounts and keys")
		case hasAccounts:
			tx.AddRandomScriptOutput(out.Accounts, out.Script, out.Amount)
		case hasKeys:
			script := out.Script
			if len(script) == 0 {
				script = common.NewThresholdScript(1)
			}
			tx.Outputs = append(tx.Outputs, &common.Output{
				Type:   common.OutputTypeScript,
				Amount: out.Amount,
				Keys:   out.Keys,
				Script: script,
				Mask:   out.Mask,
			})
		default:
			return nil, fmt.Errorf("output needs accounts or keys")
		}
	}

	extra, err := hex.DecodeString(raw.Extra)
	if err != nil {
		return nil, err
	}
	tx.Extra = extra

	signed := &common.SignedTransaction{Transaction: *tx}
	for i := range signed.Inputs {
		err := signed.SignInput(raw, i, []*common.Address{&account})
		if err != nil {
			return nil, err
		}
	}
	return signed, nil
}

func SignTransactionRaw(node string, account common.Address, rawStr string) (string, error) {
	var raw signerInput
	err := json.Unmarshal([]byte(rawStr), &raw)
	if err != nil {
		return "", err
	}
	raw.Node = node
	tx, err := SignTransaction(account, raw)
	if err != nil {
		return "", err
	}
	d := &common.VersionedTransaction{SignedTransaction: *tx}
	return hex.EncodeToString(d.Marshal()), nil
}

func SendRawTransaction(node, raw string) (string, error) {
	data, err := CallRPC(node, "sendrawtransaction", []any{raw})
	if err != nil {
		return "", err
	}
	var resp struct {
		Hash string `json:"hash"`
	}
	err = json.Unmarshal(data, &resp)
	if err != nil {
		return "", err
	}
	hash, err := crypto.HashFromString(resp.Hash)
	if err != nil || !hash.HasValue() {
		return "", fmt.Errorf("sendrawtransaction returned an invalid hash")
	}
	return resp.Hash, nil
}
