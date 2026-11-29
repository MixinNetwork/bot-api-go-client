package bot

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
)

const (
	keepAlivePeriod = 3 * time.Second
	writeWait       = 10 * time.Second
	pongWait        = 10 * time.Second
	pingPeriod      = (pongWait * 9) / 10

	blazeSubprotocol    = "Mixin-Blaze-1"
	createMessageAction = "CREATE_MESSAGE"
	maximumButtons      = 18
)

const (
	// TODO deprecate plain messages
	MessageCategoryPlainText       = "PLAIN_TEXT"
	MessageCategoryPlainImage      = "PLAIN_IMAGE"
	MessageCategoryPlainData       = "PLAIN_DATA"
	MessageCategoryPlainSticker    = "PLAIN_STICKER"
	MessageCategoryPlainLive       = "PLAIN_LIVE"
	MessageCategoryPlainContact    = "PLAIN_CONTACT"
	MessageCategoryPlainPost       = "PLAIN_POST"
	MessageCategoryPlainLocation   = "PLAIN_LOCATION"
	MessageCategoryPlainTranscript = "PLAIN_TRANSCRIPT"

	MessageCategoryEncryptedPost       = "ENCRYPTED_POST"
	MessageCategoryEncryptedText       = "ENCRYPTED_TEXT"
	MessageCategoryEncryptedImage      = "ENCRYPTED_IMAGE"
	MessageCategoryEncryptedVideo      = "ENCRYPTED_VIDEO"
	MessageCategoryEncryptedLive       = "ENCRYPTED_LIVE"
	MessageCategoryEncryptedAudio      = "ENCRYPTED_AUDIO"
	MessageCategoryEncryptedData       = "ENCRYPTED_DATA"
	MessageCategoryEncryptedSticker    = "ENCRYPTED_STICKER"
	MessageCategoryEncryptedContact    = "ENCRYPTED_CONTACT"
	MessageCategoryEncryptedLocation   = "ENCRYPTED_LOCATION"
	MessageCategoryEncryptedTranscript = "ENCRYPTED_TRANSCRIPT"

	MessageCategorySystemConversation    = "SYSTEM_CONVERSATION"
	MessageCategorySystemAccountSnapshot = "SYSTEM_ACCOUNT_SNAPSHOT"
	MessageCategoryMessageRecall         = "MESSAGE_RECALL"
	MessageCategoryMessagePin            = "MESSAGE_PIN"
	MessageCategoryAppButtonGroup        = "APP_BUTTON_GROUP"
	MessageCategoryAppCard               = "APP_CARD"

	MessageCategorySystemSafeSnapshot    = "SYSTEM_SAFE_SNAPSHOT"
	MessageCategorySystemSafeInscription = "SYSTEM_SAFE_INSCRIPTION"
)

type BlazeMessage struct {
	Id     string          `json:"id"`
	Action string          `json:"action"`
	Params map[string]any  `json:"params,omitempty"`
	Data   json.RawMessage `json:"data,omitempty"`
	Error  *Error          `json:"error,omitempty"`
}

