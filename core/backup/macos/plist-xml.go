package backup_macos

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	stderrors "errors"
	"io"
	"io/fs"
	"os"
	"strings"

	"github.com/pkg/errors"
)

// LaunchAgentMetadata holds summary fields extracted from a LaunchAgent XML plist.
type LaunchAgentMetadata struct {
	// Label is the LaunchAgent plist Label key.
	Label string
	// Program is the optional Program executable path key.
	Program string
	// ProgramArguments lists the optional ProgramArguments string array.
	ProgramArguments []string
}

// DigestSHA256Hex returns the lowercase hex SHA-256 digest of data.
func DigestSHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// IsBinaryPlist reports whether data begins with the Apple binary plist header.
func IsBinaryPlist(data []byte) bool {
	return bytes.HasPrefix(data, []byte("bplist"))
}

// RejectSymlinkPath returns ErrSymlinkTarget when path exists as a symbolic link
// and propagates any non-ENOENT lstat error.
func RejectSymlinkPath(path string) error {
	// Inspect path without following symlinks; only ENOENT means the path is absent.
	info, err := os.Lstat(path)
	if err != nil {
		if stderrors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return errors.Wrapf(err, "backup/macos: lstat %s", path)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return errors.Wrapf(ErrSymlinkTarget, "%s", path)
	}
	return nil
}

// ValidatePlistXML checks that data is well-formed XML whose root element is <plist>.
func ValidatePlistXML(data []byte) error {
	// Reject empty input or binary plists before parsing XML tokens.
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || IsBinaryPlist(trimmed) {
		return ErrInvalidPlistXML
	}

	// Stream XML tokens through EOF and require a single root <plist> element.
	dec := xml.NewDecoder(bytes.NewReader(trimmed))
	sawRoot := false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return errors.Wrap(ErrInvalidPlistXML, err.Error())
		}
		start, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		if !sawRoot {
			if start.Name.Local != "plist" {
				return errors.Wrapf(ErrInvalidPlistXML, "unexpected root element <%s>", start.Name.Local)
			}
			sawRoot = true
		}
	}
	if !sawRoot {
		return errors.Wrap(ErrInvalidPlistXML, "missing <plist> root element")
	}
	return nil
}

// NormalizePlistXML converts binary plists via plutil and validates that the result is XML1 plist.
func NormalizePlistXML(ctx context.Context, runner CommandRunner, raw []byte) ([]byte, error) {
	// Reject empty payloads immediately.
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, ErrInvalidPlistXML
	}

	// Convert binary plists to XML1 through plutil when needed.
	data := raw
	if IsBinaryPlist(raw) {
		if runner == nil {
			return nil, ErrNilRunner
		}
		res, err := runner.Run(ctx, CommandRequest{
			Name:  "plutil",
			Args:  []string{"-convert", "xml1", "-o", "-", "-"},
			Stdin: raw,
		})
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			return nil, errors.Wrapf(err, "backup/macos: plutil xml1 conversion failed: %s", strings.TrimSpace(string(res.Stderr)))
		}
		data = res.Stdout
	}

	// Validate the XML structure so corrupted exports never enter a backup snapshot.
	if err := ValidatePlistXML(data); err != nil {
		return nil, err
	}
	return bytes.Clone(data), nil
}

// ParseLaunchAgentMetadata extracts Label, Program, and ProgramArguments from a LaunchAgent XML plist.
func ParseLaunchAgentMetadata(xmlData []byte) (LaunchAgentMetadata, error) {
	// Validate XML syntax before extracting dictionary keys.
	if err := ValidatePlistXML(xmlData); err != nil {
		return LaunchAgentMetadata{}, err
	}

	// Walk the top-level <dict> inside <plist> to read string and string-array values.
	dec := xml.NewDecoder(bytes.NewReader(xmlData))
	var meta LaunchAgentMetadata
	inPlist := false
	dictDepth := 0
	var currentKey string
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return LaunchAgentMetadata{}, errors.Wrap(ErrInvalidPlistXML, err.Error())
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "plist":
				inPlist = true
			case "dict":
				if inPlist {
					dictDepth++
				}
			case "key":
				if dictDepth == 1 {
					val, err := readXMLElementText(dec)
					if err != nil {
						return LaunchAgentMetadata{}, err
					}
					currentKey = val
				}
			case "string":
				if dictDepth == 1 && currentKey != "" {
					val, err := readXMLElementText(dec)
					if err != nil {
						return LaunchAgentMetadata{}, err
					}
					switch currentKey {
					case "Label":
						meta.Label = val
					case "Program":
						meta.Program = val
					}
					currentKey = ""
				}
			case "array":
				if dictDepth == 1 && currentKey == "ProgramArguments" {
					items, err := readXMLStringArray(dec)
					if err != nil {
						return LaunchAgentMetadata{}, err
					}
					meta.ProgramArguments = items
					currentKey = ""
				} else if dictDepth == 1 && currentKey != "" {
					if err := dec.Skip(); err != nil {
						return LaunchAgentMetadata{}, errors.Wrap(ErrInvalidPlistXML, err.Error())
					}
					currentKey = ""
				}
			default:
				if dictDepth == 1 && currentKey != "" {
					if err := dec.Skip(); err != nil {
						return LaunchAgentMetadata{}, errors.Wrap(ErrInvalidPlistXML, err.Error())
					}
					currentKey = ""
				}
			}
		case xml.EndElement:
			if t.Name.Local == "dict" && dictDepth > 0 {
				dictDepth--
			}
		}
	}
	return meta, nil
}

// readXMLElementText reads character data until the matching closing element.
func readXMLElementText(dec *xml.Decoder) (string, error) {
	var out strings.Builder
	for {
		tok, err := dec.Token()
		if err != nil {
			return "", errors.Wrap(ErrInvalidPlistXML, err.Error())
		}
		switch t := tok.(type) {
		case xml.CharData:
			out.Write(t)
		case xml.EndElement:
			return out.String(), nil
		}
	}
}

// readXMLStringArray reads all <string> child elements inside a plist <array>.
func readXMLStringArray(dec *xml.Decoder) ([]string, error) {
	var items []string
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, errors.Wrap(ErrInvalidPlistXML, err.Error())
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "string" {
				val, err := readXMLElementText(dec)
				if err != nil {
					return nil, err
				}
				items = append(items, val)
			} else {
				if err := dec.Skip(); err != nil {
					return nil, errors.Wrap(ErrInvalidPlistXML, err.Error())
				}
			}
		case xml.EndElement:
			if t.Name.Local == "array" {
				return items, nil
			}
		}
	}
}
