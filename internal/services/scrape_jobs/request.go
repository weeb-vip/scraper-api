package scrape_jobs

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

// A scrape request is the same question whatever the source: what (anime or
// manga), which titles (a season, a year, chosen titles, recently updated,
// the titles we already have, or everything), and from where. Each source is
// one entry in the registry (registry.go), which says what it can do and
// builds its command; the admin panel draws its form from the same registry
// (GET /api/scrapes/sources), so adding a source needs no form change and the
// form and the API cannot disagree about what is allowed.

// Media is what a request scrapes.
type Media string

const (
	MediaAnime Media = "anime"
	MediaManga Media = "manga"
)

// TitleScope is which titles a request covers.
type TitleScope string

const (
	// TitlesSeason is one season's anime: needs season and year.
	TitlesSeason TitleScope = "season"
	// TitlesYear is one year's titles: needs year.
	TitlesYear TitleScope = "year"
	// TitlesIDs is chosen titles: needs titles (URLs or ids).
	TitlesIDs TitleScope = "ids"
	// TitlesUpdated is what changed in a recent window: needs since.
	TitlesUpdated TitleScope = "updated"
	// TitlesCatalog refreshes the titles we already have.
	TitlesCatalog TitleScope = "catalog"
	// TitlesAll is everything the source lists.
	TitlesAll TitleScope = "all"
)

// MediaDef and ScopeDef are the choices every request offers, in order.
type MediaDef struct {
	ID    Media  `json:"id"`
	Label string `json:"label"`
}

type ScopeDef struct {
	ID    TitleScope `json:"id"`
	Label string     `json:"label"`
	Help  string     `json:"help"`
	// Fields the scope needs filled in: season, year, titles, since.
	Fields []string `json:"fields"`
}

var mediaDefs = []MediaDef{{MediaAnime, "Anime"}, {MediaManga, "Manga"}}

var scopeDefs = []ScopeDef{
	{TitlesSeason, "A season", "Every title airing that season.", []string{"season", "year"}},
	{TitlesYear, "A year", "Every title that started that year.", []string{"year"}},
	{TitlesIDs, "Specific titles", "Only the titles you paste.", []string{"titles"}},
	{TitlesUpdated, "Recently updated", "Titles the source changed recently.", []string{"since"}},
	{TitlesCatalog, "Titles we have", "Refresh every title already in our catalogue.", nil},
	{TitlesAll, "Everything", "Walk the source's whole catalogue, adding what we don't have.", nil},
}

// Source is one registry entry: what it can do, and how.
type Source struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description"`
	// Exclusive sources crawl MAL: one such run at a time, across sources.
	// The others are API clients, one run per source at a time (two would
	// share one rate limit).
	Exclusive bool `json:"exclusive"`
	// TitleFormats says what Specific titles takes from this source.
	TitleFormats string `json:"titleFormats"`
	// RunCaption is the run page's line under its progress bar: what the
	// source's runs list and what each item adds. Empty: no caption.
	RunCaption string `json:"runCaption,omitempty"`
	// ChartCaption and WorkListCaption are the run page's lines beside its
	// known-against-finished chart and its work list: what the chart's
	// "known" line counts and what a row is, for this source. Empty: none.
	ChartCaption    string `json:"chartCaption,omitempty"`
	WorkListCaption string `json:"workListCaption,omitempty"`
	// RunKinds are the run kinds (the scrape-kind label) this source's runs
	// carry, and ItemKinds the progress item kinds they report, so the run
	// page can tell a run's source, a scheduled run (kind cronjob) by its
	// items.
	RunKinds  []Kind   `json:"runKinds"`
	ItemKinds []string `json:"itemKinds"`
	// Media has an entry for every Media, supported or not, and each
	// supported one an entry for every scope.
	Media   []MediaSupport `json:"media"`
	Options []Option       `json:"options"`

	// title reads one pasted title: its id for this source, and whether it
	// was a URL (which names its source) rather than a bare id (which may
	// fit several). ok is false when it is not this source's.
	title func(media Media, raw string) (id string, url, ok bool)
	// build makes the Job plan; Summary is filled in by the caller.
	build func(c Catalogue, r SourceRun) (JobPlan, error)
	// describe, when set, words the run's titles for its summary in place
	// of the scope's usual words ("" keeps them).
	describe func(r SourceRun) string
	// Alongside is said about this source's run when another source is in
	// the same request.
	Alongside []AlongsideNote `json:"alongside,omitempty"`
}

