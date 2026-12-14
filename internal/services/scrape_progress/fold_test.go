package scrape_progress

import (
	"encoding/json"
	"math/rand"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	repo "github.com/weeb-vip/scraper-api/internal/db/repositories/scrape_progress"
)

var t0 = time.Date(2027, 1, 4, 14, 2, 0, 0, time.UTC)

func at(sec int) int64 { return t0.Add(time.Duration(sec) * time.Second).UnixMilli() }

func sp(s string) *string { return &s }

// A seasonal run in miniature: the season page queues an anime, the anime a
// cast list, the cast list a voice actor.
func seasonal() []Event {
	return []Event{
		{Ev: EvRunStarted, Run: "r", Seq: 1, Ts: at(0), Workers: 2, Command: "seasonal --season WINTER_2027 --headless --limit 2"},
		{Ev: EvItemQueued, Run: "r", Seq: 2, Ts: at(0), ID: "season:winter_2027", Kind: "season", Label: "Winter 2027 season page", URL: "https://myanimelist.net/anime/season/2027/winter", MaxAttempts: 4, Data: json.RawMessage(`{"url":"https://myanimelist.net/anime/season/2027/winter","seasonYear":"WINTER_2027"}`)},
		{Ev: EvItemStarted, Run: "r", Seq: 3, Ts: at(1), ID: "season:winter_2027", Worker: 1, Attempt: 1},
		{Ev: EvItemQueued, Run: "r", Seq: 4, Ts: at(6), ID: "anime:61003", Kind: "anime", Parent: sp("season:winter_2027"), Label: "Moonlit Garden", URL: "https://myanimelist.net/anime/61003/Moonlit_Garden", MaxAttempts: 4},
		{Ev: EvItemFinished, Run: "r", Seq: 5, Ts: at(7), ID: "season:winter_2027", Attempt: 1, Outcome: "ok", Ms: 6000},
		{Ev: EvItemStarted, Run: "r", Seq: 6, Ts: at(8), ID: "anime:61003", Worker: 2, Attempt: 1},
		{Ev: EvItemFailed, Run: "r", Seq: 7, Ts: at(18), ID: "anime:61003", Attempt: 1, WillRetry: true, Error: "No english or japanese title, should retry", ErrorClass: "parse", Ms: 10000},
		{Ev: EvItemStarted, Run: "r", Seq: 8, Ts: at(20), ID: "anime:61003", Worker: 1, Attempt: 2},
		{Ev: EvItemQueued, Run: "r", Seq: 9, Ts: at(25), ID: "cast:61003", Kind: "cast", Parent: sp("anime:61003"), Label: "Moonlit Garden", URL: "https://myanimelist.net/anime/61003/Moonlit_Garden", MaxAttempts: 4, Data: json.RawMessage(`{"url":"https://myanimelist.net/anime/61003/Moonlit_Garden","id":"uuid-1","type":"characters_staff"}`)},
		{Ev: EvItemFinished, Run: "r", Seq: 10, Ts: at(26), ID: "anime:61003", Attempt: 2, Outcome: "partial", Ms: 6000, Warnings: []string{"Page load timed out after 15000ms"}, Label: "Moonlit Garden (TV)"},
		{Ev: EvItemStarted, Run: "r", Seq: 11, Ts: at(27), ID: "cast:61003", Worker: 2, Attempt: 1},
		{Ev: EvItemQueued, Run: "r", Seq: 12, Ts: at(30), ID: "person:118", Kind: "person", Parent: sp("cast:61003"), Label: "Park, Romi", URL: "https://myanimelist.net/people/118/Romi_Park", MaxAttempts: 4, Data: json.RawMessage(`{"url":"https://myanimelist.net/people/118/Romi_Park","givenName":"Romi","familyName":"Park","type":"voice_actor"}`)},
	}
}

func fold(events []Event) (*repo.ScrapeRun, map[string]*repo.ScrapeRunItem) {
	run := &repo.ScrapeRun{Name: "r"}
	items := map[string]*repo.ScrapeRunItem{}
	FoldBatch(run, items, events)
	return run, items
}

func TestFoldBuildsTheTree(t *testing.T) {
	run, items := fold(seasonal())

	assert.Equal(t, 2, run.Workers)
	assert.Equal(t, int64(12), run.LastSeq)
	assert.Equal(t, t0, *run.StartedAt)
	assert.Nil(t, run.EndedAt)

	assert.Equal(t, "season:winter_2027", items["season:winter_2027"].Path)
	assert.Equal(t, "season:winter_2027/anime:61003/cast:61003/person:118", items["person:118"].Path)
	assert.Equal(t, 3, items["person:118"].Depth)
	assert.Equal(t, "cast:61003", *items["person:118"].ParentID)
	assert.JSONEq(t, `{"url":"https://myanimelist.net/people/118/Romi_Park","givenName":"Romi","familyName":"Park","type":"voice_actor"}`, items["person:118"].Data)
}

