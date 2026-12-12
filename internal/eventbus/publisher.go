package eventbus

import (
	"context"

	"github.com/ThatCatDev/ep/v2/drivers"
	epNats "github.com/ThatCatDev/ep/v2/drivers/nats"
	"github.com/weeb-vip/scraper-api/config"
)

// Publish sends one encoded event to the configured NATS subject.
type Publish func(ctx context.Context, value []byte) error

// New builds the NATS producer and returns it with a close.
//
// The caller owns the returned close. Note that a handler builder must NOT
// defer it: BuildRootHandler returns an http.Handler and runs once at startup,
// so deferring there closes the driver before the first request.
func New(conf config.Config) (Publish, func()) {
	driver := epNats.NewNatsDriver(&epNats.Config{
		URL:        conf.NatsConfig.URL,
		StreamName: conf.NatsConfig.StreamName,
	})

	return natsPublish(driver, conf.NatsConfig.ProducerSubject), func() { _ = driver.Close() }
}

func natsPublish(driver drivers.Driver[*epNats.Message], subject string) Publish {
	return func(ctx context.Context, value []byte) error {
		return driver.Produce(ctx, subject, &epNats.Message{Data: value})
	}
}
