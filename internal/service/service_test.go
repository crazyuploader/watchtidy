package service_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crazyuploader/watchtidy/internal/history"
	"github.com/crazyuploader/watchtidy/internal/service"
)

// fake is a fake service that records the calls it gets.
type fake struct {
	*http.ServeMux
	options service.Options
	mu      sync.Mutex
	calls   []string
	shown   []service.Approval
	scope   string
}

func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{ServeMux: http.NewServeMux(), scope: "media:read"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.calls = append(f.calls, r.Method+" "+r.URL.Path)
		f.mu.Unlock()
		f.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	f.options = service.Options{
		Version: "test", API: server.URL, Auth: server.URL, Second: time.Millisecond,
		Approve: func(a service.Approval) { f.shown = append(f.shown, a) },
	}
	return f
}

func answer(w http.ResponseWriter, code int, body string) {
	w.WriteHeader(code)
	_, _ = io.WriteString(w, body)
}

func date(value string) time.Time {
	t, err := time.Parse(time.RFC3339, value)
	if err != nil {
		panic(err)
	}
	return t.UTC()
}

// traktSignIn mimics Trakt, which sends an empty 400 until the user approves.
func traktSignIn(t *testing.T, f *fake, answers ...int) {
	t.Helper()
	f.HandleFunc("POST /oauth/device/code", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		assert.Equal(t, map[string]string{"client_id": "cid"}, body)
		answer(w, 200, `{"device_code":"dev","user_code":"AB12CD34","verification_url":"https://trakt.tv/activate","expires_in":600,"interval":5}`)
	})
	f.HandleFunc("POST /oauth/device/token", func(w http.ResponseWriter, _ *http.Request) {
		if len(answers) > 0 {
			code := answers[0]
			answers = answers[1:]
			w.WriteHeader(code)
			return
		}
		answer(w, 200, `{"access_token":"tok","token_type":"bearer","expires_in":86400,"refresh_token":"r","scope":"public","created_at":1}`)
	})
	f.HandleFunc("POST /oauth/revoke", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		assert.JSONEq(t, `{"token":"tok","client_id":"cid"}`, string(body))
		answer(w, 200, `{}`)
	})
}

func TestTraktRead(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	traktSignIn(t, f, 400, 400)
	pages := []string{
		`[{"id":3,"watched_at":"2024-05-01T20:00:00.000Z","action":"watch","type":"movie",
		   "movie":{"title":"The Godfather","year":1972,"ids":{"trakt":1,"slug":"the-godfather-1972","imdb":"tt0068646","tmdb":238}}},
		  {"id":2,"watched_at":"1970-01-01T00:00:00.000Z","action":"watch","type":"episode",
		   "episode":{"season":3,"number":2,"title":"x","ids":{"trakt":73,"tvdb":301,"imdb":null,"tmdb":401}},
		   "show":{"title":"Medium","year":2005,"ids":{"trakt":36,"slug":"medium","tvdb":73265,"imdb":"tt0412175","tmdb":36}}}]`,
		// Play 2 again, as if a new play had pushed it onto the second page.
		`[{"id":2,"watched_at":"1970-01-01T00:00:00.000Z","action":"watch","type":"episode",
		   "episode":{"season":3,"number":2,"title":"x","ids":{"trakt":73}},"show":{"title":"Medium","year":2005,"ids":{"trakt":36}}}]`,
	}
	f.HandleFunc("GET /sync/history", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer tok", r.Header.Get("Authorization"))
		assert.Equal(t, "cid", r.Header.Get("Trakt-Api-Key"))
		assert.Equal(t, "2", r.Header.Get("Trakt-Api-Version"))
		assert.Equal(t, "250", r.URL.Query().Get("limit"))
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		w.Header().Set("X-Pagination-Page-Count", "2")
		answer(w, 200, pages[page-1])
	})

	trakt, err := service.NewTrakt(t.Context(), "cid", f.options)
	require.NoError(t, err)
	assert.Equal(t, []service.Approval{{Service: "Trakt", URL: "https://trakt.tv/activate", Code: "AB12CD34"}}, f.shown)
	got, err := trakt.Read(t.Context())
	require.NoError(t, err)
	assert.Equal(t, history.Library{Service: "Trakt", Plays: []history.Play{
		{
			Kind: history.Film, At: date("2024-05-01T20:00:00Z"), ID: 3,
			Title: history.Title{Name: "The Godfather", Year: 1972, IDs: history.IDs{Trakt: 1, TMDB: 238, IMDB: "tt0068646"}},
		},
		{
			ID:     2,
			Kind:   history.Episode, // 1970 is Trakt's "unknown"
			Title:  history.Title{Name: "Medium", Year: 2005, IDs: history.IDs{Trakt: 36, TMDB: 36, TVDB: 73265, IMDB: "tt0412175"}},
			Number: history.Number{Season: 3, Episode: 2}, EpisodeIDs: history.IDs{Trakt: 73, TMDB: 401, TVDB: 301},
		},
	}}, got)

	require.NoError(t, trakt.Close(t.Context()))
	assert.Equal(t, "POST /oauth/revoke", f.calls[len(f.calls)-1])
}

