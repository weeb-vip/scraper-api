package http

import (
	"fmt"
	"github.com/99designs/gqlgen/graphql/playground"
	"github.com/go-chi/chi"
	"github.com/rs/cors"
	"github.com/weeb-vip/scraper-api/config"
	"github.com/weeb-vip/scraper-api/http/handlers"
	"github.com/weeb-vip/scraper-api/http/handlers/scrapes"
	"github.com/weeb-vip/scraper-api/http/middleware"
	"github.com/weeb-vip/scraper-api/internal/kube"
	"github.com/weeb-vip/scraper-api/internal/services/scrape_jobs"
	"github.com/weeb-vip/scraper-api/metrics"
	"log"
	"net/http"
	"strings"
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
		mountScrapes(router, cfg.ScrapeConfig)
	}

	return router
}

// mountScrapes adds the admin panel's scrape controls. A cluster it cannot
// reach is logged rather than fatal, so GraphQL keeps serving.
func mountScrapes(router *chi.Mux, cfg config.ScrapeConfig) {
	client, err := kube.NewClient()
	if err != nil {
		log.Printf("scrape triggers disabled: %v", err)
		return
	}
	svc := scrape_jobs.NewScrapeJobService(client, cfg.Namespace, scrape_jobs.Catalogue{
		ScraperCronJob:   cfg.ScraperCronJob,
		RunnableCronJobs: splitList(cfg.RunnableCronJobs),
		ScraperCronJobs:  splitList(cfg.ScraperCronJobs),
	})
	router.Mount("/api/scrapes", scrapes.Router(svc))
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
