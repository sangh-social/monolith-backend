package outbox

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type fakeSQS struct {
	batches []*sqs.SendMessageBatchInput
	delays  []int32
	failed  []types.BatchResultErrorEntry
	err     error
}

func (f *fakeSQS) SendMessageBatch(_ context.Context, in *sqs.SendMessageBatchInput, _ ...func(*sqs.Options)) (*sqs.SendMessageBatchOutput, error) {
	f.batches = append(f.batches, in)
	return &sqs.SendMessageBatchOutput{Failed: f.failed}, f.err
}

func (f *fakeSQS) ChangeMessageVisibility(ctx context.Context, in *sqs.ChangeMessageVisibilityInput, _ ...func(*sqs.Options)) (*sqs.ChangeMessageVisibilityOutput, error) {
	f.delays = append(f.delays, in.VisibilityTimeout)
	return nil, ctx.Err()
}

func TestSQSSend(t *testing.T) {
	t.Parallel()
	fake := &fakeSQS{}
	q := &SQS{client: fake, url: "https://queue"}
	messages := make([]Message, 23)
	for i := range messages {
		messages[i] = Message{EventID: uuid.New(), Handler: "h"}
	}
	require.NoError(t, q.Send(t.Context(), messages))

	var sizes []int
	var got []Message
	for _, b := range fake.batches {
		require.Equal(t, "https://queue", aws.ToString(b.QueueUrl))
		sizes = append(sizes, len(b.Entries))
		ids := map[string]bool{}
		for _, e := range b.Entries {
			ids[aws.ToString(e.Id)] = true
			var m Message
			require.NoError(t, json.Unmarshal([]byte(aws.ToString(e.MessageBody)), &m))
			got = append(got, m)
		}
		require.Len(t, ids, len(b.Entries), "ids are unique within a batch")
	}
	require.Equal(t, []int{10, 10, 3}, sizes)
	require.Equal(t, messages, got)
}

func TestSQSSendFailures(t *testing.T) {
	t.Parallel()
	messages := []Message{{uuid.New(), "a"}, {uuid.New(), "b"}}
	q := &SQS{client: &fakeSQS{err: errBoom}}
	require.ErrorIs(t, q.Send(t.Context(), messages), errBoom)

	q = &SQS{client: &fakeSQS{failed: []types.BatchResultErrorEntry{{Code: aws.String("Throttled"), Message: aws.String("slow down")}}}}
	require.EqualError(t, q.Send(t.Context(), messages), "SQS refused 1 of 2 messages, the first with Throttled: slow down")
}

func TestSQSDelayGrows(t *testing.T) {
	t.Parallel()
	fake := &fakeSQS{}
	q := &SQS{client: fake}
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // the batch ran out of time
	for tries := range MaxTries + 2 {
		require.NoError(t, q.Delay(ctx, "receipt", tries))
	}
	require.Equal(t, []int32{30, 30, 120, 480, 1800, 0, 0}, fake.delays, "for 0 to 6 tries")
}