func TestTraktSignInFails(t *testing.T) {
	t.Parallel()
	for code, want := range map[int]string{
		404: "Trakt sign-in: status 404",
		410: "Trakt sign-in: the code expired",
		418: "Trakt sign-in: access was denied",
	} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			traktSignIn(t, f, 400, code)
			_, err := service.NewTrakt(t.Context(), "cid", f.options)
			require.EqualError(t, err, want)
		})
	}
	t.Run("nobody approves", func(t *testing.T) {
		t.Parallel()
		f := newFake(t)
		f.HandleFunc("POST /oauth/device/code", func(w http.ResponseWriter, _ *http.Request) {
			answer(w, 200, `{"device_code":"dev","user_code":"A","verification_url":"https://trakt.tv/activate","expires_in":20,"interval":5}`)
		})
		f.HandleFunc("POST /oauth/device/token", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadRequest) })
		_, err := service.NewTrakt(t.Context(), "cid", f.options)
		require.EqualError(t, err, "Trakt sign-in: the code expired")
	})
}

func simklSignIn(t *testing.T, f *fake, answers ...string) {
	t.Helper()
	f.HandleFunc("POST /oauth2/device", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "cid", r.PostFormValue("client_id"))
		assert.Equal(t, f.scope, r.PostFormValue("scope"), "a check must not ask for more")
		answer(w, 200, `{"device_code":"dev","user_code":"BDWP-HQPK","verification_uri":"https://simkl.com/pin",
			"verification_uri_complete":"https://simkl.com/pin?user_code=BDWP-HQPK","expires_in":900,"interval":5}`)
	})
	f.HandleFunc("POST /oauth2/token", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "urn:ietf:params:oauth:grant-type:device_code", r.PostFormValue("grant_type"))
		assert.Equal(t, "dev", r.PostFormValue("device_code"))
		if len(answers) > 0 {
			body := fmt.Sprintf(`{"error":%q}`, answers[0])
			answers = answers[1:]
			answer(w, 400, body)
			return
		}
		answer(w, 200, `{"access_token":"tok","scope":"media:read"}`)
	})
	f.HandleFunc("POST /oauth2/revoke", func(_ http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "tok", r.PostFormValue("token"))
	})
}

