package fetcher

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/SEObserver/crawlobserver/internal/applog"
	"golang.org/x/net/html/charset"
)

const maxSitemapSize = 10 * 1024 * 1024 // 10MB
const maxTotalSitemaps = 50

// SitemapFailureKind classifies a failed sitemap request or traversal.
// The values are stable so callers can make refresh decisions without
// matching error text.
type SitemapFailureKind string

const (
	SitemapFailureRequest   SitemapFailureKind = "request"
	SitemapFailureNetwork   SitemapFailureKind = "network"
	SitemapFailureTimeout   SitemapFailureKind = "timeout"
	SitemapFailureContext   SitemapFailureKind = "context"
	SitemapFailureHTTP      SitemapFailureKind = "http"
	SitemapFailureRead      SitemapFailureKind = "read"
	SitemapFailureXML       SitemapFailureKind = "xml"
	SitemapFailureChild     SitemapFailureKind = "child"
	SitemapFailureTruncated SitemapFailureKind = "truncated"
	SitemapFailureNoRoots   SitemapFailureKind = "no_roots"
)

// SitemapFailure is structured failure evidence for a sitemap document or
// the overall traversal. Child failures retain their underlying document
// failure in Cause.
type SitemapFailure struct {
	Kind       SitemapFailureKind `json:"kind"`
	URL        string             `json:"url,omitempty"`
	StatusCode int                `json:"status_code,omitempty"`
	Message    string             `json:"message"`
	Cause      *SitemapFailure    `json:"cause,omitempty"`
}

// SitemapObservationTrust describes whether a traversal can be used as a
// complete observation. Unknown is reserved for callers that have no audit
// record; fetcher results are complete, partial, or unavailable.
type SitemapObservationTrust string

const (
	SitemapTrustUnknown     SitemapObservationTrust = "unknown"
	SitemapTrustComplete    SitemapObservationTrust = "complete"
	SitemapTrustPartial     SitemapObservationTrust = "partial"
	SitemapTrustUnavailable SitemapObservationTrust = "unavailable"
)

// SitemapURL represents a single URL entry in a sitemap.
type SitemapURL struct {
	Loc               string `xml:"loc"`
	RawLoc            string `xml:"-"`
	DecodedLoc        string `xml:"-"`
	TrimmedLoc        string `xml:"-"`
	LexicalLoc        string `xml:"-"`
	HasLocElement     bool   `xml:"-"`
	LastMod           string `xml:"lastmod"`
	DecodedLastMod    string `xml:"-"`
	LexicalLastMod    string `xml:"-"`
	HasLastModElement bool   `xml:"-"`
	ChangeFreq        string `xml:"changefreq"`
	Priority          string `xml:"priority"`
}

// SitemapLastMod is a strict, precision-aware W3C sitemap lastmod value.
// Date-only values intentionally retain date precision; callers must not turn
// them into an arbitrary instant when comparing them with a datetime value.
type SitemapLastMod struct {
	Raw      string
	Time     time.Time
	DateOnly bool
}

// ParseSitemapLastMod accepts only W3C date or RFC3339 date-time values. The
// raw value is retained for audit callers, while Time is normalized to UTC for
// deterministic comparison. Missing and malformed values return an error.
func ParseSitemapLastMod(raw string) (SitemapLastMod, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return SitemapLastMod{Raw: raw}, fmt.Errorf("sitemap lastmod is missing")
	}
	if len(value) == len("2006-01-02") {
		parsed, err := time.Parse("2006-01-02", value)
		if err == nil {
			return SitemapLastMod{Raw: raw, Time: parsed.UTC(), DateOnly: true}, nil
		}
	}
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return SitemapLastMod{Raw: raw}, fmt.Errorf("invalid sitemap lastmod %q: %w", raw, err)
	}
	return SitemapLastMod{Raw: raw, Time: parsed.UTC()}, nil
}

