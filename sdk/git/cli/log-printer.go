//go:build !js

package git_cli

import (
	"strconv"
	"strings"
	"time"

	s4wave_git "github.com/s4wave/spacewave/sdk/git"
)

// logPrinter prints commits in one format.
type logPrinter struct {
	// c is the command that prints.
	c *command
	// template is the format of the commits, or empty for the medium format.
	template string
	// terminated ends every commit with a newline instead of separating them.
	terminated bool
	// abbreviated shortens the hash of the medium format.
	abbreviated bool
	// printed is whether a commit was printed.
	printed bool
}

// newLogPrinter returns the printer for a value of --format. It refuses a
// format that it cannot print in full.
func newLogPrinter(c *command, format string, abbreviated bool) (*logPrinter, error) {
	// Expand the named formats.
	printer := &logPrinter{c: c, abbreviated: abbreviated}
	switch {
	case format == mediumFormat || format == "":
		return printer, nil
	case format == onelineFormat:
		printer.terminated = true
		printer.template = "%H %s"
		if abbreviated {
			printer.template = "%h %s"
		}
	case strings.HasPrefix(format, "format:"):
		printer.template = strings.TrimPrefix(format, "format:")
	case strings.HasPrefix(format, "tformat:"):
		printer.template = strings.TrimPrefix(format, "tformat:")
		printer.terminated = true
	case strings.Contains(format, "%"):
		printer.template = format
		printer.terminated = true
	default:
		return nil, unsupportedError("--format=" + format)
	}

	// Try the template on an empty commit.
	if _, ok := expand(printer.template, &s4wave_git.CommitInfo{}); !ok {
		return nil, unsupportedError("--format=" + format)
	}
	return printer, nil
}

// print prints one commit.
func (p *logPrinter) print(commit *s4wave_git.CommitInfo) {
	// Separate the commits.
	first := !p.printed
	p.printed = true
	if p.template != "" {
		text, _ := expand(p.template, commit)
		if p.terminated {
			text += "\n"
		} else if !first {
			text = "\n" + text
		}
		p.c.printf("%s", text)
		return
	}
	if !first {
		p.c.println("")
	}

	// Print the header.
	shorten := func(hash string) string { return hash }
	if p.abbreviated {
		shorten = shortHash
	}
	p.c.println("commit " + shorten(commit.GetHash()))
	if hashes := commit.GetParentHashes(); len(hashes) > 1 {
		p.c.println("Merge: " + strings.Join(shortHashes(hashes), " "))
	}
	name, email, when := signature(commit, false)
	p.c.printf("Author: %s <%s>\nDate:   %s\n\n", name, email, when.Format(logDate))

	// Indent the message.
	for line := range strings.SplitSeq(strings.TrimRight(commit.GetMessage(), "\n"), "\n") {
		p.c.println(strings.TrimRight("    "+line, " "))
	}
}

// shortHashes abbreviates each hash.
func shortHashes(hashes []string) []string {
	out := make([]string, len(hashes))
	for i, hash := range hashes {
		out[i] = shortHash(hash)
	}
	return out
}

// splitMessage splits a commit message into its subject and body.
func splitMessage(message string) (subject, body string) {
	// The subject is the first paragraph on one line.
	message = strings.TrimLeft(message, "\n")
	paragraph, body, _ := strings.Cut(message, "\n\n")
	subject = strings.Join(strings.Split(strings.TrimRight(paragraph, "\n"), "\n"), " ")
	return subject, strings.TrimLeft(body, "\n")
}

// expand replaces the placeholders of a template. It reports false when it does
// not know one of them.
func expand(template string, commit *s4wave_git.CommitInfo) (string, bool) {
	// Copy the text between the placeholders.
	var out strings.Builder
	for template != "" {
		text, rest, found := strings.Cut(template, "%")
		out.WriteString(text)
		if !found {
			return out.String(), true
		}

		// Replace the placeholder.
		value, size := placeholder(rest, commit)
		if size == 0 {
			return "", false
		}
		out.WriteString(value)
		template = rest[size:]
	}
	return out.String(), true
}

// placeholder returns the value of the placeholder at the start of text and its
// length without the percent sign, which is zero for an unknown one.
func placeholder(text string, commit *s4wave_git.CommitInfo) (string, int) {
	// Read a byte in hexadecimal.
	if text == "" {
		return "", 0
	}
	if text[0] == 'x' && len(text) >= 3 {
		ch, err := strconv.ParseUint(text[1:3], 16, 8)
		if err != nil {
			return "", 0
		}
		return string([]byte{byte(ch)}), 3
	}

	// Read the author or the committer.
	if (text[0] == 'a' || text[0] == 'c') && len(text) >= 2 {
		value, ok := signatureField(text[1], commit, text[0] == 'c')
		if !ok {
			return "", 0
		}
		return value, 2
	}

	// Read a field of the commit.
	message := commit.GetMessage()
	if message != "" && !strings.HasSuffix(message, "\n") {
		message += "\n"
	}
	subject, body := splitMessage(message)
	switch text[0] {
	case '%':
		return "%", 1
	case 'n':
		return "\n", 1
	case 'H':
		return commit.GetHash(), 1
	case 'h':
		return shortHash(commit.GetHash()), 1
	case 'T':
		return commit.GetTreeHash(), 1
	case 't':
		return shortHash(commit.GetTreeHash()), 1
	case 'P':
		return strings.Join(commit.GetParentHashes(), " "), 1
	case 'p':
		return strings.Join(shortHashes(commit.GetParentHashes()), " "), 1
	case 's':
		return subject, 1
	case 'b':
		return body, 1
	case 'B':
		return message, 1
	default:
		return "", 0
	}
}

// signatureField returns one field of the author or the committer.
func signatureField(field byte, commit *s4wave_git.CommitInfo, committer bool) (string, bool) {
	name, email, when := signature(commit, committer)
	switch field {
	case 'n':
		return name, true
	case 'e':
		return email, true
	case 'd':
		return when.Format(logDate), true
	case 'D':
		return when.Format("Mon, 2 Jan 2006 15:04:05 -0700"), true
	case 't':
		return strconv.FormatInt(when.Unix(), 10), true
	case 'i':
		return when.Format(isoDate), true
	case 'I':
		return when.Format(time.RFC3339), true
	case 's':
		return when.Format(time.DateOnly), true
	default:
		return "", false
	}
}
