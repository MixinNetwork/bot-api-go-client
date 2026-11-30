package bot

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFetchSafeDeposit(t *testing.T) {
	requireLiveAPI(t)
	configureLiveAPIKey(t)
	pending, err := FetchPendingSafeDeposits(context.Background(), globalUser)
	require.NoError(t, err)
	for _, deposit := range pending {
		require.NotNil(t, deposit)
		require.NotEmpty(t, deposit.DepositID)
	}
}