// CompareSitemapLastMod compares two strict sitemap lastmod values. It returns
// -1, 0, or 1 and false when either input is missing or invalid. Date/date and
// mixed precision comparisons use the UTC calendar date; datetime/datetime
// comparisons use the UTC instant.
func CompareSitemapLastMod(candidate, baseline string) (int, bool) {
	left, err := ParseSitemapLastMod(candidate)
	if err != nil {
		return 0, false
	}
	right, err := ParseSitemapLastMod(baseline)
	if err != nil {
		return 0, false
	}
	if left.DateOnly || right.DateOnly {
		leftDate := left.Time.UTC().Format("2006-01-02")
		rightDate := right.Time.UTC().Format("2006-01-02")
		switch {
		case leftDate < rightDate:
			return -1, true
		case leftDate > rightDate:
			return 1, true
		default:
			return 0, true
		}
	}
	switch {
	case left.Time.Before(right.Time):
		return -1, true
	case left.Time.After(right.Time):
		return 1, true
	default:
		return 0, true
	}
}

// SitemapLastModStrictlyForward reports whether candidate is valid and ahead
// of baseline under CompareSitemapLastMod's conservative precision rules.
func SitemapLastModStrictlyForward(candidate, baseline string) bool {
	comparison, comparable := CompareSitemapLastMod(candidate, baseline)
	return comparable && comparison > 0
}

// SitemapChild preserves the raw index <loc> while exposing the transport URL
// used for the sequential child traversal.
type SitemapChild struct {
	URL    string
	RawLoc string
}

// SitemapEntry represents a fetched sitemap (index or urlset).
type SitemapEntry struct {
	URL           string
	ParentURL     string
	Type          string // "index" or "urlset"
	StatusCode    int
	URLs          []SitemapURL
	Sitemaps      []string // child sitemap URLs if index
	RawSitemaps   []string // raw <loc> evidence for index children
	ChildSitemaps []SitemapChild
	Complete      bool
	Failure       *SitemapFailure
}

// SitemapObservation is a bounded, sequential sitemap traversal. Complete is
// true for a valid traversal even when the discovered urlsets contain no URLs.
// A non-nil Failure means the observation must not be treated as fresh data.
type SitemapObservation struct {
	StartedAt     time.Time
	FetchedAt     time.Time
	FinishedAt    time.Time
	Entries       []SitemapEntry
	AttemptedURLs []string
	URLCount      int
	ValidEmpty    bool
	Complete      bool
	Trust         SitemapObservationTrust
	Failure       *SitemapFailure
}

// XML structures for parsing

type xmlSitemapIndex struct {
	XMLName  xml.Name        `xml:"sitemapindex"`
	Sitemaps []xmlSitemapLoc `xml:"sitemap"`
}

type xmlSitemapLoc struct {
	Loc string `xml:"loc"`
}

type xmlURLSet struct {
	XMLName xml.Name      `xml:"urlset"`
	URLs    []xmlURLEntry `xml:"url"`
}

type xmlURLEntry struct {
	Loc        string `xml:"loc"`
	LastMod    string `xml:"lastmod"`
	ChangeFreq string `xml:"changefreq"`
	Priority   string `xml:"priority"`
}

// FetchSitemap fetches and parses a single sitemap URL.
//
// It preserves the legacy return shape for broad crawler discovery. New
// planning code should use ObserveSitemaps when it needs to distinguish a
// complete observation from a failed or truncated one.
func FetchSitemap(ctx context.Context, client *http.Client, sitemapURL, userAgent string) SitemapEntry {
	return fetchSitemap(ctx, client, sitemapURL, userAgent)
}

