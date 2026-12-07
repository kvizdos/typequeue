package typequeue_nats

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"github.com/kvizdos/typequeue/pkg/typequeue"
	"github.com/nats-io/nats.go"
)

// Dispatcher publishes messages to a NATS JetStream subject.
type Dispatcher[T typequeue.SQSAbleMessage] struct {
	JetStream JetStreamAPI
	// Optional: resolves the targetQueue passed to Dispatch
	// into the subject that will be published to
	// (e.g. to incorporate an environment prefix).
	GetTargetSubject func(string) (string, error)
}

// Dispatch publishes event to the targetQueue subject and returns the
// Nats-Msg-Id used for the publish (which JetStream also uses for de-duplication).
//
// JetStream has no per-message delay, so passing a non-zero withDelaySeconds returns an error.
func (p Dispatcher[T]) Dispatch(ctx context.Context, event T, targetQueue string, withDelaySeconds ...int64) (*string, error) {
	traceID, ok := ctx.Value("trace-id").(string)
	if !ok {
		return nil, fmt.Errorf("typequeue: missing trace-id")
	}

	if len(withDelaySeconds) > 0 && withDelaySeconds[0] > 0 {
		return nil, fmt.Errorf("typequeue: delayed dispatch is not supported by the NATS dispatcher")
	}

	subject := targetQueue
	if p.GetTargetSubject != nil {
		v, err := p.GetTargetSubject(targetQueue)
		if err != nil {
			return nil, fmt.Errorf("typequeue: failed to get target subject: %v", err)
		}
		subject = v
	}

	// Marshal the event to JSON
	messageBody, err := json.Marshal(event)
	if err != nil {
		return nil, fmt.Errorf("typequeue: failed to marshal event: %v", err)
	}

	msgID := uuid.NewString()
	msg := nats.NewMsg(subject)
	msg.Data = messageBody
	msg.Header.Set(TraceIDHeader, traceID)
	msg.Header.Set(nats.MsgIdHdr, msgID)

	if _, err := p.JetStream.PublishMsg(ctx, msg); err != nil {
		return nil, fmt.Errorf("typequeue: failed to dispatch event to NATS: %v", err)
	}

	return &msgID, nil
}
