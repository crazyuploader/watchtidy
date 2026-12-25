// Package browser opens links in the default browser.
package browser

import (
	"context"
	"errors"
	"net/url"
	"os/exec"
	"runtime"
)

// ErrAddress is returned for anything but an https URL.
var ErrAddress = errors.New("not an https URL")

// Open opens the URL. It comes from a remote service, and the commands below would
// also open files and apps, so only https is allowed.
func Open(ctx context.Context, address string) error {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return ErrAddress
	}
	name, args := "xdg-open", []string{u.String()}
	switch runtime.GOOS {
	case "darwin":
		name = "open"
	case "windows":
		name, args = "rundll32", []string{"url.dll,FileProtocolHandler", u.String()}
	}
	return exec.CommandContext(ctx, name, args...).Run() //nolint:gosec // fixed command, URL checked above
}
