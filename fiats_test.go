package bot

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGetFiats(t *testing.T) {
	requireLiveAPI(t)
	configureLiveAPIKey(t)
	a, err := Fiats(context.Background(), globalUser)
	require.NoError(t, err)
	require.NotEmpty(t, a)
	for _, fiat := range a {
		require.NotNil(t, fiat)
		require.NotEmpty(t, fiat.Code)
	}
}