// AlongsideNote is a note a run carries when Source is picked with it.
type AlongsideNote struct {
	Source string `json:"source"`
	Note   string `json:"note"`
}

type MediaSupport struct {
	Media     Media          `json:"media"`
	Supported bool           `json:"supported"`
	Reason    string         `json:"reason,omitempty"`
	Scopes    []ScopeSupport `json:"scopes,omitempty"`
}

type ScopeSupport struct {
	Scope     TitleScope `json:"scope"`
	Supported bool       `json:"supported"`
	// Reason says why not, when not supported.
	Reason string `json:"reason,omitempty"`
	// Note says what the run does and how long it takes, when supported.
	Note string `json:"note,omitempty"`
	// AllNew: for Recently updated, the source can also take every new
	// title with no window at all (since "all").
	AllNew bool `json:"allNew,omitempty"`
}

// OptionType is how an option's value is given.
type OptionType string

const (
	OptionBool OptionType = "bool"
	OptionInt  OptionType = "int"
	// OptionChoices is a list of Choices values: only those for the
	// request's media, and every Required one. Absent, it is Default (for
	// the media); a list of all of them is the same as leaving it out.
	OptionChoices OptionType = "choices"
)

type Option struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	// Short is how a run's summary mentions a value other than the
	// default: a phrase for a bool ("dry run"), a format for an int
	// ("at most %d").
	Short   string         `json:"short,omitempty"`
	Help    string         `json:"help,omitempty"`
	Type    OptionType     `json:"type"`
	Default any            `json:"default"`
	Min     *int           `json:"min,omitempty"`
	Max     *int           `json:"max,omitempty"`
	Choices []OptionChoice `json:"choices,omitempty"`
	// Media and Scopes limit where the option applies (empty = everywhere).
	Media  []Media      `json:"media,omitempty"`
	Scopes []TitleScope `json:"scopes,omitempty"`
}

type OptionChoice struct {
	Value string  `json:"value"`
	Label string  `json:"label"`
	Media []Media `json:"media,omitempty"`
	// Required choices are always in the list: a list without them is
	// refused, and so is an empty one.
	Required bool `json:"required,omitempty"`
}

func (o Option) appliesTo(m Media, s TitleScope) bool {
	return (len(o.Media) == 0 || slices.Contains(o.Media, m)) && (len(o.Scopes) == 0 || slices.Contains(o.Scopes, s))
}

func (o Option) choicesFor(m Media) []string {
	var out []string
	for _, c := range o.Choices {
		if len(c.Media) == 0 || slices.Contains(c.Media, m) {
			out = append(out, c.Value)
		}
	}
	return out
}

// Catalog is what GET /api/scrapes/sources serves.
type Catalog struct {
	Media   []MediaDef `json:"media"`
	Scopes  []ScopeDef `json:"scopes"`
	Seasons []string   `json:"seasons"`
	// Years is the range a season or year scope takes.
	Years YearRange `json:"years"`
	// Since is the window Recently updated takes, in days.
	Since   SinceRange `json:"since"`
	Sources []Source   `json:"sources"`
}

type SinceRange struct {
	MinDays int `json:"minDays"`
	MaxDays int `json:"maxDays"`
	// Presets are the windows the form offers first; any whole number of
	// days in range is taken.
	Presets []int `json:"presets"`
}

type YearRange struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

// sinceAll is the updated window meaning every new title.
const sinceAll = "all"

// Sources returns the request choices and the registry.
func Sources() Catalog {
	return Catalog{
		Media:   mediaDefs,
		Scopes:  scopeDefs,
		Seasons: []string{"WINTER", "SPRING", "SUMMER", "FALL"},
		Years:   YearRange{Min: minYear, Max: time.Now().UTC().Year() + maxYearsAhead},
		Since:   SinceRange{MinDays: 1, MaxDays: maxDays, Presets: []int{1, 7, 30, 90}},
		Sources: registry,
	}
}

func findSource(id string) (Source, bool) {
	for _, s := range registry {
		if s.ID == id {
			return s, true
		}
	}
	return Source{}, false
}

func (s Source) mediaSupport(m Media) MediaSupport {
	for _, ms := range s.Media {
		if ms.Media == m {
			return ms
		}
	}
	return MediaSupport{Media: m, Reason: s.Label + " does not scrape " + string(m)}
}

