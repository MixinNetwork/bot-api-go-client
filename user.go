package bot

import (
	"context"
	"crypto/ed25519"
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"
	"unicode"
)

type User struct {
	UserId          string     `json:"user_id"`
	SessionId       string     `json:"session_id"`
	PinToken        string     `json:"pin_token"`
	PINTokenBase64  string     `json:"pin_token_base64"`
	IdentityNumber  string     `json:"identity_number"`
	HasSafe         bool       `json:"has_safe"`
	TIPKeyBase64    string     `json:"tip_key_base64"`
	Phone           string     `json:"phone"`
	FullName        string     `json:"full_name"`
	AvatarURL       string     `json:"avatar_url"`
	DeviceStatus    string     `json:"device_status"`
	CreatedAt       time.Time  `json:"created_at"`
	Membership      Membership `json:"membership"`
	AppId           string     `json:"app_id"`
	ServerPublicKey string     `json:"server_public_key"`
	IsDeactivated   bool       `json:"is_deactivated"`
}

type UserMeView struct {
	User
	SessionId                     string  `json:"session_id"`
	HasPIN                        bool    `json:"has_pin"`
	ReceiveMessageSource          string  `json:"receive_message_source"`
	AcceptConversationSource      string  `json:"accept_conversation_source"`
	AcceptSearchSource            string  `json:"accept_search_source"`
	FiatCurrency                  string  `json:"fiat_currency"`
	TransferNotificationThreshold float64 `json:"transfer_notification_threshold"`
	TransferConfirmationThreshold float64 `json:"transfer_confirmation_threshold"`
}

type Membership struct {
	Plan      string    `json:"plan"`
	ExpiredAt time.Time `json:"expired_at"`
}

const (
	RelationshipActionAdd     = "ADD"
	RelationshipActionUpdate  = "UPDATE"
	RelationshipActionRemove  = "REMOVE"
	RelationshipActionBlock   = "BLOCK"
	RelationshipActionUnblock = "UNBLOCK"

	PreferenceSourceAll      = "EVERYBODY"
	PreferenceSourceContacts = "CONTACTS"
	PreferenceSourceNobody   = "NOBODY"
)

func CreateUserSimple(ctx context.Context, sessionPublicKey, fullName string) (*User, error) {
	data, _ := json.Marshal(map[string]string{
		"session_secret": sessionPublicKey,
		"full_name":      fullName,
	})
	body, err := SimpleRequest(ctx, "POST", "/users", data)
	if err != nil {
		return nil, ServerError(ctx, err)
	}
	var resp struct {
		Data  *User `json:"data"`
		Error Error `json:"error"`
	}
	err = json.Unmarshal(body, &resp)
	if err != nil {
		return nil, BadDataError(ctx)
	}
	if resp.Error.Code > 0 {
		return nil, resp.Error
	}
	return resp.Data, nil
}

func CreateUser(ctx context.Context, sessionSecret, fullName string, su *SafeUser) (*User, error) {
	data, _ := json.Marshal(map[string]string{
		"session_secret": sessionSecret,
		"full_name":      fullName,
	})
	req, err := newSignedRequest(ctx, "POST", "/users", data, su)
	if err != nil {
		return nil, err
	}
	body, err := doRequest(req)
	if err != nil {
		return nil, ServerError(ctx, err)
	}
	var resp struct {
		Data  *User `json:"data"`
		Error Error `json:"error"`
	}
	err = json.Unmarshal(body, &resp)
	if err != nil {
		return nil, BadDataError(ctx)
	}
	if resp.Error.Code > 0 {
		return nil, resp.Error
	}
	return resp.Data, nil
}

func GetUser(ctx context.Context, userId string, su *SafeUser) (*User, error) {
	url := fmt.Sprintf("/users/%s", userId)
	req, err := newSignedRequest(ctx, "GET", url, nil, su)
	if err != nil {
		return nil, err
	}
	body, err := doRequest(req)
	if err != nil {
		return nil, ServerError(ctx, err)
	}
	var resp struct {
		Data  *User `json:"data"`
		Error Error `json:"error"`
	}
	err = json.Unmarshal(body, &resp)
	if err != nil {
		return nil, BadDataError(ctx)
	}
	if resp.Error.Code > 0 {
		return nil, resp.Error
	}
	return resp.Data, nil
}

