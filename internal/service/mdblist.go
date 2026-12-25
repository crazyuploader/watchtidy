package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"

	"golang.org/x/time/rate"

	"github.com/crazyuploader/watchtidy/internal/history"
	"github.com/crazyuploader/watchtidy/internal/httpx"
)

const mdblistRate = rate.Limit(2)

// MDBList reads the history of an MDBList account.
type MDBList struct {
	options Options
	client  *httpx.Client
	key     string
}

// NewMDBList takes an API key, so there is no sign-in.
func NewMDBList(key string, o Options) *MDBList {
	o.API = cmp.Or(o.API, "https://api.mdblist.com")
	o.Second = cmp.Or(o.Second, time.Second)
	return &MDBList{options: o, client: o.client(mdblistRate), key: key}
}

type mdblistPage struct {
	Movies []struct {
		ID        int64      `json:"play_id"`
		WatchedAt *time.Time `json:"watched_at"`
		Movie     title      `json:"movie"`
	} `json:"movies"`
	Episodes []struct {
		ID        int64      `json:"play_id"`
		WatchedAt *time.Time `json:"watched_at"`
		Episode   struct {
			Season int   `json:"season"`
			Number int   `json:"number"`
			IDs    ids   `json:"ids"`
			Show   title `json:"show"`
		} `json:"episode"`
	} `json:"episodes"`
	Pagination struct {
		NextCursor string `json:"next_cursor"`
	} `json:"pagination"`
}

// Read returns every play.
func (m *MDBList) Read(ctx context.Context) (history.Library, error) {
	const what = "reading MDBList"
	library := history.Library{Service: "MDBList"}
	for _, kind := range []string{"movie", "episode"} {
		query := url.Values{"apikey": {m.key}, "plays": {"all"}, "limit": {"1000"}, "mediatype": {kind}}
		seen := map[string]bool{}
		for {
			var page mdblistPage
			if _, err := m.client.Do(ctx, httpx.Request{What: what, URL: m.options.API + "/sync/watched?" + query.Encode()}, &page); err != nil {
				return history.Library{}, err
			}
			page.addTo(&library)
			next := page.Pagination.NextCursor
			if next == "" {
				break
			}
			if seen[next] {
				return history.Library{}, fmt.Errorf("%s: %w", what, errors.New("the service sent the same page twice"))
			}
			seen[next] = true
			query.Set("cursor", next)
		}
	}
	return library, nil
}

func (p *mdblistPage) addTo(library *history.Library) {
	for _, play := range p.Movies {
		library.Plays = append(library.Plays, history.Play{Kind: history.Film, Title: play.Movie.history(), At: known(play.WatchedAt), ID: play.ID})
	}
	for _, play := range p.Episodes {
		episode := play.Episode
		library.Plays = append(library.Plays, history.Play{
			Kind: history.Episode, Title: episode.Show.history(), At: known(play.WatchedAt), ID: play.ID,
			// Specials can be season -1 here. Other services use season 0.
			Number:     history.Number{Season: max(episode.Season, 0), Episode: episode.Number},
			EpisodeIDs: episode.IDs.history(),
		})
	}
}

// Close does nothing, since API keys have no session to end.
func (m *MDBList) Close(context.Context) error { return nil }