func fetchSitemap(ctx context.Context, client *http.Client, sitemapURL, userAgent string) SitemapEntry {
	entry := SitemapEntry{URL: sitemapURL}

	req, err := http.NewRequestWithContext(ctx, "GET", sitemapURL, nil)
	if err != nil {
		entry.Failure = &SitemapFailure{
			Kind:    SitemapFailureRequest,
			URL:     sitemapURL,
			Message: err.Error(),
		}
		return entry
	}
	req.Header.Set("User-Agent", userAgent)

	resp, err := client.Do(req)
	if err != nil {
		entry.Failure = sitemapFailureForError(sitemapURL, err)
		return entry
	}
	defer resp.Body.Close()

	entry.StatusCode = resp.StatusCode
	if resp.StatusCode != 200 {
		entry.Failure = &SitemapFailure{
			Kind:       SitemapFailureHTTP,
			URL:        sitemapURL,
			StatusCode: resp.StatusCode,
			Message:    fmt.Sprintf("unexpected HTTP status %d", resp.StatusCode),
		}
		return entry
	}

	// Read one byte past the limit so a complete observation can distinguish a
	// bounded document from one that was cut off before XML parsing.
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSitemapSize+1))
	if err != nil {
		entry.Failure = sitemapFailureForReadError(sitemapURL, err)
		return entry
	}
	if len(body) > maxSitemapSize {
		entry.Failure = &SitemapFailure{
			Kind:    SitemapFailureTruncated,
			URL:     sitemapURL,
			Message: fmt.Sprintf("sitemap exceeds %d byte limit", maxSitemapSize),
		}
		return entry
	}

	xmlBody, err := decodeSitemapXMLSource(body)
	if err != nil {
		entry.Failure = &SitemapFailure{
			Kind:    SitemapFailureXML,
			URL:     sitemapURL,
			Message: err.Error(),
		}
		return entry
	}

	typeName, err := sitemapType(xmlBody)
	if err != nil {
		entry.Failure = &SitemapFailure{
			Kind:    SitemapFailureXML,
			URL:     sitemapURL,
			Message: err.Error(),
		}
		return entry
	}

	switch typeName {
	case "index":
		entry.Type = "index"
		var idx xmlSitemapIndex
		if err := xml.Unmarshal(xmlBody, &idx); err != nil {
			entry.Type = ""
			entry.Failure = &SitemapFailure{
				Kind:    SitemapFailureXML,
				URL:     sitemapURL,
				Message: err.Error(),
			}
			return entry
		}
		for _, s := range idx.Sitemaps {
			rawLoc := s.Loc
			entry.RawSitemaps = append(entry.RawSitemaps, rawLoc)

			// Only trim surrounding XML formatting for the request URL. RawLoc
			// retains the original value, including any literal path whitespace.
			childURL := strings.TrimSpace(rawLoc)
			entry.ChildSitemaps = append(entry.ChildSitemaps, SitemapChild{
				URL:    childURL,
				RawLoc: rawLoc,
			})
			if childURL != "" {
				entry.Sitemaps = append(entry.Sitemaps, childURL)
			}
		}
	case "urlset":
		entry.Type = "urlset"
		var urlset xmlURLSet
		if err := xml.Unmarshal(xmlBody, &urlset); err != nil {
			entry.Type = ""
			entry.Failure = &SitemapFailure{
				Kind:    SitemapFailureXML,
				URL:     sitemapURL,
				Message: err.Error(),
			}
			return entry
		}
		lexicalURLs, err := extractSitemapURLLexicalFields(xmlBody)
		if err != nil {
			entry.Type = ""
			entry.Failure = &SitemapFailure{
				Kind:    SitemapFailureXML,
				URL:     sitemapURL,
				Message: err.Error(),
			}
			return entry
		}
		for i, u := range urlset.URLs {
			var lexical sitemapURLLexicalFields
			if i < len(lexicalURLs) {
				lexical = lexicalURLs[i]
			}
			// Loc is intentionally raw evidence. URL normalization belongs to the
			// caller and must not rewrite literal path content here. RawLoc keeps
			// its legacy decoded-text meaning; LexicalLoc is the separate inner
			// XML content (including entities/CDATA markup and whitespace).
			entry.URLs = append(entry.URLs, SitemapURL{
				Loc:               u.Loc,
				RawLoc:            u.Loc,
				DecodedLoc:        u.Loc,
				TrimmedLoc:        strings.TrimSpace(u.Loc),
				LexicalLoc:        lexical.Loc,
				HasLocElement:     lexical.HasLoc,
				LastMod:           strings.TrimSpace(u.LastMod),
				DecodedLastMod:    u.LastMod,
				LexicalLastMod:    lexical.LastMod,
				HasLastModElement: lexical.HasLastMod,
				ChangeFreq:        strings.TrimSpace(u.ChangeFreq),
				Priority:          strings.TrimSpace(u.Priority),
			})
		}
	}

	entry.Complete = true
	return entry
}

