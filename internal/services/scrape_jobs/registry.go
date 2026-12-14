package scrape_jobs

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// registry is every source a scrape request can use. Adding a source is one
// entry here: what it supports (with a reason for what it does not), its
// options, how it reads a pasted title, and how it builds its command. The
// admin panel's form is drawn from this, so it needs no change.
var registry = []Source{malSource, aniListSource, tvdbSource, mangaDexSource, mangaUpdatesSource}

func ptr(n int) *int { return &n }

func supported(scope TitleScope, note string) ScopeSupport {
	return ScopeSupport{Scope: scope, Supported: true, Note: note}
}

func unsupported(scope TitleScope, reason string) ScopeSupport {
	return ScopeSupport{Scope: scope, Reason: reason}
}

// The options several sources share. The form shows one control per id,
// labelled with the sources that take it, so shared ones keep one label.
var (
	limitOption = Option{ID: "limit", Label: "At most … titles per source (0 = no cap)", Short: "at most %d",
		Type: OptionInt, Default: 0, Min: ptr(0), Max: ptr(maxSyncLimit)}
	dryRunOption = Option{ID: "dryRun", Label: "Dry run — show changes, write nothing", Short: "dry run",
		Type: OptionBool, Default: false}
	maxReadOption = Option{ID: "maxRead", Label: "Read at most … records, ours or not (0 = no cap)", Short: "read at most %d",
		Type: OptionInt, Default: 0, Min: ptr(0), Max: ptr(maxSyncRead)}
)

// maxSyncRead caps a manga sync's --max-read: all of MangaDex is about
// 100,000 records.
const maxSyncRead = 1_000_000

// --- MyAnimeList -----------------------------------------------------------

// malDataOption is MAL's --data: all of it unless narrowed.
var malDataOption = Option{ID: "data", Label: "Data to fetch", Help: "The main page is always fetched.", Type: OptionChoices, Default: []string{"main", "characters", "episodes"},
	Choices: []OptionChoice{
		{Value: "main", Label: "Main page", Required: true},
		{Value: "characters", Label: "Characters"},
		{Value: "episodes", Label: "Episodes", Media: []Media{MediaAnime}},
	}}

var malSource = Source{
	ID:              "mal",
	Label:           "MyAnimeList",
	Description:     "Scrapes MAL's pages with a headless browser. One MAL scrape runs at a time.",
	Exclusive:       true,
	TitleFormats:    "MAL URLs or ids",
	RunCaption:      "Every anime adds a cast list and an episode list, every manga a character list; every cast list adds characters and voice actors.",
	ChartCaption:    "The dashed line climbs as pages queue more pages; the run is done when green meets it and it stops climbing.",
	WorkListCaption: "Each row is one page the scraper loads, under the page that queued it. The bar is everything queued below it, so it grows as the run finds more.",
	RunKinds:        []Kind{KindSeasonal, KindYear, KindAnime, KindManga, KindCollect, KindItems},
	ItemKinds:       []string{"season", "listing", "anime", "manga", "cast", "manga_cast", "episodes", "character", "person", "page"},
	Media: []MediaSupport{
		{Media: MediaAnime, Supported: true, Scopes: []ScopeSupport{
			supported(TitlesSeason, "Scrapes the season's MAL page and every anime on it."),
			supported(TitlesYear, "Re-scrapes every anime we hold for the year."),
			supported(TitlesIDs, "Scrapes the pasted anime pages."),
			{Scope: TitlesUpdated, Supported: true, AllNew: true,
				Note: "Titles whose links were collected in the window (MyAnimeList has no change feed); hours round up to a day."},
			supported(TitlesCatalog, "Re-scrapes every anime page we have a link for: days of crawling."),
			supported(TitlesAll, "Collects every anime link from MAL's index, then scrapes them all: days of crawling."),
		}},
		{Media: MediaManga, Supported: true, Scopes: []ScopeSupport{
			unsupported(TitlesSeason, "Seasons are anime only"),
			unsupported(TitlesYear, "MyAnimeList's year re-scrape is anime only"),
			supported(TitlesIDs, "Scrapes the pasted manga pages."),
			unsupported(TitlesUpdated, "MyAnimeList has no change feed, and its new-links scrape is anime only"),
			supported(TitlesCatalog, "Re-scrapes every manga page we have a link for: days of crawling."),
			supported(TitlesAll, "Collects manga links from MAL's ranking, then scrapes them all: days of crawling."),
		}},
	},
	Options: []Option{
		malDataOption,
		{ID: "concurrency", Label: "Pages at once (1 is gentlest on MAL)", Short: "%d at once",
			Type: OptionInt, Default: 1, Min: ptr(1), Max: ptr(maxConcurrency)},
	},
	title: func(media Media, raw string) (string, bool, bool) {
		if malIDPattern.MatchString(raw) {
			return raw, false, true
		}
		id, err := malID(string(media), raw)
		return id, true, err == nil
	},
	build: buildMAL,
	describe: func(r SourceRun) string {
		if r.Scope != TitlesUpdated {
			return ""
		}
		switch days := windowDays(r.Since); days {
		case 0:
			return "All new links"
		case 1:
			return "Added in the last day"
		default:
			return fmt.Sprintf("Added in the last %d days", days)
		}
	},
}

