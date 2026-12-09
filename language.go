package kvm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"
)

// UI language packs.
//
// The built-in locales (en, zh) ship inside the frontend bundle. Any other
// language is a user supplied JSON file in langPackDir. Keys are the same as in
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

const (
	// langPackDir holds every user supplied language pack, one file per code.
	langPackDir = "/userdata/picokvm/language-packs"

	// langPackMaxBytes caps one pack file. en.json is ~40 KB, a full
	// translation is a few hundred KB at most.
	langPackMaxBytes = 256 * 1024

	// langPackMaxEntries caps how many messages one pack may carry.
	langPackMaxEntries = 5000

	// langPackMaxValueLen caps a single translated string, in runes.
	langPackMaxValueLen = 2048

	// langPackMaxNameLen caps the display name of a pack, in runes.
	langPackMaxNameLen = 64
)

var (
	// langPackCodeRe keeps the code usable as a file name and as a language
	// tag: "fr", "pt-BR", "zh-Hans".
	langPackCodeRe = regexp.MustCompile(`^[a-z]{2,8}(-[A-Za-z0-9]{2,8})?$`)

	// langPackKeyRe matches the keys produced by the i18n extractor.
	langPackKeyRe = regexp.MustCompile(`^[0-9a-f]{8,16}$`)
)

// LanguagePack is one uploaded pack, both as stored on disk and as returned to
// the UI.
type LanguagePack struct {
	Code     string            `json:"code"`
	Name     string            `json:"name"`
	Messages map[string]string `json:"messages"`
}

// LanguagePackInfo is the list-entry form: no messages, so listing every pack
// stays cheap even with a few hundred entries each.
type LanguagePackInfo struct {
	Code    string `json:"code"`
	Name    string `json:"name"`
	Entries int    `json:"entries"`
}

// isBuiltinLanguagePack reports whether code belongs to a locale that ships in
// the bundle and therefore cannot be uploaded, replaced or deleted.
func isBuiltinLanguagePack(code string) bool {
	return code == "en" || code == "zh"
}

// languagePackPath turns a validated code into a path inside langPackDir. The
// caller must have validated code already; this only guards against traversal.
func languagePackPath(code string) (string, error) {
	if !langPackCodeRe.MatchString(code) || isBuiltinLanguagePack(code) {
		return "", fmt.Errorf("invalid language pack code %q", code)
	}
	return filepath.Join(langPackDir, code+".json"), nil
}

func validateLanguagePack(pack *LanguagePack) error {
	pack.Code = strings.TrimSpace(pack.Code)
	pack.Name = strings.TrimSpace(pack.Name)
	if !langPackCodeRe.MatchString(pack.Code) {
		return errors.New("invalid code, expected something like \"fr\" or \"pt-BR\"")
	}
	if isBuiltinLanguagePack(pack.Code) {
		return fmt.Errorf("code %q is reserved for a built-in language", pack.Code)
	}
	if pack.Name == "" {
		return errors.New("name is required")
	}
	if len([]rune(pack.Name)) > langPackMaxNameLen {
		return fmt.Errorf("name is longer than %d characters", langPackMaxNameLen)
	}
	if len(pack.Messages) == 0 {
		return errors.New("messages is empty")
	}
	if len(pack.Messages) > langPackMaxEntries {
		return fmt.Errorf("more than %d messages", langPackMaxEntries)
	}
	for key, value := range pack.Messages {
		if !langPackKeyRe.MatchString(key) {
			return fmt.Errorf("invalid message key %q, expected the i18n hash of the English text", key)
		}
		if len([]rune(value)) > langPackMaxValueLen {
			return fmt.Errorf("message %q is longer than %d characters", key, langPackMaxValueLen)
		}
	}
	return nil
}

// readLanguagePack loads one pack from disk. The file name wins over the code
// stored inside the file, so a hand-edited pack can never claim another code.
func readLanguagePack(code string) (*LanguagePack, error) {
	path, err := languagePackPath(code)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Size() > langPackMaxBytes {
		return nil, fmt.Errorf("language pack %q is larger than %d KB", code, langPackMaxBytes/1024)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var pack LanguagePack
	if err := json.Unmarshal(data, &pack); err != nil {
		return nil, fmt.Errorf("language pack %q is not valid JSON: %w", code, err)
	}
	pack.Code = code
	if err := validateLanguagePack(&pack); err != nil {
		return nil, fmt.Errorf("language pack %q is invalid: %w", code, err)
	}
	return &pack, nil
}

// writeLanguagePack replaces the pack on disk atomically: the temporary file
// lives in langPackDir so the rename stays inside one filesystem, and a reader
// therefore sees either the old or the new pack, never a half written one.
func writeLanguagePack(pack *LanguagePack) error {
	path, err := languagePackPath(pack.Code)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(pack, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(langPackDir, 0o755); err != nil {
		return fmt.Errorf("failed to create %s: %w", langPackDir, err)
	}
	tmp, err := os.CreateTemp(langPackDir, pack.Code+".json.tmp*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() {
		_ = os.Remove(tmpPath)
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, 0o644); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

func listLanguagePacks() ([]LanguagePackInfo, error) {
	entries, err := os.ReadDir(langPackDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []LanguagePackInfo{}, nil
		}
		return nil, err
	}
	packs := make([]LanguagePackInfo, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		code := strings.TrimSuffix(entry.Name(), ".json")
		if !langPackCodeRe.MatchString(code) || isBuiltinLanguagePack(code) {
			continue
		}
		pack, err := readLanguagePack(code)
		if err != nil {
			// One broken file must not hide the healthy ones: skip it and keep
			// going. The same file shows up as an error when selected directly.
			logger.Warn().Err(err).Str("code", code).Msg("skipping unreadable language pack")
			continue
		}
		packs = append(packs, LanguagePackInfo{
			Code:    pack.Code,
			Name:    pack.Name,
			Entries: len(pack.Messages),
		})
	}
	sort.Slice(packs, func(i, j int) bool { return packs[i].Code < packs[j].Code })
	return packs, nil
}

// handleLanguagePackList answers with every uploaded pack, without messages.
func handleLanguagePackList(c *gin.Context) {
	packs, err := listLanguagePacks()
	if err != nil {
		logger.Warn().Err(err).Msg("failed to list language packs")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to read language packs"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"packs": packs})
}

// handleLanguagePackGet answers with one full pack, messages included.
func handleLanguagePackGet(c *gin.Context) {
	code := c.Param("code")
	if !langPackCodeRe.MatchString(code) || isBuiltinLanguagePack(code) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid language pack code"})
		return
	}
	pack, err := readLanguagePack(code)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			c.JSON(http.StatusNotFound, gin.H{"error": "language pack not found"})
			return
		}
		logger.Warn().Err(err).Str("code", code).Msg("failed to read language pack")
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, pack)
}

