package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
)

// MaxTries is how often SQS delivers a message before it moves to the dead-letter
// queue. The queue's maxReceiveCount in Terraform must be the same.
const MaxTries = 5

const (
	// sqsTimeout is for one call. The API sends after its 8 s request deadline
	// may have passed, and Lambda ends it at 10 s.
	sqsTimeout = 1500 * time.Millisecond
	sqsBatch   = 10 // the most SQS takes in one call
)

// retryDelays is the wait in seconds after each failed try. SQS has no growing delay of its
// own. After the last try there is none, so the message reaches the dead-letter
// queue, and its alarm, at once.
var retryDelays = [MaxTries]int32{30, 2 * 60, 8 * 60, 30 * 60, 0}

type sqsClient interface {
	SendMessageBatch(context.Context, *sqs.SendMessageBatchInput, ...func(*sqs.Options)) (*sqs.SendMessageBatchOutput, error)
	ChangeMessageVisibility(context.Context, *sqs.ChangeMessageVisibilityInput, ...func(*sqs.Options)) (*sqs.ChangeMessageVisibilityOutput, error)
}

// SQS is the queue on AWS. Each message starts the worker function.
type SQS struct {
	client sqsClient
	url    string
}

// NewSQS returns the queue at url. It signs in with the function's own role.
func NewSQS(ctx context.Context, url string) (*SQS, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("set up AWS client: %w", err)
	}
	return &SQS{client: sqs.NewFromConfig(cfg), url: url}, nil
}

// Send queues the messages. After an error some may have been queued, which is
// harmless: a delivery that is done does not run again.
func (s *SQS) Send(ctx context.Context, messages []Message) error {
	for start := 0; start < len(messages); start += sqsBatch {
		if err := s.sendBatch(ctx, messages[start:min(start+sqsBatch, len(messages))]); err != nil {
			return err
		}
	}
	return nil
}

func (s *SQS) sendBatch(ctx context.Context, messages []Message) error {
	entries := make([]types.SendMessageBatchRequestEntry, len(messages))
	for i, m := range messages {
		body, err := json.Marshal(m)
		if err != nil {
			return fmt.Errorf("encode message: %w", err)
		}
		entries[i] = types.SendMessageBatchRequestEntry{Id: aws.String(strconv.Itoa(i)), MessageBody: aws.String(string(body))}
	}
	ctx, cancel := context.WithTimeout(ctx, sqsTimeout)
	defer cancel()
	out, err := s.client.SendMessageBatch(ctx, &sqs.SendMessageBatchInput{QueueUrl: aws.String(s.url), Entries: entries})
	if err != nil {
		return fmt.Errorf("send to SQS: %w", err)
	}
	if n := len(out.Failed); n > 0 {
		return fmt.Errorf("SQS refused %d of %d messages, the first with %s: %s",
			n, len(messages), aws.ToString(out.Failed[0].Code), aws.ToString(out.Failed[0].Message))
	}
	return nil
}

// Delay sets how long SQS waits before it delivers a failed message again. tries
// counts the deliveries so far.
func (s *SQS) Delay(ctx context.Context, receipt string, tries int) error {
	// Runs even when the batch is out of time.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sqsTimeout)
	defer cancel()
	wait := retryDelays[min(max(tries, 1), len(retryDelays))-1]
	_, err := s.client.ChangeMessageVisibility(ctx, &sqs.ChangeMessageVisibilityInput{
		QueueUrl:          aws.String(s.url),
		ReceiptHandle:     aws.String(receipt),
		VisibilityTimeout: wait,
	})
	if err != nil {
		return fmt.Errorf("set SQS retry delay: %w", err)
	}
	return nil
}
