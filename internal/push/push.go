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

// Pusher is the interface for sending push notifications. invalid lists the
// tokens FCM reported as permanently dead (UNREGISTERED / INVALID_ARGUMENT) —
// callers should stop sending to them. A nil/empty invalid slice is always a
// valid return, including on error.
type Pusher interface {
	SendToTokens(ctx context.Context, tokens []string, payload PushPayload) (invalid []string, err error)
}

// StubPusher logs notifications and does nothing else.
type StubPusher struct{}

func (p *StubPusher) SendToTokens(ctx context.Context, tokens []string, payload PushPayload) ([]string, error) {
	slog.Default().Info("push notification", "tokens", len(tokens), "title", payload.Title)
	return nil, nil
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

// invalidTokensFromResponses is the pure function FirebasePusher.SendToTokens
// calls per batch — split out so it's testable without a live messaging.Client.
func invalidTokensFromResponses(batch []string, resp *messaging.BatchResponse) []string {
	var invalid []string
	for j, sr := range resp.Responses {
		if sr.Success {
			continue
		}
		if messaging.IsUnregistered(sr.Error) || messaging.IsInvalidArgument(sr.Error) {
			invalid = append(invalid, batch[j])
		}
	}
	return invalid
}

// SendToTokens sends push notifications to up to 500 tokens per batch.
// Collects tokens FCM reports as permanently dead (UNREGISTERED or
// INVALID_ARGUMENT) across all batches and returns them for the caller to
// reap (see docs/phase9-design.md §9.C/C3). A batch-level send error is
// logged and that batch's tokens are skipped for invalid-collection (we have
// no per-token responses for a batch that failed outright) — remaining
// batches still proceed.
func (p *FirebasePusher) SendToTokens(ctx context.Context, tokens []string, payload PushPayload) ([]string, error) {
	if len(tokens) == 0 {
		return nil, nil
	}

	var invalid []string
	const batchSize = 500
	for i := 0; i < len(tokens); i += batchSize {
		end := i + batchSize
		if end > len(tokens) {
			end = len(tokens)
		}
		batch := tokens[i:end]

		message := &messaging.MulticastMessage{
			Tokens:       batch,
			Notification: &messaging.Notification{Title: payload.Title, Body: payload.Body},
			Data:         payload.Data,
		}

		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		resp, err := p.client.SendEachForMulticast(ctx, message)
		cancel()
		if err != nil {
			slog.Default().Error("fcm send error", "batch_start", i, "error", err)
			continue
		}

		invalid = append(invalid, invalidTokensFromResponses(batch, resp)...)
	}
	return invalid, nil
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
