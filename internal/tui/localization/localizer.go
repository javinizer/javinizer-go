package localization

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"strings"

	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"
	"golang.org/x/text/language"
)

//go:embed locales/active.*.json
var catalogs embed.FS

func localesFS() fs.FS {
	sub, err := fs.Sub(catalogs, "locales")
	if err != nil {
		panic(fmt.Sprintf("localization: cannot access embedded locales: %v", err))
	}
	return sub
}

// Localizer is a narrow, non-panicking wrapper around go-i18n that loads the embedded JSON catalogs and resolves messages for the requested locale(s).
type Localizer struct {
	inner *goi18n.Localizer
}

// New constructs a Localizer from the embedded catalogs.
func New(preferences ...string) (*Localizer, error) {
	bundle := goi18n.NewBundle(language.English)
	bundle.RegisterUnmarshalFunc("json", json.Unmarshal)

	root := localesFS()
	entries, err := fs.ReadDir(root, ".")
	if err != nil {
		return nil, fmt.Errorf("localization: cannot read embedded locales: %w", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "active.") || !strings.HasSuffix(name, ".json") {
			continue
		}
		if _, err := bundle.LoadMessageFileFS(root, name); err != nil {
			return nil, fmt.Errorf("localization: cannot load catalog %q: %w", name, err)
		}
	}

	return &Localizer{inner: goi18n.NewLocalizer(bundle, preferences...)}, nil
}

// NewFromFS constructs a Localizer from an arbitrary filesystem (for tests or custom catalogs).
func NewFromFS(catalogs fs.FS, preferences ...string) (*Localizer, error) {
	bundle := goi18n.NewBundle(language.English)
	bundle.RegisterUnmarshalFunc("json", json.Unmarshal)

	localesDir, err := fs.Sub(catalogs, "locales")
	if err != nil {
		return nil, fmt.Errorf("localization: catalogs must contain a locales/ directory: %w", err)
	}
	entries, err := fs.ReadDir(localesDir, ".")
	if err != nil {
		return nil, fmt.Errorf("localization: cannot read locales dir: %w", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "active.") || !strings.HasSuffix(name, ".json") {
			continue
		}
		if _, err := bundle.LoadMessageFileFS(localesDir, name); err != nil {
			return nil, fmt.Errorf("localization: cannot load catalog %q: %w", name, err)
		}
	}

	return &Localizer{inner: goi18n.NewLocalizer(bundle, preferences...)}, nil
}

// Localize returns the translated message for messageID.
func (l *Localizer) Localize(messageID string, template ...map[string]any) string {
	cfg := &goi18n.LocalizeConfig{
		MessageID: messageID,
	}
	if len(template) > 0 && template[0] != nil {
		cfg.TemplateData = template[0]
	}
	msg, err := l.inner.Localize(cfg)
	if err != nil {
		if fallback := l.fallbackMessage(messageID, template...); fallback != "" {
			return fallback
		}
		return messageID
	}
	return msg
}

// Plural returns a count-aware translation for messageID.
func (l *Localizer) Plural(messageID string, count interface{}, template ...map[string]any) string {
	data := map[string]any{"PluralCount": count, "Count": count}
	if len(template) > 0 && template[0] != nil {
		for k, v := range template[0] {
			data[k] = v
		}
	}
	cfg := &goi18n.LocalizeConfig{
		MessageID:    messageID,
		PluralCount:  count,
		TemplateData: data,
	}
	msg, err := l.inner.Localize(cfg)
	if err != nil {
		if fallback := l.fallbackMessage(messageID, map[string]any{"Count": count}); fallback != "" {
			return fallback
		}
		return fmt.Sprintf("%s (%v)", messageID, count)
	}
	return msg
}

func (l *Localizer) fallbackMessage(messageID string, template ...map[string]any) string {
	cfg := &goi18n.LocalizeConfig{
		MessageID: messageID,
		DefaultMessage: &goi18n.Message{
			ID: messageID,
		},
		TemplateData: nil,
	}
	if len(template) > 0 && template[0] != nil {
		cfg.TemplateData = template[0]
	}
	msg, err := l.inner.Localize(cfg)
	if err != nil {
		return ""
	}
	return msg
}

// CatalogPath returns the embedded path for a locale's catalog file, e.g. locales/active.en.json.
func CatalogPath(locale string) string {
	return path.Join("locales", "active."+locale+".json")
}