func TestSIMKLRead(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	simklSignIn(t, f, "authorization_pending", "slow_down", "RATE_LIMIT", "RATE_LIMIT", "RATE_LIMIT", "RATE_LIMIT", "RATE_LIMIT")
	library := map[string]string{
		"shows": `{"shows":[
			{"status":"completed","last_watched_at":"2013-11-29T01:01:29Z",
			 "show":{"title":"Medium","year":2005,"ids":{"simkl":2779,"slug":"medium","imdb":"tt0412175","tmdb":"36","tvdb":"73265"},"ext_ids":null},
			 "seasons":[{"number":3,"episodes":[
				{"number":1,"watched_at":"2013-11-29T00:01:29Z","tmdb":{"season":3,"episode":1},"ids":{"tvdb_id":300}},
				{"number":2,"watched_at":"2013-11-29T00:01:29Z","ids":{"tvdb_id":301}},
				{"number":3,"watched_at":"2013-11-29T00:01:29Z","tmdb":{"season":3,"episode":2},"ids":{"tvdb_id":"302"}}]}]},
			{"status":"watching","show":{"title":"Old Show","year":1990,"ids":{"simkl":5,"tvdb":"55"}},
			 "seasons":[{"number":1,"episodes":[{"number":4}]}]},
			{"status":"completed","show":{"title":"Only A Status","year":2001,"ids":{"simkl":6,"tmdb":"66"}}},
			{"status":"plantowatch","show":{"title":"Later","year":2002,"ids":{"simkl":7}}}]}`,
		"anime": `{"anime":[
			{"status":"watching","anime_type":"tv","show":{"title":"Second Season","year":2015,"ids":{"simkl":8,"mal":"1","tmdb":"88"}},
			 "seasons":[{"number":1,"episodes":[
				{"number":1,"watched_at":"2020-01-01T00:00:00Z","tvdb":{"season":2,"episode":1}},
				{"number":2,"watched_at":"2020-01-01T00:00:00Z"}]}]},
			{"status":"watching","anime_type":"tv","show":{"title":"Revival","year":2016,"ids":{"simkl":10,"tmdb":"89"},"ext_ids":{"tmdb":[{"ext_id":900}]}},
			 "seasons":[{"number":1,"episodes":[{"number":1,"watched_at":"2020-01-01T00:00:00Z","tmdb":{"season":1,"episode":1}}]}]},
			{"status":"completed","anime_type":"movie","last_watched_at":"2021-01-01T00:00:00Z",
			 "show":{"title":"Anime Film","year":2016,"ids":{"simkl":9,"tmdb":"99"}}},
			{"status":"plantowatch","anime_type":"movie","show":{"title":"Not Seen","year":2017,"ids":{"simkl":11}}}]}`,
		"movies": `{"movies":[
			{"status":"completed","last_watched_at":"1994-09-01T16:00:00Z","movie":{"title":"The Godfather","year":1972,"ids":{"simkl":1,"imdb":"tt0068646","tmdb":"238"}}},
			{"status":"plantowatch","movie":{"title":"Later","year":2030,"ids":{"simkl":2}}}]}`,
	}
	f.HandleFunc("GET /sync/all-items/{type}", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		assert.Equal(t, "Bearer tok", r.Header.Get("Authorization"))
		assert.Equal(t, "cid", q.Get("client_id"))
		assert.Equal(t, "watchtidy", q.Get("app-name"))
		assert.Equal(t, "test", q.Get("app-version"))
		assert.Equal(t, "full_anime_seasons,full_seasons_tmdb", q.Get("extended"))
		assert.Equal(t, "original", q.Get("include_all_episodes"), "yes would invent episodes")
		assert.Equal(t, "yes", q.Get("episode_watched_at"))
		assert.Equal(t, "yes", q.Get("episode_tvdb_id"))
		answer(w, 200, library[r.PathValue("type")])
	})

	simkl, err := service.NewSIMKL(t.Context(), "cid", f.options)
	require.NoError(t, err)
	assert.Equal(t, []service.Approval{{Service: "SIMKL", URL: "https://simkl.com/pin?user_code=BDWP-HQPK", Code: "BDWP-HQPK"}}, f.shown)
	got, err := simkl.Read(t.Context())
	require.NoError(t, err)

	medium := history.Title{Name: "Medium", Year: 2005, IDs: history.IDs{SIMKL: 2779, TMDB: 36, TVDB: 73265, IMDB: "tt0412175"}}
	second := history.Title{Name: "Second Season", Year: 2015, IDs: history.IDs{SIMKL: 8, TMDB: 88}}
	play := func(title history.Title, native, n history.Number, tvdb int64, at time.Time) history.Play {
		return history.Play{Kind: history.Episode, Title: title, Number: n, Native: native, EpisodeIDs: history.IDs{TVDB: tvdb}, At: at}
	}
	own := func(season, episode int) history.Number { return history.Number{Season: season, Episode: episode} }
	then, later := date("2013-11-29T00:01:29Z"), date("2020-01-01T00:00:00Z")
	assert.Equal(t, []history.Play{
		play(medium, own(3, 1), history.Number{Season: 3, Episode: 1}, 300, then),
		// TMDB merges two episodes here, so SIMKL's number 2 matches nothing.
		play(medium, own(3, 2), history.Number{Season: 3, Episode: 2, Own: true}, 301, then),
		play(medium, own(3, 3), history.Number{Season: 3, Episode: 2}, 302, then),
		play(history.Title{Name: "Old Show", Year: 1990, IDs: history.IDs{SIMKL: 5, TVDB: 55}}, own(1, 4), history.Number{Season: 1, Episode: 4, TVDB: true}, 0, time.Time{}),
		play(second, own(1, 1), history.Number{Season: 2, Episode: 1, TVDB: true}, 0, later),
		play(second, own(1, 2), history.Number{Season: 1, Episode: 2, Own: true}, 0, later),
		// ext_ids is set, so the TMDB numbers may belong to another show.
		play(history.Title{Name: "Revival", Year: 2016, IDs: history.IDs{SIMKL: 10, TMDB: 89}}, own(1, 1), history.Number{Season: 1, Episode: 1, Own: true}, 0, later),
		{Kind: history.Film, Title: history.Title{Name: "Anime Film", Year: 2016, IDs: history.IDs{SIMKL: 9, TMDB: 99}}, At: date("2021-01-01T00:00:00Z")},
		{Kind: history.Film, Title: history.Title{Name: "The Godfather", Year: 1972, IDs: history.IDs{SIMKL: 1, TMDB: 238, IMDB: "tt0068646"}}, At: date("1994-09-01T16:00:00Z")},
	}, got.Plays)
	assert.Equal(t, []history.Title{{Name: "Only A Status", Year: 2001, IDs: history.IDs{SIMKL: 6, TMDB: 66}}}, got.Whole)

	require.NoError(t, simkl.Close(t.Context()))
	assert.Equal(t, "POST /oauth2/revoke", f.calls[len(f.calls)-1])
}

