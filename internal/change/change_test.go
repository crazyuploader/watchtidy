package change_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crazyuploader/watchtidy/internal/change"
	"github.com/crazyuploader/watchtidy/internal/history"
	"github.com/crazyuploader/watchtidy/internal/httpx"
	"github.com/crazyuploader/watchtidy/internal/plan"
	"github.com/crazyuploader/watchtidy/internal/service"
)

var bulk = time.Date(2025, 3, 14, 9, 30, 12, 0, time.UTC)

// account is a service in memory. The hooks make it misbehave.
type account struct {
	name    string
	plays   []history.Play
	next    int64
	writes  [][]history.Play
	lag     int // reads that still show the old state
	old     []history.Play
	refuses func(history.Play) string
	unknown bool // Add says that it doesn't know some of the plays
	reads   int
	readErr error // from the first read after a change
	onWrite func(a *account, adding bool, plays []history.Play) error
}

func (a *account) Read(context.Context) (history.Library, error) {
	a.reads++
	if a.readErr != nil && len(a.writes) > 0 {
		return history.Library{}, a.readErr
	}
	plays := a.plays
	if a.lag > 0 {
		a.lag--
		plays = a.old
	}
	return history.Library{Service: a.name, Plays: slices.Clone(plays)}, nil
}
func (a *account) Close(context.Context) error { return nil }
func (a *account) Refuses(p history.Play) string {
	if a.refuses == nil {
		return ""
	}
	return a.refuses(p)
}

func (a *account) Add(_ context.Context, plays []history.Play) (bool, error) {
	a.writes = append(a.writes, plays)
	a.old = slices.Clone(a.plays)
	if a.onWrite != nil {
		return a.unknown, a.onWrite(a, true, plays)
	}
	a.put(plays...)
	return a.unknown, nil
}

func (a *account) put(plays ...history.Play) {
	for _, p := range plays {
		a.next++
		p.ID = 1000 + a.next
		p.At = p.At.Truncate(time.Minute) // like Trakt
		a.plays = append(a.plays, p)
	}
}

func (a *account) Remove(_ context.Context, plays []history.Play) error {
	a.writes = append(a.writes, plays)
	a.old = slices.Clone(a.plays)
	if a.onWrite != nil {
		return a.onWrite(a, false, plays)
	}
	a.drop(plays...)
	return nil
}

func (a *account) drop(plays ...history.Play) {
	a.plays = slices.DeleteFunc(a.plays, func(p history.Play) bool {
		return slices.ContainsFunc(plays, func(q history.Play) bool { return q.ID == p.ID })
	})
}

func season(show int64, from, to int, at time.Time) []history.Play {
	var plays []history.Play
	for n := from; n <= to; n++ {
		plays = append(plays, history.Play{
			Kind: history.Episode, Title: history.Title{Name: fmt.Sprintf("Show %d", show), IDs: history.IDs{TMDB: show}},
			Number: history.Number{Season: 1, Episode: n}, At: at, ID: show*100 + int64(n),
		})
	}
	return plays
}

type world struct {
	*change.Runner
	accounts map[string]*account
	saved    []plan.File
}

func newWorld(accounts ...*account) *world {
	w := &world{accounts: map[string]*account{}}
	w.Runner = &change.Runner{
		Accounts: map[string]service.Account{}, Current: map[string]history.Library{}, Second: time.Microsecond,
		Say:  func(string, ...any) {},
		Save: func(f plan.File) error { w.saved = append(w.saved, f); return nil },
	}
	for _, a := range accounts {
		w.accounts[a.name], w.Accounts[a.name] = a, a
		w.Current[a.name] = history.Library{Service: a.name, Plays: slices.Clone(a.plays)}
	}
	return w
}

func changes(service, source string, do plan.Action, plays ...history.Play) []plan.Change {
	var out []plan.Change
	for _, p := range plays {
		out = append(out, plan.Change{Service: service, Source: source, Do: do, Play: p})
	}
	return out
}

