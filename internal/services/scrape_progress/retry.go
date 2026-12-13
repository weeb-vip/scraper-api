package scrape_progress

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	repo "github.com/weeb-vip/scraper-api/internal/db/repositories/scrape_progress"
	"github.com/weeb-vip/scraper-api/internal/services/scrape_jobs"
)

// retryKinds are the kinds a retry can re-run. Season and listing pages
// are not: re-running one is re-running the whole scrape.
var retryKinds = map[string]bool{
	"anime": true, "cast": true, "episodes": true,
	"character": true, "person": true, "manga": true, "manga_cast": true,
}

// animeSide kinds can all be retried as an anime titles run: a failed cast
// or episode list is its anime page re-scraped with just that --data.
var animeSide = map[string]string{"anime": "", "cast": "characters", "episodes": "episodes"}

// MaxRetryItems matches the titles trigger's cap.
const MaxRetryItems = 200

// SkippedItem is a failed item a retry leaves out, and why.
type SkippedItem struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Label  string `json:"label"`
	Reason string `json:"reason"`
}

// RetryPlan is what a retry would start. The admin panel shows it in the
// confirm step before anything runs.
type RetryPlan struct {
	Request scrape_jobs.TriggerRequest `json:"-"`
	// Failed is how many failed items were asked for.
	Failed int `json:"failed"`
	// Retrying is how many the new run will re-run.
	Retrying int            `json:"retrying"`
	ByKind   map[string]int `json:"byKind"`
	Skipped  []SkippedItem  `json:"skipped"`
	// Remaining failed items past the per-run cap, for a later retry.
	Remaining int `json:"remaining"`
	// Mode: "titles" (the existing anime titles trigger) or "items" (the
	// scraper's items command, for anything else).
	Mode string `json:"mode"`
	// Description says in a sentence what will be re-run.
	Description string `json:"description"`
}

// PlanRetry decides how to re-run a run's failed items. Anime, and their
// cast and episode lists, go through the anime titles trigger the admin
// panel already uses; anything else -- characters, voice actors, manga --
// through the scraper's items command, which runs each page with the data it
// was first queued with (a voice actor's row is keyed on the names that came
// with it, a character's link on its anime's id).
func PlanRetry(run string, failed []repo.ScrapeRunItem, concurrency int) RetryPlan {
	plan := RetryPlan{Failed: len(failed), ByKind: map[string]int{}, Skipped: []SkippedItem{}}
	var take []repo.ScrapeRunItem
	for _, item := range failed {
		switch {
		case !retryKinds[item.Kind]:
			plan.Skipped = append(plan.Skipped, SkippedItem{item.ID, item.Kind, item.Label, notRetried(item.Kind)})
		case item.URL == "":
			plan.Skipped = append(plan.Skipped, SkippedItem{item.ID, item.Kind, item.Label, "no URL was recorded for it"})
		case len(take) >= MaxRetryItems:
			plan.Remaining++
		default:
			take = append(take, item)
		}
	}
	plan.Retrying = len(take)
	if len(take) == 0 {
		return plan
	}

	allAnimeSide := true
	data := map[string]bool{}
	for _, item := range take {
		plan.ByKind[item.Kind]++
		d, ok := animeSide[item.Kind]
		if !ok {
			allAnimeSide = false
			continue
		}
		if d == "" {
			data["*"] = true
		} else {
			data[d] = true
		}
	}

	req := scrape_jobs.TriggerRequest{RetryOf: run, Concurrency: concurrency}
	// A failed anime is scraped again with everything; failed cast or episode
	// lists alone only need theirs.
	if !data["*"] && len(data) > 0 {
		req.Data = []string{"main"}
		for _, d := range []string{"characters", "episodes"} {
			if data[d] {
				req.Data = append(req.Data, d)
			}
		}
	}

	if allAnimeSide {
		plan.Mode = "titles"
		req.Kind = scrape_jobs.KindAnime
		req.Scope = scrape_jobs.ScopeTitles
		seen := map[string]bool{}
		for _, item := range take {
			u := animeURL(item.URL)
			if !seen[u] {
				seen[u] = true
				req.Titles = append(req.Titles, u)
			}
		}
	} else {
		plan.Mode = "items"
		req.Kind = scrape_jobs.KindItems
		for _, item := range take {
			req.Items = append(req.Items, itemSpec(item))
		}
	}
	plan.Request = req
	plan.Description = describePlan(plan, req)
	return plan
}

