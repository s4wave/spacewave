//go:build !js

package git_cli

import (
	"net/mail"
	"os/user"
	"strconv"
	"strings"
	"time"

	s4wave_git "github.com/s4wave/spacewave/sdk/git"
)

// noIdentity is what Git prints when it does not know the user.
const noIdentity = "unable to auto-detect email address\n\n*** Please tell me who you are.\n\nRun\n\n" +
	"  git config --global user.email \"you@example.com\"\n  git config --global user.name \"Your Name\""

// identity returns the author or the committer, as role names it in the
// environment and in the configuration.
func (c *command) identity(role string, now time.Time) (*s4wave_git.CommitSignature, error) {
	// Prefer the variable, then the setting for the role, then the user.
	variable := "GIT_" + strings.ToUpper(role)
	sig := &s4wave_git.CommitSignature{
		Name:  firstValue(c.vars[variable+"_NAME"], c.config.get(role+".name"), c.config.get("user.name"), systemName()),
		Email: firstValue(c.vars[variable+"_EMAIL"], c.config.get(role+".email"), c.config.get("user.email"), c.vars["EMAIL"]),
	}
	if sig.GetName() == "" || sig.GetEmail() == "" {
		return nil, fatalf("%s", noIdentity)
	}

	// Read the time.
	when := now
	if value := c.vars[variable+"_DATE"]; value != "" {
		var err error
		when, err = parseDate(value)
		if err != nil {
			return nil, err
		}
	}
	setTime(sig, when)
	return sig, nil
}

// firstValue returns the first value that is not blank.
func firstValue(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

// systemName returns the full name of the user of this process, if it has one.
func systemName() string {
	// Ask the system.
	current, err := user.Current()
	if err != nil {
		return ""
	}

	// The full name comes before other details.
	name, _, _ := strings.Cut(current.Name, ",")
	return name
}

// setTime sets the time of a signature.
func setTime(sig *s4wave_git.CommitSignature, when time.Time) {
	_, offset := when.Zone()
	sig.Timestamp = when.Unix()
	sig.TzOffset = int32(offset) //nolint:gosec // an offset is less than a day.
}

// parseAuthor parses the value of --author.
func parseAuthor(value string) (name, email string, err error) {
	// Require a name and a closed address, with nothing after it.
	name, rest, ok := strings.Cut(value, "<")
	email, tail, closed := strings.Cut(rest, ">")
	name, email = strings.TrimSpace(name), strings.TrimSpace(email)
	if !ok || !closed || strings.TrimSpace(tail) != "" || name == "" || email == "" {
		return "", "", fatalf("--author '%s' is not 'Name <email>' and matches no existing author", value)
	}
	return name, email, nil
}

// parseDate parses a date in one of the formats Git documents.
func parseDate(value string) (time.Time, error) {
	// Read the internal format: seconds and an offset.
	value = strings.TrimSpace(value)
	seconds, zone, _ := strings.Cut(strings.TrimPrefix(value, "@"), " ")
	unix, err := strconv.ParseInt(seconds, 10, 64)
	if err == nil && (strings.HasPrefix(value, "@") || len(seconds) > 8) {
		if zone == "" {
			return time.Unix(unix, 0).UTC(), nil
		}
		if offset, err := time.Parse("-0700", zone); err == nil {
			return time.Unix(unix, 0).In(offset.Location()), nil
		}
	}

	// Read RFC 2822 and ISO 8601, in the local zone when the date has none.
	if when, err := mail.ParseDate(value); err == nil {
		return when, nil
	}
	for _, layout := range []string{
		time.RFC3339, isoDate, "2006-01-02T15:04:05-0700", "2006-01-02T15:04:05", time.DateTime, logDate,
	} {
		if when, err := time.ParseInLocation(layout, value, time.Local); err == nil { //nolint:gosmopolitan // Git reads dates in the local zone.
			return when, nil
		}
	}
	return time.Time{}, fatalf("invalid date format: %s", value)
}