func (s Source) scopeSupport(m Media, scope TitleScope) ScopeSupport {
	ms := s.mediaSupport(m)
	if !ms.Supported {
		return ScopeSupport{Scope: scope, Reason: ms.Reason}
	}
	for _, ss := range ms.Scopes {
		if ss.Scope == scope {
			return ss
		}
	}
	return ScopeSupport{Scope: scope, Reason: s.Label + " cannot do that"}
}

// ScrapeRequest is the uniform request: POST /api/scrapes/requests.
type ScrapeRequest struct {
	Media   Media             `json:"media"`
	Scope   ScopeRequest      `json:"scope"`
	Sources []SourceSelection `json:"sources"`
	// Start even when a run that would clash is already going.
	Force bool `json:"force,omitempty"`
}

type ScopeRequest struct {
	Type   TitleScope `json:"type"`
	Season string     `json:"season,omitempty"`
	Year   int        `json:"year,omitempty"`
	// Titles are URLs or ids of any selected source; a URL goes to the
	// source it names, a bare id to the one selected source it fits.
	Titles []string `json:"titles,omitempty"`
	// Since is a window back from now: "7d" or "12h", or "all" (every new
	// title, no window) for a source whose updated scope has AllNew.
	Since string `json:"since,omitempty"`
}

type SourceSelection struct {
	ID      string                     `json:"id"`
	Options map[string]json.RawMessage `json:"options,omitempty"`
}

// SourceRun is one source's share of a validated request.
type SourceRun struct {
	Media  Media
	Scope  TitleScope
	Season string // WINTER..FALL
	Year   int
	// IDs are this source's titles, normalised by its title func.
	IDs []string
	// Since is the checked window ("7d", or "all"); SinceText says it in
	// words.
	Since     string
	SinceText string
	Options   OptionValues
}

// OptionValues are a source's options, checked, with defaults filled in.
type OptionValues map[string]any

func (v OptionValues) Bool(id string) bool {
	b, _ := v[id].(bool)
	return b
}

func (v OptionValues) Int(id string) int {
	n, _ := v[id].(int)
	return n
}

func (v OptionValues) Strings(id string) []string {
	s, _ := v[id].([]string)
	return s
}

// PlanRequest validates req against the registry and returns one Job plan
// per selected source, in the order they were given.
func (c Catalogue) PlanRequest(req ScrapeRequest) ([]JobPlan, error) {
	if !slices.ContainsFunc(mediaDefs, func(d MediaDef) bool { return d.ID == req.Media }) {
		return nil, invalid("media must be anime or manga")
	}
	if !slices.ContainsFunc(scopeDefs, func(d ScopeDef) bool { return d.ID == req.Scope.Type }) {
		return nil, invalid("scope.type must be one of season, year, ids, updated, catalog, all")
	}
	if len(req.Sources) == 0 {
		return nil, invalid("pick at least one source")
	}

	base := SourceRun{Media: req.Media, Scope: req.Scope.Type}
	if err := c.checkScope(req.Scope, &base); err != nil {
		return nil, err
	}

	var sources []Source
	seen := map[string]bool{}
	for _, sel := range req.Sources {
		src, ok := findSource(sel.ID)
		if !ok {
			return nil, invalid("unknown source %q", sel.ID)
		}
		if seen[src.ID] {
			return nil, invalid("source %s given twice", src.ID)
		}
		seen[src.ID] = true
		ss := src.scopeSupport(req.Media, req.Scope.Type)
		if !ss.Supported {
			return nil, invalid("%s: %s", src.Label, ss.Reason)
		}
		if base.Since == sinceAll && !ss.AllNew {
			return nil, invalid("%s needs a window of days, not all new", src.Label)
		}
		sources = append(sources, src)
	}

	var ids map[string][]string
	if req.Scope.Type == TitlesIDs {
		var err error
		if ids, err = routeTitles(req.Media, req.Scope.Titles, sources); err != nil {
			return nil, err
		}
	}

	plans := make([]JobPlan, 0, len(sources))
	for i, src := range sources {
		run := base
		run.IDs = ids[src.ID]
		opts, err := checkOptions(src, req.Media, req.Scope.Type, req.Sources[i].Options)
		if err != nil {
			return nil, err
		}
		run.Options = opts
		plan, err := src.build(c, run)
		if err != nil {
			return nil, err
		}
		plan.Summary = summarize(src, run)
		plan.Source = src.ID
		plan.Note = src.scopeSupport(req.Media, req.Scope.Type).Note
		for _, a := range src.Alongside {
			if seen[a.Source] {
				plan.Note = strings.TrimSpace(plan.Note + " " + a.Note)
			}
		}
		plans = append(plans, plan)
	}
	return plans, nil
}