// animeURL is the anime page a cast or episode list belongs to: they are
// queued with the anime's own URL.
func animeURL(u string) string {
	u = strings.TrimSuffix(u, "/")
	for _, suffix := range []string{"/characters", "/episode"} {
		u = strings.TrimSuffix(u, suffix)
	}
	return u
}

// itemSpec is the scraper's items argument for an item: its queued data,
// with its kind.
func itemSpec(item repo.ScrapeRunItem) string {
	spec := map[string]any{}
	if item.Data != "" {
		_ = json.Unmarshal([]byte(item.Data), &spec)
	}
	spec["kind"] = item.Kind
	spec["url"] = item.URL
	b, _ := json.Marshal(spec)
	return string(b)
}

var kindNouns = map[string][2]string{
	"season":       {"season page", "season pages"},
	"anime":        {"anime", "anime"},
	"cast":         {"cast list", "cast lists"},
	"episodes":     {"episode list", "episode lists"},
	"character":    {"character", "characters"},
	"person":       {"voice actor", "voice actors"},
	"manga":        {"manga", "manga"},
	"manga_cast":   {"manga cast list", "manga cast lists"},
	"listing":      {"listing page", "listing pages"},
	"anilist":      {"AniList title", "AniList titles"},
	"mangadex":     {"MangaDex title", "MangaDex titles"},
	"mangaupdates": {"MangaUpdates series", "MangaUpdates series"},
}

// notRetried says why an item of kind is not in a retry.
func notRetried(kind string) string {
	switch kind {
	case "anilist":
		return "an AniList title is synced again by starting another AniList sync"
	case "mangadex":
		return "a MangaDex title is synced again by running another MangaDex sync"
	case "mangaupdates":
		return "a MangaUpdates series is synced again by running another MangaUpdates sync"
	}
	return "a " + kindNoun(kind, 1) + " is re-run by starting the scrape again"
}

func kindNoun(kind string, n int) string {
	nouns, ok := kindNouns[kind]
	if !ok {
		nouns = [2]string{"page", "pages"}
	}
	if n == 1 {
		return nouns[0]
	}
	return nouns[1]
}

func describeKinds(byKind map[string]int) string {
	kinds := make([]string, 0, len(byKind))
	for k := range byKind {
		kinds = append(kinds, k)
	}
	order := map[string]int{"anime": 0, "cast": 1, "episodes": 2, "character": 3, "person": 4, "manga": 5, "manga_cast": 6}
	sort.Slice(kinds, func(i, j int) bool { return order[kinds[i]] < order[kinds[j]] })
	parts := make([]string, 0, len(kinds))
	for _, k := range kinds {
		parts = append(parts, fmt.Sprintf("%d %s", byKind[k], kindNoun(k, byKind[k])))
	}
	return strings.Join(parts, ", ")
}

func describePlan(plan RetryPlan, req scrape_jobs.TriggerRequest) string {
	what := describeKinds(plan.ByKind)
	var how string
	if plan.Mode == "titles" {
		how = fmt.Sprintf("a new Anime · specific titles run for %d anime page%s", len(req.Titles), map[bool]string{true: "", false: "s"}[len(req.Titles) == 1])
		if len(req.Data) > 0 {
			how += " (" + strings.Join(req.Data, ", ") + ")"
		} else {
			how += ", which queues their cast and episode lists again"
		}
	} else {
		how = "a new run of just these pages, each with the data it was first queued with; an anime among them queues its cast and episode lists again"
	}
	out := fmt.Sprintf("Re-runs %s as %s.", what, how)
	if plan.Remaining > 0 {
		out += fmt.Sprintf(" %d more are over the %d-per-run limit; retry again after it.", plan.Remaining, MaxRetryItems)
	}
	if len(plan.Skipped) > 0 {
		out += fmt.Sprintf(" %d can't be re-run on their own.", len(plan.Skipped))
	}
	return out
}

// concurrencyOf reads --limit from a run's command, so a retry runs at the
// same concurrency; 1 when it cannot tell.
func concurrencyOf(command string) int {
	fields := strings.Fields(command)
	for i, f := range fields {
		if (f == "--limit" || f == "-l") && i+1 < len(fields) {
			var n int
			if _, err := fmt.Sscanf(fields[i+1], "%d", &n); err == nil && n >= 1 && n <= 5 {
				return n
			}
		}
	}
	return 1
}
