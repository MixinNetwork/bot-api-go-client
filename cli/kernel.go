package main

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/MixinNetwork/bot-api-go-client/v4"
	"github.com/MixinNetwork/mixin/common"
	"github.com/MixinNetwork/mixin/crypto"
	"github.com/MixinNetwork/mixin/rpc"
	"github.com/gofrs/uuid/v5"
	"github.com/urfave/cli/v2"
)

const KernelRPC = "https://kernel.mixin.dev"

var spendKernelUTXOsCmdCli = &cli.Command{
	Name:   "spendkernelutxos",
	Action: SpendKernelUTXOs,
	Flags: []cli.Flag{
		&cli.StringFlag{
			Name:  "view",
			Usage: "private view key",
		},
		&cli.StringFlag{
			Name:  "spend",
			Usage: "private spend key",
		},
		&cli.StringFlag{
			Name:  "asset",
			Usage: "the asset id",
		},
		&cli.StringFlag{
			Name:  "extra",
			Usage: "hex encoded extra data",
		},
		&cli.StringFlag{
			Name:  "inputs",
			Usage: "comma sperated inputs of hash:index",
		},
		&cli.StringFlag{
			Name:  "outputs",
			Usage: "comma separated outputs of receiver:amount",
		},
		&cli.StringFlag{
			Name:    "keystore",
			Aliases: []string{"k"},
			Usage:   "keystore download from https://developers.mixin.one/dashboard",
		},
	},
}

var claimMintDistributionCmdCli = &cli.Command{
	Name:   "claimmintdistribution",
	Action: ClaimMintDistribution,
	Flags: []cli.Flag{
		&cli.StringFlag{
			Name:  "view",
			Usage: "private view key",
		},
		&cli.StringFlag{
			Name:  "spend",
			Usage: "private spend key",
		},
		&cli.StringFlag{
			Name:  "outputs",
			Usage: "comma separated outputs of receiver:amount",
		},
		&cli.StringFlag{
			Name:    "keystore",
			Aliases: []string{"k"},
			Usage:   "keystore download from https://developers.mixin.one/dashboard",
		},
		&cli.Uint64Flag{
			Name:  "batch",
			Value: 1707,
			Usage: "the mint batch since 1707",
		},
	},
}

func kernelAccount(view, spend string) (*common.Address, error) {
	viewKey, err := crypto.KeyFromString(view)
	if err != nil || !viewKey.CheckPrivateKey() {
		return nil, fmt.Errorf("invalid view private key")
	}
	spendKey, err := crypto.KeyFromString(spend)
	if err != nil || !spendKey.CheckPrivateKey() {
		return nil, fmt.Errorf("invalid spend private key")
	}
	return &common.Address{
		PrivateViewKey: viewKey, PrivateSpendKey: spendKey,
		PublicViewKey: viewKey.Public(), PublicSpendKey: spendKey.Public(),
	}, nil
}

func SpendKernelUTXOs(c *cli.Context) error {
	ctx := c.Context

	traceId := uuid.Must(uuid.NewV4()).String()

	dat, err := os.ReadFile(c.String("keystore"))
	if err != nil {
		return err
	}
	var su bot.SafeUser
	err = json.Unmarshal(dat, &su)
	if err != nil {
		return err
	}

	account, err := kernelAccount(c.String("view"), c.String("spend"))
	if err != nil {
		return err
	}

	asset, err := crypto.HashFromString(c.String("asset"))
	if err != nil {
		return err
	}

	extra, err := hex.DecodeString(c.String("extra"))
	if err != nil {
		return err
	}

	var inputs []*bot.Output
	for in := range strings.SplitSeq(c.String("inputs"), ",") {
		parts := strings.Split(in, ":")
		if len(parts) != 2 {
			return fmt.Errorf("invalid input %s", in)
		}
		_, err := crypto.HashFromString(parts[0])
		if err != nil {
			return err
		}
		index, err := strconv.ParseUint(parts[1], 10, strconv.IntSize)
		if err != nil {
			return err
		}
		inputs = append(inputs, &bot.Output{TransactionHash: parts[0], OutputIndex: uint(index)})
	}

	var recipients []*bot.TransactionRecipient
	for out := range strings.SplitSeq(c.String("outputs"), ",") {
		parts := strings.Split(out, ":")
		if len(parts) != 2 {
			return fmt.Errorf("invalid output %s", out)
		}
		mix, err := parseMixinAddress(parts[0])
		if err != nil {
			return err
		}
		recipients = append(recipients, &bot.TransactionRecipient{MixAddress: mix, Amount: parts[1]})
	}
	tx, err := bot.BuildRawTransaction(ctx, asset, inputs, recipients, extra, nil, traceId, &su)
	if err != nil {
		return err
	}
	return signAndSendRawTransaction(KernelRPC, tx, account)
}

func ClaimMintDistribution(c *cli.Context) error {
	return claimMintDistribution(c, KernelRPC)
}