const maxDecodedSitemapSize = maxSitemapSize * 4

// decodeSitemapXMLSource converts a declared XML charset to UTF-8 before
// parsing. Lexical evidence is then captured from this UTF-8 representation;
// XML entity spelling and whitespace are retained, but it is not a byte-for-
// byte copy of the fetched document when the source charset was non-UTF-8.
func decodeSitemapXMLSource(body []byte) ([]byte, error) {
	encodingLabel := declaredSitemapEncoding(body)
	if encodingLabel != "" && !strings.EqualFold(encodingLabel, "utf-8") && !strings.EqualFold(encodingLabel, "utf8") {
		encoding, _ := charset.Lookup(encodingLabel)
		if encoding == nil {
			return nil, fmt.Errorf("unsupported sitemap XML encoding %q", encodingLabel)
		}
		decoded, err := encoding.NewDecoder().Bytes(body)
		if err != nil {
			return nil, fmt.Errorf("decoding sitemap XML encoding %q: %w", encodingLabel, err)
		}
		if len(decoded) > maxDecodedSitemapSize {
			return nil, fmt.Errorf("decoded sitemap exceeds %d byte limit", maxDecodedSitemapSize)
		}
		body = decoded
	}

	body = bytes.TrimPrefix(body, []byte{0xef, 0xbb, 0xbf})
	body = stripSitemapXMLDeclaration(body)
	if !utf8.Valid(body) {
		return nil, fmt.Errorf("sitemap XML is not valid UTF-8 and has no supported encoding declaration")
	}
	return body, nil
}

func declaredSitemapEncoding(body []byte) string {
	switch {
	case bytes.HasPrefix(body, []byte{0xff, 0xfe}) || len(body) >= 4 && body[0] == '<' && body[1] == 0 && body[2] == '?' && body[3] == 0:
		return "utf-16le"
	case bytes.HasPrefix(body, []byte{0xfe, 0xff}) || len(body) >= 4 && body[0] == 0 && body[1] == '<' && body[2] == 0 && body[3] == '?':
		return "utf-16be"
	}

	decoder := xml.NewDecoder(bytes.NewReader(body))
	var label string
	decoder.CharsetReader = func(encoding string, input io.Reader) (io.Reader, error) {
		label = encoding
		return input, nil
	}
	_, _ = decoder.Token()
	return label
}

func stripSitemapXMLDeclaration(body []byte) []byte {
	const prefix = "<?xml"
	if !bytes.HasPrefix(body, []byte(prefix)) || len(body) <= len(prefix) {
		return body
	}
	next := body[len(prefix)]
	if next != ' ' && next != '\t' && next != '\r' && next != '\n' {
		return body
	}
	if end := bytes.Index(body, []byte("?>")); end >= 0 {
		return body[end+2:]
	}
	return body
}

type sitemapURLLexicalFields struct {
	Loc        string
	LastMod    string
	HasLoc     bool
	HasLastMod bool
}

