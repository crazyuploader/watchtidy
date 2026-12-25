package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crazyuploader/watchtidy/internal/config"
)

func write(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func flags(t *testing.T, args ...string) *pflag.FlagSet {
	t.Helper()
	f := pflag.NewFlagSet("test", pflag.ContinueOnError)
	config.Flags(f)
	require.NoError(t, f.Parse(args))
	return f
}

func TestLoadDefaults(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	got, err := config.Load("", flags(t))
	require.NoError(t, err)
	assert.Equal(t, config.Config{Primary: "trakt", Services: []string{"trakt", "simkl", "mdblist"}, BulkMin: 10}, got)
}

func TestLoadOrder(t *testing.T) {
	path := write(t, "primary: simkl\nbulk_min: 20\ntrakt:\n  client_id: from-file\nmdblist:\n  api_key: file-key\n")
	t.Setenv("WATCHTIDY_MDBLIST_API_KEY", "env-key")
	t.Setenv("WATCHTIDY_BULK_MIN", "30")
	got, err := config.Load(path, flags(t, "--bulk-min", "40", "--services", "simkl,trakt"))
	require.NoError(t, err)
	assert.Equal(t, "simkl", got.Primary, "the file beats the default")
	assert.Equal(t, "from-file", got.Trakt.ClientID)
	assert.Equal(t, "env-key", got.MDBList.APIKey, "the environment beats the file")
	assert.Equal(t, 40, got.BulkMin, "a flag beats the environment")
	assert.Equal(t, []string{"simkl", "trakt"}, got.Services)
}

func TestLoadAllowsSpacesInTheList(t *testing.T) {
	t.Setenv("WATCHTIDY_SERVICES", "trakt, simkl")
	got, err := config.Load(write(t, ""), flags(t))
	require.NoError(t, err)
	assert.Equal(t, []string{"trakt", "simkl"}, got.Services)
}

func TestLoadRejects(t *testing.T) {
	tests := []struct {
		name, file string
		args       []string
		want       string
	}{
		{name: "a spelling mistake", file: "primry: trakt\n", want: "primry"},
		{name: "an unknown service", args: []string{"--services", "trakt,plex"}, want: `unknown service "plex", use trakt, simkl or mdblist`},
		{name: "an unknown primary", args: []string{"--primary", "plex"}, want: `unknown service "plex"`},
		{name: "a primary that is not read", args: []string{"--primary", "mdblist", "--services", "trakt,simkl"}, want: "the primary service mdblist is not in services"},
		{name: "a service named twice", args: []string{"--services", "trakt,trakt"}, want: "trakt is in services twice"},
		{name: "a limit that marks everything", args: []string{"--bulk-min", "1"}, want: "bulk-min must be 2 or more"},
		{name: "broken yaml", file: "primary: [", want: "read the config file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := config.Load(write(t, tt.file), flags(t, tt.args...))
			require.ErrorContains(t, err, tt.want)
		})
	}
}

func TestLoadNamedFileMustExist(t *testing.T) {
	_, err := config.Load(filepath.Join(t.TempDir(), "nope.yaml"), flags(t))
	require.ErrorContains(t, err, "read the config file")
}
