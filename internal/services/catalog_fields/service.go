// Package catalog_fields is the admin's view of the catalog merge: the
// source order per field (field_precedence) and, per title, which source
// supplied each merged field, what every source says, and locks.
//
// anime-scraper-go's merger applies the same tables: a locked field is never
// overwritten; the first source in the field's list with a value wins; a
// source not in the list never wins; nothing is cleared; a source whose
// record is older than StaleAfter drops to the end of every list; the image
// is the highest resolution any source has.
package catalog_fields

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	repo "github.com/weeb-vip/scraper-api/internal/db/repositories/catalog_fields"
	"github.com/weeb-vip/scraper-api/internal/logger"
	"go.uber.org/zap"
)

var (
	// ErrInvalid: the request breaks a rule (unknown kind, field or
	// source, an empty list, a source with no value).
	ErrInvalid = errors.New("invalid")
	// ErrNotFound: no such title or field.
	ErrNotFound = errors.New("not found")
)

const searchLimit = 20

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// CatalogFieldsServiceImpl is the field precedence and provenance admin.
type CatalogFieldsServiceImpl interface {
	Precedence(ctx context.Context) (*PrecedenceView, error)
	// SavePrecedence sets kind's lists (field to sources).
	SavePrecedence(ctx context.Context, kind string, lists map[string][]string, by string) (*SaveResult, error)
	// ResetPrecedence sets a field's list back to the default.
	ResetPrecedence(ctx context.Context, kind, field, by string) (*PrecedenceView, error)
	Search(ctx context.Context, kind, query string) ([]repo.TitleRef, error)
	TitleFields(ctx context.Context, kind, id string) (*TitleView, error)
	// SetLock locks or unlocks a field of a title.
	SetLock(ctx context.Context, kind, id, field string, locked bool, by string) (*TitleView, error)
	// UseSource sets a field to what source says and locks it.
	UseSource(ctx context.Context, kind, id, field, source, by string) (*TitleView, error)
}

type CatalogFieldsService struct {
	Repo repo.CatalogFieldsRepositoryImpl
	Now  func() time.Time
}

func NewCatalogFieldsService(r repo.CatalogFieldsRepositoryImpl) CatalogFieldsServiceImpl {
	return &CatalogFieldsService{Repo: r}
}

func (s *CatalogFieldsService) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// NormKind is kind as the tables name it ("manga" is "work"), or "".
func NormKind(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "anime":
		return "anime"
	case "work", "manga":
		return "work"
	}
	return ""
}

func kindLabel(kind string) string {
	if kind == "work" {
		return "Manga"
	}
	return "Anime"
}

func sourceLabel(kind, s string) string {
	for _, d := range sources[kind] {
		if d.Source == s {
			return d.Label
		}
	}
	return s
}

// ---------------------------------------------------------------- precedence

// PrecedenceView is every kind's lists.
// SaveResult is a committed save: the lists saved, the fields that changed,
// and every list read back afterwards (nil when that read failed: the save
// still stands).
type SaveResult struct {
	Precedence *PrecedenceView     `json:"precedence"`
	Changed    []string            `json:"changed"`
	Saved      map[string][]string `json:"saved"`
}

type PrecedenceView struct {
	StaleAfterDays int              `json:"staleAfterDays"`
	Kinds          []KindPrecedence `json:"kinds"`
}

type KindPrecedence struct {
	Kind  string `json:"kind"`
	Label string `json:"label"`
	// Sources is every source a list may name.
	Sources []SourceDef       `json:"sources"`
	Fields  []FieldPrecedence `json:"fields"`
}

type FieldPrecedence struct {
	FieldDef
	// Sources is the stored list (nil for the image, which has none).
	Sources        []string   `json:"sources"`
	DefaultSources []string   `json:"defaultSources"`
	IsDefault      bool       `json:"isDefault"`
	UpdatedAt      *time.Time `json:"updatedAt,omitempty"`
	UpdatedBy      string     `json:"updatedBy,omitempty"`
	// Ignored is what the merger would drop from the stored list (unknown
	// or repeated sources).
	Ignored []string `json:"ignored,omitempty"`
}

// usable is a stored list as the merger applies it: unknown and repeated
// sources dropped; an empty result means the default applies.
func usable(kind string, list []string) (kept, dropped []string) {
	seen := map[string]bool{}
	for _, s := range list {
		if !knownSource(kind, s) || seen[s] {
			dropped = append(dropped, s)
			continue
		}
		seen[s] = true
		kept = append(kept, s)
	}
	return kept, dropped
}

