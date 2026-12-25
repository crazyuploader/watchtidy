package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"golang.org/x/time/rate"

	"github.com/crazyuploader/watchtidy/internal/history"
	"github.com/crazyuploader/watchtidy/internal/httpx"
)

// Trakt allows 1000 reads every five minutes.
const (
	traktRate = rate.Limit(3)
	traktPage = 250
)

// Trakt reads the history of a Trakt account.
type Trakt struct {
	options  Options
	client   *httpx.Client
	clientID string
	token    string
}

// NewTrakt signs in. It blocks until the user approves in the browser.
func NewTrakt(ctx context.Context, clientID string, o Options) (*Trakt, error) {
	o.API = cmp.Or(o.API, "https://api.trakt.tv")
	o.Auth = cmp.Or(o.Auth, "https://auth.trakt.tv")
	o.Second = cmp.Or(o.Second, time.Second)
	t := &Trakt{options: o, client: o.client(traktRate), clientID: clientID}

	var device struct {
		DeviceCode      string `json:"device_code"`
		UserCode        string `json:"user_code"`
		VerificationURL string `json:"verification_url"`
		ExpiresIn       int    `json:"expires_in"`
		Interval        int    `json:"interval"`
	}
	const what = "Trakt sign-in"
	if _, err := t.call(ctx, what, http.MethodPost, o.Auth+"/oauth/device/code", map[string]string{"client_id": clientID}, &device); err != nil {
		return nil, err
	}
	o.Approve(Approval{Service: "Trakt", URL: device.VerificationURL, Code: device.UserCode})
	err := o.poll(ctx, device.Interval, device.ExpiresIn, func() (int, bool, error) {
		var got struct {
			AccessToken string `json:"access_token"`
		}
		_, err := t.call(ctx, what, http.MethodPost, o.Auth+"/oauth/device/token",
			map[string]string{"code": device.DeviceCode, "client_id": clientID}, &got)
		t.token = got.AccessToken
		status, answered := errors.AsType[*httpx.StatusError](err)
		switch {
		case err == nil && t.token == "":
			return 0, false, errNoToken
		case !answered:
			return 0, err == nil, err
		case status.RateLimited():
			return 5, false, nil
		}
		switch status.Code {
		case http.StatusBadRequest: // still waiting for the user
			return 0, false, nil
		case http.StatusGone:
			return 0, false, errRanOut
		case http.StatusTeapot:
			return 0, false, errDenied
		default:
			return 0, false, err
		}
	})
	if err != nil {
		return nil, signInError("Trakt", err)
	}
	return t, nil
}

func (t *Trakt) call(ctx context.Context, what, method, url string, body, out any) (http.Header, error) {
	header := http.Header{"Trakt-Api-Version": {"2"}, "Trakt-Api-Key": {t.clientID}}
	if t.token != "" {
		header.Set("Authorization", "Bearer "+t.token)
	}
	return t.client.Do(ctx, httpx.Request{What: what, Method: method, URL: url, JSON: body, Header: header}, out)
}

// Read returns every play.
func (t *Trakt) Read(ctx context.Context) (history.Library, error) {
	library := history.Library{Service: "Trakt"}
	seen := map[int64]bool{}
	for page := 1; ; page++ {
		var plays []struct {
			ID        int64      `json:"id"`
			WatchedAt *time.Time `json:"watched_at"`
			Type      string     `json:"type"`
			Movie     title      `json:"movie"`
			Show      title      `json:"show"`
			Episode   struct {
				Season int `json:"season"`
				Number int `json:"number"`
				IDs    ids `json:"ids"`
			} `json:"episode"`
		}
		header, err := t.call(ctx, "reading Trakt", http.MethodGet, fmt.Sprintf("%s/sync/history?page=%d&limit=%d", t.options.API, page, traktPage), nil, &plays)
		if err != nil {
			return history.Library{}, err
		}
		for _, p := range plays {
			if seen[p.ID] {
				continue // a new play pushed this one onto the next page
			}
			seen[p.ID] = true
			switch p.Type {
			case "movie":
				library.Plays = append(library.Plays, history.Play{Kind: history.Film, Title: p.Movie.history(), At: known(p.WatchedAt), ID: p.ID})
			case "episode":
				library.Plays = append(library.Plays, history.Play{
					Kind: history.Episode, Title: p.Show.history(), At: known(p.WatchedAt), ID: p.ID,
					Number:     history.Number{Season: p.Episode.Season, Episode: p.Episode.Number},
					EpisodeIDs: p.Episode.IDs.history(),
				})
			}
		}
		pages, err := strconv.Atoi(header.Get("X-Pagination-Page-Count"))
		if err != nil && len(plays) >= traktPage {
			return history.Library{}, errors.New("reading Trakt: the response doesn't say how many pages there are")
		}
		if page >= pages {
			return library, nil
		}
	}
}

// Close revokes the token.
func (t *Trakt) Close(ctx context.Context) error {
	_, err := t.call(ctx, "Trakt sign-out", http.MethodPost, t.options.Auth+"/oauth/revoke",
		map[string]string{"token": t.token, "client_id": t.clientID}, nil)
	return err
}