// checkScope checks the fields the scope needs, and ignores the others.
func (c Catalogue) checkScope(s ScopeRequest, run *SourceRun) error {
	switch s.Type {
	case TitlesSeason:
		season := strings.ToUpper(strings.TrimSpace(s.Season))
		if !seasons[season] {
			return invalid("season must be one of WINTER, SPRING, SUMMER, FALL")
		}
		run.Season = season
		fallthrough
	case TitlesYear:
		if err := c.checkYear(s.Year); err != nil {
			return err
		}
		run.Year = s.Year
	case TitlesUpdated:
		if strings.EqualFold(strings.TrimSpace(s.Since), sinceAll) {
			run.Since, run.SinceText = sinceAll, "all new"
			return nil
		}
		window, text, err := syncWindow(s.Since)
		if err != nil {
			return invalid("since must be a window like 7d or 12h, at most %dd, or all", maxDays)
		}
		run.Since, run.SinceText = window, text
	}
	return nil
}

// routeTitles hands each pasted title to the selected source it belongs to:
// a URL to the source it names, a bare id to the one source it fits. Every
// selected source must end up with at least one.
func routeTitles(media Media, titles []string, sources []Source) (map[string][]string, error) {
	out := map[string][]string{}
	dup := map[string]bool{}
	labels := make([]string, len(sources))
	for i, s := range sources {
		labels[i] = s.Label
	}
	n := 0
	for _, raw := range titles {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		var owners []string
		var ownerIDs []string
		for _, src := range sources {
			id, url, ok := src.title(media, t)
			if !ok {
				continue
			}
			if url {
				owners, ownerIDs = []string{src.ID}, []string{id}
				break
			}
			owners = append(owners, src.ID)
			ownerIDs = append(ownerIDs, id)
		}
		switch len(owners) {
		case 0:
			return nil, invalid("%q is not a %s URL or id for %s", t, strings.Join(labels, " or "), media)
		case 1:
		default:
			return nil, invalid("%q could be a %s id: paste its URL instead", t, strings.Join(sourceLabels(owners), " or "))
		}
		key := owners[0] + "\x00" + ownerIDs[0]
		if dup[key] {
			continue
		}
		dup[key] = true
		out[owners[0]] = append(out[owners[0]], ownerIDs[0])
		n++
	}
	if n == 0 {
		return nil, invalid("paste at least one title")
	}
	for _, src := range sources {
		if len(out[src.ID]) == 0 {
			return nil, invalid("none of the titles is a %s %s: paste one, or untick %s", src.Label, media, src.Label)
		}
		if len(out[src.ID]) > maxTitles {
			return nil, invalid("at most %d %s titles per run", maxTitles, src.Label)
		}
	}
	return out, nil
}

func sourceLabels(ids []string) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		s, _ := findSource(id)
		out[i] = s.Label
	}
	return out
}

// checkOptions parses a source's options against its spec: unknown options
// and ones that do not apply to this media and scope are refused, so a
// request can never carry a setting that silently does nothing.
func checkOptions(src Source, media Media, scope TitleScope, given map[string]json.RawMessage) (OptionValues, error) {
	out := OptionValues{}
	// Registry order, then whatever is left over, sorted: the same request
	// always fails on the same option.
	for _, opt := range src.Options {
		raw, ok := given[opt.ID]
		if !ok {
			if opt.appliesTo(media, scope) {
				switch d := opt.Default.(type) {
				case []string:
					// Only the choices this media has.
					allowed := opt.choicesFor(media)
					out[opt.ID] = slices.DeleteFunc(append([]string{}, d...), func(v string) bool { return !slices.Contains(allowed, v) })
				default:
					out[opt.ID] = d
				}
			}
			continue
		}
		if !opt.appliesTo(media, scope) {
			return nil, invalid("%s: %s does not apply here", src.Label, opt.Label)
		}
		v, err := parseOption(opt, media, raw)
		if err != nil {
			return nil, invalid("%s: %s: %s", src.Label, opt.Label, err)
		}
		out[opt.ID] = v
	}
	var unknown []string
	for id := range given {
		if !slices.ContainsFunc(src.Options, func(o Option) bool { return o.ID == id }) {
			unknown = append(unknown, id)
		}
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		return nil, invalid("%s has no option %q", src.Label, unknown[0])
	}
	return out, nil
}