// extractSitemapURLLexicalFields records the XML content between direct child
// loc/lastmod tags, before entity decoding. The document size limit bounds the
// scanned source and the total lexical output.
func extractSitemapURLLexicalFields(body []byte) ([]sitemapURLLexicalFields, error) {
	decoder := xml.NewDecoder(bytes.NewReader(body))
	var path []string
	var results []sitemapURLLexicalFields
	var current *sitemapURLLexicalFields
	var activeField string
	fieldStart, fieldDepth, previousOffset := 0, 0, 0

	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return results, nil
		}
		if err != nil {
			return nil, err
		}
		tokenStart := previousOffset
		switch value := token.(type) {
		case xml.StartElement:
			name := value.Name.Local
			if len(path) == 1 && path[0] == "urlset" && name == "url" {
				current = &sitemapURLLexicalFields{}
			}
			if current != nil && len(path) == 2 && path[0] == "urlset" && path[1] == "url" {
				if name == "loc" || name == "lastmod" {
					activeField = name
					fieldStart = int(decoder.InputOffset())
					fieldDepth = len(path) + 1
					if name == "loc" {
						current.HasLoc = true
					} else {
						current.HasLastMod = true
					}
				}
			}
			path = append(path, name)
		case xml.EndElement:
			name := value.Name.Local
			if current != nil && activeField == name && len(path) == fieldDepth {
				end := tokenStart
				if fieldStart < 0 || end < fieldStart || end > len(body) {
					return nil, fmt.Errorf("invalid lexical sitemap field offsets")
				}
				content := string(body[fieldStart:end])
				if name == "loc" {
					current.Loc = content
				} else {
					current.LastMod = content
				}
				activeField = ""
			}
			if current != nil && len(path) == 2 && path[0] == "urlset" && path[1] == "url" {
				results = append(results, *current)
				current = nil
			}
			if len(path) > 0 {
				path = path[:len(path)-1]
			}
		}
		previousOffset = int(decoder.InputOffset())
	}
}

func sitemapType(body []byte) (string, error) {
	decoder := xml.NewDecoder(bytes.NewReader(body))
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return "", fmt.Errorf("empty sitemap XML document")
		}
		if err != nil {
			return "", err
		}

		start, ok := token.(xml.StartElement)
		if !ok {
			continue
		}

		switch start.Name.Local {
		case "sitemapindex":
			return "index", nil
		case "urlset":
			return "urlset", nil
		default:
			return "", fmt.Errorf("unsupported sitemap root element %q", start.Name.Local)
		}
	}
}

func sitemapFailureForError(sitemapURL string, err error) *SitemapFailure {
	failure := &SitemapFailure{
		Kind:    SitemapFailureNetwork,
		URL:     sitemapURL,
		Message: err.Error(),
	}

	switch {
	case errors.Is(err, context.Canceled):
		failure.Kind = SitemapFailureContext
	case errors.Is(err, context.DeadlineExceeded):
		failure.Kind = SitemapFailureTimeout
	default:
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			failure.Kind = SitemapFailureTimeout
		}
	}

	return failure
}

func sitemapFailureForReadError(sitemapURL string, err error) *SitemapFailure {
	failure := sitemapFailureForError(sitemapURL, err)
	if failure.Kind == SitemapFailureNetwork {
		failure.Kind = SitemapFailureRead
	}
	return failure
}

