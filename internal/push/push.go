package push

import (
	"context"
	"log/slog"
	"time"

	firebase "firebase.google.com/go/v4"
	"firebase.google.com/go/v4/messaging"
	"google.golang.org/api/option"
)

// PushPayload is the structured payload sent via FCM.
type PushPayload struct {
	Title string            `json:"title"`
	Body  string            `json:"body"`
	Data  map[string]string `json:"data,omitempty"`
	Badge int               `json:"badge,omitempty"`
}

// Pusher is the interface for sending push notifications.
type Pusher interface {
	SendToTokens(ctx context.Context, tokens []string, payload PushPayload) error
}

// StubPusher logs notifications and does nothing else.
type StubPusher struct{}

func (p *StubPusher) SendToTokens(ctx context.Context, tokens []string, payload PushPayload) error {
	slog.Default().Info("push notification", "tokens", len(tokens), "title", payload.Title)
	return nil
}

// FirebasePusher sends push notifications via Firebase Cloud Messaging.
type FirebasePusher struct {
	client *messaging.Client
}

// NewFirebasePusher creates a FirebasePusher using the credentials file at the given path.
func NewFirebasePusher(credentialsPath string) (*FirebasePusher, error) {
	app, err := firebase.NewApp(context.Background(), nil, option.WithCredentialsFile(credentialsPath))
	if err != nil {
		return nil, err
	}
	client, err := app.Messaging(context.Background())
	if err != nil {
		return nil, err
	}
	return &FirebasePusher{client: client}, nil
}

// SendToTokens sends push notifications to up to 500 tokens per batch.
// Invalid tokens are silently ignored and the remaining batches continue.
func (p *FirebasePusher) SendToTokens(ctx context.Context, tokens []string, payload PushPayload) error {
	if len(tokens) == 0 {
		return nil
	}

	const batchSize = 500
	for i := 0; i < len(tokens); i += batchSize {
		end := i + batchSize
		if end > len(tokens) {
			end = len(tokens)
		}
		batch := tokens[i:end]

		message := &messaging.MulticastMessage{
			Tokens:        batch,
			Notification:  &messaging.Notification{Title: payload.Title, Body: payload.Body},
			Data:          payload.Data,
		}

		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		_, err := p.client.SendEachForMulticast(ctx, message)
		cancel()
		if err != nil {
			slog.Default().Error("fcm send error", "batch_start", i, "error", err)
		}
	}
	return nil
}

// New returns a StubPusher if credentialsPath is empty, otherwise a FirebasePusher.
func New(credentialsPath string) (Pusher, error) {
	if credentialsPath == "" {
		return &StubPusher{}, nil
	}
	fp, err := NewFirebasePusher(credentialsPath)
	if err != nil {
		return nil, err
	}
	return fp, nil
}

var _ Pusher = (*StubPusher)(nil)
var _ Pusher = (*FirebasePusher)(nil)