type MessageView struct {
	ConversationId   string    `json:"conversation_id"`
	UserId           string    `json:"user_id"`
	MessageId        string    `json:"message_id"`
	Category         string    `json:"category"`
	DataBase64       string    `json:"data_base64"`
	RepresentativeId string    `json:"representative_id"`
	QuoteMessageId   string    `json:"quote_message_id"`
	Status           string    `json:"status"`
	Source           string    `json:"source"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

type TransferView struct {
	Type          string    `json:"type"`
	SnapshotId    string    `json:"snapshot_id"`
	CounterUserId string    `json:"counter_user_id"`
	AssetId       string    `json:"asset_id"`
	Amount        string    `json:"amount"`
	TraceId       string    `json:"trace_id"`
	Memo          string    `json:"memo"`
	CreatedAt     time.Time `json:"created_at"`
}

type TransferSafeView struct {
	Type            string    `json:"type"`
	SnapshotId      string    `json:"snapshot_id"`
	UserId          string    `json:"user_id"`
	OpponentId      string    `json:"opponent_id"`
	TransactionHash string    `json:"transaction_hash"`
	AssetId         string    `json:"asset_id"`
	Amount          string    `json:"amount"`
	Memo            string    `json:"memo"`
	CreatedAt       time.Time `json:"created_at"`
	DepositHash     string    `json:"deposit_hash"`     // deposit only
	InscriptionHash string    `json:"inscription_hash"` // inscription only
}

type AppButtonView struct {
	Label  string `json:"label"`
	Action string `json:"action"`
	Color  string `json:"color"`
}

type AppCardAction = AppButtonView

type AppCardView struct {
	AppID       string          `json:"app_id"`
	CoverURL    string          `json:"cover_url"`
	Title       string          `json:"title"`
	Description string          `json:"description"`
	Actions     []AppCardAction `json:"actions"`
	Shareable   bool            `json:"shareable"`
}

type messageContext struct {
	transactions *tmap
	readBuffer   chan MessageView
	writeBuffer  chan []byte
}

type SystemConversationPayload struct {
	Action        string `json:"action"`
	ParticipantId string `json:"participant_id"`
	UserId        string `json:"user_id,omitempty"`
	Role          string `json:"role,omitempty"`
}

type BlazeClient struct {
	mc          *messageContext
	uid         string
	sid         string
	key         string
	dialOptions websocket.DialOptions
}

type BlazeListener interface {
	OnMessage(ctx context.Context, msg MessageView, userId string) error
	OnAckReceipt(ctx context.Context, msg MessageView, userId string) error
	SyncAck() bool
}

func NewBlazeClientWithSafeUser(user *SafeUser) *BlazeClient {
	return NewBlazeClient(user.UserId, user.SessionId, user.SessionPrivateKey)
}

func NewBlazeClient(uid, sid, key string) *BlazeClient {
	return &BlazeClient{
		mc: &messageContext{
			transactions: newTmap(),
			readBuffer:   make(chan MessageView, 102400),
			writeBuffer:  make(chan []byte),
		},
		uid: uid,
		sid: sid,
		key: key,
	}
}

// SetDialOptions configures subsequent Blaze handshakes. Call it before Loop.
// Blaze supplies the signed headers and subprotocol. Pass nil to restore defaults.
func (b *BlazeClient) SetDialOptions(options *websocket.DialOptions) {
	if options == nil {
		b.dialOptions = websocket.DialOptions{}
		return
	}
	b.dialOptions = *options
}

func (b *BlazeClient) Loop(ctx context.Context, listener BlazeListener) error {
	conn, err := b.connectMixinBlaze(ctx)
	if err != nil {
		return err
	}
	pumpCtx, stop := context.WithCancelCause(ctx)
	var pumps sync.WaitGroup
	defer func() {
		stop(nil)
		conn.CloseNow()
		pumps.Wait()
	}()
	pumps.Go(func() { stop(readPump(pumpCtx, conn, b.mc)) })
	pumps.Go(func() { stop(blazeHeartbeat(pumpCtx, conn, pingPeriod, pongWait)) })

	// Subscribe before admitting application writes, including sends already
	// waiting when this connection opens.
	err = blazeRequest(pumpCtx, b.mc.transactions, "LIST_PENDING_MESSAGES", nil, func(data []byte) error {
		return writeGzipToConn(pumpCtx, conn, data)
	})
	if err == nil {
		pumps.Go(func() { stop(writePump(pumpCtx, conn, b.mc)) })
		err = b.dispatch(pumpCtx, listener)
	} else {
		err = blazeRequestError(pumpCtx, err)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if pumpCtx.Err() != nil && errors.Is(err, pumpCtx.Err()) {
		return context.Cause(pumpCtx)
	}
	return err
}

func (b *BlazeClient) dispatch(ctx context.Context, listener BlazeListener) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case msg := <-b.mc.readBuffer:
			if msg.Source == "ACKNOWLEDGE_MESSAGE_RECEIPT" {
				if err := listener.OnAckReceipt(ctx, msg, b.uid); err != nil {
					return err
				}
			} else {
				if err := listener.OnMessage(ctx, msg, b.uid); err != nil {
					return err
				}
				if listener.SyncAck() {
					params := map[string]any{"message_id": msg.MessageId, "status": "READ"}
					if err := writeMessageAndWait(ctx, b.mc, "ACKNOWLEDGE_MESSAGE_RECEIPT", params); err != nil {
						return blazeRequestError(ctx, err)
					}
				}
			}
		}
	}
}

func (b *BlazeClient) SendMessage(ctx context.Context, conversationId, recipientId, messageId, category, content, representativeId string) error {
	params := map[string]any{
		"conversation_id":   conversationId,
		"recipient_id":      recipientId,
		"message_id":        messageId,
		"category":          category,
		"data_base64":       base64.RawURLEncoding.EncodeToString([]byte(content)),
		"representative_id": representativeId,
	}
	return blazeRequestError(ctx, writeMessageAndWait(ctx, b.mc, createMessageAction, params))
}

func (b *BlazeClient) SendPlainText(ctx context.Context, msg MessageView, content string) error {
	params := map[string]any{
		"conversation_id": msg.ConversationId,
		"recipient_id":    msg.UserId,
		"message_id":      UuidNewV4().String(),
		"category":        MessageCategoryPlainText,
		"data_base64":     base64.RawURLEncoding.EncodeToString([]byte(content)),
	}
	return blazeRequestError(ctx, writeMessageAndWait(ctx, b.mc, createMessageAction, params))
}

func (b *BlazeClient) SendRecallMessage(ctx context.Context, conversationId, recipientId, recallMessageId string) error {
	c := RecallMessagePayload{
		MessageId: recallMessageId,
	}
	a, _ := json.Marshal(c)
	params := map[string]any{
		"conversation_id": conversationId,
		"recipient_id":    recipientId,
		"message_id":      UuidNewV4().String(),
		"category":        MessageCategoryMessageRecall,
		"data_base64":     base64.RawURLEncoding.EncodeToString(a),
	}
	return blazeRequestError(ctx, writeMessageAndWait(ctx, b.mc, createMessageAction, params))
}

func (b *BlazeClient) SendPost(ctx context.Context, msg MessageView, content string) error {
	params := map[string]any{
		"conversation_id": msg.ConversationId,
		"recipient_id":    msg.UserId,
		"message_id":      UuidNewV4().String(),
		"category":        MessageCategoryPlainPost,
		"data_base64":     base64.RawURLEncoding.EncodeToString([]byte(content)),
	}
	return blazeRequestError(ctx, writeMessageAndWait(ctx, b.mc, createMessageAction, params))
}

func (b *BlazeClient) SendContact(ctx context.Context, conversationId, recipientId, contactId string) error {
	contactMap := map[string]string{"user_id": contactId}
	contactData, _ := json.Marshal(contactMap)
	params := map[string]any{
		"conversation_id": conversationId,
		"recipient_id":    recipientId,
		"message_id":      UuidNewV4().String(),
		"category":        MessageCategoryPlainContact,
		"data_base64":     base64.RawURLEncoding.EncodeToString(contactData),
	}
	return blazeRequestError(ctx, writeMessageAndWait(ctx, b.mc, createMessageAction, params))
}

func (b *BlazeClient) SendAppCard(ctx context.Context, conversationId, recipientId, title, description, action, iconUrl string) error {
	data, err := json.Marshal(map[string]string{
		"title":       title,
		"description": description,
		"action":      action,
		"icon_url":    iconUrl,
	})
	if err != nil {
		return err
	}
	params := map[string]any{
		"conversation_id": conversationId,
		"recipient_id":    recipientId,
		"message_id":      UuidNewV4().String(),
		"category":        MessageCategoryAppCard,
		"data_base64":     base64.RawURLEncoding.EncodeToString(data),
	}
	return blazeRequestError(ctx, writeMessageAndWait(ctx, b.mc, createMessageAction, params))
}

func (b *BlazeClient) SendAppButton(ctx context.Context, conversationId, recipientId, label, action, color string) error {
	btns, err := json.Marshal([]any{map[string]string{
		"label":  label,
		"action": action,
		"color":  color,
	}})
	if err != nil {
		return err
	}
	params := map[string]any{
		"conversation_id": conversationId,
		"recipient_id":    recipientId,
		"message_id":      UuidNewV4().String(),
		"category":        MessageCategoryAppButtonGroup,
		"data_base64":     base64.RawURLEncoding.EncodeToString(btns),
	}
	return blazeRequestError(ctx, writeMessageAndWait(ctx, b.mc, createMessageAction, params))
}

func (b *BlazeClient) SendGroupAppButton(ctx context.Context, conversationId, recipientId string, buttons []*AppButtonView) error {
	if len(buttons) > maximumButtons {
		return fmt.Errorf("too many buttons, maximum is %d", maximumButtons)
	}
	btns, err := json.Marshal(buttons)
	if err != nil {
		return err
	}
	params := map[string]any{
		"conversation_id": conversationId,
		"recipient_id":    recipientId,
		"message_id":      UuidNewV4().String(),
		"category":        MessageCategoryAppButtonGroup,
		"data_base64":     base64.RawURLEncoding.EncodeToString(btns),
	}
	return blazeRequestError(ctx, writeMessageAndWait(ctx, b.mc, createMessageAction, params))
}

func readPump(ctx context.Context, conn *websocket.Conn, mc *messageContext) error {
	for {
		typ, reader, err := conn.Reader(ctx)
		if err != nil {
			return err
		}
		if typ != websocket.MessageBinary {
			return fmt.Errorf("unexpected Blaze message type %v", typ)
		}
		if err := parseMessage(ctx, mc, reader); err != nil {
			return err
		}
	}
}

func writePump(ctx context.Context, conn *websocket.Conn, mc *messageContext) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case data := <-mc.writeBuffer:
			if err := writeGzipToConn(ctx, conn, data); err != nil {
				return err
			}
		}
	}
}

func blazeHeartbeat(ctx context.Context, conn *websocket.Conn, interval, timeout time.Duration) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			pingCtx, cancel := context.WithTimeout(ctx, timeout)
			err := conn.Ping(pingCtx)
			cancel()
			if err != nil {
				return err
			}
		}
	}
}

func blazeRequestError(ctx context.Context, err error) error {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if _, ok := err.(Error); ok {
		return err
	}
	if e, ok := err.(*Error); ok && e != nil {
		return *e
	}
	// Preserve the existing error format for local failures, while
	// allowing callers to act on API errors and context cancellation.
	return BlazeServerError(ctx, err)
}

func writeMessageAndWait(ctx context.Context, mc *messageContext, action string, params map[string]any) error {
	return blazeRequest(ctx, mc.transactions, action, params, func(data []byte) error {
		timer := time.NewTimer(keepAlivePeriod)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return fmt.Errorf("timeout to write %s", action)
		case mc.writeBuffer <- data:
			return nil
		}
	})
}

func blazeRequest(ctx context.Context, transactions *tmap, action string, params map[string]any, send func([]byte) error) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		resp := make(chan BlazeMessage, 1)
		id := UuidNewV4().String()
		transactions.set(id, func(t BlazeMessage) error {
			// The waiter may have already returned. Never block or fail the
			// shared reader when delivering an individual request's response.
			select {
			case resp <- t:
			default:
			}
			return nil
		})
		blazeMessage, err := json.Marshal(BlazeMessage{Id: id, Action: action, Params: params})
		if err != nil {
			transactions.retrieve(id)
			return err
		}
		if err := send(blazeMessage); err != nil {
			transactions.retrieve(id)
			return err
		}

		responseTimer := time.NewTimer(keepAlivePeriod)
		select {
		case <-ctx.Done():
			responseTimer.Stop()
			transactions.abandon(id)
			return ctx.Err()
		case <-responseTimer.C:
			transactions.abandon(id)
			return fmt.Errorf("timeout to wait %s %v", action, params)
		case response := <-resp:
			responseTimer.Stop()
			if response.Error == nil {
				return nil
			}
			// Retry rate limiting and server failures. Return rejected
			// requests to the caller with their original error details.
			e := response.Error
			retryable := e.Code == http.StatusTooManyRequests ||
				e.Code >= 500 && e.Code < 600 || e.Status >= 500 && e.Status < 600 ||
				e.Code == 7000 || e.Code == 7001
			if !retryable {
				return *e
			}
		}
		retryTimer := time.NewTimer(keepAlivePeriod)
		select {
		case <-ctx.Done():
			retryTimer.Stop()
			return ctx.Err()
		case <-retryTimer.C:
		}
	}
}

func writeGzipToConn(ctx context.Context, conn *websocket.Conn, msg []byte) error {
	var compressed bytes.Buffer
	gz, err := gzip.NewWriterLevel(&compressed, 3)
	if err != nil {
		return err
	}
	if _, err := gz.Write(msg); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	writeCtx, cancel := context.WithTimeout(ctx, writeWait)
	defer cancel()
	return conn.Write(writeCtx, websocket.MessageBinary, compressed.Bytes())
}

func decodeBlazeMessage(wsReader io.Reader, message *BlazeMessage) error {
	gzReader, err := gzip.NewReader(wsReader)
	if err != nil {
		return err
	}
	defer gzReader.Close()
	if err = json.NewDecoder(gzReader).Decode(message); err != nil {
		return err
	}
	// Finish the gzip stream (including its checksum) and the WebSocket message
	// before dispatching it or asking Coder for the next reader.
	_, err = io.Copy(io.Discard, gzReader)
	return err
}

func parseMessage(ctx context.Context, mc *messageContext, wsReader io.Reader) error {
	var message BlazeMessage
	if err := decodeBlazeMessage(wsReader, &message); err != nil {
		return err
	}
	transaction, abandoned := mc.transactions.retrieve(message.Id)
	if transaction != nil {
		return transaction(message)
	}
	// Responses can arrive after their waiter has timed out or been canceled.
	// Drop them instead of delivering them as incoming messages. Error and
	// empty responses are not incoming messages either.
	if abandoned || message.Error != nil || len(message.Data) == 0 {
		return nil
	}

	if message.Action != "CREATE_MESSAGE" && message.Action != "ACKNOWLEDGE_MESSAGE_RECEIPT" {
		return nil
	}

	var msg MessageView
	if err := json.Unmarshal(message.Data, &msg); err != nil {
		return err
	}
	if msg.MessageId == "" {
		return nil
	}
	timer := time.NewTimer(keepAlivePeriod)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return fmt.Errorf("timeout to handle %s %s", msg.Category, msg.MessageId)
	case mc.readBuffer <- msg:
	}
	return nil
}

type tmap struct {
	mutex sync.Mutex
	m     map[string]mixinTransaction
	dead  map[string]time.Time
}

type mixinTransaction func(BlazeMessage) error

func newTmap() *tmap {
	return &tmap{
		m: make(map[string]mixinTransaction),
	}
}

func (m *tmap) retrieve(key string) (mixinTransaction, bool) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	callback := m.m[key]
	delete(m.m, key)
	_, abandoned := m.dead[key]
	delete(m.dead, key)
	return callback, abandoned
}

func (m *tmap) set(key string, t mixinTransaction) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	m.m[key] = t
}

// Remove the waiter and mark its late reply under the same lock as retrieve.
func (m *tmap) abandon(id string) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if _, waiting := m.m[id]; !waiting {
		return
	}
	delete(m.m, id)
	if m.dead == nil {
		m.dead = make(map[string]time.Time)
	}
	now := time.Now()
	for k, t := range m.dead {
		if now.Sub(t) > time.Minute {
			delete(m.dead, k)
		}
	}
	m.dead[id] = now
}
