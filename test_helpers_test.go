package bot

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func newTestSafeUser(label string) (*SafeUser, ed25519.PrivateKey) {
	seed := sha256.Sum256([]byte(label))
	privateKey := ed25519.NewKeyFromSeed(seed[:])
	return &SafeUser{
		UserId:            "e95b1d4e-4d49-4ac3-9402-988804458adc",
		SessionId:         "c76310d8-c563-499e-9866-c61ae2cbee11",
		SessionPrivateKey: hex.EncodeToString(seed[:]),
	}, privateKey
}

func assertTestRequestAuthentication(t *testing.T, request *http.Request, body []byte, user *SafeUser, publicKey ed25519.PublicKey) {
	t.Helper()
	authorization := request.Header.Get("Authorization")
	if user == nil {
		assert.Empty(t, request.Header.Values("Authorization"))
		return
	}

	assert.True(t, strings.HasPrefix(authorization, "Bearer "))
	claims := parseTestJWT(t, strings.TrimPrefix(authorization, "Bearer "), publicKey)
	requestID := request.Header.Get("X-Request-Id")
	assert.NotEmpty(t, requestID)
	assert.Equal(t, requestID, claims["jti"])
	sum := sha256.Sum256([]byte(request.Method + request.URL.RequestURI() + string(body)))
	assert.Equal(t, user.UserId, claims["uid"])
	assert.Equal(t, user.SessionId, claims["sid"])
	assert.Equal(t, "FULL", claims["scp"])
	assert.Equal(t, hex.EncodeToString(sum[:]), claims["sig"])
}

func useTestServer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()

	oldClient := httpClient
	oldURI := httpUri
	oldUser := globalUser
	server := httptest.NewServer(handler)
	httpClient = server.Client()
	httpUri = server.URL
	t.Cleanup(func() {
		server.Close()
		httpClient = oldClient
		httpUri = oldURI
		globalUser = oldUser
	})
	return server
}

func requireLiveAPI(t *testing.T) {
	t.Helper()
	if os.Getenv("MIXIN_API_INTEGRATION") == "" {
		t.Skip("set MIXIN_API_INTEGRATION=1 to run live API integration tests")
	}
}

func configureLiveAPIKey(t *testing.T) {
	t.Helper()
	userID := os.Getenv("MIXIN_USER_ID")
	sessionID := os.Getenv("MIXIN_SESSION_ID")
	privateKey := os.Getenv("MIXIN_SESSION_PRIVATE_KEY")
	if userID == "" || sessionID == "" || privateKey == "" {
		t.Skip("MIXIN_USER_ID, MIXIN_SESSION_ID, and MIXIN_SESSION_PRIVATE_KEY are required")
	}
	old := globalUser
	t.Cleanup(func() { globalUser = old })
	WithAPIKey(userID, sessionID, privateKey)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

// interceptTestRequests lets a test replace selected replies from a mock API.
func interceptTestRequests(t *testing.T, reply func(*http.Request) *http.Response) {
	t.Helper()
	previous := httpClient
	t.Cleanup(func() { httpClient = previous })
	httpClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if response := reply(r); response != nil {
			return response, nil
		}
		if previous.Transport == nil {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		return previous.Transport.RoundTrip(r)
	})}
}

func jsonTestResponse(t *testing.T, body any) *http.Response {
	t.Helper()
	w := httptest.NewRecorder()
	if err := json.NewEncoder(w).Encode(body); err != nil {
		t.Fatal(err)
	}
	return w.Result()
}
