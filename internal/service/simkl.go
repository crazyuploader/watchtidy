package service

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"

	"golang.org/x/time/rate"

	"github.com/crazyuploader/watchtidy/internal/history"
	"github.com/crazyuploader/watchtidy/internal/httpx"
)

// SIMKL allows ten GETs but only one POST per second, and signing in uses POST.
const simklRate = rate.Limit(1)

// SIMKL reads the library of a SIMKL account.
type SIMKL struct {
	options  Options
	client   *httpx.Client
	clientID string
	token    string
}

// NewSIMKL signs in, with read-only access unless o.Write is set. It blocks until the
// user approves in the browser.
func NewSIMKL(ctx context.Context, clientID string, o Options) (*SIMKL, error) {
	o.API = cmp.Or(o.API, "https://api.simkl.com")
	o.Second = cmp.Or(o.Second, time.Second)
	s := &SIMKL{options: o, client: o.client(simklRate), clientID: clientID}

	var device struct {
		DeviceCode string `json:"device_code"`
		UserCode   string `json:"user_code"`
		Complete   string `json:"verification_uri_complete"`
		ExpiresIn  int    `json:"expires_in"`
		Interval   int    `json:"interval"`
	}
	const what = "SIMKL sign-in"
	scope := "media:read"
	if o.Write {
		scope += " media:write"
	}
	form := url.Values{"client_id": {clientID}, "scope": {scope}}
	if err := s.post(ctx, what, "/oauth2/device", form, &device); err != nil {
		return nil, err
	}
	o.Approve(Approval{Service: "SIMKL", URL: device.Complete, Code: device.UserCode})
	form = url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}, "client_id": {clientID}, "device_code": {device.DeviceCode},
	}
	err := o.poll(ctx, device.Interval, device.ExpiresIn, func() (int, bool, error) {
		var got struct {
			AccessToken string `json:"access_token"`
		}
		err := s.post(ctx, what, "/oauth2/token", form, &got)
		s.token = got.AccessToken
		status, answered := errors.AsType[*httpx.StatusError](err)
		switch {
		case err == nil && s.token == "":
			return 0, false, errNoToken
		case !answered:
			return 0, err == nil, err
		case status.RateLimited():
			return 5, false, nil
		}
		switch status.Message {
		case "authorization_pending":
			return 0, false, nil
		case "slow_down":
			return 5, false, nil
		case "expired_token":
			return 0, false, errRanOut
		case "access_denied":
			return 0, false, errDenied
		default:
			return 0, false, err
		}
	})
	if err != nil {
		return nil, signInError("SIMKL", err)
	}
	return s, nil
}

func (s *SIMKL) post(ctx context.Context, what, path string, form url.Values, out any) error {
	_, err := s.client.Do(ctx, httpx.Request{What: what, Method: http.MethodPost, URL: s.options.API + path, Form: form}, out)
	return err
}

type simklEpisode struct {
	Number    int          `json:"number"`
	WatchedAt *time.Time   `json:"watched_at"`
	TMDB      *simklNumber `json:"tmdb"`
	TVDB      *simklNumber `json:"tvdb"`
	IDs       struct {
		TVDB number `json:"tvdb_id"`
	} `json:"ids"`
}

type simklNumber struct {
	Season  int `json:"season"`
	Episode int `json:"episode"`
}

type simklEntry struct {
	Status        string     `json:"status"`
	LastWatchedAt *time.Time `json:"last_watched_at"`
	AnimeType     string     `json:"anime_type"`
	Movie         title      `json:"movie"`
	Show          struct {
		title
		// Elsewhere is set if TMDB lists part of this title as a different show.
		Elsewhere json.RawMessage `json:"ext_ids"`
	} `json:"show"`
	Seasons []struct {
		Number   int            `json:"number"`
		Episodes []simklEpisode `json:"episodes"`
	} `json:"seasons"`
}

// Read returns every film and episode, each with its one watch date.
func (s *SIMKL) Read(ctx context.Context) (history.Library, error) {
	library := history.Library{Service: "SIMKL"}
	for _, kind := range []string{"shows", "anime", "movies"} {
		query := url.Values{
			"client_id": {s.clientID}, "app-name": {appName}, "app-version": {s.options.Version},
			"extended": {"full_anime_seasons,full_seasons_tmdb"}, "episode_watched_at": {"yes"}, "episode_tvdb_id": {"yes"},
			// "yes" would include episodes nobody recorded.
			"include_all_episodes": {"original"},
		}
		var got map[string][]simklEntry
		_, err := s.client.Do(ctx, httpx.Request{
			What: "reading SIMKL", URL: s.options.API + "/sync/all-items/" + kind + "?" + query.Encode(),
			Header: http.Header{"Authorization": {"Bearer " + s.token}},
		}, &got)
		if err != nil {
			return history.Library{}, err
		}
		for _, entry := range got[kind] {
			entry.addTo(&library, kind)
		}
	}
	return library, nil
}

func (e *simklEntry) addTo(library *history.Library, kind string) {
	completed := e.Status == "completed"
	switch {
	case kind == "movies":
		if completed {
			library.Plays = append(library.Plays, history.Play{Kind: history.Film, Title: e.Movie.history(), At: known(e.LastWatchedAt)})
		}
	case e.AnimeType == "movie": // other services list these as films
		if completed || len(e.Seasons) > 0 {
			library.Plays = append(library.Plays, history.Play{Kind: history.Film, Title: e.Show.history(), At: known(e.LastWatchedAt)})
		}
	case len(e.Seasons) == 0:
		if completed {
			library.Whole = append(library.Whole, e.Show.history())
		}
	default:
		e.addEpisodes(library, kind == "anime")
	}
}

func (e *simklEntry) addEpisodes(library *history.Library, anime bool) {
	elsewhere := len(e.Show.Elsewhere) > 0 && string(e.Show.Elsewhere) != "null"
	// An anime entry is often a single season that starts again at 1, so its numbers
	// don't match other services. In a show with TMDB numbers, an episode without
	// them has the same problem.
	own := anime
	for _, season := range e.Seasons {
		for _, episode := range season.Episodes {
			own = own || episode.TMDB != nil
		}
	}
	for _, season := range e.Seasons {
		for _, episode := range season.Episodes {
			place := history.Number{Season: season.Number, Episode: episode.Number, Own: own, TVDB: !own}
			switch {
			case episode.TMDB != nil && !elsewhere:
				place = history.Number{Season: episode.TMDB.Season, Episode: episode.TMDB.Episode}
			case episode.TVDB != nil:
				place = history.Number{Season: episode.TVDB.Season, Episode: episode.TVDB.Episode, TVDB: true}
			}
			library.Plays = append(library.Plays, history.Play{
				Kind: history.Episode, Title: e.Show.history(), At: known(episode.WatchedAt),
				Number: place, Native: history.Number{Season: season.Number, Episode: episode.Number}, EpisodeIDs: history.IDs{TVDB: int64(episode.IDs.TVDB)},
			})
		}
	}
}

// Close revokes the token.
func (s *SIMKL) Close(ctx context.Context) error {
	return s.post(ctx, "SIMKL sign-out", "/oauth2/revoke", url.Values{"client_id": {s.clientID}, "token": {s.token}}, nil)
}