func TestSIMKLSignInFails(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	simklSignIn(t, f, "access_denied")
	_, err := service.NewSIMKL(t.Context(), "cid", f.options)
	require.EqualError(t, err, "SIMKL sign-in: access was denied")
}

func TestSIMKLReadsAnEmptyLibrary(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	simklSignIn(t, f)
	f.HandleFunc("GET /sync/all-items/{type}", func(w http.ResponseWriter, _ *http.Request) { answer(w, 200, `null`) })
	simkl, err := service.NewSIMKL(t.Context(), "cid", f.options)
	require.NoError(t, err)
	got, err := simkl.Read(t.Context())
	require.NoError(t, err)
	assert.Equal(t, history.Library{Service: "SIMKL"}, got)
}

func TestMDBListRead(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.HandleFunc("GET /sync/watched", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		assert.Equal(t, "key", q.Get("apikey"))
		assert.Equal(t, "all", q.Get("plays"))
		switch q.Get("mediatype") + q.Get("cursor") {
		case "movie":
			answer(w, 200, `{"movies":[{"play_id":1,"watched_at":"2024-05-01T20:00:00.000Z",
				"movie":{"title":"The Godfather","year":1972,"ids":{"tmdb":238,"trakt":1,"imdb":"tt0068646","mdblist":"x"}}}],"pagination":{"next_cursor":null}}`)
		case "episode":
			answer(w, 200, `{"episodes":[{"play_id":2,"watched_at":"2024-05-02T20:00:00.000Z",
				"episode":{"season":3,"number":2,"name":"x","ids":{"tmdb":401,"tvdb":301},"show":{"title":"Medium","year":2005,"ids":{"tmdb":36,"tvdb":73265}}}}],
				"pagination":{"next_cursor":"n"}}`)
		case "episoden":
			answer(w, 200, `{"episodes":[{"play_id":3,"watched_at":null,
				"episode":{"season":-1,"number":5,"name":null,"ids":{"tmdb":402,"tvdb":null},"show":{"title":"Medium","year":2005,"ids":{"tmdb":36}}}}],
				"pagination":{}}`)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	mdblist := service.NewMDBList("key", f.options)
	got, err := mdblist.Read(t.Context())
	require.NoError(t, err)
	assert.Equal(t, history.Library{Service: "MDBList", Plays: []history.Play{
		{
			Kind: history.Film, At: date("2024-05-01T20:00:00Z"), ID: 1,
			Title: history.Title{Name: "The Godfather", Year: 1972, IDs: history.IDs{Trakt: 1, TMDB: 238, IMDB: "tt0068646"}},
		},
		{
			Kind: history.Episode, At: date("2024-05-02T20:00:00Z"), ID: 2,
			Title:  history.Title{Name: "Medium", Year: 2005, IDs: history.IDs{TMDB: 36, TVDB: 73265}},
			Number: history.Number{Season: 3, Episode: 2}, EpisodeIDs: history.IDs{TMDB: 401, TVDB: 301},
		},
		{
			ID:     3,
			Kind:   history.Episode, // specials are season 0 on other services
			Title:  history.Title{Name: "Medium", Year: 2005, IDs: history.IDs{TMDB: 36}},
			Number: history.Number{Episode: 5}, EpisodeIDs: history.IDs{TMDB: 402},
		},
	}}, got)
	require.NoError(t, mdblist.Close(t.Context()))
}

func TestMDBListWrongKey(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.HandleFunc("GET /sync/watched", func(w http.ResponseWriter, _ *http.Request) { answer(w, 401, `{"error":"Invalid API key!"}`) })
	_, err := service.NewMDBList("bad-key", f.options).Read(t.Context())
	require.EqualError(t, err, "reading MDBList: status 401: Invalid API key!")
}

func TestTraktNeedsThePageCount(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	traktSignIn(t, f)
	f.HandleFunc("GET /sync/history", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, 200, "["+strings.TrimSuffix(strings.Repeat(`{"id":1,"type":"movie"},`, 250), ",")+"]")
	})
	trakt, err := service.NewTrakt(t.Context(), "cid", f.options)
	require.NoError(t, err)
	_, err = trakt.Read(t.Context())
	require.EqualError(t, err, "reading Trakt: the response doesn't say how many pages there are")
}

