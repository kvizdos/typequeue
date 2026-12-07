package typequeue_nats

import (
	"context"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// TraceIDHeader is the NATS header used to propagate trace IDs,
// mirroring the "X-Trace-ID" SQS message attribute.
const TraceIDHeader = "X-Trace-ID"

// JetStreamAPI defines the subset of the jetstream.JetStream client methods that our code uses.
// A jetstream.JetStream (from jetstream.New(nc)) satisfies this interface.
type JetStreamAPI interface {
	PublishMsg(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error)
	Consumer(ctx context.Context, stream string, consumer string) (jetstream.Consumer, error)
}
