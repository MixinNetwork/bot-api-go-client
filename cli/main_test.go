package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	bot "github.com/MixinNetwork/bot-api-go-client/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUserCommands(t *testing.T) {
	const id = "e95b1d4e-4d49-4ac3-9402-988804458adc"
	user := bot.SafeUser{UserId: id, SessionId: "c76310d8-c563-499e-9866-c61ae2cbee11", SessionPrivateKey: strings.Repeat("ab", 32), SpendPrivateKey: "private-test-marker"}
	keyFile := filepath.Join(t.TempDir(), "user.json")
	b, err := json.Marshal(user)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(keyFile, b, 0600))
	for _, tc := range []struct {
		name                  string
		args                  []string
		method, path, payload string
	}{
		{"me", []string{"me", "-k", keyFile}, "GET", "/safe/me", `{"full_name":"Test Reader"}`},
		{"user", []string{"user", "--keystore", keyFile, "--id", id}, "GET", "/users/" + id, `{"full_name":"Test Reader"}`},
		{"users", []string{"users", "-k", keyFile, "--users", id}, "POST", "/users/fetch", `[{"full_name":"Test Reader"}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, tc.method, r.Method)
				assert.Equal(t, tc.path, r.URL.Path)
				assert.NotEmpty(t, r.Header.Get("Authorization"))
				if tc.method == "POST" {
					var ids []string
					assert.NoError(t, json.NewDecoder(r.Body).Decode(&ids))
					assert.Equal(t, []string{id}, ids)
				}
				fmt.Fprintf(w, `{"data":%s}`, tc.payload)
			}))
			t.Cleanup(server.Close)
			bot.SetBaseUri(server.URL)
			t.Cleanup(func() { bot.SetBaseUri(bot.DefaultApiHost) })
			var output bytes.Buffer
			old := log.Writer()
			log.SetOutput(&output)
			t.Cleanup(func() { log.SetOutput(old) })
			require.NoError(t, newApp().Run(append([]string{"bot"}, tc.args...)))
			require.Contains(t, output.String(), "Test Reader")
			require.NotContains(t, output.String(), user.SessionPrivateKey)
			require.NotContains(t, output.String(), user.SpendPrivateKey)
		})
	}
}

func TestCommandHelp(t *testing.T) {
	for _, cmd := range newApp().Commands {
		t.Run(cmd.Name, func(t *testing.T) {
			app := newApp()
			var output bytes.Buffer
			app.Writer = &output
			app.ErrWriter = io.Discard
			require.NoError(t, app.Run([]string{"bot", cmd.Name, "-h"}))
			require.Contains(t, output.String(), "USAGE")
			for _, flag := range cmd.Flags {
				names := flag.Names()
				if names[0] == "keystore" {
					require.Contains(t, names, "k")
				}
			}
		})
	}
}