func (s *CatalogFieldsService) Precedence(ctx context.Context) (*PrecedenceView, error) {
	rows, err := s.Repo.Precedence(ctx)
	if err != nil {
		return nil, err
	}
	byKey := map[string]repo.Precedence{}
	for _, r := range rows {
		byKey[r.MediaKind+"/"+r.Field] = r
	}
	view := &PrecedenceView{StaleAfterDays: int(StaleAfter / (24 * time.Hour))}
	for _, kind := range Kinds {
		kp := KindPrecedence{Kind: kind, Label: kindLabel(kind), Sources: Sources(kind), Fields: []FieldPrecedence{}}
		for _, def := range Fields(kind) {
			fp := FieldPrecedence{FieldDef: def}
			if r, ok := byKey[kind+"/"+def.Field]; ok && !def.Resolution {
				at := r.UpdatedAt
				fp.Sources, fp.DefaultSources = r.Sources, r.DefaultSources
				fp.UpdatedAt, fp.UpdatedBy = &at, r.UpdatedBy
				fp.IsDefault = equal(r.Sources, r.DefaultSources)
				_, fp.Ignored = usable(kind, r.Sources)
			} else if !def.Resolution {
				// No row (the migration not run yet): nothing to show.
				continue
			}
			kp.Fields = append(kp.Fields, fp)
		}
		view.Kinds = append(view.Kinds, kp)
	}
	return view, nil
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (s *CatalogFieldsService) SavePrecedence(ctx context.Context, kind string, lists map[string][]string, by string) (*SaveResult, error) {
	k := NormKind(kind)
	if k == "" {
		return nil, fmt.Errorf("%w: unknown kind %q", ErrInvalid, kind)
	}
	if len(lists) == 0 {
		return nil, fmt.Errorf("%w: no fields to save", ErrInvalid)
	}
	clean := map[string][]string{}
	for f, list := range lists {
		def := fieldDef(k, f)
		if def == nil || def.Field != f {
			return nil, fmt.Errorf("%w: %s has no field %q", ErrInvalid, kindLabel(k), f)
		}
		if def.Resolution {
			return nil, fmt.Errorf("%w: %s has no source list (the highest resolution wins)", ErrInvalid, def.Label)
		}
		if len(list) == 0 {
			return nil, fmt.Errorf("%w: %s needs at least one source", ErrInvalid, def.Label)
		}
		kept, dropped := usable(k, list)
		if len(dropped) > 0 {
			return nil, fmt.Errorf("%w: %s: unknown or repeated source %s", ErrInvalid, def.Label, strings.Join(dropped, ", "))
		}
		clean[f] = kept
	}
	changed, err := s.Repo.SavePrecedence(ctx, k, clean, by)
	if errors.Is(err, repo.ErrNotFound) {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, err)
	}
	if err != nil {
		return nil, err
	}
	logger.FromCtx(ctx).Info("field precedence saved",
		zap.String("kind", k), zap.Strings("changed", changed), zap.String("by", by), zap.Any("lists", clean))
	view, err := s.Precedence(ctx)
	if changed == nil {
		changed = []string{}
	}
	if err != nil {
		// The save committed: say so, without the lists read back.
		logger.FromCtx(ctx).Warn("field precedence saved but not read back", zap.String("kind", k), zap.Error(err))
		view = nil
	}
	return &SaveResult{Precedence: view, Changed: changed, Saved: clean}, nil
}

func (s *CatalogFieldsService) ResetPrecedence(ctx context.Context, kind, field, by string) (*PrecedenceView, error) {
	k := NormKind(kind)
	def := fieldDef(k, field)
	if k == "" || def == nil || def.Field != field || def.Resolution {
		return nil, fmt.Errorf("%w: no list for %s %q", ErrInvalid, kind, field)
	}
	changed, err := s.Repo.ResetPrecedence(ctx, k, field, by)
	if errors.Is(err, repo.ErrNotFound) {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, err)
	}
	if err != nil {
		return nil, err
	}
	if changed {
		logger.FromCtx(ctx).Info("field precedence reset to default",
			zap.String("kind", k), zap.String("field", field), zap.String("by", by))
	}
	return s.Precedence(ctx)
}

