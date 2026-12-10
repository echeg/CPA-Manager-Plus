package alerting

import "context"

// Notifier delivers one rendered message. Send is synchronous: it returns
// after the message was accepted or after it gave up, and the returned error
// never carries a secret such as a bot token.
type Notifier interface {
	Send(ctx context.Context, msg Message) error
}
