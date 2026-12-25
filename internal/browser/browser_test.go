package browser_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/crazyuploader/watchtidy/internal/browser"
)

func TestOpenRefusesOtherAddresses(t *testing.T) {
	t.Parallel()
	for _, address := range []string{"", "http://trakt.tv/activate", "file:///etc/passwd", "-a Calculator", "https://", "https://a b"} {
		t.Run(address, func(t *testing.T) {
			t.Parallel()
			require.ErrorIs(t, browser.Open(t.Context(), address), browser.ErrAddress)
		})
	}
}
