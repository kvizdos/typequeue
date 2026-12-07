package typequeue_nats_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/kvizdos/typequeue/pkg/typequeue"
	"github.com/kvizdos/typequeue/pkg/typequeue_nats"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
)

var _ typequeue.TypeQueueDispatcher[*TestMessage] = &typequeue_nats.Dispatcher[*TestMessage]{}
var _ typequeue_nats.JetStreamAPI = jetstream.JetStream(nil)

func TestDispatcherDispatchMissingTraceID(t *testing.T) {
	dispatcher := typequeue_nats.Dispatcher[*TestMessage]{
		JetStream: &fakeJetStream{
			PublishMsgFn: func(*nats.Msg) (*jetstream.PubAck, error) {
				t.Fatal("PublishMsg should not be called")
				return nil, nil
			},
		},
	}

	_, err := dispatcher.Dispatch(context.Background(), &TestMessage{Message: "Hello"}, "orders.created")
	assert.Error(t, err, "Expected error when trace-id is missing")
}

func TestDispatcherDispatchWithDelayUnsupported(t *testing.T) {
	dispatcher := typequeue_nats.Dispatcher[*TestMessage]{
		JetStream: &fakeJetStream{
			PublishMsgFn: func(*nats.Msg) (*jetstream.PubAck, error) {
				t.Fatal("PublishMsg should not be called")
				return nil, nil
			},
		},
	}

	ctx := context.WithValue(context.Background(), "trace-id", "test-trace-id")
	_, err := dispatcher.Dispatch(ctx, &TestMessage{Message: "Hello"}, "orders.created", 5)
	assert.ErrorContains(t, err, "delayed dispatch is not supported")
}

func TestDispatcherDispatchSuccess(t *testing.T) {
	traceID := "test-trace-id"
	var captured *nats.Msg

	dispatcher := typequeue_nats.Dispatcher[*TestMessage]{
		JetStream: &fakeJetStream{
			PublishMsgFn: func(msg *nats.Msg) (*jetstream.PubAck, error) {
				captured = msg
				return &jetstream.PubAck{Stream: "ORDERS", Sequence: 1}, nil
			},
		},
		GetTargetSubject: func(target string) (string, error) {
			return "dev." + target, nil
		},
	}

	ctx := context.WithValue(context.Background(), "trace-id", traceID)
	event := &TestMessage{Message: "Hello, Unit!"}

	msgID, err := dispatcher.Dispatch(ctx, event, "orders.created", 0)
	assert.NoError(t, err, "Dispatch should succeed")
	assert.NotNil(t, msgID)
	assert.NotNil(t, captured)

	assert.Equal(t, "dev.orders.created", captured.Subject)
	assert.Equal(t, traceID, captured.Header.Get("X-Trace-ID"))
	assert.Equal(t, *msgID, captured.Header.Get(nats.MsgIdHdr))

	var unmarshaled TestMessage
	assert.NoError(t, json.Unmarshal(captured.Data, &unmarshaled))
	assert.Equal(t, event.Message, unmarshaled.Message)
}

func TestDispatcherDispatchTargetSubjectError(t *testing.T) {
	dispatcher := typequeue_nats.Dispatcher[*TestMessage]{
		JetStream: &fakeJetStream{},
		GetTargetSubject: func(string) (string, error) {
			return "", errors.New("lookup failed")
		},
	}

	ctx := context.WithValue(context.Background(), "trace-id", "test-trace-id")
	_, err := dispatcher.Dispatch(ctx, &TestMessage{}, "orders.created")
	assert.ErrorContains(t, err, "lookup failed")
}

func TestDispatcherDispatchPublishError(t *testing.T) {
	dispatcher := typequeue_nats.Dispatcher[*TestMessage]{
		JetStream: &fakeJetStream{
			PublishMsgFn: func(*nats.Msg) (*jetstream.PubAck, error) {
				return nil, errors.New("no responders")
			},
		},
	}

	ctx := context.WithValue(context.Background(), "trace-id", "test-trace-id")
	msgID, err := dispatcher.Dispatch(ctx, &TestMessage{}, "orders.created")
	assert.Nil(t, msgID)
	assert.ErrorContains(t, err, "no responders")
}

// IdempotentMessage carries its own idempotency key.
type IdempotentMessage struct {
	TestMessage
	Key string `json:"key"`
}

func (m *IdempotentMessage) Idempotent() string { return m.Key }

var _ typequeue_nats.Idempotent = &IdempotentMessage{}

func TestDispatcherDispatchUsesIdempotencyKey(t *testing.T) {
	var captured *nats.Msg
	dispatcher := typequeue_nats.Dispatcher[*IdempotentMessage]{
		JetStream: &fakeJetStream{
			PublishMsgFn: func(msg *nats.Msg) (*jetstream.PubAck, error) {
				captured = msg
				return &jetstream.PubAck{}, nil
			},
		},
	}

	ctx := context.WithValue(context.Background(), "trace-id", "test-trace-id")
	msgID, err := dispatcher.Dispatch(ctx, &IdempotentMessage{Key: "order-123"}, "orders.created")
	assert.NoError(t, err)
	assert.Equal(t, "order-123", *msgID)
	assert.Equal(t, "order-123", captured.Header.Get(nats.MsgIdHdr))
}

func TestDispatcherDispatchEmptyIdempotencyKeyFallsBack(t *testing.T) {
	var captured *nats.Msg
	dispatcher := typequeue_nats.Dispatcher[*IdempotentMessage]{
		JetStream: &fakeJetStream{
			PublishMsgFn: func(msg *nats.Msg) (*jetstream.PubAck, error) {
				captured = msg
				return &jetstream.PubAck{}, nil
			},
		},
	}

	ctx := context.WithValue(context.Background(), "trace-id", "test-trace-id")
	msgID, err := dispatcher.Dispatch(ctx, &IdempotentMessage{}, "orders.created")
	assert.NoError(t, err)
	assert.NotEmpty(t, *msgID)
	assert.Equal(t, *msgID, captured.Header.Get(nats.MsgIdHdr))
}
