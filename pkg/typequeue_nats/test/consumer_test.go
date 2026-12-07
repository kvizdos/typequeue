package typequeue_nats_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/kvizdos/typequeue/pkg/typequeue"
	"github.com/kvizdos/typequeue/pkg/typequeue_nats"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
)

var _ typequeue.TypeQueueConsumer[*TestMessage] = &typequeue_nats.Consumer[*TestMessage]{}

func newTestConsumer(t *testing.T, logger *TestLogger, msgs ...jetstream.Msg) *typequeue_nats.Consumer[*TestMessage] {
	fc := &fakeConsumer{batches: [][]jetstream.Msg{msgs}}
	return &typequeue_nats.Consumer[*TestMessage]{
		Logger: logger,
		Stream: "ORDERS",
		JetStream: &fakeJetStream{
			ConsumerFn: func(stream, consumer string) (jetstream.Consumer, error) {
				assert.Equal(t, "ORDERS", stream)
				assert.Equal(t, "orders-worker", consumer)
				return fc, nil
			},
		},
	}
}

var testOpts = typequeue.ConsumerSQSOptions{
	TargetQueue:         "orders-worker",
	MaxNumberOfMessages: 10,
	WaitTimeSeconds:     1,
}

func TestConsumerConsumeSuccess(t *testing.T) {
	traceID := "test-trace-id"
	body, _ := json.Marshal(TestMessage{Message: "Hello, Consumer!"})
	msg := newFakeMsg(body, traceID, "$JS.ACK.ORDERS.orders-worker.1.1.1.0.0")

	logger := &TestLogger{}
	consumer := newTestConsumer(t, logger, msg)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go consumer.Consume(ctx, testOpts, func(received *TestMessage) error {
		assert.Equal(t, "Hello, Consumer!", received.Message)
		assert.Equal(t, traceID, *received.TraceID)
		assert.Equal(t, msg.reply, *received.ReceiptID)
		return nil
	})

	assert.Equal(t, "ack", msg.waitSettled(t))
	assert.Empty(t, logger.Errors(), "No errors should have been logged")
}

func TestConsumerConsumeProcessErrorNaks(t *testing.T) {
	body, _ := json.Marshal(TestMessage{Message: "Hello, Consumer!"})
	msg := newFakeMsg(body, "test-trace-id", "$JS.ACK.ORDERS.orders-worker.1.2.2.0.0")

	logger := &TestLogger{}
	consumer := newTestConsumer(t, logger, msg)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go consumer.Consume(ctx, testOpts, func(*TestMessage) error {
		return errors.New("process failure")
	})

	assert.Equal(t, "nak", msg.waitSettled(t))
	time.Sleep(10 * time.Millisecond) // let logs flush
	errs := logger.Errors()
	assert.Len(t, errs, 1)
	assert.Contains(t, errs[0], "process failure")
}

func TestConsumerConsumeBadPayloadTerms(t *testing.T) {
	msg := newFakeMsg([]byte("not json"), "test-trace-id", "$JS.ACK.ORDERS.orders-worker.1.3.3.0.0")

	logger := &TestLogger{}
	consumer := newTestConsumer(t, logger, msg)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go consumer.Consume(ctx, testOpts, func(*TestMessage) error {
		t.Error("processFunc should not be called for a bad payload")
		return nil
	})

	assert.Equal(t, "term", msg.waitSettled(t))
	assert.Contains(t, logger.Errors()[0], "failed to unmarshal")
}

func TestConsumerConsumeMissingTraceID(t *testing.T) {
	body, _ := json.Marshal(TestMessage{Message: "no trace"})
	msg := newFakeMsg(body, "", "$JS.ACK.ORDERS.orders-worker.1.4.4.0.0")

	consumer := newTestConsumer(t, &TestLogger{}, msg)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go consumer.Consume(ctx, testOpts, func(received *TestMessage) error {
		assert.Nil(t, received.TraceID)
		return nil
	})

	assert.Equal(t, "ack", msg.waitSettled(t))
}

func TestConsumerConsumeStopsOnContextCancel(t *testing.T) {
	consumer := newTestConsumer(t, &TestLogger{})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() {
		done <- consumer.Consume(ctx, testOpts, func(*TestMessage) error { return nil })
	}()

	cancel()
	select {
	case err := <-done:
		assert.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("Consume did not return after context cancel")
	}
}

func TestConsumerConsumeUnknownConsumer(t *testing.T) {
	consumer := &typequeue_nats.Consumer[*TestMessage]{
		Logger: &TestLogger{},
		Stream: "ORDERS",
		JetStream: &fakeJetStream{
			ConsumerFn: func(string, string) (jetstream.Consumer, error) {
				return nil, jetstream.ErrConsumerNotFound
			},
		},
	}

	err := consumer.Consume(context.Background(), testOpts, func(*TestMessage) error { return nil })
	assert.ErrorIs(t, err, jetstream.ErrConsumerNotFound)
}

func TestConsumerAckUnknownReceipt(t *testing.T) {
	consumer := &typequeue_nats.Consumer[*TestMessage]{Logger: &TestLogger{}}
	id := "nope"
	assert.Error(t, consumer.Ack(&id))
	assert.Error(t, consumer.Reject(&id))
}
