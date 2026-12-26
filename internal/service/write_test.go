package service_test

import (
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crazyuploader/watchtidy/internal/history"
	"github.com/crazyuploader/watchtidy/internal/service"
)

var (
	when    = date("2025-03-14T09:30:12Z")
	harbor  = history.Title{Name: "Night Harbor", IDs: history.IDs{Trakt: 1, TMDB: 7, TVDB: 70, IMDB: "tt7"}}
	lantern = history.Title{Name: "Lantern", IDs: history.IDs{TMDB: 8, IMDB: "tt8"}}
	onSIMKL = history.Title{Name: "Night Harbor", IDs: history.IDs{SIMKL: 100, TMDB: 7}}
)

func ep(title history.Title, n history.Number, ids history.IDs, at time.Time) history.Play {
	return history.Play{Kind: history.Episode, Title: title, Number: n, EpisodeIDs: ids, At: at}
}

// bodies notes what is sent to a path.
func (f *fake) bodies(path string) *[]string {
	sent := &[]string{}
	f.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		*sent = append(*sent, string(body))
		answer(w, 201, `{}`)
	})
	return sent
}

func mixed() []history.Play {
	return []history.Play{
		{Kind: history.Film, Title: lantern, At: when},
		ep(harbor, history.Number{Season: 1, Episode: 2}, history.IDs{Trakt: 12, TMDB: 712, TVDB: 7012}, when),
		ep(harbor, history.Number{Season: 1, Episode: 3}, history.IDs{TVDB: 7013}, when),
		ep(harbor, history.Number{Season: 1, Episode: 4}, history.IDs{TVDB: 7014}, when),
		ep(harbor, history.Number{Season: 9, Episode: 5, TVDB: true}, history.IDs{TVDB: 7015}, when),
	}
}

func TestTraktWrites(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	traktSignIn(t, f)
	added, removed := f.bodies("/sync/history"), f.bodies("/sync/history/remove")
	trakt, err := service.NewTrakt(t.Context(), "cid", f.options)
	require.NoError(t, err)

	undated := mixed()[1]
	undated.At = time.Time{}
	_, err = trakt.Add(t.Context(), append(mixed(), undated))
	require.NoError(t, err)
	require.Len(t, *added, 1)
	assert.JSONEq(t, `{
		"movies":[{"ids":{"tmdb":8},"watched_at":"2025-03-14T09:30:12Z"}],
		"episodes":[{"ids":{"trakt":12},"watched_at":"2025-03-14T09:30:12Z"},{"ids":{"tvdb":7015},"watched_at":"2025-03-14T09:30:12Z"},
			{"ids":{"trakt":12},"watched_at":"unknown"}],
		"shows":[{"ids":{"trakt":1},"seasons":[{"number":1,"episodes":[
			{"number":3,"watched_at":"2025-03-14T09:30:12Z"},{"number":4,"watched_at":"2025-03-14T09:30:12Z"}]}]}]}`, (*added)[0])
	assert.Empty(t, trakt.Refuses(undated))

	require.NoError(t, trakt.Remove(t.Context(), []history.Play{{ID: 5}, {ID: 6}}))
	assert.JSONEq(t, `{"ids":[5,6]}`, (*removed)[0])
	require.Error(t, trakt.Remove(t.Context(), []history.Play{{ID: 5}, {}}), "a play without an ID could be anything")
	assert.Len(t, *removed, 1)
}

func TestMDBListWrites(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	added, removed := f.bodies("/sync/watched"), f.bodies("/sync/watched/plays/remove")
	mdblist := service.NewMDBList("key", f.options)
	_, err := mdblist.Add(t.Context(), mixed())
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"movies":[{"ids":{"tmdb":8},"watched_at":"2025-03-14T09:30:12Z"}],
		"episodes":[{"ids":{"tmdb":712},"watched_at":"2025-03-14T09:30:12Z"},{"ids":{"tvdb":7015},"watched_at":"2025-03-14T09:30:12Z"}],
		"shows":[{"ids":{"tmdb":7},"seasons":[{"number":1,"episodes":[
			{"number":3,"watched_at":"2025-03-14T09:30:12Z"},{"number":4,"watched_at":"2025-03-14T09:30:12Z"}]}]}]}`, (*added)[0])
	require.NoError(t, mdblist.Remove(t.Context(), []history.Play{{ID: 5}}))
	assert.JSONEq(t, `{"play_ids":[5]}`, (*removed)[0])
}

func newSIMKL(t *testing.T) (*fake, *service.SIMKL) {
	t.Helper()
	f := newFake(t)
	f.scope, f.options.Write = "media:read media:write", true
	simklSignIn(t, f)
	simkl, err := service.NewSIMKL(t.Context(), "cid", f.options)
	require.NoError(t, err)
	return f, simkl
}

func TestSIMKLAdds(t *testing.T) {
	t.Parallel()
	f, simkl := newSIMKL(t)
	added := f.bodies("/sync/history")
	restored := ep(onSIMKL, history.Number{Season: 2, Episode: 1}, history.IDs{TVDB: 7021}, when)
	restored.Native = history.Number{Season: 1, Episode: 14}
	_, err := simkl.Add(t.Context(), append(mixed(), restored))
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"movies":[{"ids":{"tmdb":8},"watched_at":"2025-03-14T09:30:12Z","status":"completed"}],
		"episodes":[{"ids":{"tmdb":712},"watched_at":"2025-03-14T09:30:12Z"},{"ids":{"tvdb":7015},"watched_at":"2025-03-14T09:30:12Z"}],
		"shows":[
			{"ids":{"tmdb":7},"use_tmdb_seasons":true,"seasons":[{"number":1,"episodes":[
				{"number":3,"watched_at":"2025-03-14T09:30:12Z"},{"number":4,"watched_at":"2025-03-14T09:30:12Z"}]}]},
			{"ids":{"simkl":100},"seasons":[{"number":1,"episodes":[{"number":14,"watched_at":"2025-03-14T09:30:12Z"}]}]}]}`, (*added)[0])
}

