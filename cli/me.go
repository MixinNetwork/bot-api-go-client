package main

import (
	"context"
	"encoding/json"
	"log"
	"os"

	"github.com/MixinNetwork/bot-api-go-client/v4"
	"github.com/urfave/cli/v2"
)

var appMeCmdCli = &cli.Command{
	Name:   "me",
	Action: appMeCmd,
	Flags: []cli.Flag{
		&cli.StringFlag{
			Name:    "keystore",
			Aliases: []string{"k"},
			Usage:   "keystore download from https://developers.mixin.one/dashboard",
		},
	},
}

func appMeCmd(c *cli.Context) error {
	keystore := c.String("keystore")

	dat, err := os.ReadFile(keystore)
	if err != nil {
		return err
	}
	var su bot.SafeUser
	err = json.Unmarshal([]byte(dat), &su)
	if err != nil {
		return err
	}
	me, err := bot.RequestUserMe(context.Background(), &su)
	if err != nil {
		return err
	}
	log.Printf("%#v", me)
	return nil
}
