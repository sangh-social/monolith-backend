package mail

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/aws/aws-sdk-go-v2/service/sesv2/types"
	"github.com/aws/smithy-go"
)

// sesTimeout covers the client's own retries too. It leaves the API time to clean
// up and answer within its 8 s.
const sesTimeout = 5 * time.Second

type sesClient interface {
	SendEmail(context.Context, *sesv2.SendEmailInput, ...func(*sesv2.Options)) (*sesv2.SendEmailOutput, error)
}

// SES sends through Amazon SES.
type SES struct {
	client sesClient
	from   string
}

// NewSES returns the mailer on AWS. from is the sender, such as
// "Sangh <login@example.com>". It signs in with the function's own role.
func NewSES(ctx context.Context, from string) (*SES, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("set up AWS client: %w", err)
	}
	return &SES{client: sesv2.NewFromConfig(cfg), from: from}, nil
}

// Send sends m.
func (s *SES) Send(ctx context.Context, m Message) error {
	ctx, cancel := context.WithTimeout(ctx, sesTimeout)
	defer cancel()
	_, err := s.client.SendEmail(ctx, &sesv2.SendEmailInput{
		FromEmailAddress: aws.String(s.from),
		Destination:      &types.Destination{ToAddresses: []string{m.To}},
		Content: &types.EmailContent{Simple: &types.Message{
			Subject: utf8(m.Subject),
			Body:    &types.Body{Text: utf8(m.Text)},
		}},
	})
	var refused smithy.APIError
	if errors.As(err, &refused) {
		// Its text can name the recipient, so keep only the code.
		if refused.ErrorFault() == smithy.FaultServer {
			return errors.New("SES failed: " + refused.ErrorCode())
		}
		return fmt.Errorf("%w by SES: %s", ErrRefused, refused.ErrorCode())
	}
	if err != nil {
		return fmt.Errorf("send with SES: %w", err)
	}
	return nil
}

func utf8(text string) *types.Content {
	return &types.Content{Data: aws.String(text), Charset: aws.String("UTF-8")}
}