func (w *world) run(t *testing.T, todo []plan.Change) (change.Result, error) {
	t.Helper()
	steps, _ := w.Prepare(todo)
	return w.Run(t.Context(), steps)
}

func at(plays []history.Play) []string {
	var out []string
	for _, p := range plays {
		out = append(out, fmt.Sprintf("%s %s %s", p.Title.Name, p.Number, p.At.Format("2006-01-02 15:04")))
	}
	slices.Sort(out)
	return out
}

func TestRemove(t *testing.T) {
	t.Parallel()
	keep := season(3, 1, 5, bulk.AddDate(-1, 0, 0))
	wrong := append(season(1, 1, 20, bulk), season(2, 1, 2, bulk)...)
	mdblist := &account{name: "MDBList", plays: append(slices.Clone(keep), wrong...)}
	w := newWorld(mdblist)
	got, err := w.run(t, changes("MDBList", "", plan.Remove, wrong...))
	require.NoError(t, err)
	assert.Equal(t, 22, got.Done)
	assert.Empty(t, got.Failed)
	assert.Equal(t, at(keep), at(mdblist.plays))
	require.Len(t, mdblist.writes, 2)
	assert.Equal(t, at(season(2, 1, 2, bulk)), at(mdblist.writes[0]), "the smallest title goes first")
	assert.Len(t, w.saved[0].Changes(), 2, "the undo file is there before the first change")
	assert.Len(t, w.saved[len(w.saved)-1].Changes(), 22)
}

func TestRemoveOnlyWhatIsStillTheSame(t *testing.T) {
	t.Parallel()
	planned := season(1, 1, 4, bulk)
	now := slices.Clone(planned)
	now[0].At = bulk.AddDate(0, 1, 0)                       // got a real date since then
	now[1].ID = 999                                         // another play with the same date
	now[2].Number.Episode, planned[2].Number.Episode = 3, 3 // unchanged
	w := newWorld(&account{name: "MDBList", plays: now[:3]})
	steps, skipped := w.Prepare(changes("MDBList", "", plan.Remove, planned...))
	require.Len(t, steps, 1)
	assert.Equal(t, at(now[2:3]), at(steps[0].Plays))
	require.Len(t, skipped, 1)
	assert.Equal(t, 3, skipped[0].Plays)
	assert.Contains(t, skipped[0].Reason, "gone or changed")
}

// Two seasons can share their episode IDs, and a bulk mark gives them the same date.
func TestRemoveTellsEpisodesWithTheSameIDApart(t *testing.T) {
	t.Parallel()
	first, second := season(1, 1, 1, bulk)[0], season(1, 1, 1, bulk)[0]
	first.EpisodeIDs.TVDB, second.EpisodeIDs.TVDB = 500, 500
	second.Number.Season = 2
	first.ID, second.ID = 0, 0
	first.Title.IDs.SIMKL, second.Title.IDs.SIMKL = 9, 9
	first.Native, second.Native = first.Number, second.Number
	w := newWorld(&account{name: "SIMKL", plays: []history.Play{first, second}})
	steps, _ := w.Prepare(changes("SIMKL", "", plan.Remove, second))
	require.Len(t, steps, 1)
	assert.Equal(t, at([]history.Play{second}), at(steps[0].Plays))
}

