package bot

import (
	"bytes"
	"crypto/ed25519"
	"testing"

	"filippo.io/edwards25519"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/curve25519"
)

func TestHashMember(t *testing.T) {
	assert := assert.New(t)
	mems := []string{"0355e4c0-ba3a-4ba6-82c0-6311e332f57a", "506694b3-0c16-4bd2-8ea0-ba3de6840a5a", "834c17e1-1427-434a-a280-1b3cfee05111"}
	hash := HashMembers(mems)
	assert.Equal(hash, "36972be0d8ef46deb3974334aa2242bfcdab044cbb99864ecc7f6ddbb9ee8ed9")
}

func TestCurve25519Conversion(t *testing.T) {
	private := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{5}, ed25519.SeedSize))
	public := private.Public().(ed25519.PublicKey)
	var curve25519Private [32]byte
	PrivateKeyToCurve25519(&curve25519Private, private)
	want, err := curve25519.X25519(curve25519Private[:], curve25519.Basepoint)
	require.NoError(t, err)
	p, err := (&edwards25519.Point{}).SetBytes(public)
	require.NoError(t, err)
	got, err := PublicKeyToCurve25519(public)
	require.NoError(t, err)
	require.Equal(t, want, got[:])
	require.Equal(t, p.BytesMontgomery(), got[:])
}