// buildMAL maps the request onto the MAL trigger kinds, so a request runs
// exactly what the per-kind triggers run.
func buildMAL(c Catalogue, r SourceRun) (JobPlan, error) {
	t := TriggerRequest{
		Season:      r.Season,
		Year:        r.Year,
		Titles:      r.IDs,
		Data:        fullDataIsNone(r),
		Concurrency: r.Options.Int("concurrency"),
	}
	switch {
	case r.Scope == TitlesSeason && r.Media == MediaAnime:
		return c.planSeasonal(t)
	case r.Scope == TitlesYear && r.Media == MediaAnime:
		return c.planYear(t)
	case r.Scope == TitlesUpdated && r.Media == MediaAnime:
		// MAL has no change feed: the nearest thing is the links collected
		// lately that were never scraped (scrape --new --days N).
		t.Scope = ScopeNew
		t.Days = windowDays(r.Since)
	case r.Scope == TitlesIDs:
		t.Scope = ScopeTitles
	case r.Scope == TitlesCatalog:
		t.Scope = ScopeAll
	case r.Scope == TitlesAll:
		// Everything is the link collection, then a scrape of every link.
		t.Scope = ScopeAll
		t.Target = string(r.Media)
		collect, err := c.planCollect(t)
		if err != nil {
			return JobPlan{}, err
		}
		scrape, err := buildMAL(c, SourceRun{Media: r.Media, Scope: TitlesCatalog, Options: r.Options})
		if err != nil {
			return JobPlan{}, err
		}
		scrape.Steps = [][]string{collect.Args, scrape.Args}
		scrape.Args = nil
		return scrape, nil
	default:
		return JobPlan{}, invalid("MyAnimeList cannot scrape %s %s", r.Media, r.Scope)
	}
	if r.Media == MediaManga {
		return c.planManga(t)
	}
	return c.planAnime(t)
}

// fullDataIsNone is the data choices for the scraper: none when they are
// all of the media's, which the scraper does without --data.
func fullDataIsNone(r SourceRun) []string {
	data := r.Options.Strings("data")
	if len(data) == len(malDataOption.choicesFor(r.Media)) {
		return nil
	}
	return data
}

// windowDays turns a checked window ("7d", "12h") into whole days, rounding
// hours up: MAL's --days counts days. "all" is 0: every new link.
func windowDays(window string) int {
	if window == sinceAll {
		return 0
	}
	n, _ := strconv.Atoi(window[:len(window)-1])
	if strings.HasSuffix(window, "h") {
		return (n + 23) / 24
	}
	return n
}

// --- AniList ---------------------------------------------------------------