func GetUsers(ctx context.Context, userIds []string, su *SafeUser) ([]*User, error) {
	url := "/users/fetch"
	data, _ := json.Marshal(userIds)
	req, err := newSignedRequest(ctx, "POST", url, data, su)
	if err != nil {
		return nil, err
	}
	body, err := doRequest(req)
	if err != nil {
		return nil, ServerError(ctx, err)
	}
	var resp struct {
		Data  []*User `json:"data"`
		Error Error   `json:"error"`
	}
	err = json.Unmarshal(body, &resp)
	if err != nil {
		return nil, BadDataError(ctx)
	}
	if resp.Error.Code > 0 {
		return nil, resp.Error
	}
	return resp.Data, nil
}

func SearchUser(ctx context.Context, query string, su *SafeUser) (*User, error) {
	if strings.IndexFunc(query, unicode.IsSpace) >= 0 {
		return nil, NotFoundError(ctx)
	}
	url := fmt.Sprintf("/search/%s", query)
	req, err := newSignedRequest(ctx, "GET", url, nil, su)
	if err != nil {
		return nil, err
	}
	body, err := doRequest(req)
	if err != nil {
		return nil, ServerError(ctx, err)
	}
	var resp struct {
		Data  *User `json:"data"`
		Error Error `json:"error"`
	}
	err = json.Unmarshal(body, &resp)
	if err != nil {
		return nil, BadDataError(ctx)
	}
	if resp.Error.Code > 0 {
		return nil, resp.Error
	}
	return resp.Data, nil
}

func UpdateTipPin(ctx context.Context, pin, pubTip string, su *SafeUser) error {
	oldEncryptedPin, err := EncryptEd25519PIN(pin, uint64(time.Now().UnixNano()), su)
	if err != nil {
		return err
	}

	pubTipBuf, err := hex.DecodeString(pubTip)
	if err != nil {
		return err
	}
	if len(pubTipBuf) != ed25519.PublicKeySize {
		return fmt.Errorf("invalid public key")
	}

	counter := make([]byte, 8)
	binary.BigEndian.PutUint64(counter, 1)
	pubTipBuf = append(pubTipBuf, counter...)
	encryptedPin, err := EncryptEd25519PIN(hex.EncodeToString(pubTipBuf), uint64(time.Now().UnixNano()), su)
	if err != nil {
		return err
	}

	return UpdatePin(ctx, oldEncryptedPin, encryptedPin, su)
}

func UpdatePin(ctx context.Context, oldEncryptedPin, encryptedPin string, su *SafeUser) error {
	data, _ := json.Marshal(map[string]string{
		"old_pin_base64": oldEncryptedPin,
		"pin_base64":     encryptedPin,
	})

	req, err := newSignedRequest(ctx, "POST", "/pin/update", data, su)
	if err != nil {
		return err
	}
	body, err := doRequest(req)
	if err != nil {
		return ServerError(ctx, err)
	}
	var resp struct {
		Error Error `json:"error"`
	}
	err = json.Unmarshal(body, &resp)
	if err != nil {
		return ServerError(ctx, err)
	}
	if resp.Error.Code > 0 {
		return resp.Error
	}
	return nil
}

func UserMeWithRequestID(ctx context.Context, requestID string, su *SafeUser) (*UserMeView, error) {
	req, err := newSignedRequestWithID(ctx, "GET", "/safe/me", nil, requestID, su)
	if err != nil {
		return nil, err
	}
	body, err := doRequest(req)
	if err != nil {
		return nil, ServerError(ctx, err)
	}
	return parseUserMeResponse(ctx, body)
}

func RequestUserMe(ctx context.Context, su *SafeUser) (*UserMeView, error) {
	return UserMeWithRequestID(ctx, UuidNewV4().String(), su)
}

