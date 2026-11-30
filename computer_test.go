package bot

import (
	"context"
	"encoding/hex"
	"testing"

	"github.com/gofrs/uuid/v5"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

func TestComputerIntegration(t *testing.T) {
	requireLiveAPI(t)
	check := require.New(t)
	ctx := context.Background()

	info, err := GetComputerInfo(ctx)
	check.NoError(err)
	check.NotNil(info)
	check.Equal("c1931517-4a0e-41c2-a1eb-eaae7c6242ee", info.ObserverId)
	check.Equal("BaEPep2hKPNLyafnv51foxRbymh5BbZ2H6DKRiKww4ka", info.Payer)
	check.True(info.Height > 348843998)
	check.Equal("0acfe278-714f-4cfc-ae52-70ce34e3eb11", info.Members.AppId)
	check.Len(info.Members.Members, 7)
	check.Equal(5, info.Members.Threshold)
	check.Equal("c94ac88f-4671-3976-b60a-09064f1811e8", info.Params.Operation.Asset)
	check.Equal("0.001", info.Params.Operation.Price)

	err = ComputerDeployExternalAsset(ctx, []string{XINAssetId})
	check.NoError(err)
	as, err := GetComputerDeployedAssets(ctx)
	check.NoError(err)
	var deployed *ComputerDeployedAsset
	for _, asset := range as {
		if asset != nil && asset.AssetID == XINAssetId {
			deployed = asset
			break
		}
	}
	check.NotNil(deployed)
	check.Equal("4s4H5v4TXpmS4Ss66nxcCLgxrU5nunuwtkQceinZfGuw", deployed.Address)
	check.Equal("51590fcb-388f-32b0-bb01-bae77a52dfc0", deployed.GetSolanaAssetId())

	user, err := GetComputerUser(ctx, "MIX3QEetjLB1hKcPGEbBKF8PvMaxSuttJg")
	check.NoError(err)
	check.NotNil(user)
	check.Equal("281474976710657", user.ID)
	check.Equal("MIX3QEetjLB1hKcPGEbBKF8PvMaxSuttJg", user.MixAddress)
	check.Equal("6LeUogC869ABqSCQM9ysRjH6eWdTEJRYxYJnoNq5g2tf", user.ChainAddress)

	nonce, err := LockComputerNonceAccount(ctx, user.MixAddress)
	check.NoError(err)
	check.NotNil(nonce)
	check.Equal("MIX3QEetjLB1hKcPGEbBKF8PvMaxSuttJg", nonce.Mix)

	fee, err := GetFeeOnXINBasedOnSOL(ctx, "0.001")
	check.NoError(err)
	check.NotNil(fee)
	_, err = uuid.FromString(fee.FeeID)
	check.NoError(err)
	check.True(decimal.RequireFromString(fee.XINAmount).GreaterThan(decimal.RequireFromString("0.001")))

	call, err := GetComputerSystemCall(ctx, "c4080ecf-044a-3ef5-8da6-de3e9beb1030")
	check.NoError(err)
	check.NotNil(call)
	check.Equal("c4080ecf-044a-3ef5-8da6-de3e9beb1030", call.ID)
	check.Equal("main", call.Type)
	check.Len(call.SubCalls, 2)
	check.Equal("prepare", call.SubCalls[0].Type)
	check.Equal("3gwRRFbE4R9F1zx6EJQArht8GZW9cZ2YSHMKxDsah8H8sa5stPuYN8Q3KnX2wYhMNBc8VYBhmRGtKqDxAtXEnZpH", call.SubCalls[0].Hash)
	check.Equal("post_process", call.SubCalls[1].Type)
	check.Equal("4QNaXPsXttmD4pt9d2VydT56opyjrRGLqTu4iGc7fkZfCFJXKf1CUy8VeFTuTMEYkRv4RhXpMCni6urikXMBbr42", call.SubCalls[1].Hash)

	call, err = GetComputerSystemCall(ctx, "1477df43-7560-37e6-80a0-bee43d20c7ea")
	check.NoError(err)
	check.NotNil(call)
	check.Equal("1477df43-7560-37e6-80a0-bee43d20c7ea", call.ID)
	check.Equal("main", call.Type)
	check.Equal("failed", call.State)
	check.Len(call.RefundTraces, 1)

	extra, err := BuildSystemCallExtra("281474976710657", "ded9e592-111a-4272-a5b7-9e18e627ba3c", false, "1055985c-5759-3839-b5b5-977915ac424d")
	check.NoError(err)
	check.Equal("0001000000000001ded9e592111a4272a5b79e18e627ba3c001055985c57593839b5b5977915ac424d", hex.EncodeToString(extra))
}
