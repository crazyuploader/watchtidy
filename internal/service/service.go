// Package service reads watch histories from Trakt, SIMKL and MDBList.
package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"golang.org/x/time/rate"

	"github.com/crazyuploader/watchtidy/internal/history"
	"github.com/crazyuploader/watchtidy/internal/httpx"
)

const appName = "watchtidy"

var (
	errRanOut  = errors.New("the code expired")
	errDenied  = errors.New("access was denied")
	errNoToken = errors.New("got no access token")
)

// Reader reads the history of one account.
type Reader interface {
	Read(ctx context.Context) (history.Library, error)
	// Close revokes the token, if there is one.
	Close(ctx context.Context) error
}

// Account can also change the history. A caller has to read it again afterwards to see
// what really happened.
type Account interface {
	Reader
	// Refuses returns why a play can't be added, or an empty string.
	Refuses(play history.Play) string
	// Add also returns whether the service said that it doesn't know some of the plays.
	Add(ctx context.Context, plays []history.Play) (unknown bool, err error)
	// Remove takes plays that came from Read.
	Remove(ctx context.Context, plays []history.Play) error
}

// Approval tells the user where to approve access and which code to enter.
type Approval struct {
	Service string
	URL     string
	Code    string
}

// Options apply to every service. API, Auth and Second are only set in tests.
type Options struct {
	Version string
	// Write asks for permission to change the history, on services that make a difference.
	Write bool
	// Approve shows the approval to the user. It should return right away.
	Approve func(Approval)
	API     string
	Auth    string
	// Second scales every delay and rate limit. Zero means a real second.
	Second time.Duration
}

func (o Options) client(perSecond rate.Limit) *httpx.Client {
	return &httpx.Client{
		UserAgent: appName + "/" + o.Version,
		Limiter:   rate.NewLimiter(rate.Every(time.Duration(float64(o.Second)/float64(perSecond))), 1),
		Pause:     o.Second,
	}
}

// poll calls try until the user approves, refuses or runs out of time. try returns
// how many seconds to add to the interval, and whether the user approved.
func (o Options) poll(ctx context.Context, interval, expires int, try func() (int, bool, error)) error {
	wait, end := time.Duration(max(interval, 1))*o.Second, time.Now().Add(time.Duration(expires)*o.Second)
	for time.Now().Before(end) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(min(wait, time.Until(end))):
		}
		slower, done, err := try()
		if err != nil || done {
			return err
		}
		wait += time.Duration(slower) * o.Second
	}
	return errRanOut
}

func signInError(service string, err error) error {
	if _, ok := errors.AsType[*httpx.StatusError](err); ok {
		return err // already says which call failed
	}
	return fmt.Errorf("%s sign-in: %w", service, err)
}

// number is an ID that may arrive as a string. Anything that is not a number is 0.
type number int64

func (n *number) UnmarshalJSON(data []byte) error {
	value, err := strconv.ParseInt(strings.Trim(string(data), `"`), 10, 64)
	if err != nil {
		value = 0
	}
	*n = number(value)
	return nil
}

var _ json.Unmarshaler = (*number)(nil)

// ids covers the ID fields of all three services.
type ids struct {
	Trakt number `json:"trakt"`
	TMDB  number `json:"tmdb"`
	TVDB  number `json:"tvdb"`
	SIMKL number `json:"simkl"`
	IMDB  string `json:"imdb"`
}

func (i ids) history() history.IDs {
	return history.IDs{Trakt: int64(i.Trakt), TMDB: int64(i.TMDB), TVDB: int64(i.TVDB), SIMKL: int64(i.SIMKL), IMDB: history.Clean(i.IMDB)}
}

type title struct {
	Title string `json:"title"`
	Year  int    `json:"year"`
	IDs   ids    `json:"ids"`
}

func (t title) history() history.Title {
	return history.Title{Name: history.Clean(t.Title), Year: t.Year, IDs: t.IDs.history()}
}

// known returns the zero time for missing dates and for 1 January 1970, which Trakt
// uses for "unknown". Older dates are real: plays can be dated to the release.
func known(at *time.Time) time.Time {
	if at == nil || at.Unix()/86400 == 0 && at.Unix() >= 0 {
		return time.Time{}
	}
	return at.UTC()
}
