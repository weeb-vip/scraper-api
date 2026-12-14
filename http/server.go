package http

import (
	"context"
	"fmt"
	"github.com/99designs/gqlgen/graphql/playground"
	"github.com/go-chi/chi"
	"github.com/rs/cors"
	"github.com/weeb-vip/scraper-api/config"
	"github.com/weeb-vip/scraper-api/http/handlers"
	"github.com/weeb-vip/scraper-api/http/handlers/catalog"
	"github.com/weeb-vip/scraper-api/http/handlers/scrapes"
	"github.com/weeb-vip/scraper-api/http/middleware"
	"github.com/weeb-vip/scraper-api/internal/db"
	catalog_fields_repo "github.com/weeb-vip/scraper-api/internal/db/repositories/catalog_fields"
	scrape_progress_repo "github.com/weeb-vip/scraper-api/internal/db/repositories/scrape_progress"
	"github.com/weeb-vip/scraper-api/internal/eventbus"
	"github.com/weeb-vip/scraper-api/internal/kube"
	"github.com/weeb-vip/scraper-api/internal/logger"
	"github.com/weeb-vip/scraper-api/internal/services/catalog_fields"
	"github.com/weeb-vip/scraper-api/internal/services/scrape_jobs"
	"github.com/weeb-vip/scraper-api/internal/services/scrape_progress"
	"github.com/weeb-vip/scraper-api/metrics"
	"go.uber.org/zap"
	"log"
	"net/http"
	"strings"
	"time"
)

func SetupServer(cfg config.Config) *chi.Mux {

	router := chi.NewRouter()

	router.Use(cors.New(cors.Options{
		AllowedOrigins:   []string{"http://localhost:8081", "http://localhost:3000"},
		AllowCredentials: true,
		Debug:            false,
	}).Handler)

	router.Handle("/ui/playground", playground.Handler("GraphQL playground", "/graphql"))
	router.With(middleware.GzipRequestMiddleware, middleware.GzipMiddleware).Handle("/graphql", handlers.BuildRootHandler(cfg))
	router.Handle("/healthcheck", handlers.HealthCheckHandler())
	router.Handle("/metrics", metrics.NewPrometheusInstance().Handler())

	if cfg.ScrapeConfig.Enabled {
		// Before /api/scrapes: the admin panel's proxy forwards only that
		// prefix here, and the more specific mount wins.
		mountCatalog(router, cfg)
		mountScrapes(router, cfg)
	}

	return router
}

// mountScrapes adds the admin panel's scrape controls. A cluster it cannot
// reach is logged rather than fatal, so GraphQL keeps serving.
func mountScrapes(router *chi.Mux, conf config.Config) {
	cfg := conf.ScrapeConfig
	client, err := kube.NewClient()
	if err != nil {
		log.Printf("scrape triggers disabled: %v", err)
		return
	}
	svc := scrape_jobs.NewScrapeJobService(client, cfg.Namespace, scrape_jobs.Catalogue{
		ScraperCronJob:     cfg.ScraperCronJob,
		TVDBCronJob:        cfg.TVDBCronJob,
		AniListCronJob:     cfg.AniListCronJob,
		RunnableCronJobs:   splitList(cfg.RunnableCronJobs),
		ScraperCronJobs:    splitList(cfg.ScraperCronJobs),
		ProgressConfigMaps: splitList(cfg.ProgressConfigMaps),
	})
	var progress scrape_progress.ScrapeProgressServiceImpl
	if conf.ScrapeProgressConfig.Enabled {
		progress = startScrapeProgress(context.Background(), conf)
	}
	router.Mount("/api/scrapes", scrapes.Router(svc, progress))
}

// mountCatalog adds the catalog merge controls (field precedence, per-title
// provenance and locks) over the anime database.
func mountCatalog(router *chi.Mux, conf config.Config) {
	database := db.NewDatabase(conf.DBConfig)
	fields := catalog_fields.NewCatalogFieldsService(catalog_fields_repo.NewCatalogFieldsRepository(database))
	router.Mount("/api/scrapes/catalog", catalog.Router(fields))
}

// startScrapeProgress folds the scraper's item events into Postgres in the
// background, prunes old runs daily, and returns the service the routes read.
func startScrapeProgress(ctx context.Context, conf config.Config) scrape_progress.ScrapeProgressServiceImpl {
	pc := conf.ScrapeProgressConfig
	database := db.NewDatabase(conf.DBConfig)
	progress := scrape_progress.NewScrapeProgressService(scrape_progress_repo.NewScrapeProgressRepository(database))
	zlog := logger.Get()

	go eventbus.Consume(ctx, eventbus.ConsumerConfig{
		URL:      conf.NatsConfig.URL,
		Stream:   pc.Stream,
		Subject:  pc.Subject,
		Durable:  pc.Consumer,
		MaxAge:   7 * 24 * time.Hour,
		MaxBytes: 256 << 20, // as nats-streams sets it (weeb-argocd)
		Batch:    pc.Batch,
	}, func(ctx context.Context, payloads [][]byte) error {
		events, bad := scrape_progress.DecodeBatch(payloads)
		for _, err := range bad {
			zlog.Warn("dropping unreadable scrape event", zap.Error(err))
		}
		if err := progress.Apply(ctx, events); err != nil {
			return err
		}
		return nil
	})

	retention := time.Duration(max(pc.RetentionDays, 1)) * 24 * time.Hour
	go func() {
		ticker := time.NewTicker(24 * time.Hour)
		defer ticker.Stop()
		for {
			if n, err := progress.Prune(ctx, retention); err != nil {
				zlog.Warn("pruning scrape progress failed", zap.Error(err))
			} else if n > 0 {
				zlog.Info("pruned old scrape runs", zap.Int64("runs", n))
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()

	zlog.Info("scrape progress on",
		zap.String("stream", pc.Stream), zap.String("subject", pc.Subject), zap.String("consumer", pc.Consumer))
	return progress
}

func splitList(s string) []string {
	var out []string
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func StartServer() error {
	cfg := config.LoadConfigOrPanic()
	router := SetupServer(cfg)

	log.Printf("connect to http://localhost:%d/ for GraphQL playground", cfg.AppConfig.Port)

	return http.ListenAndServe(fmt.Sprintf(":%d", cfg.AppConfig.Port), router)
}
