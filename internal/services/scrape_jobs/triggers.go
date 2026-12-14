package scrape_jobs

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Kind names a type of scrape the admin panel can start.
type Kind string

const (
	// KindSeasonal scrapes one MAL season, e.g. WINTER_2027.
	KindSeasonal Kind = "seasonal"
	// KindYear re-scrapes every anime the catalogue holds for one year.
	KindYear Kind = "year"
	// KindAnime re-scrapes anime pages: all, only new ones, or chosen titles.
	KindAnime Kind = "anime"
	// KindManga re-scrapes manga pages: all, or chosen titles.
	KindManga Kind = "manga"
	// KindCollect walks MAL's index for links to scrape later.
	KindCollect Kind = "collect"
	// KindCronJob runs one of the scheduled CronJobs now, unchanged.
	KindCronJob Kind = "cronjob"
	// KindItems re-runs chosen pages of any kind -- anime, cast and episode
	// lists, characters, voice actors, manga -- with the data they were first
	// queued with: the retry of a run's failed items (scraper `items`).
	KindItems Kind = "items"
	// KindAniList syncs titles from AniList's API into the catalogue (the Go
	// scraper's `sync anilist`); it does not touch MAL.
	KindAniList Kind = "anilist"
	// KindMangaDex matches MangaDex manga to our works (`sync mangadex`); it
	// never creates a title. Started only through a scrape request.
	KindMangaDex Kind = "mangadex"
	// KindTVDB runs the TheTVDB sync CronJob's command (scraper-api's own
	// `sync`), optionally with --derive-all. Started only through a request.
	KindTVDB Kind = "tvdb"
	// KindMangaUpdates refreshes the MangaUpdates series sync mangadex tied
	// to our works (`sync mangaupdates`). Started only through a scrape request.
	KindMangaUpdates Kind = "mangaupdates"
)

// AniListMode is which titles an AniList sync fetches.
type AniListMode string

const (
	// AniListSeason syncs one season's anime.
	AniListSeason AniListMode = "season"
	// AniListIDs syncs chosen AniList ids.
	AniListIDs AniListMode = "ids"
	// AniListUpdated syncs what AniList changed in a recent window.
	AniListUpdated AniListMode = "updated"
	// AniListYear syncs the titles that started in Year (--year).
	AniListYear AniListMode = "year"
	// AniListAll walks AniList's whole catalogue of the kind (--all).
	AniListAll AniListMode = "all"
	// AniListFromCatalog looks up our own MAL ids on AniList (--from-catalog):
	// only titles not yet matched, unless IncludeMatched.
	AniListFromCatalog AniListMode = "fromCatalog"
)

// Scope narrows an anime or manga re-scrape.
type Scope string

const (
	ScopeAll    Scope = "all"
	ScopeNew    Scope = "new"
	ScopeTitles Scope = "titles"
)

// The scraper's --data values. "main" (metadata and seasons) is always
// scraped; the others are the expensive extra crawls.
var dataTypes = map[string]bool{"main": true, "characters": true, "episodes": true}

// mangaDataTypes are the --data values a manga scrape takes: a manga page
// queues a characters crawl and nothing else.
var mangaDataTypes = map[string]bool{"main": true, "characters": true}

var seasons = map[string]bool{"WINTER": true, "SPRING": true, "SUMMER": true, "FALL": true}

const (
	// nodeScraperEntrypoint is the Node scraper's script (weeb-vip/anime_scraper).
	nodeScraperEntrypoint = "/usr/src/app/main.js"
	// goScraperImage is the Go port's image name (weeb-vip/anime-scraper-go).
	goScraperImage = "anime-scraper-go"
	maxTitles      = 200
	maxConcurrency = 5
	maxDays        = 365
	maxMangaPages  = 1700
	// maxSyncLimit caps an AniList sync's --limit: at 25 requests a minute
	// and 50 titles a page, even this many takes an hour or so.
	maxSyncLimit = 50000
	maxSyncHours = maxDays * 24
)

// The years a season or year scope takes: see checkYear.
const (
	minYear       = 1917
	maxYearsAhead = 2
)

// ErrInvalidTrigger wraps every validation failure, so the HTTP layer can tell
// a bad request from a cluster error.
var ErrInvalidTrigger = errors.New("invalid trigger")

