package mail

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/aws/smithy-go"
	"github.com/stretchr/testify/require"

	"github.com/sangh-social/monolith-backend/internal/platform/logging"
)

var message = Message{To: "asha@example.com", Subject: "Hello", Text: "Namaste, नमस्ते"}

type fakeSES struct {
	sent *sesv2.SendEmailInput
	err  error
}

func (f *fakeSES) SendEmail(ctx context.Context, in *sesv2.SendEmailInput, _ ...func(*sesv2.Options)) (*sesv2.SendEmailOutput, error) {
	if _, ok := ctx.Deadline(); !ok {
		return nil, errors.New("no deadline")
	}
	f.sent = in
	return &sesv2.SendEmailOutput{}, f.err
}

func TestSES(t *testing.T) {
	t.Parallel()
	fake := &fakeSES{}
	require.NoError(t, (&SES{client: fake, from: "Sangh <login@example.com>"}).Send(t.Context(), message))
	require.Equal(t, "Sangh <login@example.com>", aws.ToString(fake.sent.FromEmailAddress))
	require.Equal(t, []string{message.To}, fake.sent.Destination.ToAddresses)
	require.Equal(t, message.Subject, aws.ToString(fake.sent.Content.Simple.Subject.Data))
	require.Equal(t, message.Text, aws.ToString(fake.sent.Content.Simple.Body.Text.Data))
	require.Equal(t, "UTF-8", aws.ToString(fake.sent.Content.Simple.Body.Text.Charset))
}

func TestSESErrorsHideTheAddress(t *testing.T) {
	t.Parallel()
	refused := &smithy.GenericAPIError{Code: "MessageRejected", Message: "Email address is not verified: asha@example.com"}
	err := (&SES{client: &fakeSES{err: refused}}).Send(t.Context(), message)
	require.EqualError(t, err, "email refused by SES: MessageRejected")
	require.ErrorIs(t, err, ErrRefused)

	refused.Fault = smithy.FaultServer
	err = (&SES{client: &fakeSES{err: refused}}).Send(t.Context(), message)
	require.EqualError(t, err, "SES failed: MessageRejected")
	require.NotErrorIs(t, err, ErrRefused, "it may have been sent")

	err = (&SES{client: &fakeSES{err: context.DeadlineExceeded}}).Send(t.Context(), message)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.NotErrorIs(t, err, ErrRefused, "it may have been sent")
}

func TestLogIsReadable(t *testing.T) {
	t.Parallel()
	logs := &bytes.Buffer{}
	require.NoError(t, Log{logging.New(logs, slog.LevelInfo, "json", "test")}.Send(t.Context(), message))
	for _, part := range []string{message.To, message.Subject, message.Text} {
		require.Contains(t, logs.String(), part, "the logger must not blank it")
	}
}