var aniListSource = Source{
	ID:              "anilist",
	Label:           "AniList",
	Description:     "Syncs titles from AniList's API, matched to ours by external id and merged field by field.",
	TitleFormats:    "AniList URLs or ids",
	RunCaption:      "One item per AniList title, synced as the walk reaches it; nothing queues more.",
	ChartCaption:    "The dashed line is the titles the walk has reached; it climbs as AniList's pages are read. The run is done when green meets it and it stops climbing.",
	WorkListCaption: "Each row is one AniList title, in the order the walk reached it. Nothing is queued below a title.",
	RunKinds:        []Kind{KindAniList},
	ItemKinds:       []string{"anilist"},
	Media: []MediaSupport{
		{Media: MediaAnime, Supported: true, Scopes: []ScopeSupport{
			supported(TitlesSeason, "One season's anime on AniList: minutes."),
			supported(TitlesYear, "Every anime that started that year, by start date: minutes."),
			supported(TitlesIDs, "Syncs the pasted AniList titles."),
			supported(TitlesUpdated, "What AniList changed in the window; stops at AniList's 5,000-result cap."),
			supported(TitlesCatalog, "Looks up our MAL ids on AniList, 50 a request (about 240 requests for 12,000 anime), then merges each title it finds."),
			supported(TitlesAll, "Walks AniList's whole anime catalogue by start date: about 3 hours."),
		}},
		{Media: MediaManga, Supported: true, Scopes: []ScopeSupport{
			unsupported(TitlesSeason, "Seasons are anime only"),
			supported(TitlesYear, "Every manga that started that year, by start date: minutes."),
			supported(TitlesIDs, "Syncs the pasted AniList titles."),
			supported(TitlesUpdated, "What AniList changed in the window; stops at AniList's 5,000-result cap."),
			supported(TitlesCatalog, "Looks up our MAL ids on AniList, 50 a request (about 1,650 requests for 82,000 works), then merges each title it finds."),
			supported(TitlesAll, "Walks AniList's whole manga catalogue (100,000+ titles) by start date: most of a day."),
		}},
	},
	Options: []Option{
		{ID: "includeMatched", Label: "Include titles already matched to AniList", Short: "matched ones too",
			Type: OptionBool, Default: false, Scopes: []TitleScope{TitlesCatalog}},
		limitOption,
		dryRunOption,
	},
	title: func(media Media, raw string) (string, bool, bool) {
		if aniListIDPattern.MatchString(raw) {
			id := strings.TrimLeft(raw, "0")
			return id, false, id != ""
		}
		m := aniListURLPattern.FindStringSubmatch(raw)
		if m == nil || m[1] != string(media) {
			return "", false, false
		}
		id := strings.TrimLeft(m[2], "0")
		return id, true, id != ""
	},
	build: func(c Catalogue, r SourceRun) (JobPlan, error) {
		modes := map[TitleScope]AniListMode{
			TitlesSeason: AniListSeason, TitlesYear: AniListYear, TitlesIDs: AniListIDs,
			TitlesUpdated: AniListUpdated, TitlesCatalog: AniListFromCatalog, TitlesAll: AniListAll,
		}
		return c.planAniList(TriggerRequest{
			Kind:           KindAniList,
			Target:         string(r.Media),
			Mode:           modes[r.Scope],
			Season:         r.Season,
			Year:           r.Year,
			Titles:         r.IDs,
			UpdatedSince:   r.Since,
			IncludeMatched: r.Options.Bool("includeMatched"),
			Limit:          r.Options.Int("limit"),
			DryRun:         r.Options.Bool("dryRun"),
		})
	},
}

// --- TheTVDB ----------------------------------------------------------------

const tvdbEpisodesOnly = "TheTVDB sync refreshes the anime we have linked; it cannot pick titles"

