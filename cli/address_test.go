package main

import (
	"bytes"
	"strings"
	"testing"

	bot "github.com/MixinNetwork/bot-api-go-client/v4"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v2"
)

func TestBuildMixAddress(t *testing.T) {
	const id = "00000000-0000-4000-a000-000000000001"
	const other = "00000000-0000-4000-a000-000000000002"
	var out bytes.Buffer
	app := &cli.App{
		Commands: []*cli.Command{buildMixAddressCmdCli}, Writer: &out,
		ExitErrHandler: func(*cli.Context, error) {},
	}
	for _, name := range []string{"buildmixaddress", "buildmixinaddress"} {
		out.Reset()
		require.NoError(t, app.Run([]string{"bot", name, "--members", id + "," + other, "--threshold", "2"}))
		addr, err := bot.NewMixAddressFromString(strings.TrimSpace(out.String()))
		require.NoError(t, err)
		require.Equal(t, byte(2), addr.Threshold)
		require.Equal(t, []string{id, other}, addr.Members())
	}
	for _, tc := range []struct{ members, threshold string }{
		{id, "-255"}, {id, "0"}, {id, "2"}, {id, "257"}, {id, "9223372036854775808"},
		{"invalid", "1"}, {strings.Repeat(id+",", 64) + id, "1"},
	} {
		out.Reset()
		err := app.Run([]string{"bot", "buildmixaddress", "--members", tc.members, "--threshold", tc.threshold})
		var exit cli.ExitCoder
		require.ErrorAs(t, err, &exit)
		require.NotZero(t, exit.ExitCode())
		require.Empty(t, out.String())
	}
}