func TestSIMKLRemoves(t *testing.T) {
	t.Parallel()
	f, simkl := newSIMKL(t)
	removed := f.bodies("/sync/history/remove")
	first := ep(onSIMKL, history.Number{Season: 2, Episode: 1}, history.IDs{}, when)
	first.Native = history.Number{Season: 1, Episode: 14}
	second := first
	second.Native = history.Number{Season: 0, Episode: 3}
	film := history.Play{Kind: history.Film, Title: history.Title{IDs: history.IDs{SIMKL: 200, TMDB: 8}}}
	require.NoError(t, simkl.Remove(t.Context(), []history.Play{first, second, film}))
	assert.JSONEq(t, `{"movies":[{"ids":{"simkl":200}}],
		"shows":[{"ids":{"simkl":100},"seasons":[{"number":0,"episodes":[{"number":3}]},{"number":1,"episodes":[{"number":14}]}]}]}`, (*removed)[0])

	// SIMKL deletes the whole show if a request names no episode of it.
	noNumber, noID := first, first
	noNumber.Native = history.Number{}
	noID.Title.IDs.SIMKL = 0
	for _, play := range []history.Play{noNumber, noID} {
		require.Error(t, simkl.Remove(t.Context(), []history.Play{first, play}))
	}
	assert.Len(t, *removed, 1)
}

func TestWritesAreSplit(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	sent := f.bodies("/sync/watched/plays/remove")
	plays := make([]history.Play, 450)
	for i := range plays {
		plays[i].ID = int64(i + 1)
	}
	require.NoError(t, service.NewMDBList("key", f.options).Remove(t.Context(), plays))
	assert.Len(t, *sent, 3)
}

func TestRefuses(t *testing.T) {
	t.Parallel()
	f, simkl := newSIMKL(t)
	traktSignIn(t, f)
	trakt, err := service.NewTrakt(t.Context(), "cid", f.options)
	require.NoError(t, err)
	mdblist := service.NewMDBList("key", f.options)

	undated := ep(harbor, history.Number{Season: 1, Episode: 1}, history.IDs{}, time.Time{})
	assert.Empty(t, trakt.Refuses(undated))
	assert.Contains(t, mdblist.Refuses(undated), "no date")
	assert.Contains(t, simkl.Refuses(undated), "no date")

	fromSIMKL := ep(onSIMKL, history.Number{Season: 1, Episode: 1}, history.IDs{}, time.Time{})
	fromSIMKL.Native = fromSIMKL.Number
	assert.Contains(t, simkl.Refuses(fromSIMKL), "no date", "SIMKL would date it today")

	nameless := ep(history.Title{Name: "X", IDs: history.IDs{SIMKL: 1}}, history.Number{Season: 1, Episode: 1, Own: true}, history.IDs{}, when)
	nameless.Native = history.Number{Season: 1, Episode: 1}
	assert.Contains(t, trakt.Refuses(nameless), "no ID")
	assert.Contains(t, mdblist.Refuses(nameless), "no ID")
	assert.Empty(t, simkl.Refuses(nameless), "it is its own")
	_, err = trakt.Add(t.Context(), []history.Play{nameless})
	require.Error(t, err)
	_, err = mdblist.Add(t.Context(), []history.Play{undated})
	require.Error(t, err, "it would be dated today")
	assert.Contains(t, trakt.Refuses(history.Play{Kind: history.Film, At: when}), "no ID")
}

func TestAddNoticesWhatTheServiceDoesNotKnow(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]bool{
		`{"added":{"episodes":1},"not_found":{"movies":[],"shows":[],"episodes":[]}}`: false,
		`{"not_found":{"movies":[{"ids":{"tmdb":8}}],"shows":[]}}`:                    true,
		`{"updated":{},"not_found":[]}`:                                               false, `{"not_found":[{"ids":{"tmdb":1}}]}`: true, `{}`: false, `[]`: false,
	} {
		f := newFake(t)
		f.HandleFunc("POST /sync/watched", func(w http.ResponseWriter, _ *http.Request) { answer(w, 200, body) })
		got, err := service.NewMDBList("key", f.options).Add(t.Context(), mixed()[:1])
		require.NoError(t, err)
		assert.Equal(t, want, got, body)
	}
}