// TriggerRequest is what the admin panel sends. Which fields matter depends on
// Kind; the rest are ignored.
type TriggerRequest struct {
	Kind Kind `json:"kind"`

	// seasonal
	Season string `json:"season,omitempty"`
	// seasonal, year
	Year int `json:"year,omitempty"`

	// anime, manga
	Scope Scope `json:"scope,omitempty"`
	// anime with scope new: only anime added in the last Days days (0 = all new)
	Days int `json:"days,omitempty"`
	// anime and manga with scope titles: MAL URLs or bare MAL IDs
	Titles []string `json:"titles,omitempty"`

	// seasonal, year, anime, items: which extra crawls to run (empty = all).
	// manga: main and characters only (manga have no episodes).
	Data []string `json:"data,omitempty"`

	// collect: "anime" or "manga"
	Target string `json:"target,omitempty"`
	// collect manga: ranking pages to walk (0 = the scraper's default)
	Pages int `json:"pages,omitempty"`

	// cronjob: which CronJob to run
	CronJob string `json:"cronJob,omitempty"`

	// items: one per page, each a MAL URL or a JSON object with the url and
	// the data the scraper first queued it with (see the scraper's `items`).
	Items []string `json:"items,omitempty"`

	// RetryOf names the run whose failed items this one re-runs, for the
	// run's summary line.
	RetryOf string `json:"retryOf,omitempty"`

	// anilist: which titles (season, ids, updated, all or fromCatalog).
	// season uses Season and Year; ids uses Titles (AniList ids or URLs);
	// updated uses UpdatedSince; fromCatalog uses IncludeMatched.
	// Target is anime or manga (empty = anime).
	Mode AniListMode `json:"mode,omitempty"`
	// anilist updated: a window back from now, "7d" or "12h".
	UpdatedSince string `json:"updatedSince,omitempty"`
	// anilist: fetch and map but write nothing; the plan goes to the log.
	DryRun bool `json:"dryRun,omitempty"`
	// anilist: sync at most this many titles (0 = no cap).
	Limit int `json:"limit,omitempty"`
	// anilist fromCatalog: every MAL id of ours, matched to AniList or not.
	IncludeMatched bool `json:"includeMatched,omitempty"`

	// Puppeteer concurrency; defaults to 1, which is what the scheduled
	// jobs use to stay under MAL's rate limit.
	Concurrency int `json:"concurrency,omitempty"`

	// Start even when another scrape is already running.
	Force bool `json:"force,omitempty"`
}

// JobPlan is a validated trigger: which CronJob to copy the pod from, and what
// to run in it instead of the CronJob's own command.
type JobPlan struct {
	Kind Kind
	// BaseCronJob is the CronJob whose job template (image, env, resources)
	// the new Job copies.
	BaseCronJob string
	// Command and Args replace the container's; both nil keeps the CronJob's.
	Command []string
	Args    []string
	// ExtraArgs are added after the CronJob's own args (Command and Args nil).
	ExtraArgs []string
	// Steps, with ScraperCLI, are several scraper CLI runs one after another
	// in one pod (each must succeed for the next to start); Args is unused.
	Steps [][]string
	// ScraperCLI means Args are scraper CLI arguments (subcommand first), to
	// run with whichever scraper the CronJob's image holds.
	ScraperCLI bool
	// Summary is a one-line description shown in the run list.
	Summary string
	// Source and Note, for a scrape request's run: the registry source
	// that planned it, and what its scope does there.
	Source string
	Note   string
	// Scraper marks a run that crawls MAL, which only one should do at a time.
	Scraper bool
	// GoOnly: Args exist only in the Go scraper's CLI, so the run is refused
	// when the CronJob's image is the Node scraper.
	GoOnly bool
}

// Catalogue holds the CronJob names triggers are built on.
type Catalogue struct {
	// ScraperCronJob supplies the anime_scraper pod for every MAL scrape.
	ScraperCronJob string
	// TVDBCronJob is the TheTVDB sync, which the TheTVDB source runs.
	TVDBCronJob string
	// AniListCronJob is the scheduled AniList sync: an AniList run waits for
	// its Jobs, and running it as-is waits for AniList runs.
	AniListCronJob string
	// RunnableCronJobs may be started as-is with KindCronJob.
	RunnableCronJobs []string
	// ScraperCronJobs are the CronJobs that crawl MAL, for the one-at-a-time rule.
	ScraperCronJobs []string
	// ProgressConfigMaps are the ConfigMaps known to carry NATSURL, for a
	// run's reportsProgress (this service cannot read them).
	ProgressConfigMaps []string
	// Now is injectable for tests.
	Now func() time.Time
}

