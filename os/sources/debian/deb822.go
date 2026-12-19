package os_sources_debian

import (
	"bufio"
	"bytes"
	"io"
	"strings"
)

// ParseDeb822 parses RFC822/Deb822 control stanzas separated by blank lines into
// lowercase-keyed field maps, preserving continuation lines.
func ParseDeb822(data []byte) ([]map[string]string, error) {
	return ParseDeb822Reader(bytes.NewReader(data))
}

// ParseDeb822Reader streams RFC822/Deb822 control stanzas from r without
// copying the entire input into a normalized contiguous buffer.
func ParseDeb822Reader(r io.Reader) ([]map[string]string, error) {
	// Scan line-by-line stripping optional CR endings and accumulating stanzas.
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	var stanzas []map[string]string
	cur := make(map[string]string)
	lastKey := ""

	// Accumulate key:value pairs and indented continuation lines per stanza.
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		if strings.TrimSpace(line) == "" {
			if len(cur) > 0 {
				stanzas = append(stanzas, cur)
				cur = make(map[string]string)
				lastKey = ""
			}
			continue
		}
		if (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")) && lastKey != "" {
			if cur[lastKey] != "" {
				cur[lastKey] += "\n" + strings.TrimSpace(line)
			} else {
				cur[lastKey] = strings.TrimSpace(line)
			}
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		lastKey = strings.ToLower(strings.TrimSpace(k))
		cur[lastKey] = strings.TrimSpace(v)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(cur) > 0 {
		stanzas = append(stanzas, cur)
	}
	return stanzas, nil
}
