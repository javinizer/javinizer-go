package aggregator

import (
	"regexp"
	"strings"
	"sync"

	"github.com/javinizer/javinizer-go/internal/matcher"
)

var remasterDisplayTailRegex = regexp.MustCompile(`(?i)^(?:.+?[-_.\s]|.+?\d)[-_.\s]?[ez]?(HD|AI|H)$`)

var canonicalDisplayIDMatcher = sync.OnceValue(func() *matcher.Matcher {
	m, _ := matcher.NewMatcher(&matcher.Config{})
	return m
})

func foldRemasterDisplayID(id string) string {
	trimmed := strings.TrimSpace(id)
	if !remasterDisplayTailRegex.MatchString(trimmed) {
		return id
	}
	if canonical := canonicalDisplayIDMatcher().MatchString(trimmed); canonical != "" {
		return canonical
	}
	return id
}
