// Package config loads settings from flags, environment variables, a config file
// and defaults, in that order of priority.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/pflag"
	"github.com/spf13/viper"
)

// Supported services.
const (
	Trakt   = "trakt"
	SIMKL   = "simkl"
	MDBList = "mdblist"
)

// Names returns every supported service.
func Names() []string { return []string{Trakt, SIMKL, MDBList} }

// Config holds all settings.
type Config struct {
	Primary  string   `mapstructure:"primary"`
	Services []string `mapstructure:"services"`
	BulkMin  int      `mapstructure:"bulk_min"`
	Trakt    App      `mapstructure:"trakt"`
	SIMKL    App      `mapstructure:"simkl"`
	MDBList  Key      `mapstructure:"mdblist"`
}

// App is an API app the user registered. Client IDs are not secret.
type App struct {
	ClientID string `mapstructure:"client_id"`
}

// Key is the login for a service that uses an API key, which is secret.
type Key struct {
	APIKey string `mapstructure:"api_key"`
}

// Flags registers the flags Load needs.
func Flags(flags *pflag.FlagSet) {
	flags.String("primary", Trakt, "service to compare the others against")
	flags.StringSlice("services", Names(), "services to check")
	flags.Int("bulk-min", 10, "how many plays within a minute of each other make a bulk mark")
}

// Path returns the default location of the config file.
func Path() (string, error) {
	folder, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("find the config folder: %w", err)
	}
	return filepath.Join(folder, "watchtidy", "config.yaml"), nil
}

// Load reads the settings. With an empty path it tries the default file, which may
// be missing. A file named in path must exist.
func Load(path string, flags *pflag.FlagSet) (Config, error) {
	v := viper.New()
	v.SetEnvPrefix("WATCHTIDY")
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.AutomaticEnv()
	// Viper ignores environment variables for keys it has never heard of.
	for _, key := range []string{"trakt.client_id", "simkl.client_id", "mdblist.api_key"} {
		v.SetDefault(key, "")
	}
	for key, flag := range map[string]string{"primary": "primary", "services": "services", "bulk_min": "bulk-min"} {
		if err := v.BindPFlag(key, flags.Lookup(flag)); err != nil {
			return Config{}, fmt.Errorf("bind --%s: %w", flag, err)
		}
	}

	named := path != ""
	if !named {
		var err error
		if path, err = Path(); err != nil {
			return Config{}, err
		}
	}
	v.SetConfigFile(path)
	if err := v.ReadInConfig(); err != nil && (named || !errors.Is(err, os.ErrNotExist)) {
		return Config{}, fmt.Errorf("read the config file: %w", err)
	}
	var c Config
	if err := v.UnmarshalExact(&c); err != nil {
		return Config{}, fmt.Errorf("read the configuration: %w", err)
	}
	for i, name := range c.Services {
		c.Services[i] = strings.TrimSpace(name)
	}
	return c, c.validate()
}

func (c Config) validate() error {
	for i, name := range append([]string{c.Primary}, c.Services...) {
		if !slices.Contains(Names(), name) {
			return fmt.Errorf("unknown service %q, use trakt, simkl or mdblist", name)
		}
		if i > 0 && slices.Contains(c.Services[:i-1], name) {
			return fmt.Errorf("%s is in services twice", name)
		}
	}
	if !slices.Contains(c.Services, c.Primary) {
		return fmt.Errorf("the primary service %s is not in services", c.Primary)
	}
	if c.BulkMin < 2 {
		return errors.New("bulk-min must be 2 or more")
	}
	return nil
}
