package typequeue_nats_test

import (
	"context"
	"fmt"
	"log"
	"sync"
	"testing"
	"time"

	"github.com/kvizdos/typequeue/pkg/typequeue"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// TestMessage is a simple implementation of the SQSAbleMessage interface for testing.
type TestMessage struct {
	typequeue.SQSAble
	Message string `json:"msg"`
}

type TestLogger struct {
	DebugLogs []string
	ErrorLogs []string
	mutex     sync.Mutex
}

func (l *TestLogger) Panicf(format string, v ...any) {
	panic(fmt.Sprintf(format, v...))
}

func (l *TestLogger) Errorf(format string, v ...any) {
	l.mutex.Lock()
	defer l.mutex.Unlock()
	l.ErrorLogs = append(l.ErrorLogs, fmt.Sprintf(format, v...))
	log.Printf("Error -- %s", fmt.Sprintf(format, v...))
}

func (l *TestLogger) Debugf(format string, v ...any) {
	l.mutex.Lock()
	defer l.mutex.Unlock()
	l.DebugLogs = append(l.DebugLogs, fmt.Sprintf(format, v...))
	log.Printf("Debug -- %s", fmt.Sprintf(format, v...))
}

func (l *TestLogger) Errors() []string {
	l.mutex.Lock()
	defer l.mutex.Unlock()
	return append([]string{}, l.ErrorLogs...)
}

// fakeJetStream implements just enough of the JetStream API for our tests.
type fakeJetStream struct {
	PublishMsgFn func(*nats.Msg) (*jetstream.PubAck, error)
	ConsumerFn   func(stream, consumer string) (jetstream.Consumer, error)
}

func (f *fakeJetStream) PublishMsg(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	return f.PublishMsgFn(msg)
}

func (f *fakeJetStream) Consumer(ctx context.Context, stream string, consumer string) (jetstream.Consumer, error) {
	return f.ConsumerFn(stream, consumer)
}

// fakeConsumer hands out each queued batch once, then empty batches.
type fakeConsumer struct {
	jetstream.Consumer // unimplemented methods panic

	mu      sync.Mutex
	batches [][]jetstream.Msg
}

func (f *fakeConsumer) Fetch(batch int, opts ...jetstream.FetchOpt) (jetstream.MessageBatch, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var msgs []jetstream.Msg
	if len(f.batches) > 0 {
		msgs = f.batches[0]
		f.batches = f.batches[1:]
	} else {
		time.Sleep(10 * time.Millisecond)
	}
	ch := make(chan jetstream.Msg, len(msgs))
	for _, m := range msgs {
		ch <- m
	}
	close(ch)
	return &fakeBatch{ch: ch}, nil
}

type fakeBatch struct {
	ch chan jetstream.Msg
}

func (b *fakeBatch) Messages() <-chan jetstream.Msg { return b.ch }
func (b *fakeBatch) Error() error                   { return nil }

// fakeMsg records how it was settled.
type fakeMsg struct {
	jetstream.Msg // unimplemented methods panic

	data    []byte
	headers nats.Header
	reply   string

	mu      sync.Mutex
	settled string
	done    chan struct{}
}

func newFakeMsg(data []byte, traceID string, reply string) *fakeMsg {
	h := nats.Header{}
	if traceID != "" {
		h.Set("X-Trace-ID", traceID)
	}
	return &fakeMsg{data: data, headers: h, reply: reply, done: make(chan struct{})}
}

func (m *fakeMsg) Data() []byte         { return m.data }
func (m *fakeMsg) Headers() nats.Header { return m.headers }
func (m *fakeMsg) Reply() string        { return m.reply }
func (m *fakeMsg) Ack() error           { return m.settle("ack") }
func (m *fakeMsg) Nak() error           { return m.settle("nak") }
func (m *fakeMsg) Term() error          { return m.settle("term") }

func (m *fakeMsg) settle(how string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.settled != "" {
		return fmt.Errorf("already settled: %s", m.settled)
	}
	m.settled = how
	close(m.done)
	return nil
}

func (m *fakeMsg) waitSettled(t *testing.T) string {
	t.Helper()
	select {
	case <-m.done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for message to be settled")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.settled
}
