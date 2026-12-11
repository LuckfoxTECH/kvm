package kvm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/gin-gonic/gin"

	"kvm/internal/langpack"
)

// langPacks is the store behind the /language-packs endpoints: one JSON file per
// uploaded pack under the fixed pack directory.
var langPacks = langpack.New(&langpack.Options{Logger: logger})

// handleLanguagePackList answers with every uploaded pack, without messages.
func handleLanguagePackList(c *gin.Context) {
	packs, err := langPacks.List()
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
	if _, err := langPacks.Path(code); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid language pack code"})
		return
	}
	pack, err := langPacks.Read(code)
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
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, langpack.MaxBytes+1))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "failed to read request body"})
		return
	}
	if len(body) > langpack.MaxBytes {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{
			"error": fmt.Sprintf("language pack is larger than %d KB", langpack.MaxBytes/1024),
		})
		return
	}
	var pack langpack.Pack
	if err := json.NewDecoder(bytes.NewReader(body)).Decode(&pack); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid JSON: " + err.Error()})
		return
	}
	if err := langPacks.Validate(&pack); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err := langPacks.Write(&pack); err != nil {
		logger.Warn().Err(err).Str("code", pack.Code).Msg("failed to store language pack")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to store language pack"})
		return
	}
	logger.Info().Str("code", pack.Code).Int("entries", len(pack.Messages)).Msg("language pack stored")
	c.JSON(http.StatusOK, langpack.Info{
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
	if !langpack.IsBuiltin(code) {
		// A pack deleted behind the config's back leaves a stale code behind.
		// Answering with English keeps the login page readable instead of empty.
		pack, err := langPacks.Read(code)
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
	if !langpack.IsBuiltin(code) {
		if _, err := langPacks.Path(code); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		if _, err := langPacks.Read(code); err != nil {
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
	code := c.Param("code")
	if _, err := langPacks.Path(code); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err := langPacks.Delete(code); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			c.JSON(http.StatusNotFound, gin.H{"error": "language pack not found"})
			return
		}
		logger.Warn().Err(err).Str("code", code).Msg("failed to delete language pack")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to delete language pack"})
		return
	}
	logger.Info().Str("code", code).Msg("language pack deleted")
	c.Status(http.StatusNoContent)
}
