package explorer

import (
	"regexp"
	"strings"
)

// Redacted replaces a secret in what the explorer shows.
const Redacted = "[disembunyikan]"

// redactor hides the values that must never leave the proxy (FR-14): the
// gateway key, the apotek's "a" and "reg", and any token vmedis returns.
type redactor struct {
	secrets []string
}

func newRedactor(secrets []string) redactor {
	var kept []string
	for _, s := range secrets {
		// A very short value (a one-letter reg, say) would blank out
		// ordinary text; such values aren't secret enough to matter.
		if len(s) >= 3 {
			kept = append(kept, s)
		}
	}
	return redactor{secrets: kept}
}

// text hides the secrets in s.
func (r redactor) text(s string) string {
	for _, secret := range r.secrets {
		s = strings.ReplaceAll(s, secret, Redacted)
	}
	return s
}

// longToken is a run of 24 or more characters that could be a key or a token:
// letters, digits and the characters of base64 and JWTs.
var longToken = regexp.MustCompile(`[A-Za-z0-9+/=_\-.]{24,}`)

// wordRun is a run of 24 or more characters without separators.
var wordRun = regexp.MustCompile(`[A-Za-z0-9+=_]{24,}`)

// code hides the secrets in an excerpt of vmedis' page code, and any string
// of 24 characters or more, which may be a key.
func (r redactor) code(s string) string {
	s = r.text(s)
	return longToken.ReplaceAllStringFunc(s, func(m string) string {
		// Keep dotted identifiers and paths such as a.b.c or x/y-z, which
		// are code, not keys: they contain no run of 24 word characters.
		if !wordRun.MatchString(m) {
			return m
		}
		return Redacted
	})
}

// isTokenField reports whether a field's name says it holds a token or key.
func isTokenField(name string) bool {
	n := strings.ToLower(name)
	for _, word := range []string{"token", "secret", "password", "passwd", "apikey", "api_key"} {
		if strings.Contains(n, word) {
			return true
		}
	}
	return false
}

// value hides secrets in a decoded JSON value: string values are redacted,
// fields that hold tokens are replaced, and keys that equal a secret too.
func (r redactor) value(v any) any {
	switch x := v.(type) {
	case string:
		return r.text(x)
	case []any:
		for i := range x {
			x[i] = r.value(x[i])
		}
		return x
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			key := r.text(k)
			if isTokenField(k) && val != nil && val != "" {
				out[key] = Redacted
				continue
			}
			out[key] = r.value(val)
		}
		return out
	default:
		return v
	}
}