// lists is the precedence as the merger applies it to kind: stored lists
// with what it ignores dropped, the default where nothing is left.
func (s *CatalogFieldsService) lists(ctx context.Context, kind string) (map[string][]string, error) {
	rows, err := s.Repo.Precedence(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, r := range rows {
		if r.MediaKind != kind {
			continue
		}
		kept, _ := usable(kind, r.Sources)
		if len(kept) == 0 {
			kept, _ = usable(kind, r.DefaultSources)
		}
		out[r.Field] = kept
	}
	return out, nil
}

// ---------------------------------------------------------------- titles

func (s *CatalogFieldsService) Search(ctx context.Context, kind, query string) ([]repo.TitleRef, error) {
	k := NormKind(kind)
	if k == "" {
		return nil, fmt.Errorf("%w: unknown kind %q", ErrInvalid, kind)
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return []repo.TitleRef{}, nil
	}
	out, err := s.Repo.Search(ctx, k, query, searchLimit)
	if out == nil {
		out = []repo.TitleRef{}
	}
	return out, err
}

// TitleView is a title's merged fields and where each came from.
type TitleView struct {
	Kind           string       `json:"kind"`
	ID             string       `json:"id"`
	Title          string       `json:"title"`
	MalID          *int         `json:"malId,omitempty"`
	Type           *string      `json:"type,omitempty"`
	StaleAfterDays int          `json:"staleAfterDays"`
	Sources        []SourceView `json:"sources"`
	Fields         []FieldView  `json:"fields"`
}

// SourceView is a source with a stored record of the title.
type SourceView struct {
	Source    string    `json:"source"`
	Label     string    `json:"label"`
	SourceID  string    `json:"sourceId"`
	URL       string    `json:"url,omitempty"`
	FetchedAt time.Time `json:"fetchedAt"`
	Stale     bool      `json:"stale"`
	// Unreadable is set when the record could not be read (the merger
	// skips it too).
	Unreadable bool `json:"unreadable,omitempty"`
}

type FieldView struct {
	FieldDef
	Current *Value `json:"current"`
	// Source supplied the current value; SourceAssumed when no provenance
	// row says so (the merger takes such a column to be MAL's).
	Source        string     `json:"source"`
	SourceLabel   string     `json:"sourceLabel"`
	SourceAssumed bool       `json:"sourceAssumed,omitempty"`
	Locked        bool       `json:"locked"`
	LockedBy      *string    `json:"lockedBy,omitempty"`
	UpdatedAt     *time.Time `json:"updatedAt,omitempty"`
	// Order is the list as it applies to this title: stale sources moved to
	// the end. Nil for the image.
	Order []string `json:"order"`
	// Candidates is every listed source (in Order) and then every other
	// source with a record.
	Candidates []Candidate `json:"candidates"`
	// NextPick is the source the next merge would take the field from by
	// these rules ("" when locked or nobody has a value): a preview, the
	// merger decides.
	NextPick string `json:"nextPick"`
}

type Candidate struct {
	Source string `json:"source"`
	Label  string `json:"label"`
	// Rank is the 1-based place in Order; 0 for a source not in the list,
	// which never wins.
	Rank      int    `json:"rank"`
	Listed    bool   `json:"listed"`
	Stale     bool   `json:"stale"`
	HasRecord bool   `json:"hasRecord"`
	Value     *Value `json:"value"`
	// MatchesCurrent: the value is the column's.
	MatchesCurrent bool `json:"matchesCurrent"`
}

// demote is list with stale sources moved to the end, in their order.
func demote(list []string, stale map[string]bool) []string {
	out := make([]string, 0, len(list))
	var last []string
	for _, s := range list {
		if stale[s] {
			last = append(last, s)
			continue
		}
		out = append(out, s)
	}
	return append(out, last...)
}

func validTitle(kind, id string) (string, error) {
	k := NormKind(kind)
	if k == "" {
		return "", fmt.Errorf("%w: unknown kind %q", ErrInvalid, kind)
	}
	if !uuidPattern.MatchString(id) {
		return "", fmt.Errorf("%w: no %s %q", ErrNotFound, k, id)
	}
	return k, nil
}

func (s *CatalogFieldsService) TitleFields(ctx context.Context, kind, id string) (*TitleView, error) {
	k, err := validTitle(kind, id)
	if err != nil {
		return nil, err
	}
	t, err := s.Repo.Title(ctx, k, id)
	if errors.Is(err, repo.ErrNotFound) {
		return nil, fmt.Errorf("%w: no %s %s", ErrNotFound, k, id)
	}
	if err != nil {
		return nil, err
	}
	provRows, err := s.Repo.Provenance(ctx, k, id)
	if err != nil {
		return nil, err
	}
	records, err := s.Repo.SourceRecords(ctx, k, id)
	if err != nil {
		return nil, err
	}
	lists, err := s.lists(ctx, k)
	if err != nil {
		return nil, err
	}
	resolve := func(ctx context.Context, source, sourceID string) (string, error) {
		w, err := s.Repo.WorkBySourceID(ctx, source, sourceID)
		if err != nil || w == nil {
			return "", err
		}
		return w.ID, nil
	}

	view := &TitleView{Kind: k, ID: t.ID, Title: displayTitle(t), MalID: t.MalID, Type: t.Type,
		StaleAfterDays: int(StaleAfter / (24 * time.Hour)), Sources: []SourceView{}, Fields: []FieldView{}}
	picked, err := pickRecords(ctx, k, records, resolve)
	if err != nil {
		return nil, err
	}
	cands := picked.vals
	stale := map[string]bool{}
	// live, as in the merger: MAL always, and every source with a stored
	// record, readable or not (the row's value from it keeps standing).
	live := map[string]bool{rowSource: true}
	now := s.now()
	for src, at := range picked.fetched {
		if now.Sub(at) > StaleAfter {
			stale[src] = true
		}
	}
	for i, r := range records {
		live[r.Source] = true
		sv := SourceView{Source: r.Source, Label: sourceLabel(k, r.Source), SourceID: r.SourceID, FetchedAt: r.FetchedAt,
			Stale: now.Sub(r.FetchedAt) > StaleAfter, Unreadable: picked.unreadable[i]}
		if r.URL != nil {
			sv.URL = *r.URL
		}
		view.Sources = append(view.Sources, sv)
	}

	current := currentValues(k, t)
	prov := map[string]repo.Provenance{}
	for _, p := range provRows {
		prov[p.Field] = p
	}
	for _, def := range Fields(k) {
		fv := FieldView{FieldDef: def, Candidates: []Candidate{}}
		cur, hasCur := current[def.Field]
		var curPtr *value
		if hasCur {
			curPtr = &cur
			fv.Current = cur.view()
		}
		p, hasProv := prov[def.Column]
		fv.Source, fv.SourceAssumed = rowSource, true
		if hasProv && p.Source != "" {
			fv.Source, fv.SourceAssumed = p.Source, false
			fv.Locked, fv.LockedBy = p.Locked, p.LockedBy
			at := p.UpdatedAt
			fv.UpdatedAt = &at
		}
		fv.SourceLabel = sourceLabel(k, fv.Source)

		candidate := func(src string, rank int) Candidate {
			c := Candidate{Source: src, Label: sourceLabel(k, src), Rank: rank, Listed: rank > 0, Stale: stale[src]}
			vals, ok := cands[src]
			c.HasRecord = ok
			if v, ok := vals[def.Field]; ok {
				c.Value = v.view()
				c.MatchesCurrent = same(&v, curPtr)
			}
			return c
		}
		listed := map[string]bool{}
		if !def.Resolution {
			fv.Order = demote(lists[def.Field], stale)
			for i, src := range fv.Order {
				listed[src] = true
				fv.Candidates = append(fv.Candidates, candidate(src, i+1))
			}
		}
		var others []string
		for src := range cands {
			if !listed[src] {
				others = append(others, src)
			}
		}
		sort.Strings(others)
		for _, src := range others {
			c := candidate(src, 0)
			if def.Resolution {
				c.Listed = true // every source competes on resolution
			}
			fv.Candidates = append(fv.Candidates, c)
		}
		if def.Resolution {
			sort.SliceStable(fv.Candidates, func(i, j int) bool {
				return width(fv.Candidates[i].Value) > width(fv.Candidates[j].Value)
			})
		}
		if !fv.Locked {
			fv.NextPick = nextPick(def, fv.Order, cands, fv.Source, live[fv.Source], curPtr)
		}
		view.Fields = append(view.Fields, fv)
	}
	return view, nil
}

func width(v *Value) int {
	if v == nil {
		return -1
	}
	return v.Width
}

// nextPick is the merger's choice for an unlocked field (see the package
// comment): the row's value stands for its source while that source still
// has a live record (MAL always).
func nextPick(def FieldDef, order []string, cands map[string]map[string]value, rowSrc string, rowLive bool, current *value) string {
	has := func(src string) (value, bool) {
		if v, ok := cands[src][def.Field]; ok {
			return v, true
		}
		if src == rowSrc && rowLive && current != nil {
			return *current, true
		}
		return value{}, false
	}
	if def.Resolution {
		best, bestW := "", -1
		if rowLive && current != nil {
			best, bestW = rowSrc, nominalImageWidth[rowSrc]
		}
		srcs := make([]string, 0, len(cands))
		for s := range cands {
			srcs = append(srcs, s)
		}
		sort.Strings(srcs)
		for _, s := range srcs {
			if v, ok := cands[s]["image"]; ok && (best == "" || v.width > bestW) {
				best, bestW = s, v.width
			}
		}
		return best
	}
	for _, src := range order {
		if v, ok := has(src); ok && !v.partial() {
			return src
		}
	}
	if current == nil && (def.Field == "start_date" || def.Field == "end_date") {
		for _, src := range order {
			if _, ok := has(src); ok {
				return src
			}
		}
	}
	return ""
}

func displayTitle(t *repo.Title) string {
	for _, s := range []*string{t.TitleEn, t.TitleRomaji, t.TitleNative} {
		if s != nil && strings.TrimSpace(*s) != "" {
			return *s
		}
	}
	return t.ID
}

func (s *CatalogFieldsService) field(kind, field string) (*FieldDef, error) {
	def := fieldDef(kind, field)
	if def == nil {
		return nil, fmt.Errorf("%w: %s has no field %q", ErrInvalid, kindLabel(kind), field)
	}
	return def, nil
}

func (s *CatalogFieldsService) SetLock(ctx context.Context, kind, id, field string, locked bool, by string) (*TitleView, error) {
	view, err := s.TitleFields(ctx, kind, id)
	if err != nil {
		return nil, err
	}
	def, err := s.field(view.Kind, field)
	if err != nil {
		return nil, err
	}
	// A lock with no provenance row records who the merger takes the
	// value to be from; an existing row keeps its source.
	source := rowSource
	for _, f := range view.Fields {
		if f.Field == def.Field {
			source = f.Source
		}
	}
	if err := s.Repo.SetLock(ctx, view.Kind, view.ID, def.Column, source, locked, by); err != nil {
		return nil, err
	}
	logger.FromCtx(ctx).Info("catalog field lock set",
		zap.String("kind", view.Kind), zap.String("id", view.ID), zap.String("column", def.Column),
		zap.Bool("locked", locked), zap.String("by", by))
	return s.TitleFields(ctx, view.Kind, view.ID)
}

func (s *CatalogFieldsService) UseSource(ctx context.Context, kind, id, field, source, by string) (*TitleView, error) {
	k, err := validTitle(kind, id)
	if err != nil {
		return nil, err
	}
	def, err := s.field(k, field)
	if err != nil {
		return nil, err
	}
	records, err := s.Repo.SourceRecords(ctx, k, id)
	if err != nil {
		return nil, err
	}
	resolve := func(ctx context.Context, src, sourceID string) (string, error) {
		w, err := s.Repo.WorkBySourceID(ctx, src, sourceID)
		if err != nil || w == nil {
			return "", err
		}
		return w.ID, nil
	}
	picked, err := pickRecords(ctx, k, records, resolve)
	if err != nil {
		return nil, err
	}
	vals, ok := picked.vals[source]
	if !ok {
		for _, r := range records {
			if r.Source == source {
				return nil, fmt.Errorf("%w: %s's record of this title is unreadable", ErrInvalid, sourceLabel(k, source))
			}
		}
	}
	var chosen *value
	if v, ok := vals[def.Field]; ok {
		chosen = &v
	}
	if chosen == nil {
		return nil, fmt.Errorf("%w: %s has no %s for this title", ErrInvalid, sourceLabel(k, source), strings.ToLower(def.Label))
	}
	if err := s.Repo.UseValue(ctx, k, id, def.Column, chosen.column(), source, by); err != nil {
		if errors.Is(err, repo.ErrNotFound) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, err)
		}
		return nil, err
	}
	logger.FromCtx(ctx).Info("catalog field set from a source",
		zap.String("kind", k), zap.String("id", id), zap.String("column", def.Column),
		zap.String("source", source), zap.String("by", by))
	return s.TitleFields(ctx, k, id)
}
