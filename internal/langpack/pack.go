// Package langpack stores user supplied UI language packs.
//
// The built-in locales (en, zh) ship inside the frontend bundle. Any other
// language is a JSON file in the pack directory. Keys are the same as in
// en.json: md5(English source string) truncated to ten hex characters. A pack
// only has to carry the entries it translates, because the frontend merges it
// over en.json -- entries missing from the pack keep falling back to English.
//
// Layout of one pack:
//
//	{
//	  "code": "fr",
//	  "name": "Français",
//	  "messages": { "d721757161": "Thème" }
//	}
package langpack

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	// DefaultDir holds every user supplied language pack, one file per code.
	DefaultDir = "/userdata/picokvm/language-packs"

	// MaxBytes caps one pack file. en.json is ~40 KB, a full translation is a
	// few hundred KB at most.
	MaxBytes = 256 * 1024

	// maxEntries caps how many messages one pack may carry.
	maxEntries = 5000

	// maxValueLen caps a single translated string, in runes.
	maxValueLen = 2048

	// maxNameLen caps the display name of a pack, in runes.
	maxNameLen = 64
)

var (
	// codeRe keeps the code usable as a file name and as a language tag: "fr",
	// "pt-BR", "zh-Hans".
	codeRe = regexp.MustCompile(`^[a-z]{2,8}(-[A-Za-z0-9]{2,8})?$`)

	// keyRe matches the keys produced by the i18n extractor.
	keyRe = regexp.MustCompile(`^[0-9a-f]{8,16}$`)
)

// Pack is one uploaded pack, both as stored on disk and as returned to the UI.
type Pack struct {
	Code     string            `json:"code"`
	Name     string            `json:"name"`
	Messages map[string]string `json:"messages"`
}

// Info is the list-entry form: no messages, so listing every pack stays cheap
// even with a few hundred entries each.
type Info struct {
	Code    string `json:"code"`
	Name    string `json:"name"`
	Entries int    `json:"entries"`
}

// IsBuiltin reports whether code belongs to a locale that ships in the bundle
// and therefore cannot be uploaded, replaced or deleted.
func IsBuiltin(code string) bool {
	return code == "en" || code == "zh"
}

// PathOf turns a validated code into a file path inside dir. The caller must
// have validated code already; this only guards against traversal.
func pathOf(dir, code string) (string, error) {
	if !codeRe.MatchString(code) || IsBuiltin(code) {
		return "", fmt.Errorf("invalid language pack code %q", code)
	}
	return filepath.Join(dir, code+".json"), nil
}

// Validate normalises pack in place and rejects anything the UI could not
// render: a bad code, a missing name, oversized or malformed messages.
func Validate(pack *Pack) error {
	pack.Code = strings.TrimSpace(pack.Code)
	pack.Name = strings.TrimSpace(pack.Name)
	if !codeRe.MatchString(pack.Code) {
		return errors.New("invalid code, expected something like \"fr\" or \"pt-BR\"")
	}
	if IsBuiltin(pack.Code) {
		return fmt.Errorf("code %q is reserved for a built-in language", pack.Code)
	}
	if pack.Name == "" {
		return errors.New("name is required")
	}
	if len([]rune(pack.Name)) > maxNameLen {
		return fmt.Errorf("name is longer than %d characters", maxNameLen)
	}
	if len(pack.Messages) == 0 {
		return errors.New("messages is empty")
	}
	if len(pack.Messages) > maxEntries {
		return fmt.Errorf("more than %d messages", maxEntries)
	}
	for key, value := range pack.Messages {
		if !keyRe.MatchString(key) {
			return fmt.Errorf("invalid message key %q, expected the i18n hash of the English text", key)
		}
		if len([]rune(value)) > maxValueLen {
			return fmt.Errorf("message %q is longer than %d characters", key, maxValueLen)
		}
	}
	return nil
}
