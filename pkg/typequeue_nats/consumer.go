package typequeue_nats

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/kvizdos/typequeue/pkg/typequeue"
	"github.com/nats-io/nats.go/jetstream"
)

// Consumer consumes messages from an existing JetStream pull consumer.
//
// ConsumerSQSOptions are interpreted as:
//   - TargetQueue: the durable consumer name (on Stream)
//   - MaxNumberOfMessages: the Fetch batch size
//   - WaitTimeSeconds: the Fetch max wait
//
// Successfully processed messages are Ack'd, failed messages are Nak'd
// (redelivered), and messages that cannot be unmarshaled are Term'd.
type Consumer[T typequeue.SQSAbleMessage] struct {
	JetStream JetStreamAPI

	Logger typequeue.Logger

	// The JetStream stream that the consumer belongs to.
	Stream string

	// Optional: resolves opts.TargetQueue into the consumer name.
	GetTargetConsumer func(string) (string, error)

	// In-flight messages keyed by receipt ID (the message's reply subject).
	pending sync.Map
}

func (m *Consumer[T]) Ack(receiptID *string) error {
	m.Logger.Debugf("typequeue: acknowledging %s", *receiptID)
	msg, ok := m.pending.LoadAndDelete(*receiptID)
	if !ok {
		return fmt.Errorf("typequeue: unknown receipt id %s", *receiptID)
	}
	return msg.(jetstream.Msg).Ack()
}

func (m *Consumer[T]) Reject(messageID *string) error {
	m.Logger.Debugf("typequeue: rejecting %s", *messageID)
	msg, ok := m.pending.LoadAndDelete(*messageID)
	if !ok {
		return fmt.Errorf("typequeue: unknown message id %s", *messageID)
	}
	return msg.(jetstream.Msg).Nak()
}

// Consume fetches messages from the JetStream consumer until ctx is done.
func (m *Consumer[T]) Consume(ctx context.Context, opts typequeue.ConsumerSQSOptions, processFunc typequeue.TypeQueueProcessingFunc[T]) error {
	consumerName := opts.TargetQueue
	if m.GetTargetConsumer != nil {
		v, err := m.GetTargetConsumer(opts.TargetQueue)
		if err != nil {
			return fmt.Errorf("typequeue: failed to get target consumer: %w", err)
		}
		consumerName = v
	}

	cons, err := m.JetStream.Consumer(ctx, m.Stream, consumerName)
	if err != nil {
		return fmt.Errorf("typequeue: failed to get consumer %s on stream %s: %w", consumerName, m.Stream, err)
	}

	batchSize := int(opts.MaxNumberOfMessages)
	if batchSize < 1 {
		batchSize = 1
	}
	fetchOpts := []jetstream.FetchOpt{}
	if opts.WaitTimeSeconds > 0 {
		fetchOpts = append(fetchOpts, jetstream.FetchMaxWait(time.Duration(opts.WaitTimeSeconds)*time.Second))
	}

	var wg sync.WaitGroup

	for {
		// Check if the context is done.
		select {
		case <-ctx.Done():
			return nil
		default:
			// continue
		}

		batch, err := cons.Fetch(batchSize, fetchOpts...)
		if err != nil {
			m.Logger.Errorf("typequeue: failed to receive messages: %v", err)
			// Avoid a hot loop on persistent errors (e.g. lost connection).
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(time.Second):
			}
			continue
		}

		for msg := range batch.Messages() {
			var unmarshaled T
			if err := json.Unmarshal(msg.Data(), &unmarshaled); err != nil {
				m.Logger.Errorf("typequeue: failed to unmarshal message: %s, error: %v", string(msg.Data()), err)
				// It will never unmarshal, so don't redeliver it.
				if err := msg.Term(); err != nil {
					m.Logger.Errorf("typequeue: failed to terminate message: %v", err)
				}
				continue
			}

			receiptID := msg.Reply()
			m.pending.Store(receiptID, msg)
			unmarshaled.SetReceiptID(&receiptID)
			if traceID := msg.Headers().Get(TraceIDHeader); traceID != "" {
				unmarshaled.SetTraceID(&traceID)
			}

			// Run the process function in a goroutine
			wg.Add(1)
			go func(msg T, msgId *string) {
				defer wg.Done()

				err := processFunc(msg)

				if err != nil {
					m.Logger.Errorf("typequeue: error processing message: %s", err.Error())
					if err := m.Reject(msgId); err != nil {
						m.Logger.Errorf("typequeue: failed to reject message (%s): %s", *msgId, err.Error())
					}
					return
				}

				err = m.Ack(msg.GetReceiptID())
				if err != nil {
					m.Logger.Errorf("typequeue: failed to acknowledge message (%s): %s", *msgId, err.Error())
				}
			}(unmarshaled, &receiptID)
		}

		if err := batch.Error(); err != nil {
			m.Logger.Errorf("typequeue: error while fetching messages: %v", err)
		}

		wg.Wait()
	}
}
