package normalizer

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"

	"github.com/PuerkitoBio/purell"
)

// Flags used for URL normalization
const normalizationFlags = purell.FlagLowercaseScheme |
	purell.FlagLowercaseHost |
	purell.FlagUppercaseEscapes |
	purell.FlagDecodeUnnecessaryEscapes |
	purell.FlagRemoveDefaultPort |
	purell.FlagRemoveEmptyQuerySeparator |
	purell.FlagRemoveFragment |
	purell.FlagRemoveDuplicateSlashes |
	purell.FlagSortQuery

// trackingParams are URL parameters used for tracking that should be removed.
var trackingParams = map[string]struct{}{
	"utm_source":   {},
	"utm_medium":   {},
	"utm_campaign": {},
	"utm_term":     {},
	"utm_content":  {},
	"fbclid":       {},
	"gclid":        {},
	"mc_cid":       {},
	"mc_eid":       {},
}

// EnsureScheme prepends "http://" to a URL if it has no scheme.
// This is intended for seed URLs entered by users (e.g. "blog.axe-net.fr").
func EnsureScheme(rawURL string) string {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return rawURL
	}
	if !strings.Contains(rawURL, "://") {
		return "http://" + rawURL
	}
	return rawURL
}

// Normalize normalizes a URL string for deduplication.
func Normalize(rawURL string) (string, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return "", nil
	}

	normalized, err := purell.NormalizeURLString(rawURL, normalizationFlags)
	if err != nil {
		return "", err
	}

	normalized = removeTrackingParams(normalized)

	// Ensure root URLs have a trailing slash so that "https://example.com"
	// and "https://example.com/" are treated as the same page (they are,
	// per RFC 3986 — the empty path at the root is equivalent to "/").
	// Without this, a bare-host seed and any relative link resolved by
	// url.ResolveReference (which produces "host/") create two separate
	// dedup entries for what is a single page.
	if u, perr := url.Parse(normalized); perr == nil && u.Host != "" && u.Path == "" {
		u.Path = "/"
		normalized = u.String()
	}

	return normalized, nil
}

// SitemapURLIdentity separates a sitemap value's comparison identity from its
// XML evidence. Invalid values remain addressable without being mistaken for
// valid URLs.
type SitemapURLIdentity struct {
	Key           string
	NormalizedURL string
	Kind          string
	Provenance    string
	InvalidReason string
}

const (
	SitemapIdentityURL     = "url"
	SitemapIdentityInvalid = "invalid"

	SitemapProvenanceExact      = "exact"
	SitemapProvenanceDecoded    = "decoded"
	SitemapProvenanceNormalized = "normalized"
	SitemapProvenanceInvalid    = "invalid"
)

// NormalizeAbsoluteHTTPURL normalizes an already absolute HTTP(S) URL. Unlike
// EnsureScheme, it never turns a malformed or relative sitemap loc into a
// fetchable URL.
func NormalizeAbsoluteHTTPURL(rawURL string) (string, error) {
	value := strings.TrimSpace(rawURL)
	if value == "" {
		return "", fmt.Errorf("empty sitemap URL")
	}

	parsed, err := url.Parse(value)
	if err != nil {
		return "", fmt.Errorf("invalid sitemap URL: %w", err)
	}
	if !parsed.IsAbs() || parsed.Opaque != "" || parsed.Hostname() == "" {
		return "", fmt.Errorf("sitemap URL must be absolute and include a host")
	}
	if !strings.EqualFold(parsed.Scheme, "http") && !strings.EqualFold(parsed.Scheme, "https") {
		return "", fmt.Errorf("sitemap URL scheme must be HTTP or HTTPS")
	}

	normalized, err := Normalize(value)
	if err != nil {
		return "", fmt.Errorf("normalizing sitemap URL: %w", err)
	}
	finalURL, err := url.Parse(normalized)
	if err != nil || !finalURL.IsAbs() || finalURL.Hostname() == "" ||
		(!strings.EqualFold(finalURL.Scheme, "http") && !strings.EqualFold(finalURL.Scheme, "https")) {
		return "", fmt.Errorf("normalized sitemap URL is not absolute HTTP(S)")
	}
	return normalized, nil
}

// BuildSitemapURLIdentity uses the crawler normalizer for valid absolute
// HTTP(S) values and a namespaced SHA-256 key for invalid evidence. The hash
// input is decoded text when present, falling back to lexical XML content for
// empty/whitespace-only decoded values.
func BuildSitemapURLIdentity(decodedLoc, lexicalLoc string) SitemapURLIdentity {
	return BuildSitemapURLIdentityWithPresence(decodedLoc, lexicalLoc, true)
}

// BuildSitemapURLIdentityWithPresence also distinguishes a missing loc element
// from an explicitly empty loc element, so both remain inspectable.
func BuildSitemapURLIdentityWithPresence(decodedLoc, lexicalLoc string, hasLoc bool) SitemapURLIdentity {
	comparisonValue := strings.TrimSpace(decodedLoc)
	if normalized, err := NormalizeAbsoluteHTTPURL(comparisonValue); err == nil {
		provenance := SitemapProvenanceExact
		switch {
		case lexicalLoc != "" && lexicalLoc != decodedLoc:
			provenance = SitemapProvenanceDecoded
		case comparisonValue != normalized:
			provenance = SitemapProvenanceNormalized
		}
		return SitemapURLIdentity{
			Key:           normalized,
			NormalizedURL: normalized,
			Kind:          SitemapIdentityURL,
			Provenance:    provenance,
		}
	} else {
		input := decodedLoc
		if strings.TrimSpace(input) == "" && lexicalLoc != "" {
			input = lexicalLoc
		}
		prefix := "loc:"
		if !hasLoc {
			prefix = "missing:loc:"
		}
		digest := sha256.Sum256([]byte(prefix + input))
		return SitemapURLIdentity{
			Key:           "invalid:sha256:" + hex.EncodeToString(digest[:]),
			Kind:          SitemapIdentityInvalid,
			Provenance:    SitemapProvenanceInvalid,
			InvalidReason: err.Error(),
		}
	}
}

// Resolve resolves a relative URL against a base URL and normalizes the result.
func Resolve(base, ref string) (string, error) {
	baseURL, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	refURL, err := url.Parse(ref)
	if err != nil {
		return "", err
	}
	resolved := baseURL.ResolveReference(refURL).String()
	return Normalize(resolved)
}

func removeTrackingParams(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	q := u.Query()
	changed := false
	for param := range trackingParams {
		if q.Has(param) {
			q.Del(param)
			changed = true
		}
	}
	if !changed {
		return rawURL
	}
	u.RawQuery = q.Encode()
	return u.String()
}
