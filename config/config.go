package config

import (
	"github.com/jinzhu/configor"
)

type Config struct {
	AppConfig     AppConfig `env:"APP_CONFIG"`
	DBConfig      DBConfig
	DataDogConfig DataDogConfig
	TheTVDBConfig TheTVDBConfig `env:"THETVDB"`
	NatsConfig    NatsConfig
	ScrapeConfig  ScrapeConfig
	// ScrapeProgressConfig is the scraper's per-item progress events, read
	// from JetStream and kept in Postgres for the admin panel's run page.
	ScrapeProgressConfig ScrapeProgressConfig
}

// ScrapeProgressConfig: anime_scraper publishes an event per item it queues,
// starts, finishes or fails to scrape.runs.<run>.items; scraper-api folds them
// into scrape_run and scrape_run_item. Off by default, like the triggers.
type ScrapeProgressConfig struct {
	Enabled bool `default:"false" env:"SCRAPE_PROGRESS_ENABLED"`
	// Stream is created here, if missing, over Subject. ep names streams after
	// their subject; this one covers a wildcard, so it gets a plain name.
	Stream  string `default:"scrape-runs" env:"NATSSCRAPESTREAM"`
	Subject string `default:"scrape.runs.>" env:"NATSSCRAPESUBJECT"`
	// Consumer is the durable consumer every replica shares.
	Consumer string `default:"scraper-api-scrape-progress" env:"NATSSCRAPECONSUMER"`
	// Batch is how many events to fetch and fold in one transaction. A run
	// queues tens of thousands of items in its first seconds.
	Batch int `default:"1000" env:"SCRAPE_PROGRESS_BATCH"`
	// RetentionDays keeps a run's items this long after it was last updated.
	RetentionDays int `default:"30" env:"SCRAPE_PROGRESS_RETENTION_DAYS"`
}

// ScrapeConfig turns on the /api/scrapes routes, which start scrapes as
// Kubernetes Jobs. They carry no auth of their own: they are meant to be
// reached only through the admin panel's oauth2-proxy, never the gateway.
type ScrapeConfig struct {
	Enabled bool `default:"false" env:"SCRAPE_TRIGGERS_ENABLED"`
	// Namespace the CronJobs live in and Jobs are created in.
	Namespace string `default:"weeb" env:"POD_NAMESPACE"`
	// ScraperCronJob supplies the anime_scraper pod every MAL scrape runs in.
	ScraperCronJob string `default:"anime-scraper" env:"SCRAPE_SCRAPER_CRONJOB"`
	// TVDBCronJob is the TheTVDB sync a scrape request's TheTVDB source runs.
	TVDBCronJob string `default:"tvdb-sync" env:"SCRAPE_TVDB_CRONJOB"`
	// AniListCronJob is the scheduled AniList sync, for the one-AniList-sync-
	// at-a-time rule.
	AniListCronJob string `default:"anime-scraper-anilist-sync" env:"SCRAPE_ANILIST_CRONJOB"`
	// RunnableCronJobs may be run as-is from the admin panel (comma-separated).
	RunnableCronJobs string `default:"anime-scraper,anime-scraper-yearly,tvdb-sync" env:"SCRAPE_RUNNABLE_CRONJOBS"`
	// ScraperCronJobs crawl MAL; only one MAL scrape runs at a time (comma-separated).
	ScraperCronJobs string `default:"anime-scraper,anime-scraper-yearly" env:"SCRAPE_SCRAPER_CRONJOBS"`
	// ProgressConfigMaps are the ConfigMaps known to carry the scraper's
	// NATSURL: a Job that gets its env from one (whole, unprefixed) has it.
	// scraper-api cannot read ConfigMaps, so this says what they hold.
	ProgressConfigMaps string `default:"anime-scraper-configmap,anime-scraper-yearly-configmap,anime-scraper-anilist-sync-configmap" env:"SCRAPE_PROGRESS_CONFIGMAPS"`
}

type AppConfig struct {
	APPName string `default:"scraper-api"`
	Port    int    `env:"PORT" default:"3000"`
	Version string `default:"x.x.x" env:"VERSION"`
}

type DBConfig struct {
	Host     string `default:"localhost" env:"DBHOST"`
	DataBase string `default:"weeb" env:"DBNAME"`
	User     string `default:"weeb" env:"DBUSERNAME"`
	Password string `required:"true" env:"DBPASSWORD" default:"mysecretpassword"`
	Port     uint   `default:"3306" env:"DBPORT"`
	SSLMode  string `default:"disable" env:"DBSSL"`
}

type DataDogConfig struct {
	DD_AGENT_HOST string `env:"DD_AGENT_HOST" default:"localhost"`
	DD_AGENT_PORT int    `env:"DD_AGENT_PORT" default:"8125"`
}

type TheTVDBConfig struct {
	APIKey string `default:"" env:"API_KEY"`
	APIPIN string `default:"" env:"API_PIN"`
}

// NatsConfig is where scraper-api publishes its events.
type NatsConfig struct {
	URL string `default:"nats://localhost:4222" env:"NATSURL"`

	// Empty StreamName: this subject is produced here rather than by Debezium,
	// so nothing else declares a stream over it and the driver creates one from
	// the subject.
	StreamName string `env:"NATSSTREAMNAME"`

	ProducerSubject string `default:"image-sync" env:"NATSPRODUCERSUBJECT"`
}

func LoadConfigOrPanic() Config {
	var config = Config{}
	configor.Load(&config, "config/config.dev.json")

	return config
}