func claimMintDistribution(c *cli.Context, endpoint string) error {
	ctx := c.Context

	dat, err := os.ReadFile(c.String("keystore"))
	if err != nil {
		return err
	}
	var su bot.SafeUser
	err = json.Unmarshal(dat, &su)
	if err != nil {
		return err
	}

	account, err := kernelAccount(c.String("view"), c.String("spend"))
	if err != nil {
		return err
	}

	traceId := bot.UniqueObjectId(account.PrivateViewKey.String(), account.PrivateSpendKey.String())
	traceId = bot.UniqueObjectId(traceId, "MINTDIST", fmt.Sprint(c.Uint64("batch")))

	mints, err := rpc.ListMintDistributions(endpoint, c.Uint64("batch"), 1)
	if err != nil {
		return err
	}
	if len(mints) == 0 {
		return fmt.Errorf("no mint distribution for batch %d", c.Uint64("batch"))
	}
	mint := mints[0]
	if batch := mint.Inputs[0].Mint.Batch; batch != c.Uint64("batch") {
		return fmt.Errorf("expected mint batch %d, got %d", c.Uint64("batch"), batch)
	}
	if len(mint.Outputs) < 2 {
		return fmt.Errorf("mint batch %d has no distribution output", c.Uint64("batch"))
	}

	safe, err := rpc.GetUTXO(endpoint, mint.PayloadHash().String(), uint64(len(mint.Outputs)-2))
	if err != nil {
		return err
	}
	if safe == nil || !safe.LockHash.HasValue() {
		return fmt.Errorf("no safe distribution yet %s", mint.PayloadHash())
	}
	stx, _, err := rpc.GetTransaction(endpoint, safe.LockHash.String())
	if err != nil {
		return err
	}

	if stx == nil {
		return fmt.Errorf("missing distribution transaction %s", safe.LockHash)
	}
	var total common.Integer
	var inputs []*bot.Output
	extra := fmt.Appendf(nil, "MINT %d", c.Uint64("batch"))
	for i, out := range mint.Outputs {
		if !checkMyOutput(out, uint64(i), account) {
			continue
		}
		inputs = append(inputs, &bot.Output{TransactionHash: mint.PayloadHash().String(), OutputIndex: uint(i)})
		total = total.Add(out.Amount)
	}
	for i, out := range stx.Outputs {
		if !checkMyOutput(out, uint64(i), account) {
			continue
		}
		inputs = append(inputs, &bot.Output{TransactionHash: stx.PayloadHash().String(), OutputIndex: uint(i)})
		total = total.Add(out.Amount)
	}
	if total.Sign() == 0 {
		return nil
	}

	var outputTotal common.Integer
	var recipients []*bot.TransactionRecipient
	for out := range strings.SplitSeq(c.String("outputs"), ",") {
		parts := strings.Split(out, ":")
		if len(parts) != 2 {
			return fmt.Errorf("invalid output %s", out)
		}
		share, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || share <= 0 || share > 10000 {
			return fmt.Errorf("invalid output %s", out)
		}
		amount := total.Mul(int(share)).Div(10000)
		if amount.Sign() <= 0 {
			return fmt.Errorf("share rounds to zero for %s", parts[0])
		}
		mix, err := parseMixinAddress(parts[0])
		if err != nil {
			return err
		}
		outputTotal = outputTotal.Add(amount)
		recipients = append(recipients, &bot.TransactionRecipient{
			MixAddress: mix,
			Amount:     amount.String(),
		})
	}
	if outputTotal.Cmp(total) > 0 {
		return fmt.Errorf("output total %s exceeds available amount %s", outputTotal, total)
	}
	change := total.Sub(outputTotal)
	threshold := common.NewIntegerFromString("0.00000005")
	if change.Cmp(threshold) >= 0 {
		return fmt.Errorf("undistributed mint amount %s", change)
	}
	if change.Sign() > 0 {
		r := recipients[len(recipients)-1]
		r.Amount = common.NewIntegerFromString(r.Amount).Add(change).String()
	}

	tx, err := bot.BuildRawTransaction(ctx, common.XINAssetId, inputs, recipients, extra, nil, traceId, &su)
	if err != nil {
		return err
	}
	return signAndSendRawTransaction(endpoint, tx, account)
}

func parseMixinAddress(str string) (*bot.MixAddress, error) {
	if strings.HasPrefix(str, "MIX") {
		return bot.NewMixAddressFromString(str)
	}
	if strings.HasPrefix(str, "XIN") {
		if _, err := common.NewAddressFromString(str); err != nil {
			return nil, err
		}
		return bot.NewMainnetMixAddress([]string{str}, 1), nil
	}
	id, err := uuid.FromString(str)
	if err != nil {
		return nil, err
	}
	return bot.NewUUIDMixAddress([]string{id.String()}, 1), nil
}

type utxoKeysRPCReader struct {
	endpoint string
}

func (r utxoKeysRPCReader) ReadUTXOKeys(hash crypto.Hash, index uint) (*common.UTXOKeys, error) {
	utxo, err := rpc.GetUTXO(r.endpoint, hash.String(), uint64(index))
	if err != nil || utxo == nil {
		return nil, err
	}
	return &common.UTXOKeys{Mask: utxo.Mask, Keys: utxo.Keys}, nil
}

func signAndSendRawTransaction(endpoint string, tx *common.Transaction, account *common.Address) error {
	signed := tx.AsVersioned()
	ur := utxoKeysRPCReader{endpoint: endpoint}
	for i := range tx.Inputs {
		err := signed.SignInput(ur, i, []*common.Address{account})
		if err != nil {
			return err
		}
	}
	raw := hex.EncodeToString(signed.Marshal())
	fmt.Println(raw)
	hash, err := rpc.SendRawTransaction(endpoint, raw)
	if err != nil {
		return err
	}
	fmt.Println(hash.String())
	if hash != signed.PayloadHash() {
		return fmt.Errorf("submitted hash %s differs from local hash %s", hash, signed.PayloadHash())
	}
	return nil
}

func checkMyOutput(out *common.Output, index uint64, a *common.Address) bool {
	if out == nil || len(out.Keys) == 0 || out.Keys[0] == nil {
		return false
	}
	p := crypto.DeriveGhostPrivateKey(&out.Mask, &a.PrivateViewKey, &a.PrivateSpendKey, index)
	return p.Public() == *out.Keys[0]
}
