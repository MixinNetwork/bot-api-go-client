package bot

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReadCode(t *testing.T) {
	requireLiveAPI(t)
	ctx := context.Background()
	c, err := ReadCode[*MultisigRequest](ctx, "c76310d8-c563-499e-9866-c61ae2cbee11", nil)
	require.NoError(t, err)
	require.NotNil(t, c)
	require.NotEmpty(t, c.RequestId)
}