func TestCopy(t *testing.T) {
	t.Parallel()
	have := season(1, 1, 3, bulk.AddDate(-1, 0, 0))
	trakt := &account{name: "Trakt", plays: slices.Clone(have), next: 5}
	w := newWorld(trakt)
	todo := changes("Trakt", "SIMKL", plan.Copy, append(season(1, 1, 6, bulk), season(2, 1, 1, time.Time{})...)...)
	todo = append(todo, changes("Trakt", "MDBList", plan.Copy, season(1, 5, 7, bulk)...)...)
	steps, skipped := w.Prepare(todo)
	require.Len(t, steps, 2)
	assert.Len(t, steps[0].Plays, 4)
	assert.Len(t, steps[1].Plays, 1, "what comes from SIMKL already must not come from MDBList again")
	require.Len(t, skipped, 1)
	assert.Equal(t, change.Skip{Service: "Trakt", Do: plan.Copy, Reason: "there already", Plays: 5}, skipped[0])

	got, err := w.Run(t.Context(), steps)
	require.NoError(t, err)
	assert.Equal(t, 5, got.Done)
	assert.Len(t, trakt.plays, 8)
	undo := w.saved[len(w.saved)-1].Changes()
	require.Len(t, undo, 5)
	for _, c := range undo {
		assert.Equal(t, plan.Remove, c.Do)
		assert.Greater(t, c.Play.ID, int64(1000), "undo needs the IDs that the service gave")
	}
}

func TestCopySkipsWhatTheServiceCannotStore(t *testing.T) {
	t.Parallel()
	w := newWorld(&account{name: "SIMKL", refuses: func(p history.Play) string {
		if p.At.IsZero() {
			return "no date"
		}
		return ""
	}})
	twice := append(season(1, 1, 1, bulk), season(1, 1, 1, bulk.AddDate(1, 0, 0))...)
	steps, skipped := w.Prepare(changes("SIMKL", "Trakt", plan.Copy, append(twice, season(2, 1, 1, time.Time{})...)...))
	require.Len(t, steps, 1)
	assert.Equal(t, []string{"Show 1 S01E01 2026-03-14 09:30"}, at(steps[0].Plays), "SIMKL keeps one date, so the latest")
	require.Len(t, skipped, 2)
}

func TestWaitsForASlowService(t *testing.T) {
	t.Parallel()
	trakt := &account{name: "Trakt"}
	trakt.onWrite = func(a *account, _ bool, plays []history.Play) error { a.put(plays...); a.lag = 3; return nil }
	w := newWorld(trakt)
	got, err := w.run(t, changes("Trakt", "SIMKL", plan.Copy, season(1, 1, 3, bulk)...))
	require.NoError(t, err)
	assert.Equal(t, 3, got.Done)
	assert.Empty(t, got.Failed)
}

func TestStopsWhenTheServiceDoesMore(t *testing.T) {
	t.Parallel()
	t.Run("marks a whole show", func(t *testing.T) {
		t.Parallel()
		simkl := &account{name: "MDBList"}
		simkl.onWrite = func(a *account, _ bool, _ []history.Play) error { a.put(season(1, 1, 50, bulk)...); return nil }
		w := newWorld(simkl)
		got, err := w.run(t, changes("MDBList", "Trakt", plan.Copy, append(season(1, 1, 1, bulk), season(2, 1, 9, bulk)...)...))
		require.ErrorIs(t, err, change.ErrUnexpected)
		assert.Len(t, got.Surprises, 49)
		assert.Len(t, simkl.writes, 1, "it must not go on")
		assert.Len(t, w.saved[len(w.saved)-1].Changes(), 50, "undo has to cover all of it")
	})
	t.Run("deletes a whole show", func(t *testing.T) {
		t.Parallel()
		all := append(season(1, 1, 30, bulk.AddDate(-1, 0, 0)), season(1, 31, 32, bulk)...)
		simkl := &account{name: "MDBList", plays: slices.Clone(all)}
		simkl.onWrite = func(a *account, _ bool, _ []history.Play) error { a.plays = nil; return nil }
		w := newWorld(simkl)
		_, err := w.run(t, changes("MDBList", "", plan.Remove, all[30:]...))
		require.ErrorIs(t, err, change.ErrUnexpected)
		assert.Len(t, simkl.writes, 1)
		assert.Equal(t, at(all), at(playsOf(w.saved[len(w.saved)-1])))
	})
	t.Run("marks another episode", func(t *testing.T) {
		t.Parallel()
		trakt := &account{name: "Trakt"}
		trakt.onWrite = func(a *account, _ bool, _ []history.Play) error { a.put(season(8, 4, 4, bulk)...); return nil }
		w := newWorld(trakt)
		_, err := w.run(t, changes("Trakt", "SIMKL", plan.Copy, season(1, 1, 2, bulk)...))
		require.ErrorIs(t, err, change.ErrUnexpected)
	})
}

