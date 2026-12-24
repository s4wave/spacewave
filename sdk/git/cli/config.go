//go:build !js

package git_cli

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/go-git/go-git/v6/plumbing/format/config"
	"github.com/pkg/errors"
)

// gitConfig holds the Git configuration in effect.
type gitConfig struct {
	// values maps the lowercase section and key, with any subsection between
	// them, to the last value set.
	values map[string]string
}

// loadConfig reads the configuration files that exist, from the lowest to the
// highest priority, and then the overrides, which have the form key=value.
func loadConfig(files, overrides []string) (*gitConfig, error) {
	// Read each file over the ones before it.
	cfg := &gitConfig{values: make(map[string]string)}
	for _, name := range files {
		if err := cfg.readFile(name); err != nil {
			return nil, err
		}
	}

	// Apply the overrides. A key without a value is true.
	for _, override := range overrides {
		key, value, ok := strings.Cut(override, "=")
		if !ok {
			value = "true"
		}
		cfg.values[foldConfigKey(key)] = value
	}
	return cfg, nil
}

// readFile adds the values of a configuration file. A missing or unreadable
// file adds none.
func (c *gitConfig) readFile(name string) error {
	// Parse the file.
	f, err := os.Open(name) //nolint:gosec // Git reads the configuration files the user names.
	if err != nil {
		return nil //nolint:nilerr // every configuration file is optional.
	}
	defer f.Close()
	parsed := config.New()
	if err := config.NewDecoder(f).Decode(parsed); err != nil {
		return errors.Wrap(err, "bad config file "+name)
	}

	// Keep the last value of each option.
	for _, section := range parsed.Sections {
		for _, opt := range section.Options {
			c.values[strings.ToLower(section.Name+"."+opt.Key)] = opt.Value
		}
		for _, sub := range section.Subsections {
			for _, opt := range sub.Options {
				c.values[strings.ToLower(section.Name)+"."+sub.Name+"."+strings.ToLower(opt.Key)] = opt.Value
			}
		}
	}
	return nil
}

// foldConfigKey lowercases the section and the name of a key. A subsection
// between them keeps its case.
func foldConfigKey(key string) string {
	first, last := strings.IndexByte(key, '.'), strings.LastIndexByte(key, '.')
	if first < 0 {
		return strings.ToLower(key)
	}
	return strings.ToLower(key[:first]) + key[first:last] + strings.ToLower(key[last:])
}

// get returns the value of a key, or an empty string when it is not set.
func (c *gitConfig) get(key string) string {
	return c.values[foldConfigKey(key)]
}

// getBool returns the boolean value of a key, or def when it is not set.
func (c *gitConfig) getBool(key string, def bool) bool {
	value, ok := c.values[foldConfigKey(key)]
	if !ok {
		return def
	}
	switch strings.ToLower(value) {
	case "", "false", "no", "off", "0":
		return false
	default:
		return true
	}
}

// configFiles returns the paths of the configuration files of the user and the
// system, from the lowest to the highest priority.
func (c *command) configFiles() []string {
	// The system file comes first.
	var files []string
	if c.vars["GIT_CONFIG_NOSYSTEM"] == "" {
		system := c.vars["GIT_CONFIG_SYSTEM"]
		if system == "" {
			system = "/etc/gitconfig"
		}
		files = append(files, system)
	}

	// One variable replaces both files of the user.
	if global, ok := c.vars["GIT_CONFIG_GLOBAL"]; ok {
		return append(files, global)
	}
	if dir := c.userConfigDir(); dir != "" {
		files = append(files, filepath.Join(dir, "git", "config"))
	}
	if home := c.vars["HOME"]; home != "" {
		files = append(files, filepath.Join(home, ".gitconfig"))
	}
	return files
}

// userConfigDir returns the configuration directory of the user, or an empty
// string when there is none.
func (c *command) userConfigDir() string {
	if dir := c.vars["XDG_CONFIG_HOME"]; dir != "" {
		return dir
	}
	if home := c.vars["HOME"]; home != "" {
		return filepath.Join(home, ".config")
	}
	return ""
}

// configOverrides returns the configuration set by the environment and by the
// command line, in the form key=value.
func (c *command) configOverrides() []string {
	// The command line overrides the environment.
	var overrides []string
	count, _ := strconv.Atoi(c.vars["GIT_CONFIG_COUNT"])
	for i := range count {
		n := strconv.Itoa(i)
		overrides = append(overrides, c.vars["GIT_CONFIG_KEY_"+n]+"="+c.vars["GIT_CONFIG_VALUE_"+n])
	}
	return append(overrides, c.overrides...)
}
