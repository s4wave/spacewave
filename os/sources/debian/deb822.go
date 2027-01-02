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
	var lastLines []string

	// endField stores the lines collected for the last key. Joining them once
	// keeps a field's cost linear in its length.
	endField := func() {
		if lastKey != "" {
			cur[lastKey] = strings.Join(lastLines, "\n")
		}
		lastKey, lastLines = "", nil
	}

	// Accumulate key:value pairs and indented continuation lines per stanza.
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		if strings.TrimSpace(line) == "" {
			endField()
			if len(cur) > 0 {
				stanzas = append(stanzas, cur)
				cur = make(map[string]string)
			}
			continue
		}
		if (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")) && lastKey != "" {
			lastLines = append(lastLines, strings.TrimSpace(line))
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		endField()
		lastKey = strings.ToLower(strings.TrimSpace(k))
		if value := strings.TrimSpace(v); value != "" {
			lastLines = append(lastLines, value)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	endField()
	if len(cur) > 0 {
		stanzas = append(stanzas, cur)
	}
	return stanzas, nil
}