// Plan validates req and turns it into a JobPlan.
func (c Catalogue) Plan(req TriggerRequest) (JobPlan, error) {
	plan, err := c.plan(req)
	if err != nil || req.RetryOf == "" {
		return plan, err
	}
	if !runNamePattern.MatchString(req.RetryOf) {
		return JobPlan{}, invalid("retryOf must be a run name")
	}
	plan.Summary = "Retry of " + req.RetryOf + ": " + plan.Summary
	return plan, nil
}

var runNamePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

func (c Catalogue) plan(req TriggerRequest) (JobPlan, error) {
	switch req.Kind {
	case KindItems:
		return c.planItems(req)
	case KindSeasonal:
		return c.planSeasonal(req)
	case KindYear:
		return c.planYear(req)
	case KindAnime:
		return c.planAnime(req)
	case KindManga:
		return c.planManga(req)
	case KindCollect:
		return c.planCollect(req)
	case KindCronJob:
		return c.planCronJob(req)
	case KindAniList:
		return c.planAniList(req)
	default:
		return JobPlan{}, invalid("unknown kind %q", req.Kind)
	}
}

func (c Catalogue) planSeasonal(req TriggerRequest) (JobPlan, error) {
	season := strings.ToUpper(strings.TrimSpace(req.Season))
	if !seasons[season] {
		return JobPlan{}, invalid("season must be one of WINTER, SPRING, SUMMER, FALL")
	}
	if err := c.checkYear(req.Year); err != nil {
		return JobPlan{}, err
	}
	wanted, err := normalizeData(req.Data)
	if err != nil {
		return JobPlan{}, err
	}
	data := dataFlag(wanted)
	concurrency, err := concurrencyFlag(req.Concurrency)
	if err != nil {
		return JobPlan{}, err
	}
	seasonYear := fmt.Sprintf("%s_%d", season, req.Year)
	args := []string{"seasonal", "--season", seasonYear, "--headless", "--limit", concurrency}
	args = append(args, data...)

	return c.scraperPlan(KindSeasonal, args, "Season "+seasonYear+describeData(wanted)), nil
}

func (c Catalogue) planYear(req TriggerRequest) (JobPlan, error) {
	if err := c.checkYear(req.Year); err != nil {
		return JobPlan{}, err
	}
	wanted, err := normalizeData(req.Data)
	if err != nil {
		return JobPlan{}, err
	}
	data := dataFlag(wanted)
	concurrency, err := concurrencyFlag(req.Concurrency)
	if err != nil {
		return JobPlan{}, err
	}
	args := []string{"year", strconv.Itoa(req.Year), "--headless", "--limit", concurrency}
	args = append(args, data...)

	return c.scraperPlan(KindYear, args, fmt.Sprintf("Year %d%s", req.Year, describeData(wanted))), nil
}

func (c Catalogue) planAnime(req TriggerRequest) (JobPlan, error) {
	wanted, err := normalizeData(req.Data)
	if err != nil {
		return JobPlan{}, err
	}
	data := dataFlag(wanted)
	concurrency, err := concurrencyFlag(req.Concurrency)
	if err != nil {
		return JobPlan{}, err
	}
	args := []string{"scrape", "--site", "myanimelist", "--headless", "--limit", concurrency}
	var summary string

	switch req.Scope {
	case ScopeAll:
		summary = "All anime"
	case ScopeNew:
		if req.Days < 0 || req.Days > maxDays {
			return JobPlan{}, invalid("days must be between 0 and %d", maxDays)
		}
		args = append(args, "--new")
		summary = "New anime"
		if req.Days > 0 {
			args = append(args, "--days", strconv.Itoa(req.Days))
			summary = fmt.Sprintf("Anime added in the last %d days", req.Days)
		}
	case ScopeTitles:
		urls, err := malURLs("anime", req.Titles)
		if err != nil {
			return JobPlan{}, err
		}
		// Options come before the URLs so commander cannot read a URL as an
		// option's value.
		args = append(args, data...)
		data = nil
		args = append(args, urls...)
		summary = describeTitles("anime", urls)
	default:
		return JobPlan{}, invalid("scope must be all, new or titles")
	}
	args = append(args, data...)

	return c.scraperPlan(KindAnime, args, summary+describeData(wanted)), nil
}