func playsOf(f plan.File) []history.Play {
	var plays []history.Play
	for _, c := range f.Changes() {
		plays = append(plays, c.Play)
	}
	return plays
}

func TestSomebodyWatchingMeanwhileIsFine(t *testing.T) {
	t.Parallel()
	trakt := &account{name: "Trakt"}
	trakt.onWrite = func(a *account, _ bool, plays []history.Play) error {
		a.put(append(slices.Clone(plays), season(77, 1, 1, time.Now())...)...)
		return nil
	}
	w := newWorld(trakt)
	got, err := w.run(t, changes("Trakt", "SIMKL", plan.Copy, season(1, 1, 1, bulk)...))
	require.NoError(t, err)
	assert.Equal(t, 1, got.Done)
	assert.Len(t, w.saved[len(w.saved)-1].Changes(), 1)
}

func TestReportsWhatDidNotWork(t *testing.T) {
	t.Parallel()
	mdblist := &account{name: "MDBList"}
	mdblist.onWrite = func(a *account, _ bool, plays []history.Play) error {
		for _, p := range plays {
			if p.Number.Episode != 4 { // the service doesn't know this one
				a.put(p)
			}
		}
		return nil
	}
	w := newWorld(mdblist)
	got, err := w.run(t, changes("MDBList", "Trakt", plan.Copy, append(season(1, 1, 1, bulk), season(2, 1, 5, bulk)...)...))
	require.NoError(t, err)
	assert.Equal(t, 5, got.Done)
	require.Len(t, got.Failed, 1)
	assert.Equal(t, "S01E04", got.Failed[0].Play.Number.String())
}

func TestStopsWhenTheFirstTitleDoesNotWork(t *testing.T) {
	t.Parallel()
	mdblist := &account{name: "MDBList", onWrite: func(*account, bool, []history.Play) error { return nil }}
	w := newWorld(mdblist)
	var plays []history.Play
	for show := range int64(6) {
		plays = append(plays, season(show+1, 1, 5, bulk)...)
	}
	got, err := w.run(t, changes("MDBList", "Trakt", plan.Copy, plays...))
	require.ErrorIs(t, err, change.ErrNothingHappened)
	assert.Len(t, mdblist.writes, 3)
	assert.Len(t, got.Failed, 15, "the user has to see which ones")
}

func TestAnErrorHalfWay(t *testing.T) {
	t.Parallel()
	lost := errors.New("connection lost")
	mdblist := &account{name: "MDBList"}
	mdblist.onWrite = func(a *account, _ bool, plays []history.Play) error {
		if len(a.writes) == 1 {
			a.put(plays...)
			return nil
		}
		a.put(plays[:2]...)
		return lost
	}
	w := newWorld(mdblist)
	_, err := w.run(t, changes("MDBList", "Trakt", plan.Copy, append(season(1, 1, 1, bulk), season(2, 1, 5, bulk)...)...))
	require.ErrorIs(t, err, lost)
	groups := last(w).Groups
	require.Len(t, groups, 2)
	assert.Len(t, groups[0].Titles, 2, "what was done")
	assert.Contains(t, groups[1].Found, "Maybe", "and what can still show up")
	w.undoAll(t)
	assert.Empty(t, mdblist.plays)
}

func TestStopsBeforeChangingAnythingWithoutAnUndoFile(t *testing.T) {
	t.Parallel()
	full := errors.New("disk full")
	mdblist := &account{name: "MDBList", plays: season(1, 1, 3, bulk)}
	w := newWorld(mdblist)
	w.Save = func(plan.File) error { return full }
	_, err := w.run(t, changes("MDBList", "", plan.Remove, mdblist.plays...))
	require.ErrorIs(t, err, full)
	assert.Empty(t, mdblist.writes)
}