// handleLanguagePackUpload stores a pack posted by the UI. The body is the pack
// file itself, so the browser can upload the parsed selection unchanged.
func handleLanguagePackUpload(c *gin.Context) {
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, langPackMaxBytes+1))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "failed to read request body"})
		return
	}
	if len(body) > langPackMaxBytes {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{
			"error": fmt.Sprintf("language pack is larger than %d KB", langPackMaxBytes/1024),
		})
		return
	}
	var pack LanguagePack
	if err := json.NewDecoder(bytes.NewReader(body)).Decode(&pack); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid JSON: " + err.Error()})
		return
	}
	if err := validateLanguagePack(&pack); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err := writeLanguagePack(&pack); err != nil {
		logger.Warn().Err(err).Str("code", pack.Code).Msg("failed to store language pack")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to store language pack"})
		return
	}
	logger.Info().Str("code", pack.Code).Int("entries", len(pack.Messages)).Msg("language pack stored")
	c.JSON(http.StatusOK, LanguagePackInfo{
		Code:    pack.Code,
		Name:    pack.Name,
		Entries: len(pack.Messages),
	})
}

// uiLanguageBootstrap is what the login page needs before it has a session: the
// language the device should render and, for an uploaded pack, the dictionary
// itself. Built-in locales answer with an empty map because the bundles already
// ship with the UI.
type uiLanguageBootstrap struct {
	Code     string            `json:"code"`
	Messages map[string]string `json:"messages"`
}

// configuredUILanguage returns the persisted choice, falling back to English for
// configs written before the field existed.
func configuredUILanguage() string {
	ensureConfigLoaded()
	configLock.Lock()
	defer configLock.Unlock()

	if config == nil || config.UILanguage == "" {
		return "en"
	}
	return config.UILanguage
}

// handleUILanguageBootstrap serves the dictionary to a client that cannot use
// the authenticated pack endpoints yet. It is public on purpose: the login page
// has no session, and it needs the labels before it can render a single field.
// Nothing secret is exposed -- only the language code and UI strings.
func handleUILanguageBootstrap(c *gin.Context) {
	code := configuredUILanguage()
	bootstrap := uiLanguageBootstrap{Code: code, Messages: map[string]string{}}
	if !isBuiltinLanguagePack(code) {
		// A pack deleted behind the config's back leaves a stale code behind.
		// Answering with English keeps the login page readable instead of empty.
		pack, err := readLanguagePack(code)
		if err != nil {
			logger.Warn().Err(err).Str("code", code).Msg("configured ui language has no pack, serving english")
			bootstrap.Code = "en"
		} else {
			bootstrap.Messages = pack.Messages
		}
	}
	c.JSON(http.StatusOK, bootstrap)
}

// handleUILanguageSet persists the language the user picked, so every client --
// including a browser that never visited this device before -- opens in it.
func handleUILanguageSet(c *gin.Context) {
	var req struct {
		Code string `json:"code"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid JSON: " + err.Error()})
		return
	}
	code := strings.TrimSpace(req.Code)
	if code == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "code is required"})
		return
	}
	// Accept a built-in locale, or an uploaded pack that really exists: storing a
	// code with no pack behind it would leave every client without a dictionary.
	if !isBuiltinLanguagePack(code) {
		if _, err := languagePackPath(code); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		if _, err := readLanguagePack(code); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "language pack not found"})
			return
		}
	}

	ensureConfigLoaded()
	configLock.Lock()
	if config.UILanguage == code {
		configLock.Unlock()
		c.Status(http.StatusNoContent)
		return
	}
	config.UILanguage = code
	saveErr := saveConfigLocked()
	configLock.Unlock()
	if saveErr != nil {
		logger.Warn().Err(saveErr).Str("code", code).Msg("failed to persist ui language")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to save ui language"})
		return
	}
	logger.Info().Str("code", code).Msg("ui language stored")
	c.Status(http.StatusNoContent)
}

// handleLanguagePackDelete removes one uploaded pack. Built-in locales are
// rejected instead of silently ignored, so the UI never thinks it deleted en.
func handleLanguagePackDelete(c *gin.Context) {
	path, err := languagePackPath(c.Param("code"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err := os.Remove(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			c.JSON(http.StatusNotFound, gin.H{"error": "language pack not found"})
			return
		}
		logger.Warn().Err(err).Str("code", c.Param("code")).Msg("failed to delete language pack")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to delete language pack"})
		return
	}
	logger.Info().Str("code", c.Param("code")).Msg("language pack deleted")
	c.Status(http.StatusNoContent)
}