func (c Catalogue) planManga(req TriggerRequest) (JobPlan, error) {
	wanted, err := normalizeMangaData(req.Data)
	if err != nil {
		return JobPlan{}, err
	}
	concurrency, err := concurrencyFlag(req.Concurrency)
	if err != nil {
		return JobPlan{}, err
	}
	// --data before any URLs, as for anime.
	args := []string{"scrape", "manga", "--headless", "--limit", concurrency}
	args = append(args, dataFlag(wanted)...)
	var summary string

	switch req.Scope {
	case ScopeAll:
		summary = "All manga"
	case ScopeTitles:
		urls, err := malURLs("manga", req.Titles)
		if err != nil {
			return JobPlan{}, err
		}
		args = append(args, urls...)
		summary = describeTitles("manga", urls)
	default:
		return JobPlan{}, invalid("scope must be all or titles")
	}

	return c.scraperPlan(KindManga, args, summary+describeData(wanted)), nil
}

func (c Catalogue) planCollect(req TriggerRequest) (JobPlan, error) {
	concurrency, err := concurrencyFlag(req.Concurrency)
	if err != nil {
		return JobPlan{}, err
	}
	switch req.Target {
	case "anime":
		args := []string{"collect", "--site", "myanimelist", "--headless", "--limit", concurrency}
		return c.scraperPlan(KindCollect, args, "Collect anime links"), nil
	case "manga":
		if req.Pages < 0 || req.Pages > maxMangaPages {
			return JobPlan{}, invalid("pages must be between 0 and %d", maxMangaPages)
		}
		args := []string{"collect", "manga", "--headless", "--limit", concurrency}
		summary := "Collect manga links"
		if req.Pages > 0 {
			args = append(args, "--pages", strconv.Itoa(req.Pages))
			summary = fmt.Sprintf("Collect manga links (%d pages)", req.Pages)
		}
		return c.scraperPlan(KindCollect, args, summary), nil
	default:
		return JobPlan{}, invalid("target must be anime or manga")
	}
}

var (
	aniListIDPattern  = regexp.MustCompile(`^\d{1,9}$`)
	aniListURLPattern = regexp.MustCompile(`^https?://(?:www\.)?anilist\.co/(anime|manga)/(\d{1,9})(?:[/?#].*)?$`)
	windowPattern     = regexp.MustCompile(`^(\d{1,4})([dh])$`)
)

// planAniList runs the Go scraper's `sync anilist`: one season's anime,
// chosen AniList titles, what AniList changed recently, its whole catalogue
// (--all), or our own titles looked up by MAL id (--from-catalog).
func (c Catalogue) planAniList(req TriggerRequest) (JobPlan, error) {
	media := strings.ToLower(strings.TrimSpace(req.Target))
	if media == "" {
		media = "anime"
	}
	if media != "anime" && media != "manga" {
		return JobPlan{}, invalid("target must be anime or manga")
	}
	if req.Limit < 0 || req.Limit > maxSyncLimit {
		return JobPlan{}, invalid("limit must be between 0 and %d", maxSyncLimit)
	}
	args := []string{"sync", "anilist", "--kind", media}
	var summary string

	switch req.Mode {
	case AniListSeason:
		if media != "anime" {
			return JobPlan{}, invalid("a season sync is for anime only")
		}
		season := strings.ToUpper(strings.TrimSpace(req.Season))
		if !seasons[season] {
			return JobPlan{}, invalid("season must be one of WINTER, SPRING, SUMMER, FALL")
		}
		if err := c.checkYear(req.Year); err != nil {
			return JobPlan{}, err
		}
		args = append(args, "--season", fmt.Sprintf("%s_%d", season, req.Year))
		summary = fmt.Sprintf("%s %d anime", season[:1]+strings.ToLower(season[1:]), req.Year)
	case AniListIDs:
		ids, err := aniListIDs(media, req.Titles)
		if err != nil {
			return JobPlan{}, err
		}
		args = append(args, "--ids", strings.Join(ids, ","))
		noun := "title"
		if len(ids) != 1 {
			noun = "titles"
		}
		summary = fmt.Sprintf("%d %s %s", len(ids), media, noun)
	case AniListUpdated:
		window, text, err := syncWindow(req.UpdatedSince)
		if err != nil {
			return JobPlan{}, err
		}
		args = append(args, "--updated-since", window)
		summary = "updated in " + text + " · " + media
	case AniListYear:
		if err := c.checkYear(req.Year); err != nil {
			return JobPlan{}, err
		}
		args = append(args, "--year", strconv.Itoa(req.Year))
		summary = fmt.Sprintf("%s starting in %d", media, req.Year)
	case AniListAll:
		args = append(args, "--all")
		summary = "all " + media
	case AniListFromCatalog:
		args = append(args, "--from-catalog")
		summary = "our " + media + ", not yet matched"
		if req.IncludeMatched {
			args = append(args, "--include-matched")
			summary = "all our " + media
		}
	default:
		return JobPlan{}, invalid("mode must be season, year, ids, updated, all or fromCatalog")
	}
	if req.IncludeMatched && req.Mode != AniListFromCatalog {
		return JobPlan{}, invalid("includeMatched is for mode fromCatalog only")
	}

	if req.Limit > 0 {
		args = append(args, "--limit", strconv.Itoa(req.Limit))
		summary += fmt.Sprintf(" · at most %d", req.Limit)
	}
	if req.DryRun {
		args = append(args, "--dry-run")
		summary += " (dry run)"
	}
	return JobPlan{
		Kind:        KindAniList,
		BaseCronJob: c.ScraperCronJob,
		ScraperCLI:  true,
		Args:        args,
		Summary:     "AniList · " + summary,
		GoOnly:      true,
	}, nil
}