func TestInterrupt(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	mdblist := &account{name: "MDBList", plays: append(season(1, 1, 1, bulk), season(2, 1, 5, bulk)...)}
	mdblist.onWrite = func(a *account, _ bool, plays []history.Play) error { a.drop(plays...); cancel(); return nil }
	w := newWorld(mdblist)
	steps, _ := w.Prepare(changes("MDBList", "", plan.Remove, mdblist.plays...))
	_, err := w.Run(ctx, steps)
	require.ErrorIs(t, err, context.Canceled)
	assert.Len(t, mdblist.writes, 1)
	assert.NotEmpty(t, w.saved[len(w.saved)-1].Changes())
}

func TestUndoRestoresExactly(t *testing.T) {
	t.Parallel()
	watched := season(1, 1, 1, bulk.AddDate(-1, 0, 0))
	wrong := season(1, 1, 8, bulk)
	for i := range wrong {
		wrong[i].ID += 50
	}
	start := append(slices.Clone(watched), wrong...)
	mdblist := &account{name: "MDBList", plays: slices.Clone(start)}
	trakt := &account{name: "Trakt"}
	w := newWorld(mdblist, trakt)
	todo := append(changes("MDBList", "", plan.Remove, wrong...), changes("Trakt", "MDBList", plan.Copy, wrong...)...)
	got, err := w.run(t, todo)
	require.NoError(t, err)
	require.Equal(t, 16, got.Done)
	require.Len(t, mdblist.plays, 1)
	require.Len(t, trakt.plays, 8)
	assert.Len(t, trakt.writes[0], 1, "a single title starts with one play")

	back := newWorld(mdblist, trakt)
	back.Undo = true
	got, err = back.run(t, w.saved[len(w.saved)-1].Changes())
	require.NoError(t, err)
	assert.Equal(t, 16, got.Done)
	assert.Equal(t, at(start), at(mdblist.plays), "also the episode that has another play")
	assert.Empty(t, trakt.plays)
}

func TestRemoveNeedsIDsThatAgree(t *testing.T) {
	t.Parallel()
	wanted, other := season(1, 1, 1, bulk)[0], season(1, 1, 1, bulk)[0]
	wanted.ID, other.ID = 0, 0
	wanted.Title.IDs.IMDB, other.Title.IDs.IMDB = "tt1", "tt2" // a revival with the same TMDB number
	w := newWorld(&account{name: "MDBList", plays: []history.Play{other}})
	steps, skipped := w.Prepare(changes("MDBList", "", plan.Remove, wanted))
	assert.Empty(t, steps)
	assert.Len(t, skipped, 1)

	other.Title.IDs = history.IDs{TVDB: 5}
	w = newWorld(&account{name: "MDBList", plays: []history.Play{other}})
	steps, _ = w.Prepare(changes("MDBList", "", plan.Remove, wanted))
	assert.Empty(t, steps, "no ID in common is not enough either")
}

func TestRemoveCountsAPlayOnce(t *testing.T) {
	t.Parallel()
	one := season(1, 1, 1, bulk)[0]
	w := newWorld(&account{name: "MDBList", plays: []history.Play{one}})
	again := one
	again.ID = 0 // the same play, written differently
	steps, skipped := w.Prepare(changes("MDBList", "", plan.Remove, one, again))
	require.Len(t, steps, 1)
	assert.Len(t, steps[0].Plays, 1)
	assert.Equal(t, 1, skipped[0].Plays)
}