func TestFoldFollowsAnItemThroughARetry(t *testing.T) {
	_, items := fold(seasonal()[:7])
	anime := items["anime:61003"]
	assert.Equal(t, repo.StateRetrying, anime.State)
	assert.Equal(t, int64(7), anime.QueueSeq, "a retry goes to the back of the queue")
	assert.Equal(t, "parse", anime.ErrorClass)
	assert.Nil(t, anime.FinishedAt)

	_, items = fold(seasonal())
	anime = items["anime:61003"]
	assert.Equal(t, repo.StatePartial, anime.State)
	assert.Equal(t, 2, anime.Attempt)
	assert.Equal(t, "Moonlit Garden (TV)", anime.Label, "the label the scraper learned replaces the queued one")
	assert.Equal(t, t0.Add(26*time.Second), *anime.FinishedAt)
	assert.JSONEq(t, `["Page load timed out after 15000ms"]`, anime.Warnings)

	attempts := readAttempts(anime)
	require.Len(t, attempts, 2)
	assert.Equal(t, Attempt{N: 1, Worker: 2, StartedAt: ptr(t0.Add(8 * time.Second)), Ms: 10000, Outcome: "error", Error: "No english or japanese title, should retry", ErrorClass: "parse"}, attempts[0])
	assert.Equal(t, "partial", attempts[1].Outcome)
	assert.Equal(t, 1, attempts[1].Worker)
}

func TestFoldFinalFailure(t *testing.T) {
	events := append(seasonal()[:6], Event{Ev: EvItemFailed, Run: "r", Seq: 7, Ts: at(18), ID: "anime:61003", Attempt: 4, WillRetry: false, Error: "Timeout hit: 300000", ErrorClass: "timeout"})
	_, items := fold(events)
	anime := items["anime:61003"]
	assert.Equal(t, repo.StateFailed, anime.State)
	assert.Equal(t, 4, anime.Attempt)
	assert.Equal(t, t0.Add(18*time.Second), *anime.FinishedAt)
}

func TestFoldIsIdempotentAndIgnoresStaleEvents(t *testing.T) {
	run, items := fold(seasonal())
	before := *items["anime:61003"]

	// Redelivered: the same events again change nothing.
	FoldBatch(run, items, seasonal())
	assert.Equal(t, before, *items["anime:61003"])

	// An old "started" never moves a finished item back to running.
	FoldBatch(run, items, []Event{{Ev: EvItemStarted, Run: "r", Seq: 6, Ts: at(8), ID: "anime:61003", Worker: 2, Attempt: 1}})
	assert.Equal(t, repo.StatePartial, items["anime:61003"].State)
}

func TestFoldOutOfOrderStillEndsRight(t *testing.T) {
	// With several replicas a later event can be folded before the item's
	// queued event; the queued event still fills in what only it knows.
	events := seasonal()
	run := &repo.ScrapeRun{Name: "r"}
	items := map[string]*repo.ScrapeRunItem{}
	FoldBatch(run, items, []Event{events[9]}) // anime finished, seq 10
	assert.Equal(t, repo.StatePartial, items["anime:61003"].State)
	assert.Equal(t, "anime", items["anime:61003"].Kind)

	FoldBatch(run, items, events[:9])
	anime := items["anime:61003"]
	assert.Equal(t, repo.StatePartial, anime.State, "older events do not regress the state")
	assert.Equal(t, "season:winter_2027/anime:61003", anime.Path)
	assert.Equal(t, "https://myanimelist.net/anime/61003/Moonlit_Garden", anime.URL)
	assert.Len(t, readAttempts(anime), 2, "attempt history is still filled in")
}

func TestFoldRunSummaryEndsTheRun(t *testing.T) {
	run, _ := fold(append(seasonal(), Event{Ev: EvRunSummary, Run: "r", Seq: 13, Ts: at(40), Deduped: 7}))
	assert.Equal(t, t0.Add(40*time.Second), *run.EndedAt)
	assert.Equal(t, 7, run.Deduped)
}