// aniListIDs turns pasted AniList ids or URLs into ids, refusing anything
// else, and URLs of the other kind.
func aniListIDs(media string, titles []string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, raw := range titles {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		id := t
		if !aniListIDPattern.MatchString(t) {
			m := aniListURLPattern.FindStringSubmatch(t)
			if m == nil || m[1] != media {
				return nil, invalid("%q is not an AniList %s id or URL", t, media)
			}
			id = m[2]
		}
		id = strings.TrimLeft(id, "0")
		if id == "" {
			return nil, invalid("%q is not an AniList %s id", t, media)
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		return nil, invalid("ids needs at least one AniList %s id", media)
	}
	if len(out) > maxTitles {
		return nil, invalid("at most %d ids per run", maxTitles)
	}
	return out, nil
}

// syncWindow checks an updated-since window ("7d", "12h") and returns it as
// the flag value and as words for the summary.
func syncWindow(raw string) (flag, text string, err error) {
	m := windowPattern.FindStringSubmatch(strings.ToLower(strings.TrimSpace(raw)))
	if m == nil {
		return "", "", invalid("updatedSince must be a window like 7d or 12h")
	}
	n, _ := strconv.Atoi(m[1])
	unit := "day"
	if m[2] == "h" {
		unit = "hour"
	}
	if n < 1 || (unit == "day" && n > maxDays) || (unit == "hour" && n > maxSyncHours) {
		return "", "", invalid("updatedSince must be between 1h and %dd", maxDays)
	}
	if n != 1 {
		unit += "s"
	}
	return fmt.Sprintf("%d%s", n, m[2]), fmt.Sprintf("the last %d %s", n, unit), nil
}

// itemKinds are what the scraper's `items` command can run on its own, with
// the noun the summary uses.
var itemKinds = map[string][2]string{
	"anime":      {"anime", "anime"},
	"cast":       {"cast list", "cast lists"},
	"episodes":   {"episode list", "episode lists"},
	"character":  {"character", "characters"},
	"person":     {"voice actor", "voice actors"},
	"manga":      {"manga", "manga"},
	"manga_cast": {"manga cast list", "manga cast lists"},
}

var itemKindOrder = []string{"anime", "cast", "episodes", "character", "person", "manga", "manga_cast"}

const maxItemArg = 4 << 10

func (c Catalogue) planItems(req TriggerRequest) (JobPlan, error) {
	if len(req.Items) == 0 {
		return JobPlan{}, invalid("items needs at least one item")
	}
	if len(req.Items) > maxTitles {
		return JobPlan{}, invalid("at most %d items per run", maxTitles)
	}
	wanted, err := normalizeData(req.Data)
	if err != nil {
		return JobPlan{}, err
	}
	concurrency, err := concurrencyFlag(req.Concurrency)
	if err != nil {
		return JobPlan{}, err
	}
	counts := map[string]int{}
	args := []string{"items", "--headless", "--limit", concurrency}
	args = append(args, dataFlag(wanted)...)
	for _, item := range req.Items {
		kind, err := checkItem(item)
		if err != nil {
			return JobPlan{}, err
		}
		counts[kind]++
		args = append(args, item)
	}
	var parts []string
	for _, k := range itemKindOrder {
		if n := counts[k]; n > 0 {
			noun := itemKinds[k][0]
			if n != 1 {
				noun = itemKinds[k][1]
			}
			parts = append(parts, fmt.Sprintf("%d %s", n, noun))
		}
	}
	return c.scraperPlan(KindItems, args, strings.Join(parts, ", ")), nil
}

// checkItem refuses an item the scraper could not run, or one that is not a
// MAL page, and returns its kind.
func checkItem(item string) (string, error) {
	if len(item) > maxItemArg {
		return "", invalid("item too long")
	}
	var spec struct {
		Kind string `json:"kind"`
		URL  string `json:"url"`
	}
	raw := strings.TrimSpace(item)
	if strings.HasPrefix(raw, "{") {
		if err := json.Unmarshal([]byte(raw), &spec); err != nil {
			return "", invalid("item is not valid JSON")
		}
	} else {
		spec.URL = raw
	}
	u, err := url.Parse(spec.URL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.") != "myanimelist.net" {
		return "", invalid("%q is not a MAL URL", spec.URL)
	}
	if spec.Kind == "" {
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		switch {
		case len(parts) >= 2 && parts[0] == "anime" && malIDPattern.MatchString(parts[1]):
			spec.Kind = "anime"
		case len(parts) >= 2 && parts[0] == "manga" && malIDPattern.MatchString(parts[1]):
			spec.Kind = "manga"
		case len(parts) >= 2 && parts[0] == "character":
			spec.Kind = "character"
		case len(parts) >= 2 && parts[0] == "people":
			spec.Kind = "person"
		}
	}
	if _, ok := itemKinds[spec.Kind]; !ok {
		return "", invalid("cannot re-run %q on its own", spec.URL)
	}
	return spec.Kind, nil
}

func (c Catalogue) planCronJob(req TriggerRequest) (JobPlan, error) {
	for _, name := range c.RunnableCronJobs {
		if name == req.CronJob {
			return JobPlan{
				Kind:        KindCronJob,
				BaseCronJob: name,
				Summary:     "Run " + name + " now",
				Scraper:     c.isScraperCronJob(name),
			}, nil
		}
	}

	return JobPlan{}, invalid("cronJob must be one of %s", strings.Join(c.RunnableCronJobs, ", "))
}

// scraperPlan runs the scraper CLI with args (its subcommand and flags) in a
// pod copied from the scraper CronJob; buildJob picks the executable from the
// CronJob's image.
func (c Catalogue) scraperPlan(kind Kind, args []string, summary string) JobPlan {
	return JobPlan{
		Kind:        kind,
		BaseCronJob: c.ScraperCronJob,
		ScraperCLI:  true,
		Args:        args,
		Summary:     summary,
		Scraper:     true,
	}
}

func (c Catalogue) isScraperCronJob(name string) bool {
	for _, n := range c.ScraperCronJobs {
		if n == name {
			return true
		}
	}
	return false
}

func (c Catalogue) checkYear(year int) error {
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	// MAL's seasons start in 1917; the next year's seasons are announced
	// well ahead, so allow up to two years out.
	if year < minYear || year > now().UTC().Year()+maxYearsAhead {
		return invalid("year must be between %d and %d", minYear, now().UTC().Year()+maxYearsAhead)
	}
	return nil
}

func concurrencyFlag(n int) (string, error) {
	if n == 0 {
		n = 1
	}
	if n < 1 || n > maxConcurrency {
		return "", invalid("concurrency must be between 1 and %d", maxConcurrency)
	}
	return strconv.Itoa(n), nil
}

// normalizeData lowercases and de-duplicates --data values, refusing unknown ones.
func normalizeData(data []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, d := range data {
		d = strings.ToLower(strings.TrimSpace(d))
		if !dataTypes[d] {
			return nil, invalid("data must be any of main, characters, episodes")
		}
		if !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	return out, nil
}

// normalizeMangaData is normalizeData for a manga scrape, which takes only
// main and characters.
func normalizeMangaData(data []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, d := range data {
		d = strings.ToLower(strings.TrimSpace(d))
		if !mangaDataTypes[d] {
			return nil, invalid("manga data must be any of main, characters")
		}
		if !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	return out, nil
}

func dataFlag(data []string) []string {
	if len(data) == 0 {
		return nil
	}
	return []string{"--data", strings.Join(data, ",")}
}

var malIDPattern = regexp.MustCompile(`^\d{1,9}$`)

// malURLs turns pasted MAL URLs or bare IDs into canonical page URLs, refusing
// anything that is not a MAL page of the given type.
func malURLs(kind string, titles []string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, raw := range titles {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		id, err := malID(kind, t)
		if err != nil {
			return nil, err
		}
		u := fmt.Sprintf("https://myanimelist.net/%s/%s", kind, id)
		if !seen[u] {
			seen[u] = true
			out = append(out, u)
		}
	}
	if len(out) == 0 {
		return nil, invalid("titles needs at least one MAL %s URL or ID", kind)
	}
	if len(out) > maxTitles {
		return nil, invalid("at most %d titles per run", maxTitles)
	}
	return out, nil
}

func malID(kind, t string) (string, error) {
	if malIDPattern.MatchString(t) {
		return t, nil
	}
	u, err := url.Parse(t)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return "", invalid("%q is not a MAL %s URL or ID", t, kind)
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if host != "myanimelist.net" || len(parts) < 2 || parts[0] != kind || !malIDPattern.MatchString(parts[1]) {
		return "", invalid("%q is not a MAL %s URL or ID", t, kind)
	}
	return parts[1], nil
}

func describeData(data []string) string {
	if len(data) == 0 {
		return ""
	}
	return " (" + strings.Join(data, ", ") + ")"
}

func describeTitles(kind string, urls []string) string {
	if len(urls) == 1 {
		return "1 " + kind + " title"
	}
	return fmt.Sprintf("%d %s titles", len(urls), kind)
}

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidTrigger, fmt.Sprintf(format, a...))
}

// isGoScraper is true when image is the Go port's.
func isGoScraper(image string) bool {
	name := image
	if i := strings.LastIndex(name, "@"); i >= 0 {
		name = name[:i]
	}
	if i := strings.LastIndex(name, ":"); i > strings.LastIndex(name, "/") {
		name = name[:i]
	}
	return name[strings.LastIndex(name, "/")+1:] == goScraperImage
}

// scraperScript runs several scraper CLI calls in turn in one container,
// through sh: each must succeed for the next to start.
func scraperScript(image string, steps [][]string) (command, args []string) {
	lines := make([]string, len(steps))
	for i, step := range steps {
		cmd, full := scraperCommand(image, step)
		if isGoScraper(image) {
			cmd = cmd[2:] // tini wraps the shell, not each step
		}
		lines[i] = shellJoin(append(append([]string{}, cmd...), full...))
	}
	script := strings.Join(lines, " && ")
	if isGoScraper(image) {
		return []string{"/sbin/tini", "--", "/bin/sh", "-c"}, []string{script}
	}
	return []string{"/bin/sh", "-c"}, []string{script}
}

var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_./:=,@%+-]+$`)

// shellJoin quotes each word for sh where it needs it.
func shellJoin(words []string) string {
	out := make([]string, len(words))
	for i, w := range words {
		if shellSafe.MatchString(w) {
			out[i] = w
		} else {
			out[i] = "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
		}
	}
	return strings.Join(out, " ")
}

// scraperCommand is how a container running image starts the scraper CLI with
// args: the Go port's binary (under tini, which reaps Chromium's children), or
// node with the Node scraper's script. The Node scraper's `scrape manga` has
// no --data, so it is dropped there: that run scrapes characters too.
func scraperCommand(image string, args []string) (command, fullArgs []string) {
	if isGoScraper(image) {
		return []string{"/sbin/tini", "--", "anime-scraper"}, append([]string{}, args...)
	}
	return []string{"node"}, append([]string{nodeScraperEntrypoint}, nodeArgs(args)...)
}

// nodeArgs drops --data from `scrape manga`, which the Node scraper refuses.
func nodeArgs(args []string) []string {
	if len(args) < 2 || args[0] != "scrape" || args[1] != "manga" {
		return args
	}
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if args[i] == "--data" && i+1 < len(args) {
			i++
			continue
		}
		out = append(out, args[i])
	}
	return out
}