// UserMeForOAuth reads the profile of the user who granted ou, the scope
// must include PROFILE:READ.
func UserMeForOAuth(ctx context.Context, ou *OAuthUser) (*UserMeView, error) {
	req, err := newOAuthSignedRequest(ctx, "GET", "/safe/me", nil, ou)
	if err != nil {
		return nil, err
	}
	body, err := doRequest(req)
	if err != nil {
		return nil, ServerError(ctx, err)
	}
	return parseUserMeResponse(ctx, body)
}

func parseUserMeResponse(ctx context.Context, body []byte) (*UserMeView, error) {
	var resp struct {
		Data  *UserMeView `json:"data"`
		Error Error       `json:"error"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, BadDataError(ctx)
	}
	if resp.Error.Code > 0 {
		return nil, resp.Error
	}
	return resp.Data, nil
}

func UpdateUserMe(ctx context.Context, fullName, avatarBase64 string, su *SafeUser) (*User, error) {
	data, err := json.Marshal(map[string]any{
		"full_name":     fullName,
		"avatar_base64": avatarBase64,
	})
	if err != nil {
		return nil, err
	}

	path := "/me"
	req, err := newSignedRequest(ctx, "POST", path, data, su)
	if err != nil {
		return nil, err
	}
	body, err := doRequest(req)
	if err != nil {
		return nil, ServerError(ctx, err)
	}
	var resp struct {
		Data  *User `json:"data"`
		Error Error `json:"error"`
	}
	err = json.Unmarshal(body, &resp)
	if err != nil {
		return nil, BadDataError(ctx)
	}
	if resp.Error.Code > 0 {
		return nil, resp.Error
	}
	return resp.Data, nil
}

func UpdatePreference(ctx context.Context, messageSource, conversationSource, currency string, threshold float64, su *SafeUser) (*User, error) {
	data, err := json.Marshal(map[string]any{
		"receive_message_source":          messageSource,
		"accept_conversation_source":      conversationSource,
		"fiat_currency":                   currency,
		"transfer_notification_threshold": threshold,
	})
	if err != nil {
		return nil, err
	}
	path := "/me/preferences"
	req, err := newSignedRequest(ctx, "POST", path, data, su)
	if err != nil {
		return nil, err
	}
	body, err := doRequest(req)
	if err != nil {
		return nil, ServerError(ctx, err)
	}
	var resp struct {
		Data  *User `json:"data"`
		Error Error `json:"error"`
	}
	err = json.Unmarshal(body, &resp)
	if err != nil {
		return nil, BadDataError(ctx)
	}
	if resp.Error.Code > 0 {
		return nil, resp.Error
	}
	return resp.Data, nil
}

func Relationship(ctx context.Context, userId, action string, su *SafeUser) (*User, error) {
	data, err := json.Marshal(map[string]any{
		"user_id": userId,
		"action":  action,
	})
	if err != nil {
		return nil, err
	}

	path := "/relationships"
	req, err := newSignedRequest(ctx, "POST", path, data, su)
	if err != nil {
		return nil, err
	}
	body, err := doRequest(req)
	if err != nil {
		return nil, ServerError(ctx, err)
	}
	var resp struct {
		Data  *User `json:"data"`
		Error Error `json:"error"`
	}
	err = json.Unmarshal(body, &resp)
	if err != nil {
		return nil, BadDataError(ctx)
	}
	if resp.Error.Code > 0 {
		return nil, resp.Error
	}
	return resp.Data, nil
}

type Session struct {
	UserID    string `json:"user_id"`
	SessionID string `json:"session_id"`
	PublicKey string `json:"public_key"`
}

func GenerateUserChecksum(sessions []*Session) string {
	if len(sessions) < 1 {
		return ""
	}
	sessions = append([]*Session(nil), sessions...)
	sort.Slice(sessions, func(i, j int) bool {
		return sessions[i].SessionID < sessions[j].SessionID
	})
	h := md5.New()
	for _, s := range sessions {
		n, err := io.WriteString(h, s.SessionID)
		if err != nil || n != len(s.SessionID) {
			panic(err)
		}
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:])
}