// run.expected sets the run's expected count; an older one folded late (seq
// below the one that set it) does not replace it, and it never goes
// negative.
func TestFoldRunExpected(t *testing.T) {
	run, _ := fold(seasonal())
	assert.Nil(t, run.Expected, "none until the scraper sends one")
	FoldRun(run, Event{Ev: EvRunExpected, Run: "r", Seq: 20, Ts: at(50), Expected: 300, More: true})
	assert.Equal(t, ptr(300), run.Expected)
	assert.True(t, run.ExpectedMore)
	FoldRun(run, Event{Ev: EvRunExpected, Run: "r", Seq: 15, Ts: at(45), Expected: 100})
	assert.Equal(t, ptr(300), run.Expected, "an older estimate is stale")
	assert.True(t, run.ExpectedMore)
	FoldRun(run, Event{Ev: EvRunExpected, Run: "r", Seq: 21, Ts: at(51), Expected: -1})
	assert.Equal(t, ptr(0), run.Expected)
	assert.False(t, run.ExpectedMore)
	assert.EqualValues(t, 21, run.LastSeq)
}

func TestBatchIDsIncludesParents(t *testing.T) {
	assert.Equal(t, []string{"season:winter_2027", "anime:61003", "cast:61003", "person:118"}, BatchIDs(seasonal()))
}

func TestDecodeEvent(t *testing.T) {
	ev, err := DecodeEvent([]byte(`{"v":1,"ev":"item.failed","run":"r","seq":3,"ts":1,"id":"anime:1","attempt":2,"willRetry":true,"error":"x","errorClass":"other","ms":5}`))
	require.NoError(t, err)
	assert.True(t, ev.WillRetry)
	assert.Equal(t, 2, ev.Attempt)

	for _, bad := range []string{`nope`, `{"ev":"item.started","run":"r","seq":1}`, `{"ev":"what","run":"r","seq":1}`, `{"ev":"run.started","seq":1}`} {
		_, err := DecodeEvent([]byte(bad))
		assert.Error(t, err, bad)
	}
	ev, err = DecodeEvent([]byte(`{"v":1,"ev":"run.expected","run":"r","seq":4,"ts":1,"expected":4870,"more":true}`))
	require.NoError(t, err)
	assert.Equal(t, 4870, ev.Expected)
	assert.True(t, ev.More)

	events, errs := DecodeBatch([][]byte{[]byte(`{"ev":"run.started","run":"r","seq":1}`), []byte(`x`)})
	assert.Len(t, events, 1)
	assert.Len(t, errs, 1)
}

func TestFoldWithoutItemQueued(t *testing.T) {
	// The scraper dropped the item.queued events: what follows still makes
	// an item, from what each event carries.
	_, items := fold([]Event{
		{Ev: EvItemStarted, Run: "r", Seq: 3, Ts: at(1), ID: "manga:7", Worker: 2, Attempt: 1},
		{Ev: EvItemFinished, Run: "r", Seq: 4, Ts: at(3), ID: "manga:7", Attempt: 1, Outcome: "ok", Ms: 2000, Label: "Seven"},
		{Ev: EvItemFailed, Run: "r", Seq: 5, Ts: at(4), ID: "character:9", Kind: "character", Parent: sp("manga:7"), Attempt: 3, Error: "gone", ErrorClass: "other"},
		{Ev: EvItemFailed, Run: "r", Seq: 6, Ts: at(5), ID: "nokind", Attempt: 1, WillRetry: true},
	})
	m := items["manga:7"]
	require.NotNil(t, m)
	assert.Equal(t, "manga", m.Kind, "from the id")
	assert.Equal(t, repo.StateOK, m.State)
	assert.Equal(t, "Seven", m.Label)
	assert.Equal(t, "manga:7", m.Path)
	assert.Equal(t, t0.Add(1*time.Second), *m.StartedAt)
	assert.Equal(t, int64(4), m.LastSeq)

	c := items["character:9"]
	require.NotNil(t, c)
	assert.Equal(t, repo.StateFailed, c.State)
	assert.Equal(t, "manga:7/character:9", c.Path, "under the parent the event names")
	assert.Equal(t, 1, c.Depth)
	assert.Equal(t, 3, c.MaxAttempts)

	n := items["nokind"]
	assert.Equal(t, "nokind", n.Kind)
	assert.Equal(t, repo.StateRetrying, n.State)
	assert.Equal(t, "{}", n.Data)
}