func TestUndoTwiceChangesNothingMore(t *testing.T) {
	t.Parallel()
	mdblist := &account{name: "MDBList"}
	removed := changes("MDBList", "", plan.Copy, season(1, 1, 3, bulk)...)
	w := newWorld(mdblist)
	w.Undo = true
	_, err := w.run(t, removed)
	require.NoError(t, err)
	again := newWorld(mdblist)
	again.Undo = true
	steps, skipped := again.Prepare(removed)
	assert.Empty(t, steps)
	assert.Equal(t, 3, skipped[0].Plays)
}

func TestTheUndoFileKeepsWhatWasDoneBefore(t *testing.T) {
	t.Parallel()
	mdblist := &account{name: "MDBList", plays: append(season(1, 1, 1, bulk), season(2, 1, 5, bulk)...)}
	w := newWorld(mdblist)
	_, err := w.run(t, changes("MDBList", "", plan.Remove, mdblist.plays...))
	require.NoError(t, err)
	var sizes []int
	for _, f := range w.saved {
		sizes = append(sizes, len(f.Changes()))
	}
	assert.Equal(t, []int{1, 1, 6, 6}, sizes)
}

// Two services can know the same episode under IDs that have nothing in common. The one
// that gets it knows both, but only after the first copy.
func TestCopyFromTwoSourcesAddsOnce(t *testing.T) {
	t.Parallel()
	fromSIMKL, fromMDBList := season(1, 1, 1, bulk)[0], season(1, 1, 1, bulk)[0]
	fromSIMKL.Title.IDs, fromSIMKL.Number, fromSIMKL.EpisodeIDs = history.IDs{SIMKL: 5}, history.Number{Season: 9, Episode: 9, Own: true}, history.IDs{TVDB: 500}
	fromMDBList.EpisodeIDs = history.IDs{TMDB: 600}
	trakt := &account{name: "Trakt"}
	trakt.onWrite = func(a *account, _ bool, _ []history.Play) error {
		full := fromMDBList
		full.EpisodeIDs = history.IDs{TVDB: 500, TMDB: 600}
		a.put(full)
		return nil
	}
	w := newWorld(trakt)
	got, err := w.run(t, append(changes("Trakt", "SIMKL", plan.Copy, fromSIMKL), changes("Trakt", "MDBList", plan.Copy, fromMDBList)...))
	require.NoError(t, err)
	assert.Equal(t, 1, got.Done)
	assert.Len(t, trakt.plays, 1)
}

func TestStopsWhenAddingRemovesSomething(t *testing.T) {
	t.Parallel()
	old := season(3, 1, 4, bulk.AddDate(-1, 0, 0))
	mdblist := &account{name: "MDBList", plays: slices.Clone(old)}
	mdblist.onWrite = func(a *account, _ bool, plays []history.Play) error {
		a.plays = a.plays[:2]
		a.put(plays...)
		return nil
	}
	w := newWorld(mdblist)
	_, err := w.run(t, changes("MDBList", "Trakt", plan.Copy, season(1, 1, 1, bulk)...))
	require.ErrorIs(t, err, change.ErrUnexpected)
	assert.Len(t, w.saved[len(w.saved)-1].Changes(), 3, "one to take away again, two to bring back")
}

// The checks below come from a review that looked for ways to lose data.

func last(w *world) plan.File { return w.saved[len(w.saved)-1] }

// undoAll runs the last undo file against the accounts as they are now.
func (w *world) undoAll(t *testing.T) {
	t.Helper()
	var accounts []*account
	for _, a := range w.accounts {
		a.onWrite, a.readErr, a.lag = nil, nil, 0
		accounts = append(accounts, a)
	}
	back := newWorld(accounts...)
	back.Undo = true
	_, err := back.run(t, last(w).Changes())
	require.NoError(t, err)
}

