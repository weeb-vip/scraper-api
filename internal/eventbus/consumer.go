package eventbus

import (
	"context"
	"errors"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/weeb-vip/scraper-api/internal/logger"
	"go.uber.org/zap"
)

// ConsumerConfig is one durable JetStream consumer over a stream this
// service owns.
type ConsumerConfig struct {
	URL     string
	Stream  string
	Subject string
	Durable string
	// MaxAge and MaxBytes bound the stream when this creates it. The
	// nats-streams chart applies the same limits to an existing one.
	MaxAge   time.Duration
	MaxBytes int64
	// Batch is how many messages to fold at once (default 1000). Larger
	// batches mean fewer transactions: the fold keeps up with thousands of
	// events a second this way.
	Batch int
}

// Handle processes a batch of message payloads. An error leaves the whole
// batch to be redelivered, so a Handle should skip (and log) a message it can
// never process rather than fail on it.
type Handle func(ctx context.Context, payloads [][]byte) error

// Consume reads the stream until ctx ends, reconnecting after failures. It
// creates the stream if it does not exist: the scraper publishes to it, and
// JetStream refuses a publish with no stream over its subject.
func Consume(ctx context.Context, cfg ConsumerConfig, handle Handle) {
	log := logger.FromCtx(ctx).With(zap.String("stream", cfg.Stream), zap.String("consumer", cfg.Durable))
	backoff := time.Second
	for ctx.Err() == nil {
		err := consumeOnce(ctx, cfg, handle, func() { backoff = time.Second })
		if ctx.Err() != nil {
			return
		}
		log.Warn("scrape progress consumer stopped, restarting", zap.Error(err), zap.Duration("in", backoff))
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, time.Minute)
	}
}

func consumeOnce(ctx context.Context, cfg ConsumerConfig, handle Handle, healthy func()) error {
	nc, err := nats.Connect(cfg.URL, nats.Name("scraper-api-scrape-progress"), nats.MaxReconnects(-1))
	if err != nil {
		return err
	}
	defer nc.Close()
	js, err := jetstream.New(nc)
	if err != nil {
		return err
	}
	stream, err := ensureStream(ctx, js, cfg)
	if err != nil {
		return err
	}
	batch := cfg.Batch
	if batch <= 0 {
		batch = 1000
	}
	cons, err := stream.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{
		Durable:       cfg.Durable,
		FilterSubject: cfg.Subject,
		AckPolicy:     jetstream.AckExplicitPolicy,
		DeliverPolicy: jetstream.DeliverAllPolicy,
		AckWait:       time.Minute,
		MaxAckPending: max(5000, 2*batch),
	})
	if err != nil {
		return err
	}
	for ctx.Err() == nil {
		msgs, err := cons.Fetch(batch, jetstream.FetchMaxWait(2*time.Second))
		if err != nil {
			return err
		}
		var got []jetstream.Msg
		for m := range msgs.Messages() {
			got = append(got, m)
		}
		if err := msgs.Error(); err != nil && !errors.Is(err, nats.ErrTimeout) {
			return err
		}
		if len(got) == 0 {
			continue
		}
		healthy()
		payloads := make([][]byte, len(got))
		for i, m := range got {
			payloads[i] = m.Data()
		}
		if err := handle(ctx, payloads); err == nil {
			for _, m := range got {
				_ = m.Ack()
			}
		} else {
			logger.FromCtx(ctx).Warn("scrape progress batch failed, will redeliver", zap.Error(err), zap.Int("messages", len(got)))
			for _, m := range got {
				_ = m.NakWithDelay(5 * time.Second)
			}
		}
	}
	return ctx.Err()
}

func ensureStream(ctx context.Context, js jetstream.JetStream, cfg ConsumerConfig) (jetstream.Stream, error) {
	stream, err := js.Stream(ctx, cfg.Stream)
	if err == nil {
		return stream, nil
	}
	if !errors.Is(err, jetstream.ErrStreamNotFound) {
		return nil, err
	}
	return js.CreateStream(ctx, jetstream.StreamConfig{
		Name:      cfg.Stream,
		Subjects:  []string{cfg.Subject},
		Retention: jetstream.LimitsPolicy,
		Storage:   jetstream.FileStorage,
		Discard:   jetstream.DiscardOld,
		MaxAge:    cfg.MaxAge,
		MaxBytes:  cfg.MaxBytes,
		// The scraper sets Nats-Msg-Id to <run>-<seq>, so a publish retried
		// after a lost ack is stored once.
		Duplicates: 2 * time.Minute,
	})
}