// The AniList CronJob's two passes in one run, as an older scraper sends
// them: each process starts its seq at 1 again.
func twoPasses() (anime, manga []Event) {
	anime = []Event{
		{Ev: EvRunStarted, Run: "r", Seq: 1, Ts: at(0), Workers: 1, Command: "sync anilist --kind anime --all"},
		{Ev: EvItemQueued, Run: "r", Seq: 2, Ts: at(1), ID: "anilist:1", Kind: "anilist"},
		{Ev: EvItemStarted, Run: "r", Seq: 3, Ts: at(1), ID: "anilist:1", Attempt: 1},
		{Ev: EvItemFinished, Run: "r", Seq: 4, Ts: at(2), ID: "anilist:1", Attempt: 1, Outcome: "ok"},
		{Ev: EvItemQueued, Run: "r", Seq: 5, Ts: at(3), ID: "anilist:2", Kind: "anilist"},
		{Ev: EvItemStarted, Run: "r", Seq: 6, Ts: at(3), ID: "anilist:2", Attempt: 1},
		{Ev: EvItemFinished, Run: "r", Seq: 7, Ts: at(4), ID: "anilist:2", Attempt: 1, Outcome: "ok"},
		{Ev: EvRunSummary, Run: "r", Seq: 8, Ts: at(4), Deduped: 2},
	}
	manga = []Event{
		{Ev: EvRunStarted, Run: "r", Seq: 1, Ts: at(5), Workers: 1, Command: "sync anilist --kind manga --all"},
		{Ev: EvItemQueued, Run: "r", Seq: 2, Ts: at(6), ID: "anilist:30001", Kind: "anilist"},
		{Ev: EvItemStarted, Run: "r", Seq: 3, Ts: at(6), ID: "anilist:30001", Attempt: 1},
		{Ev: EvItemFinished, Run: "r", Seq: 4, Ts: at(7), ID: "anilist:30001", Attempt: 1, Outcome: "ok"},
		{Ev: EvRunSummary, Run: "r", Seq: 5, Ts: at(8), Deduped: 3},
	}
	return anime, manga
}

// foldEach folds the events one batch each, in the order given: as several
// replicas, each with its own batch, might.
func foldEach(run *repo.ScrapeRun, items map[string]*repo.ScrapeRunItem, events []Event) {
	for _, ev := range events {
		FoldBatch(run, items, []Event{ev})
	}
}

func TestFoldTwoPassesInOrder(t *testing.T) {
	anime, manga := twoPasses()
	run := &repo.ScrapeRun{Name: "r"}
	items := map[string]*repo.ScrapeRunItem{}

	foldEach(run, items, anime)
	assert.Equal(t, t0.Add(4*time.Second), *run.EndedAt, "the first pass has ended, and nothing says more follows yet")

	foldEach(run, items, manga[:2])
	assert.Equal(t, t0, *run.StartedAt, "the second pass's run.started does not move the start")
	assert.Nil(t, run.EndedAt, "a later run.started reopens the run")
	assert.Equal(t, 2, run.PassesStarted)
	assert.Equal(t, 1, run.PassesEnded)

	foldEach(run, items, manga[2:])
	assert.Equal(t, t0, *run.StartedAt)
	assert.Equal(t, t0.Add(8*time.Second), *run.EndedAt, "the last pass's summary ends the run")
	assert.Equal(t, 5, run.Deduped, "deduped sums the passes")
	assert.Equal(t, 2, run.PassesEnded)
	assert.EqualValues(t, 8, run.LastSeq)
	assert.EqualValues(t, 13, run.Events)
	assert.Equal(t, "sync anilist --kind anime --all", run.Command)

	// Redelivered, the run's events change nothing.
	foldEach(run, items, []Event{anime[0], anime[7], manga[0], manga[4]})
	assert.Equal(t, 2, run.PassesStarted)
	assert.Equal(t, 2, run.PassesEnded)
	assert.Equal(t, 5, run.Deduped)
	assert.Equal(t, t0.Add(8*time.Second), *run.EndedAt)
}

