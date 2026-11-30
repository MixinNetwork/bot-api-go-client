package bot

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCreateUserSimple(t *testing.T) {
	requireLiveAPI(t)
	configureLiveAPIKey(t)
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	sessionSecret := base64.RawURLEncoding.EncodeToString(pub[:])
	u, err := CreateUserSimple(context.Background(), sessionSecret, "abccc")
	require.NoError(t, err)
	require.NotNil(t, u)
	require.NotEmpty(t, u.UserId)
	require.Equal(t, "abccc", u.FullName)
}