// tvdbSource runs the TheTVDB sync CronJob (scraper-api's own `sync`): it
// derives seasons for anime with a TheTVDB id and republishes every link
// so thetvdb-enrichment refreshes episodes and artwork. That is all it
// does, so its one scope is the titles we already have.
var tvdbSource = Source{
	ID:          "tvdb",
	Label:       "TheTVDB",
	Description: "Derives seasons for anime with a TheTVDB id and republishes every link, so episodes and artwork refresh.",
	RunKinds:    []Kind{KindTVDB},
	ItemKinds:   []string{},
	Media: []MediaSupport{
		{Media: MediaAnime, Supported: true, Scopes: []ScopeSupport{
			unsupported(TitlesSeason, tvdbEpisodesOnly),
			unsupported(TitlesYear, tvdbEpisodesOnly),
			unsupported(TitlesIDs, tvdbEpisodesOnly),
			unsupported(TitlesUpdated, "TheTVDB sync has no change window"),
			supported(TitlesCatalog, "Derives seasons for unlinked anime, then republishes every TheTVDB link: about an hour."),
			unsupported(TitlesAll, "TheTVDB sync never adds titles: pick Titles we have"),
		}},
		{Media: MediaManga, Reason: "TheTVDB has no manga"},
	},
	Options: []Option{
		{ID: "deriveAll", Label: "Re-derive anime that already have a link (thousands of TheTVDB calls)", Short: "re-derive linked",
			Type: OptionBool, Default: false},
	},
	title: func(Media, string) (string, bool, bool) { return "", false, false },
	build: func(c Catalogue, r SourceRun) (JobPlan, error) {
		if c.TVDBCronJob == "" {
			return JobPlan{}, invalid("TheTVDB sync is not configured (SCRAPE_TVDB_CRONJOB)")
		}
		extra := []string{}
		if r.Options.Bool("deriveAll") {
			extra = append(extra, "--derive-all")
		}
		return JobPlan{Kind: KindTVDB, BaseCronJob: c.TVDBCronJob, ExtraArgs: extra}, nil
	},
}

// --- MangaDex and MangaUpdates ----------------------------------------------

const (
	onlyOurs = "Only matches titles we already have"
	// everything is a --updated-since that walks all of MangaDex.
	everything = "2018-01-01"
)

var (
	uuidPattern            = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	mangaUpdatesIDPattern  = regexp.MustCompile(`^(?:\d{9,15}|[0-9a-z]{7})$`)
	mangaUpdatesURLPattern = regexp.MustCompile(`^/series/([0-9a-z]{7})(?:/.*)?$`)
)

var mangaDexSource = Source{
	ID:              "mangadex",
	Label:           "MangaDex",
	Description:     "Matches MangaDex manga to our works by their MAL link and records their MangaUpdates link and tags. Never creates a title.",
	TitleFormats:    "MangaDex title URLs or manga ids (UUIDs)",
	RunCaption:      "One item per MangaDex manga that is one of our works; manga we don't have are read and skipped, not listed.",
	ChartCaption:    "The dashed line is our works found so far among the manga MangaDex changed; it climbs as its pages are read. The run is done when green meets it and it stops climbing.",
	WorkListCaption: "Each row is one MangaDex manga matched to one of our works. Nothing is queued below it.",
	RunKinds:        []Kind{KindMangaDex},
	ItemKinds:       []string{"mangadex"},
	Media: []MediaSupport{
		{Media: MediaAnime, Reason: "MangaDex has no anime"},
		{Media: MediaManga, Supported: true, Scopes: []ScopeSupport{
			unsupported(TitlesSeason, onlyOurs),
			unsupported(TitlesYear, onlyOurs),
			supported(TitlesIDs, "Matches the pasted MangaDex manga, if they are ours."),
			supported(TitlesUpdated, "What MangaDex changed in the window, matched to our titles."),
			supported(TitlesCatalog, "Walks all of MangaDex (about a thousand requests of 100 manga) and matches the titles that are ours."),
			unsupported(TitlesAll, onlyOurs),
		}},
	},
	Options: []Option{limitOption, maxReadOption, dryRunOption},
	title: func(_ Media, raw string) (string, bool, bool) {
		if uuidPattern.MatchString(raw) {
			return strings.ToLower(raw), false, true
		}
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.") != "mangadex.org" {
			return "", false, false
		}
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) < 2 || parts[0] != "title" || !uuidPattern.MatchString(parts[1]) {
			return "", false, false
		}
		return strings.ToLower(parts[1]), true, true
	},
	build: func(c Catalogue, r SourceRun) (JobPlan, error) {
		args := []string{"sync", "mangadex"}
		switch r.Scope {
		case TitlesIDs:
			args = append(args, "--ids", strings.Join(r.IDs, ","))
		case TitlesUpdated:
			args = append(args, "--updated-since", r.Since)
		case TitlesCatalog:
			args = append(args, "--updated-since", everything)
		default:
			return JobPlan{}, invalid("MangaDex cannot sync %s", r.Scope)
		}
		return c.mangaSyncPlan(KindMangaDex, args, r), nil
	},
}