func TestUndoAfterTheCheckFailed(t *testing.T) {
	t.Parallel()
	// The plays have IDs of the service that they come from, and SIMKL knows other IDs.
	odd := season(1, 1, 3, bulk)
	for i := range odd {
		odd[i].Title.IDs.TVDB = 999
	}
	trakt := &account{name: "Trakt", plays: season(3, 1, 2, bulk), readErr: errors.New("connection lost")}
	trakt.onWrite = func(a *account, _ bool, plays []history.Play) error {
		for i := range plays {
			plays[i].Title.IDs.TVDB = 5
		}
		a.put(plays...)
		return nil
	}
	w := newWorld(trakt)
	got, err := w.run(t, changes("Trakt", "MDBList", plan.Copy, odd...))
	require.ErrorContains(t, err, "connection lost")
	assert.Equal(t, 1, got.Unsure)
	require.Len(t, trakt.plays, 3)
	w.undoAll(t)
	assert.Equal(t, at(season(3, 1, 2, bulk)), at(trakt.plays))
}

func TestTheUndoFileStaysWhenAChangeIsNotVisible(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]error{
		"lost answer": errors.New("timeout"), "server error": &httpx.StatusError{Code: http.StatusBadGateway}, "a long lag": nil,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			trakt := &account{name: "Trakt", plays: season(1, 1, 1, bulk)}
			trakt.onWrite = func(a *account, _ bool, plays []history.Play) error { a.drop(plays...); a.lag = 1000; return answer }
			w := newWorld(trakt)
			got, err := w.run(t, changes("Trakt", "", plan.Remove, trakt.plays...))
			require.ErrorIs(t, err, answer)
			require.Len(t, got.Failed, 1)
			require.Len(t, last(w).Changes(), 1)
			w.undoAll(t)
			assert.Equal(t, at(season(1, 1, 1, bulk)), at(trakt.plays))
		})
	}
	t.Run("but not when the service refused", func(t *testing.T) {
		t.Parallel()
		trakt := &account{name: "Trakt", plays: season(1, 1, 1, bulk)}
		trakt.onWrite = func(*account, bool, []history.Play) error { return &httpx.StatusError{Code: http.StatusForbidden} }
		w := newWorld(trakt)
		_, err := w.run(t, changes("Trakt", "", plan.Remove, trakt.plays...))
		require.Error(t, err)
		assert.Empty(t, last(w).Groups)
		assert.LessOrEqual(t, trakt.reads, 2, "there is nothing to wait for")
	})
}

func TestWhatChangedSinceThePreviewIsLeftAlone(t *testing.T) {
	t.Parallel()
	mdblist := &account{name: "MDBList", plays: season(1, 1, 3, bulk)}
	w := newWorld(mdblist)
	steps, _ := w.Prepare(changes("MDBList", "", plan.Remove, mdblist.plays...))
	watched := time.Now().UTC()
	mdblist.plays[1].At = watched // while the program waits for an answer
	got, err := w.Run(t.Context(), steps)
	require.NoError(t, err)
	assert.Equal(t, 2, got.Done)
	require.Len(t, got.Skipped, 1)
	assert.Equal(t, 1, got.Skipped[0].Plays)
	require.Len(t, mdblist.plays, 1)
	assert.Equal(t, watched, mdblist.plays[0].At)
}

func TestUndoLeavesWhatTheUserWatchedMeanwhile(t *testing.T) {
	t.Parallel()
	trakt := &account{name: "Trakt"}
	trakt.onWrite = func(a *account, _ bool, plays []history.Play) error {
		a.put(plays...)
		a.put(season(1, 9, 9, time.Now())...) // another episode of the same show
		return nil
	}
	w := newWorld(trakt)
	got, err := w.run(t, changes("Trakt", "SIMKL", plan.Copy, season(1, 1, 1, bulk)...))
	require.ErrorIs(t, err, change.ErrUnexpected)
	require.Len(t, got.Surprises, 1)
	assert.Equal(t, 9, got.Surprises[0].Play.Number.Episode)
	w.undoAll(t)
	require.Len(t, trakt.plays, 1)
	assert.Equal(t, 9, trakt.plays[0].Number.Episode)
}