func parseOption(opt Option, media Media, raw json.RawMessage) (any, error) {
	if t := bytes.TrimSpace(raw); len(t) == 0 || bytes.Equal(t, []byte("null")) {
		// Leave an option out for its default; null is a mistake.
		return nil, fmt.Errorf("must not be null")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	switch opt.Type {
	case OptionBool:
		var b bool
		if err := dec.Decode(&b); err != nil {
			return nil, fmt.Errorf("must be true or false")
		}
		return b, nil
	case OptionInt:
		var f float64
		if err := dec.Decode(&f); err != nil || f != math.Trunc(f) {
			return nil, fmt.Errorf("must be a whole number")
		}
		n := int(f)
		if (opt.Min != nil && n < *opt.Min) || (opt.Max != nil && n > *opt.Max) {
			return nil, fmt.Errorf("must be between %d and %d", deref(opt.Min), deref(opt.Max))
		}
		return n, nil
	case OptionChoices:
		var vals []string
		if err := dec.Decode(&vals); err != nil {
			return nil, fmt.Errorf("must be a list")
		}
		allowed := opt.choicesFor(media)
		var out []string
		for _, v := range vals {
			v = strings.ToLower(strings.TrimSpace(v))
			if !slices.Contains(allowed, v) {
				return nil, fmt.Errorf("must be any of %s", strings.Join(allowed, ", "))
			}
			if !slices.Contains(out, v) {
				out = append(out, v)
			}
		}
		for _, c := range opt.Choices {
			if c.Required && slices.Contains(allowed, c.Value) && !slices.Contains(out, c.Value) {
				return nil, fmt.Errorf("must include %s", strings.ToLower(c.Label))
			}
		}
		return out, nil
	}
	return nil, fmt.Errorf("unknown option type")
}

func deref(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// summarize is the run's one line, the same shape for every source:
// "Anime · Winter 2027 · AniList", then any options that change the run.
func summarize(src Source, r SourceRun) string {
	parts := []string{strings.ToUpper(string(r.Media[:1])) + string(r.Media[1:])}
	switch r.Scope {
	case TitlesSeason:
		parts = append(parts, fmt.Sprintf("%s %d", r.Season[:1]+strings.ToLower(r.Season[1:]), r.Year))
	case TitlesYear:
		parts = append(parts, fmt.Sprintf("%d", r.Year))
	case TitlesIDs:
		noun := "titles"
		if len(r.IDs) == 1 {
			noun = "title"
		}
		parts = append(parts, fmt.Sprintf("%d %s", len(r.IDs), noun))
	case TitlesUpdated:
		if r.SinceText == "all new" {
			parts = append(parts, "All new")
		} else {
			parts = append(parts, "Updated in "+r.SinceText)
		}
	case TitlesCatalog:
		parts = append(parts, "Titles we have")
	case TitlesAll:
		parts = append(parts, "Everything")
	}
	if src.describe != nil {
		if d := src.describe(r); d != "" {
			parts[1] = d
		}
	}
	parts = append(parts, src.Label)
	line := strings.Join(parts, " · ")

	var extra []string
	for _, opt := range src.Options {
		v, ok := r.Options[opt.ID]
		if !ok {
			continue
		}
		switch x := v.(type) {
		case bool:
			if x && opt.Short != "" {
				extra = append(extra, opt.Short)
			}
		case int:
			if x != defaultInt(opt.Default) && opt.Short != "" {
				extra = append(extra, fmt.Sprintf(opt.Short, x))
			}
		case []string:
			if len(x) > 0 && len(x) < len(opt.choicesFor(r.Media)) {
				extra = append(extra, strings.Join(x, ", "))
			}
		}
	}
	if len(extra) > 0 {
		line += " (" + strings.Join(extra, "; ") + ")"
	}
	return line
}

func defaultInt(v any) int {
	n, _ := v.(int)
	return n
}