var mangaUpdatesSource = Source{
	ID:              "mangaupdates",
	Label:           "MangaUpdates",
	Description:     "Refreshes the MangaUpdates series MangaDex tied to our works: publication status, volumes, chapters. Never creates a title.",
	TitleFormats:    "MangaUpdates series URLs, ids or slugs",
	RunCaption:      "One item per MangaUpdates series tied to one of our works, least recently refreshed first.",
	ChartCaption:    "The dashed line is the series reached so far; the run is done when green meets it and it stops climbing.",
	WorkListCaption: "Each row is one MangaUpdates series tied to one of our works. Nothing is queued below it.",
	RunKinds:        []Kind{KindMangaUpdates},
	ItemKinds:       []string{"mangaupdates"},
	Media: []MediaSupport{
		{Media: MediaAnime, Reason: "MangaUpdates has no anime"},
		{Media: MediaManga, Supported: true, Scopes: []ScopeSupport{
			unsupported(TitlesSeason, onlyOurs),
			unsupported(TitlesYear, onlyOurs),
			supported(TitlesIDs, "Fetches the pasted series, if a work of ours is tied to them."),
			unsupported(TitlesUpdated, "Refreshes stalest first instead: pick Titles we have"),
			supported(TitlesCatalog, "Every work MangaDex tied to a MangaUpdates series, least recently fetched first."),
			unsupported(TitlesAll, onlyOurs),
		}},
	},
	Options: []Option{limitOption, maxReadOption, dryRunOption},
	Alongside: []AlongsideNote{{Source: "mangadex",
		Note: "Runs alongside MangaDex: ties MangaDex makes in this run are refreshed next time."}},
	title: func(_ Media, raw string) (string, bool, bool) {
		if mangaUpdatesIDPattern.MatchString(raw) {
			return raw, false, true
		}
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.") != "mangaupdates.com" {
			return "", false, false
		}
		m := mangaUpdatesURLPattern.FindStringSubmatch(u.Path)
		if m == nil {
			return "", false, false
		}
		return m[1], true, true
	},
	build: func(c Catalogue, r SourceRun) (JobPlan, error) {
		args := []string{"sync", "mangaupdates"}
		switch r.Scope {
		case TitlesIDs:
			args = append(args, "--ids", strings.Join(r.IDs, ","))
		case TitlesCatalog:
		default:
			return JobPlan{}, invalid("MangaUpdates cannot sync %s", r.Scope)
		}
		return c.mangaSyncPlan(KindMangaUpdates, args, r), nil
	},
}

// mangaSyncPlan adds the manga syncs' common flags and runs them in the
// scraper CronJob's pod, as an AniList sync does.
func (c Catalogue) mangaSyncPlan(kind Kind, args []string, r SourceRun) JobPlan {
	if n := r.Options.Int("limit"); n > 0 {
		args = append(args, "--limit", strconv.Itoa(n))
	}
	if n := r.Options.Int("maxRead"); n > 0 {
		args = append(args, "--max-read", strconv.Itoa(n))
	}
	if r.Options.Bool("dryRun") {
		args = append(args, "--dry-run")
	}
	return JobPlan{
		Kind:        kind,
		BaseCronJob: c.ScraperCronJob,
		ScraperCLI:  true,
		Args:        args,
		GoOnly:      true,
	}
}