// ObserveSitemaps fetches a bounded sitemap tree sequentially. Unlike the
// compatibility discovery API below, it records enough status to reject a
// partial tree as a fresh sitemap observation.
func ObserveSitemaps(ctx context.Context, client *http.Client, userAgent string, sitemapURLs []string) SitemapObservation {
	startedAt := time.Now().UTC()
	observation := SitemapObservation{StartedAt: startedAt, FetchedAt: startedAt}
	type queuedSitemap struct {
		url       string
		parentURL string
	}

	seen := make(map[string]bool)
	queue := make([]queuedSitemap, 0, len(sitemapURLs))
	succeededDocuments := 0
	setFailure := func(failure *SitemapFailure) {
		if observation.Failure == nil {
			observation.Failure = failure
		}
	}
	enqueue := func(sitemapURL, parentURL string) {
		url := strings.TrimSpace(sitemapURL)
		if url == "" {
			setFailure(&SitemapFailure{
				Kind:    SitemapFailureChild,
				URL:     parentURL,
				Message: "sitemap index contains an empty child loc",
				Cause: &SitemapFailure{
					Kind:    SitemapFailureRequest,
					Message: "empty sitemap URL",
				},
			})
			return
		}
		if seen[url] {
			return
		}
		if len(observation.Entries)+len(queue) >= maxTotalSitemaps {
			setFailure(&SitemapFailure{
				Kind:    SitemapFailureTruncated,
				URL:     url,
				Message: fmt.Sprintf("sitemap traversal reached %d document limit", maxTotalSitemaps),
			})
			return
		}

		seen[url] = true
		queue = append(queue, queuedSitemap{url: url, parentURL: parentURL})
	}

	for _, sitemapURL := range sitemapURLs {
		enqueue(sitemapURL, "")
	}
	if len(queue) == 0 && observation.Failure == nil {
		observation.Failure = &SitemapFailure{
			Kind:    SitemapFailureNoRoots,
			Message: "no sitemap URLs provided",
		}
	}

	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			setFailure(sitemapFailureForError("", err))
			break
		}

		current := queue[0]
		queue = queue[1:]
		observation.AttemptedURLs = append(observation.AttemptedURLs, current.url)

		entry := fetchSitemap(ctx, client, current.url, userAgent)
		entry.ParentURL = current.parentURL
		observation.Entries = append(observation.Entries, entry)
		if !entry.Complete {
			if current.parentURL == "" {
				setFailure(entry.Failure)
			} else {
				setFailure(&SitemapFailure{
					Kind:    SitemapFailureChild,
					URL:     entry.URL,
					Message: "required sitemap index child could not be fetched or parsed",
					Cause:   entry.Failure,
				})
			}
			continue
		}
		succeededDocuments++

		observation.URLCount += len(entry.URLs)
		if entry.Type != "index" {
			continue
		}
		for _, child := range entry.ChildSitemaps {
			enqueue(child.URL, entry.URL)
		}
	}

	observation.Complete = observation.Failure == nil
	observation.ValidEmpty = observation.Complete && observation.URLCount == 0
	observation.FinishedAt = time.Now().UTC()
	switch {
	case observation.Complete:
		observation.Trust = SitemapTrustComplete
	case succeededDocuments > 0:
		observation.Trust = SitemapTrustPartial
	default:
		observation.Trust = SitemapTrustUnavailable
	}
	return observation
}

// DiscoverSitemaps fetches all given sitemap URLs, recursing into indexes.
// Returns at most maxTotalSitemaps entries.
func DiscoverSitemaps(ctx context.Context, client *http.Client, userAgent string, sitemapURLs []string) []SitemapEntry {
	var results []SitemapEntry
	seen := make(map[string]bool)

	var queue []string
	for _, u := range sitemapURLs {
		if !seen[u] {
			seen[u] = true
			queue = append(queue, u)
		}
	}

	for len(queue) > 0 && len(results) < maxTotalSitemaps {
		if ctx.Err() != nil {
			applog.Infof("fetcher", "Sitemap discovery cancelled")
			break
		}

		url := queue[0]
		queue = queue[1:]

		applog.Infof("fetcher", "Fetching sitemap: %s", url)
		entry := FetchSitemap(ctx, client, url, userAgent)
		results = append(results, entry)

		// If it's an index, enqueue children
		if entry.Type == "index" {
			for _, child := range entry.Sitemaps {
				if !seen[child] && len(results)+len(queue) < maxTotalSitemaps {
					seen[child] = true
					queue = append(queue, child)
				}
			}
		}
	}

	return results
}