func TestFoldTwoPassesOutOfOrder(t *testing.T) {
	anime, manga := twoPasses()
	all := append(append([]Event{}, anime...), manga...)
	// Every order the same: one batch sorted by seq (as Apply sorts it,
	// interleaving the passes), reversed, and shuffled one by one.
	orders := [][]Event{}
	sorted := append([]Event{}, all...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Seq < sorted[j].Seq })
	orders = append(orders, sorted)
	rev := make([]Event, len(all))
	for i, ev := range all {
		rev[len(all)-1-i] = ev
	}
	orders = append(orders, rev)
	for seed := int64(0); seed < 20; seed++ {
		shuffled := append([]Event{}, all...)
		rand.New(rand.NewSource(seed)).Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
		orders = append(orders, shuffled)
	}
	for i, events := range orders {
		run := &repo.ScrapeRun{Name: "r"}
		items := map[string]*repo.ScrapeRunItem{}
		if i == 0 {
			FoldBatch(run, items, events)
		} else {
			foldEach(run, items, events)
		}
		assert.Equal(t, t0, *run.StartedAt, "order %d", i)
		require.NotNil(t, run.EndedAt, "order %d", i)
		assert.Equal(t, t0.Add(8*time.Second), *run.EndedAt, "order %d", i)
		assert.Equal(t, 5, run.Deduped, "order %d", i)
		assert.Len(t, items, 3)
	}

	// The first pass's summary folded after the second pass began does not
	// end the run.
	run := &repo.ScrapeRun{Name: "r"}
	items := map[string]*repo.ScrapeRunItem{}
	foldEach(run, items, anime[:7])
	foldEach(run, items, manga[:3])
	foldEach(run, items, anime[7:])
	assert.Nil(t, run.EndedAt)
	assert.Equal(t, t0, *run.StartedAt)

	// Nor does a second pass whose run.started was lost, once its items say
	// the run went on past the summary.
	run = &repo.ScrapeRun{Name: "r"}
	items = map[string]*repo.ScrapeRunItem{}
	foldEach(run, items, anime)
	foldEach(run, items, manga[1:3])
	assert.Nil(t, run.EndedAt)
	foldEach(run, items, manga[3:])
	assert.Equal(t, t0.Add(8*time.Second), *run.EndedAt, "its summary still ends it")
}

func TestFoldAPassWithoutSummary(t *testing.T) {
	anime, manga := twoPasses()
	// The anime pass died before its summary; the manga pass ran on.
	run, _ := fold(append(append([]Event{}, anime[:7]...), manga...))
	assert.Nil(t, run.EndedAt, "a pass never ended: only the Job can end the run")
	assert.Equal(t, 2, run.PassesStarted)
	assert.Equal(t, 1, run.PassesEnded)
	assert.Equal(t, t0, *run.StartedAt)

	// And the last pass without one: running.
	run, _ = fold(append(append([]Event{}, anime...), manga[:4]...))
	assert.Nil(t, run.EndedAt)
}

// Each pass says how many it expects; the run expects their sum.
func TestFoldExpectedSumsThePasses(t *testing.T) {
	anime, manga := twoPasses()
	run, _ := fold(append(append([]Event{}, anime...), manga[:2]...))
	FoldRun(run, Event{Ev: EvRunExpected, Run: "r", Seq: 9, Ts: at(1), Expected: 2})
	FoldRun(run, Event{Ev: EvRunExpected, Run: "r", Seq: 3, Ts: at(6), Expected: 40, More: true})
	FoldRun(run, Event{Ev: EvRunExpected, Run: "r", Seq: 4, Ts: at(6), Expected: 50, More: true})
	assert.Equal(t, ptr(52), run.Expected)
	assert.True(t, run.ExpectedMore)
	var p Passes
	require.NoError(t, json.Unmarshal([]byte(*run.Passes), &p))
	assert.Len(t, p.Expected, 2, "only each pass's newest is kept")
}

// A run recorded before passes were kept picks up from its row.
func TestFoldLegacyRun(t *testing.T) {
	_, manga := twoPasses()
	started := t0.Add(-time.Hour)
	run := &repo.ScrapeRun{Name: "r", StartedAt: &started, LastEventAt: ptr(t0.Add(5 * time.Second)), LastSeq: 68285, Events: 68285}
	items := map[string]*repo.ScrapeRunItem{}
	foldEach(run, items, manga[1:4])
	assert.Nil(t, run.EndedAt)
	assert.Equal(t, started, *run.StartedAt)
	foldEach(run, items, manga[4:])
	assert.Equal(t, t0.Add(8*time.Second), *run.EndedAt)
	assert.EqualValues(t, 68285, run.LastSeq)

	ended := &repo.ScrapeRun{Name: "s", StartedAt: &started, EndedAt: ptr(t0), LastEventAt: ptr(t0), Deduped: 4, LastSeq: 9}
	FoldRun(ended, Event{Ev: EvItemFinished, Run: "s", Seq: 8, Ts: at(0), ID: "x"})
	assert.Equal(t, t0, *ended.EndedAt, "a late item of the same pass keeps it ended")
	assert.Equal(t, 4, ended.Deduped)
}