func TestSignInNeedsAToken(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	const device = `{"device_code":"d","expires_in":600,"interval":1}`
	for _, path := range []string{"/oauth/device/code", "/oauth2/device"} {
		f.HandleFunc("POST "+path, func(w http.ResponseWriter, _ *http.Request) { answer(w, 200, device) })
	}
	for _, path := range []string{"/oauth/device/token", "/oauth2/token"} {
		f.HandleFunc("POST "+path, func(w http.ResponseWriter, _ *http.Request) { answer(w, 200, `{}`) })
	}
	_, err := service.NewTrakt(t.Context(), "cid", f.options)
	require.EqualError(t, err, "Trakt sign-in: got no access token")
	_, err = service.NewSIMKL(t.Context(), "cid", f.options)
	require.EqualError(t, err, "SIMKL sign-in: got no access token")
}

func TestSignInStopsWhenTheCodeExpires(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.options.Second = 10 * time.Millisecond
	f.HandleFunc("POST /oauth/device/code", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, 200, `{"device_code":"d","expires_in":5,"interval":3000}`)
	})
	f.HandleFunc("POST /oauth/device/token", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadRequest) })
	start := time.Now()
	_, err := service.NewTrakt(t.Context(), "cid", f.options)
	require.EqualError(t, err, "Trakt sign-in: the code expired")
	assert.Less(t, time.Since(start), 10*time.Second)
}

func TestTraktKeepsOldDates(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	traktSignIn(t, f)
	f.HandleFunc("GET /sync/history", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, 200, `[{"id":1,"type":"movie","watched_at":"1962-10-05T00:00:00.000Z"}]`) // watched "on release"
	})
	trakt, err := service.NewTrakt(t.Context(), "cid", f.options)
	require.NoError(t, err)
	got, err := trakt.Read(t.Context())
	require.NoError(t, err)
	assert.Equal(t, date("1962-10-05T00:00:00Z"), got.Plays[0].At)
}

func TestReadStopsWhenACursorRepeats(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.HandleFunc("GET /sync/watched", func(w http.ResponseWriter, r *http.Request) {
		next := map[string]string{"": "a", "a": "b", "b": "a"}[r.URL.Query().Get("cursor")]
		answer(w, 200, fmt.Sprintf(`{"pagination":{"next_cursor":%q}}`, next))
	})
	_, err := service.NewMDBList("key", f.options).Read(t.Context())
	require.EqualError(t, err, "reading MDBList: the service sent the same page twice")
}
