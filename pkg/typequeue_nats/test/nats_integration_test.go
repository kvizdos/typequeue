package typequeue_nats_test

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kvizdos/typequeue/pkg/typequeue"
	"github.com/kvizdos/typequeue/pkg/typequeue_nats"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// createNATS starts a NATS server with JetStream enabled and returns a connected JetStream client.
func createNATS(t *testing.T, ctx context.Context) (testcontainers.Container, *nats.Conn, jetstream.JetStream) {
	t.Helper()
	container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        "nats:latest",
			Cmd:          []string{"-js"},
			ExposedPorts: []string{"4222/tcp"},
			WaitingFor:   wait.ForLog("Server is ready"),
		},
		Started: true,
	})
	require.NoError(t, err, "failed to start NATS container")

	host, err := container.Host(ctx)
	require.NoError(t, err)
	port, err := container.MappedPort(ctx, "4222")
	require.NoError(t, err)

	nc, err := nats.Connect(fmt.Sprintf("nats://%s:%s", host, port.Port()))
	require.NoError(t, err)

	js, err := jetstream.New(nc)
	require.NoError(t, err)

	_, err = js.CreateStream(ctx, jetstream.StreamConfig{
		Name:     "ORDERS",
		Subjects: []string{"orders.>"},
	})
	require.NoError(t, err)

	_, err = js.CreateOrUpdateConsumer(ctx, "ORDERS", jetstream.ConsumerConfig{
		Durable:   "orders-worker",
		AckPolicy: jetstream.AckExplicitPolicy,
		AckWait:   30 * time.Second,
	})
	require.NoError(t, err)

	return container, nc, js
}

func TestIntegrationNATSDispatchAndConsume(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	ctx := context.Background()
	container, nc, js := createNATS(t, ctx)
	defer container.Terminate(ctx)
	defer nc.Close()

	dispatcher := typequeue_nats.Dispatcher[*TestMessage]{JetStream: js}
	logger := &TestLogger{}
	consumer := typequeue_nats.Consumer[*TestMessage]{
		JetStream: js,
		Logger:    logger,
		Stream:    "ORDERS",
	}

	traceID := "test-trace-id"
	dispatchCtx := context.WithValue(ctx, "trace-id", traceID)
	_, err := dispatcher.Dispatch(dispatchCtx, &TestMessage{Message: "Hello, NATS!"}, "orders.created")
	require.NoError(t, err)

	consumeCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	received := make(chan *TestMessage, 1)
	go consumer.Consume(consumeCtx, typequeue.ConsumerSQSOptions{
		TargetQueue:         "orders-worker",
		MaxNumberOfMessages: 1,
		WaitTimeSeconds:     1,
	}, func(msg *TestMessage) error {
		received <- msg
		return nil
	})

	select {
	case msg := <-received:
		assert.Equal(t, "Hello, NATS!", msg.Message)
		assert.Equal(t, traceID, *msg.TraceID)
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for message consumption")
	}

	// The message should be acked: nothing pending on the consumer.
	assert.Eventually(t, func() bool {
		info, err := js.Consumer(ctx, "ORDERS", "orders-worker")
		if err != nil {
			return false
		}
		ci, err := info.Info(ctx)
		return err == nil && ci.NumAckPending == 0 && ci.NumPending == 0
	}, 5*time.Second, 50*time.Millisecond)
	assert.Empty(t, logger.Errors())
}

func TestIntegrationNATSRejectRedelivers(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	ctx := context.Background()
	container, nc, js := createNATS(t, ctx)
	defer container.Terminate(ctx)
	defer nc.Close()

	dispatcher := typequeue_nats.Dispatcher[*TestMessage]{JetStream: js}
	consumer := typequeue_nats.Consumer[*TestMessage]{
		JetStream: js,
		Logger:    &TestLogger{},
		Stream:    "ORDERS",
	}

	dispatchCtx := context.WithValue(ctx, "trace-id", "test-trace-id")
	_, err := dispatcher.Dispatch(dispatchCtx, &TestMessage{Message: "retry me"}, "orders.created")
	require.NoError(t, err)

	consumeCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var attempts atomic.Int32
	succeeded := make(chan struct{})
	go consumer.Consume(consumeCtx, typequeue.ConsumerSQSOptions{
		TargetQueue:         "orders-worker",
		MaxNumberOfMessages: 1,
		WaitTimeSeconds:     1,
	}, func(msg *TestMessage) error {
		if attempts.Add(1) == 1 {
			return fmt.Errorf("transient failure")
		}
		close(succeeded)
		return nil
	})

	select {
	case <-succeeded:
		assert.Equal(t, int32(2), attempts.Load(), "expected the rejected message to be redelivered once")
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for redelivery")
	}
}

func TestIntegrationNATSIdempotentDispatchDeduplicates(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	ctx := context.Background()
	container, nc, js := createNATS(t, ctx)
	defer container.Terminate(ctx)
	defer nc.Close()

	dispatcher := typequeue_nats.Dispatcher[*IdempotentMessage]{JetStream: js}
	dispatchCtx := context.WithValue(ctx, "trace-id", "test-trace-id")

	for i := 0; i < 3; i++ {
		msgID, err := dispatcher.Dispatch(dispatchCtx, &IdempotentMessage{Key: "order-123"}, "orders.created")
		require.NoError(t, err)
		assert.Equal(t, "order-123", *msgID)
	}

	stream, err := js.Stream(ctx, "ORDERS")
	require.NoError(t, err)
	info, err := stream.Info(ctx)
	require.NoError(t, err)
	assert.Equal(t, uint64(1), info.State.Msgs, "duplicate publishes should be dropped by JetStream")
}