func TestOneUnknownTitleDoesNotBlockTheRest(t *testing.T) {
	t.Parallel()
	mdblist := &account{name: "MDBList", unknown: true}
	mdblist.onWrite = func(a *account, _ bool, plays []history.Play) error {
		a.put(slices.DeleteFunc(slices.Clone(plays), func(p history.Play) bool { return p.Title.IDs.TMDB == 1 })...)
		return nil
	}
	w := newWorld(mdblist)
	todo := append(season(1, 1, 1, bulk), append(season(2, 1, 2, bulk), season(3, 1, 9, bulk)...)...)
	got, err := w.run(t, changes("MDBList", "Trakt", plan.Copy, todo...))
	require.NoError(t, err)
	assert.Equal(t, 11, got.Done)
	require.Len(t, got.Failed, 1)
	assert.EqualValues(t, 1, got.Failed[0].Play.Title.IDs.TMDB)
}

func TestMDBListMergesPlaysOfOneEvening(t *testing.T) {
	t.Parallel()
	twice := append(season(1, 1, 1, bulk), season(1, 1, 1, bulk.Add(3*time.Hour))...)
	twice = append(twice, season(1, 1, 1, bulk.Add(48*time.Hour))...)
	steps, skipped := newWorld(&account{name: "MDBList"}).Prepare(changes("MDBList", "Trakt", plan.Copy, twice...))
	require.Len(t, steps, 1)
	assert.Len(t, steps[0].Plays, 2)
	require.Len(t, skipped, 1)
	assert.Contains(t, skipped[0].Reason, "12 hours")
}

func TestASingleTitleStartsWithAWholeEpisode(t *testing.T) {
	t.Parallel()
	trakt := &account{name: "Trakt"}
	plays := append(season(1, 1, 5, bulk), season(1, 1, 1, bulk.AddDate(1, 0, 0))...)
	w := newWorld(trakt)
	_, err := w.run(t, changes("Trakt", "SIMKL", plan.Copy, plays...))
	require.NoError(t, err)
	for _, p := range trakt.writes[0] {
		assert.Equal(t, trakt.writes[0][0].Number, p.Number)
	}
	assert.Len(t, trakt.plays, 6, "all plays of an episode go together, or a second run would skip the rest")
}

func TestTheSamePlayInTwoGroupsCountsOnce(t *testing.T) {
	t.Parallel()
	trakt := &account{name: "Trakt", plays: season(1, 1, 2, bulk)}
	w := newWorld(trakt)
	steps, skipped := w.Prepare(append(changes("Trakt", "", plan.Remove, trakt.plays...), changes("Trakt", "", plan.Remove, trakt.plays...)...))
	require.Len(t, steps, 1)
	assert.Len(t, steps[0].Plays, 2)
	assert.Empty(t, skipped)
}

func TestIDsOfAnotherServiceNeverReachARemoval(t *testing.T) {
	t.Parallel()
	copied := season(1, 1, 1, bulk)[0]
	remove := copied
	remove.ID = 0
	w := newWorld(&account{name: "Trakt", plays: season(5, 1, 1, bulk)})
	steps, _ := w.Prepare(append(changes("Trakt", "MDBList", plan.Copy, copied), changes("Trakt", "", plan.Remove, remove)...))
	require.Len(t, steps, 1)
	assert.Equal(t, plan.Copy, steps[0].Do)
	assert.Zero(t, steps[0].Plays[0].ID)
}

func TestIDsWithADifferentTVDBNumberDoNotAgree(t *testing.T) {
	t.Parallel()
	wanted, other := season(1, 1, 1, bulk)[0], season(1, 1, 1, bulk)[0]
	wanted.ID, other.ID = 0, 0
	wanted.Title.IDs.TVDB, other.Title.IDs.TVDB = 1, 2
	steps, _ := newWorld(&account{name: "MDBList", plays: []history.Play{other}}).Prepare(changes("MDBList", "", plan.Remove, wanted))
	assert.Empty(t, steps)
}
