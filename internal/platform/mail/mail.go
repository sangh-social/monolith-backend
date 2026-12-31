// Package mail sends email.
package mail

import (
	"context"
	"errors"
	"log/slog"
)

// Message is one plain-text email.
type Message struct {
	To      string
	Subject string
	Text    string
}

// ErrRefused means the email was certainly not sent. After any other error it may
// still arrive.
var ErrRefused = errors.New("email refused")

// Mailer sends email. Its errors never contain an address, because they are logged.
type Mailer interface {
	Send(ctx context.Context, m Message) error
}

// Log is the Mailer for local work: it writes each email to the log and sends
// nothing. Staging and production refuse to start with it (topic 2), because the
// log then holds addresses and login codes.
type Log struct{ Logger *slog.Logger }

// Send logs m. The field names are ones the logger does not blank.
func (l Log) Send(ctx context.Context, m Message) error {
	l.Logger.InfoContext(ctx, "email logged, not sent", "to", m.To, "subject", m.Subject, "text", m.Text)
	return nil
}
