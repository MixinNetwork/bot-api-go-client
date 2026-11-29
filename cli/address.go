package main

import (
	"fmt"
	"strings"

	"github.com/MixinNetwork/bot-api-go-client/v4"
	"github.com/urfave/cli/v2"
)

var buildMixAddressCmdCli = &cli.Command{
	Name:    "buildmixaddress",
	Aliases: []string{"buildmixinaddress"},
	Action:  buildMixAddress,
	OnUsageError: func(_ *cli.Context, err error, _ bool) error {
		return cli.Exit(err, 2)
	},
	Flags: []cli.Flag{
		&cli.StringFlag{
			Name:  "members",
			Usage: "comma separated UUIDs",
		},
		&cli.Int64Flag{
			Name:  "threshold",
			Usage: "the members threshold",
		},
	},
}

func buildMixAddress(c *cli.Context) error {
	members := strings.Split(c.String("members"), ",")
	if len(members) > 64 {
		return cli.Exit("a MIX address supports at most 64 members", 2)
	}
	threshold := c.Int64("threshold")
	if threshold < 1 || threshold > int64(len(members)) {
		return cli.Exit(fmt.Sprintf("threshold must be between 1 and %d, got %d", len(members), threshold), 2)
	}
	for _, member := range members {
		if _, err := bot.UuidFromString(member); err != nil {
			return cli.Exit(fmt.Errorf("invalid member UUID %q: %w", member, err), 2)
		}
	}
	mix := bot.NewUUIDMixAddress(members, byte(threshold))
	_, err := fmt.Fprintln(c.App.Writer, mix.String())
	return err
}

var hashMembersCmdCli = &cli.Command{
	Name:   "hashmembers",
	Action: hashMembers,
	Flags: []cli.Flag{
		&cli.StringFlag{
			Name:  "members",
			Usage: "comma separated UUIDs",
		},
	},
}

func hashMembers(c *cli.Context) error {
	members := strings.Split(c.String("members"), ",")
	fmt.Println(bot.HashMembers(members))
	return nil
}
