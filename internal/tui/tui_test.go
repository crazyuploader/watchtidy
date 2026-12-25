package tui_test

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crazyuploader/watchtidy/internal/audit"
	"github.com/crazyuploader/watchtidy/internal/history"
	"github.com/crazyuploader/watchtidy/internal/tui"
)

func sample() audit.Report {
	at := time.Date(2025, 3, 14, 9, 30, 12, 0, time.UTC)
	var plays []history.Play
	for n := 1; n <= 40; n++ {
		plays = append(plays, history.Play{
			Kind: history.Episode, At: at, Number: history.Number{Season: 1, Episode: n},
			Title: history.Title{Name: "Night Harbor", Year: 2001, IDs: history.IDs{TMDB: 1}},
		})
	}
	plays = append(plays, history.Play{Kind: history.Film, Title: history.Title{Name: "Lantern", IDs: history.IDs{TMDB: 2}}})
	return audit.Check(history.Library{Service: "Trakt"}, []history.Library{{Service: "SIMKL", Plays: plays}}, 10)
}

// screen sends input to the model and reads back what it shows.
type screen struct {
	t     *testing.T
	model tea.Model
	quit  bool
	stop  bool
}

func open(t *testing.T, r audit.Report, width, height int) *screen {
	t.Helper()
	s := &screen{t: t, model: tui.New(r, time.UTC)}
	s.send(tea.WindowSizeMsg{Width: width, Height: height})
	return s
}

func (s *screen) send(msg tea.Msg) {
	s.t.Helper()
	var cmd tea.Cmd
	s.model, cmd = s.model.Update(msg)
	if cmd == nil {
		return
	}
	switch msg := cmd().(type) {
	case tea.QuitMsg:
		s.quit = true
	case tea.InterruptMsg:
		s.stop = true
	case nil, tea.BatchMsg:
	default:
		s.model, _ = s.model.Update(msg)
	}
}

func (s *screen) press(keys ...string) {
	s.t.Helper()
	for _, k := range keys {
		switch k {
		case "enter":
			s.send(tea.KeyPressMsg{Code: tea.KeyEnter})
		case "esc":
			s.send(tea.KeyPressMsg{Code: tea.KeyEscape})
		case "ctrl+c":
			s.send(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
		case "down":
			s.send(tea.KeyPressMsg{Code: tea.KeyDown})
		default:
			s.send(tea.KeyPressMsg{Code: rune(k[0]), Text: k})
		}
	}
}

func (s *screen) text() string { return ansi.Strip(s.model.View().Content) }

func TestBrowse(t *testing.T) {
	t.Parallel()
	s := open(t, sample(), 100, 30)
	assert.Contains(t, s.text(), "Night Harbor (2001)")
	assert.Contains(t, s.text(), "SIMKL, 40 episodes. Suspect: not on Trakt, and only marked in bulk")
	assert.Contains(t, s.text(), "Lantern")

	s.press("enter")
	assert.Contains(t, s.text(), "S01E01  14 Mar 2025 09:30")
	assert.NotContains(t, s.text(), "S01E40", "it is below the edge")
	s.press("G")
	assert.Contains(t, s.text(), "S01E40")

	s.press("esc")
	assert.Contains(t, s.text(), "Lantern")
	s.press("down", "enter")
	assert.Contains(t, s.text(), "Film  no date")
	assert.False(t, s.quit)
	s.press("q")
	assert.True(t, s.quit)
}

func TestTypingAFilterDoesNotQuit(t *testing.T) {
	t.Parallel()
	s := open(t, sample(), 100, 30)
	s.press("/", "q")
	assert.False(t, s.quit)
}

func TestCtrlCStopsEverywhere(t *testing.T) {
	t.Parallel()
	for name, keys := range map[string][]string{"list": nil, "dates": {"enter"}, "filter": {"/", "a"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := open(t, sample(), 100, 30)
			s.press(append(keys, "ctrl+c")...)
			assert.True(t, s.stop)
		})
	}
}

func TestSmallWindow(t *testing.T) {
	t.Parallel()
	s := open(t, sample(), 100, 30)
	for _, size := range [][2]int{{20, 5}, {1, 1}, {45, 12}} {
		s.send(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		for _, view := range []string{"list", "detail"} {
			text := s.text()
			for line := range strings.Lines(text) {
				assert.LessOrEqual(t, ansi.StringWidth(strings.TrimSuffix(line, "\n")), size[0], "%s at %v", view, size)
			}
			assert.LessOrEqual(t, strings.Count(text, "\n")+1, size[1], "%s at %v", view, size)
			s.press("enter")
		}
		s.press("esc")
	}
}

func TestNothingToShow(t *testing.T) {
	t.Parallel()
	s := open(t, audit.Check(history.Library{Service: "Trakt"}, nil, 10), 80, 20)
	assert.Contains(t, s.text(), "No differences")
	s.press("enter")
	assert.Contains(t, s.text(), "No differences")
}

func TestCompletedWithoutEpisodes(t *testing.T) {
	t.Parallel()
	whole := history.Library{Service: "SIMKL", Whole: []history.Title{{Name: "Only A Status"}}}
	s := open(t, audit.Check(history.Library{Service: "Trakt"}, []history.Library{whole}, 10), 100, 20)
	assert.Contains(t, s.text(), "Only A Status")
	assert.Contains(t, s.text(), "Completed without a single episode")
	s.press("enter")
	assert.Contains(t, s.text(), "No episodes recorded")
}

func TestRun(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T, key string) (context.CancelFunc, chan error) {
		t.Helper()
		in, keys := io.Pipe()
		t.Cleanup(func() { _ = keys.Close() })
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			done <- tui.Run(ctx, sample(), time.UTC, tea.WithInput(in), tea.WithOutput(io.Discard), tea.WithWindowSize(80, 24))
		}()
		if key != "" {
			go func() { _, _ = io.WriteString(keys, key) }()
		}
		return cancel, done
	}
	t.Run("q is a normal end", func(t *testing.T) {
		t.Parallel()
		cancel, done := start(t, "q")
		defer cancel()
		require.NoError(t, <-done)
	})
	t.Run("ctrl+c is an interrupt", func(t *testing.T) {
		t.Parallel()
		cancel, done := start(t, "\x03")
		defer cancel()
		require.ErrorIs(t, <-done, context.Canceled)
	})
	t.Run("so is a signal", func(t *testing.T) {
		t.Parallel()
		cancel, done := start(t, "")
		cancel()
		require.ErrorIs(t, <-done, context.Canceled)
	})
}
