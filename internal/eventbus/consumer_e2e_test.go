package eventbus_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"
	"github.com/weeb-vip/scraper-api/internal/db"
	repo "github.com/weeb-vip/scraper-api/internal/db/repositories/scrape_progress"
	"github.com/weeb-vip/scraper-api/internal/eventbus"
	"github.com/weeb-vip/scraper-api/internal/services/scrape_progress"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Publishes a run's startup burst to a JetStream and times the consumer
// folding it into Postgres. Needs SCRAPE_PROGRESS_E2E_NATS (a NATS URL with
// JetStream) and SCRAPE_PROGRESS_E2E_DSN (a migrated database).
func TestConsumeBurst(t *testing.T) {
	url, dsn := os.Getenv("SCRAPE_PROGRESS_E2E_NATS"), os.Getenv("SCRAPE_PROGRESS_E2E_DSN")
	if url == "" || dsn == "" {
		t.Skip("SCRAPE_PROGRESS_E2E_NATS / SCRAPE_PROGRESS_E2E_DSN not set")
	}
	const items = 80_000
	run := fmt.Sprintf("scrape-e2e-%d", time.Now().Unix())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	gdb, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	svc := scrape_progress.NewScrapeProgressService(repo.NewScrapeProgressRepository(&db.DB{DB: gdb}))

	cfg := eventbus.ConsumerConfig{URL: url, Stream: "scrape-runs-e2e", Subject: "scrape.e2e.>", Durable: "e2e", MaxAge: time.Hour, MaxBytes: 1 << 30}
	nc, err := nats.Connect(url)
	require.NoError(t, err)
	defer nc.Close()
	js, err := jetstream.New(nc)
	require.NoError(t, err)
	_ = js.DeleteStream(ctx, cfg.Stream)
	_, err = js.CreateStream(ctx, jetstream.StreamConfig{Name: cfg.Stream, Subjects: []string{cfg.Subject}, Duplicates: 2 * time.Minute})
	require.NoError(t, err)

	// Publish the burst first, as a backlog, then time the drain.
	seq := 0
	publish := func(ev map[string]any) {
		seq++
		ev["v"], ev["run"], ev["seq"], ev["ts"] = 1, run, seq, time.Now().UnixMilli()
		b, _ := json.Marshal(ev)
		msg := nats.NewMsg("scrape.e2e." + run + ".items")
		msg.Data = b
		msg.Header.Set(nats.MsgIdHdr, fmt.Sprintf("%s-%d", run, seq))
		_, err := js.PublishMsgAsync(msg)
		require.NoError(t, err)
	}
	publish(map[string]any{"ev": "run.started", "workers": 8})
	for i := 1; i <= items; i++ {
		publish(map[string]any{"ev": "item.queued", "id": fmt.Sprintf("manga:%d", i), "kind": "manga", "label": fmt.Sprintf("Manga %d", i), "url": fmt.Sprintf("https://myanimelist.net/manga/%d", i), "maxAttempts": 4})
	}
	for i := 1; i <= 2000; i++ {
		publish(map[string]any{"ev": "item.started", "id": fmt.Sprintf("manga:%d", i), "attempt": 1, "worker": i % 8})
		publish(map[string]any{"ev": "item.finished", "id": fmt.Sprintf("manga:%d", i), "attempt": 1, "outcome": "ok", "ms": 1500})
	}
	select {
	case <-js.PublishAsyncComplete():
	case <-time.After(time.Minute):
		t.Fatal("publishing timed out")
	}
	total := int64(seq)

	var folded atomic.Int64
	start := time.Now()
	go eventbus.Consume(ctx, cfg, func(ctx context.Context, payloads [][]byte) error {
		events, _ := scrape_progress.DecodeBatch(payloads)
		if err := svc.Apply(ctx, events); err != nil {
			return err
		}
		folded.Add(int64(len(payloads)))
		return nil
	})
	for folded.Load() < total {
		require.Less(t, time.Since(start), 5*time.Minute, "folded %d of %d", folded.Load(), total)
		time.Sleep(50 * time.Millisecond)
	}
	took := time.Since(start)
	t.Logf("consumed %d events in %s = %.0f events/s", total, took.Round(time.Millisecond), float64(total)/took.Seconds())

	var n int64
	require.NoError(t, gdb.Table("scrape_run_item").Where("run_name = ?", run).Count(&n).Error)
	require.Equal(t, int64(items), n)
	require.NoError(t, gdb.Exec("DELETE FROM scrape_run WHERE name = ?", run).Error)
	_ = js.DeleteStream(context.Background(), cfg.Stream)
}
