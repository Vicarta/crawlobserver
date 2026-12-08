package parser

import (
	"bytes"
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"
)

const testHTML = `<!DOCTYPE html>
<html>
<head>
	<title>Test Page Title</title>
	<meta name="description" content="Test meta description">
	<meta name="robots" content="index, follow">
	<link rel="canonical" href="https://example.com/page">
</head>
<body>
	<h1>Main Heading</h1>
	<h2>Sub Heading 1</h2>
	<h2>Sub Heading 2</h2>
	<h3>Sub Sub Heading</h3>
	<p>Some text with a <a href="/internal-link">internal link</a>.</p>
	<p><a href="https://external.com/page" rel="nofollow">External Link</a></p>
	<p><a href="/relative/path">Relative Link</a></p>
	<p><a href="mailto:test@example.com">Email</a></p>
	<p><a href="javascript:void(0)">JS Link</a></p>
	<p><a href="tel:+1234567890">Phone</a></p>
	<p><a href="#section">Anchor</a></p>
</body>
</html>`

// docFromHTML is a helper to create a goquery.Document from an HTML string.
func docFromHTML(html string) *goquery.Document {
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader([]byte(html)))
	if err != nil {
		panic(err)
	}
	return doc
}

func TestParse(t *testing.T) {
	data, err := Parse([]byte(testHTML), "https://example.com/page")
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	if data.Title != "Test Page Title" {
		t.Errorf("Title = %q, want %q", data.Title, "Test Page Title")
	}

	if data.Canonical != "https://example.com/page" {
		t.Errorf("Canonical = %q, want %q", data.Canonical, "https://example.com/page")
	}

	if data.MetaRobots != "index, follow" {
		t.Errorf("MetaRobots = %q, want %q", data.MetaRobots, "index, follow")
	}

	if data.MetaDescription != "Test meta description" {
		t.Errorf("MetaDescription = %q, want %q", data.MetaDescription, "Test meta description")
	}

	if len(data.H1) != 1 || data.H1[0] != "Main Heading" {
		t.Errorf("H1 = %v, want [Main Heading]", data.H1)
	}

	if len(data.H2) != 2 {
		t.Errorf("H2 count = %d, want 2", len(data.H2))
	}

	if len(data.H3) != 1 {
		t.Errorf("H3 count = %d, want 1", len(data.H3))
	}

	wantOutline := []Heading{
		{Level: 1, Text: "Main Heading"},
		{Level: 2, Text: "Sub Heading 1"},
		{Level: 2, Text: "Sub Heading 2"},
		{Level: 3, Text: "Sub Sub Heading"},
	}
	if len(data.HeadingOutline) != len(wantOutline) {
		t.Fatalf("HeadingOutline count = %d, want %d: %#v", len(data.HeadingOutline), len(wantOutline), data.HeadingOutline)
	}
	for i, want := range wantOutline {
		if got := data.HeadingOutline[i]; got != want {
			t.Errorf("HeadingOutline[%d] = %#v, want %#v", i, got, want)
		}
	}
}

func TestExtractHeadingOutlinePreservesOrderAndSkipsEmptyHeadings(t *testing.T) {
	html := `<html><body>
		<h2>First section</h2>
		<h4>Nested detail</h4>
		<h3>Second section</h3>
		<h2>   </h2>
		<h1>Page title</h1>
	</body></html>`

	outline, err := ExtractHeadingOutline([]byte(html))
	if err != nil {
		t.Fatalf("ExtractHeadingOutline() error = %v", err)
	}
	want := []Heading{
		{Level: 2, Text: "First section"},
		{Level: 4, Text: "Nested detail"},
		{Level: 3, Text: "Second section"},
		{Level: 1, Text: "Page title"},
	}
	if len(outline) != len(want) {
		t.Fatalf("outline count = %d, want %d: %#v", len(outline), len(want), outline)
	}
	for i, expected := range want {
		if outline[i] != expected {
			t.Errorf("outline[%d] = %#v, want %#v", i, outline[i], expected)
		}
	}
}

func TestParseCaseInsensitiveSEOAttributes(t *testing.T) {
	html := `<html LANG="en-GB"><head>
		<link REL="CANONICAL" HREF="https://example.com/canonical">
		<link REL="ALTERNATE" hrefLang="fr" HREF="https://example.com/fr">
		<link REL="STYLESHEET" HREF="/assets/app.css">
		<meta NAME="description" CONTENT="Mixed attributes">
		<meta PROPERTY="OG:Title" CONTENT="OpenGraph Title">
		<script TYPE="APPLICATION/LD+JSON; charset=utf-8">{"@type": "WebPage"}</script>
		<script SRC="/assets/app.js"></script>
	</head><body>
		<a HREF="/mixed-link" REL="NOFOLLOW">Mixed link</a>
		<img DATA-SRC="/images/lazy.jpg" ALT="Lazy image">
		<div ITEMTYPE="https://schema.org/Product"></div>
	</body></html>`

	data, err := Parse([]byte(html), "https://example.com/page")
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	if data.Lang != "en-GB" {
		t.Errorf("Lang = %q, want %q", data.Lang, "en-GB")
	}
	if data.Canonical != "https://example.com/canonical" {
		t.Errorf("Canonical = %q, want %q", data.Canonical, "https://example.com/canonical")
	}
	if data.MetaDescription != "Mixed attributes" {
		t.Errorf("MetaDescription = %q, want %q", data.MetaDescription, "Mixed attributes")
	}
	if data.OGTitle != "OpenGraph Title" {
		t.Errorf("OGTitle = %q, want %q", data.OGTitle, "OpenGraph Title")
	}
	if len(data.Hreflang) != 1 {
		t.Fatalf("Hreflang count = %d, want 1: %+v", len(data.Hreflang), data.Hreflang)
	}
	if data.Hreflang[0].Lang != "fr" || data.Hreflang[0].URL != "https://example.com/fr" {
		t.Errorf("Hreflang[0] = %+v, want fr -> https://example.com/fr", data.Hreflang[0])
	}

	found := map[string]bool{}
	for _, tp := range data.SchemaTypes {
		found[tp] = true
	}
	if !found["WebPage"] || !found["Product"] {
		t.Errorf("SchemaTypes = %v, want WebPage and Product", data.SchemaTypes)
	}
	if len(data.Links) != 1 {
		t.Fatalf("Links count = %d, want 1: %+v", len(data.Links), data.Links)
	}
	if data.Links[0].TargetURL != "https://example.com/mixed-link" || data.Links[0].Rel != "NOFOLLOW" {
		t.Errorf("Links[0] = %+v, want mixed-link with NOFOLLOW rel", data.Links[0])
	}
	if len(data.Images) != 1 {
		t.Fatalf("Images count = %d, want 1: %+v", len(data.Images), data.Images)
	}
	if data.Images[0].Src != "https://example.com/images/lazy.jpg" || data.Images[0].Alt != "Lazy image" {
		t.Errorf("Images[0] = %+v, want lazy image with resolved src", data.Images[0])
	}
	if len(data.Resources) != 3 {
		t.Fatalf("Resources count = %d, want 3: %+v", len(data.Resources), data.Resources)
	}
}

func TestParseDetectsStructuredDataFormatsAndPreservesBlockOrder(t *testing.T) {
	html := `<html><head>
		<script type="application/ld+json"></script>
		<script type="application/ld+json; charset=utf-8">{"@type":"Article"}</script>
	</head><body>
		<div itemscope itemtype="https://schema.org/Product"></div>
		<div itemscope itemtype="https://schema.org/Service"></div>
	</body></html>`
	data, err := Parse([]byte(html), "https://example.test/page")
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if len(data.JSONLDBlocks) != 2 || data.JSONLDBlocks[0] != "" || !strings.Contains(data.JSONLDBlocks[1], "Article") {
		t.Fatalf("JSON-LD blocks = %#v", data.JSONLDBlocks)
	}
	if len(data.StructuredDataFormats) != 2 || data.StructuredDataFormats[0] != "json-ld" || data.StructuredDataFormats[1] != "microdata" {
		t.Fatalf("formats = %#v", data.StructuredDataFormats)
	}
	if len(data.MicrodataTypes) != 2 || data.MicrodataTypes[0] != "https://schema.org/Product" || data.MicrodataTypes[1] != "https://schema.org/Service" {
		t.Fatalf("Microdata types = %#v", data.MicrodataTypes)
	}
}

func TestParsePageDatesPrefersJSONLD(t *testing.T) {
	html := `<html><head>
		<meta property="article:published_time" content="2025-01-02T03:04:05Z">
		<meta property="article:modified_time" content="2025-02-03T04:05:06Z">
		<script type="application/ld+json">{
			"@type": "Article",
			"datePublished": "2024-03-04T05:06:07+02:00",
			"dateModified": "2024-04-05"
		}</script>
	</head><body></body></html>`

	data, err := Parse([]byte(html), "https://example.com/article")
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if data.PublishedAt == nil || data.PublishedAt.Format("2006-01-02T15:04:05Z") != "2024-03-04T03:06:07Z" {
		t.Errorf("PublishedAt = %v, want JSON-LD date in UTC", data.PublishedAt)
	}
	if data.ModifiedAt == nil || data.ModifiedAt.Format("2006-01-02") != "2024-04-05" {
		t.Errorf("ModifiedAt = %v, want JSON-LD date", data.ModifiedAt)
	}
	if data.ModifiedAtSource != "json_ld" || data.ModifiedAtPrecision != "date" || data.ModifiedAtProvenance != "json_ld[1].dateModified" {
		t.Errorf("Modified date evidence = %q/%q/%q, want JSON-LD date evidence", data.ModifiedAtSource, data.ModifiedAtPrecision, data.ModifiedAtProvenance)
	}
}

func TestParsePageDatesFallsBackToMetaAndIgnoresInvalidValues(t *testing.T) {
	html := `<html><head>
		<script type="application/ld+json">{"datePublished":"not-a-date"}</script>
		<meta itemprop="datePublished" content="2025-06-07">
		<meta name="dateModified" content="2025-06-08T09:10:11Z">
	</head><body></body></html>`

	data, err := Parse([]byte(html), "https://example.com/article")
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if data.PublishedAt == nil || data.PublishedAt.Format("2006-01-02") != "2025-06-07" {
		t.Errorf("PublishedAt = %v, want meta fallback", data.PublishedAt)
	}
	if data.ModifiedAt == nil || data.ModifiedAt.Format("2006-01-02T15:04:05Z") != "2025-06-08T09:10:11Z" {
		t.Errorf("ModifiedAt = %v, want meta fallback", data.ModifiedAt)
	}
	if data.ModifiedAtSource != "meta" || data.ModifiedAtPrecision != "datetime" || data.ModifiedAtProvenance != "meta.name=dateModified" {
		t.Errorf("Modified date evidence = %q/%q/%q, want meta name evidence", data.ModifiedAtSource, data.ModifiedAtPrecision, data.ModifiedAtProvenance)
	}
}

func TestParsePageDateMetaAttributeProvenance(t *testing.T) {
	tests := []struct {
		name       string
		meta       string
		provenance string
		precision  string
	}{
		{
			name:       "property",
			meta:       `<meta property="og:updated_time" content=" 2025-06-08 ">`,
			provenance: "meta.property=og:updated_time",
			precision:  "date",
		},
		{
			name:       "name",
			meta:       `<meta name="dateModified" content="2025-06-08T09:10:11Z">`,
			provenance: "meta.name=dateModified",
			precision:  "datetime",
		},
		{
			name:       "itemprop",
			meta:       `<meta itemprop="dateModified" content="2025-06-08">`,
			provenance: "meta.itemprop=dateModified",
			precision:  "date",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := Parse([]byte(`<html><head>`+tt.meta+`</head><body></body></html>`), "https://example.com/article")
			if err != nil {
				t.Fatalf("Parse() error = %v", err)
			}
			if data.ModifiedAt == nil {
				t.Fatal("ModifiedAt = nil, want parsed date")
			}
			if data.ModifiedAtSource != "meta" || data.ModifiedAtPrecision != tt.precision || data.ModifiedAtProvenance != tt.provenance {
				t.Errorf("Modified date evidence = %q/%q/%q, want meta/%q/%q", data.ModifiedAtSource, data.ModifiedAtPrecision, data.ModifiedAtProvenance, tt.precision, tt.provenance)
			}
		})
	}
}

func TestParseLinks(t *testing.T) {
	data, err := Parse([]byte(testHTML), "https://example.com/page")
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	// Should have 3 links: /internal-link, https://external.com/page, /relative/path
	// mailto:, javascript:, tel:, and # should be filtered out
	if len(data.Links) != 3 {
		t.Fatalf("Links count = %d, want 3, links: %+v", len(data.Links), data.Links)
	}

	// Check internal link
	found := false
	for _, l := range data.Links {
		if l.AnchorText == "internal link" {
			found = true
			if !l.IsInternal {
				t.Error("expected /internal-link to be internal")
			}
			if l.Tag != "a" {
				t.Errorf("expected tag 'a', got %q", l.Tag)
			}
		}
	}
	if !found {
		t.Error("internal link not found")
	}

	// Check external link
	found = false
	for _, l := range data.Links {
		if l.AnchorText == "External Link" {
			found = true
			if l.IsInternal {
				t.Error("expected external link to not be internal")
			}
			if l.Rel != "nofollow" {
				t.Errorf("expected rel=nofollow, got %q", l.Rel)
			}
		}
	}
	if !found {
		t.Error("external link not found")
	}
}

func TestParseLinkLocations(t *testing.T) {
	html := `<html><body>
		<nav><a href="/menu">Menu link</a></nav>
		<footer><a href="/footer-semantic">Footer semantic</a></footer>
		<div role="contentinfo"><a href="/footer-role">Footer role</a></div>
		<div id="site-footer"><a href="/footer-id">Footer id</a></div>
		<div class="layout-footer-links"><a href="/footer-class">Footer class</a></div>
	</body></html>`
	data, err := Parse([]byte(html), "https://example.com/")
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	locations := map[string]string{}
	for _, l := range data.Links {
		locations[l.AnchorText] = l.Location
	}

	if locations["Menu link"] != "body" {
		t.Errorf("Menu link location = %q, want body", locations["Menu link"])
	}
	for _, text := range []string{"Footer semantic", "Footer role", "Footer id", "Footer class"} {
		if locations[text] != "footer" {
			t.Errorf("%s location = %q, want footer", text, locations[text])
		}
	}
}

func TestParseEmptyHTML(t *testing.T) {
	data, err := Parse([]byte("<html></html>"), "https://example.com")
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if data.Title != "" {
		t.Errorf("expected empty title, got %q", data.Title)
	}
	if len(data.Links) != 0 {
		t.Errorf("expected 0 links, got %d", len(data.Links))
	}
}

// --- extractSchemaTypes tests ---

func TestExtractSchemaTypes_JSONLD_Single(t *testing.T) {
	html := `<html><head>
	<script type="application/ld+json">{"@type": "Product", "name": "Widget"}</script>
	</head><body></body></html>`
	doc := docFromHTML(html)
	types := extractSchemaTypes(doc)

	if len(types) != 1 {
		t.Fatalf("expected 1 type, got %d: %v", len(types), types)
	}
	if types[0] != "Product" {
		t.Errorf("expected Product, got %q", types[0])
	}
}

func TestExtractSchemaTypes_JSONLD_Multiple(t *testing.T) {
	html := `<html><head>
	<script type="application/ld+json">{"@type": "Organization", "name": "Acme"}</script>
	<script type="application/ld+json">{"@type": "WebPage", "name": "Home"}</script>
	</head><body></body></html>`
	doc := docFromHTML(html)
	types := extractSchemaTypes(doc)

	if len(types) != 2 {
		t.Fatalf("expected 2 types, got %d: %v", len(types), types)
	}
	found := map[string]bool{}
	for _, tp := range types {
		found[tp] = true
	}
	if !found["Organization"] {
		t.Error("expected Organization type")
	}
	if !found["WebPage"] {
		t.Error("expected WebPage type")
	}
}

func TestExtractSchemaTypes_JSONLD_NestedTypes(t *testing.T) {
	html := `<html><head>
	<script type="application/ld+json">
	{"@type": "Product", "offers": {"@type": "Offer", "price": "9.99"}}
	</script>
	</head><body></body></html>`
	doc := docFromHTML(html)
	types := extractSchemaTypes(doc)

	if len(types) != 2 {
		t.Fatalf("expected 2 types, got %d: %v", len(types), types)
	}
	found := map[string]bool{}
	for _, tp := range types {
		found[tp] = true
	}
	if !found["Product"] {
		t.Error("expected Product type")
	}
	if !found["Offer"] {
		t.Error("expected Offer type")
	}
}

func TestExtractSchemaTypes_JSONLD_Dedup(t *testing.T) {
	html := `<html><head>
	<script type="application/ld+json">{"@type": "Product"}</script>
	<script type="application/ld+json">{"@type": "Product"}</script>
	</head><body></body></html>`
	doc := docFromHTML(html)
	types := extractSchemaTypes(doc)

	if len(types) != 1 {
		t.Fatalf("expected 1 type (dedup), got %d: %v", len(types), types)
	}
}

func TestExtractSchemaTypes_Microdata(t *testing.T) {
	html := `<html><body>
	<div itemscope itemtype="https://schema.org/Product">
		<span itemprop="name">Widget</span>
	</div>
	</body></html>`
	doc := docFromHTML(html)
	types := extractSchemaTypes(doc)

	if len(types) != 1 {
		t.Fatalf("expected 1 type, got %d: %v", len(types), types)
	}
	if types[0] != "Product" {
		t.Errorf("expected Product, got %q", types[0])
	}
}

func TestExtractSchemaTypes_MicrodataAndJSONLD(t *testing.T) {
	html := `<html><head>
	<script type="application/ld+json">{"@type": "WebPage"}</script>
	</head><body>
	<div itemscope itemtype="https://schema.org/Product">
		<span itemprop="name">Widget</span>
	</div>
	</body></html>`
	doc := docFromHTML(html)
	types := extractSchemaTypes(doc)

	if len(types) != 2 {
		t.Fatalf("expected 2 types, got %d: %v", len(types), types)
	}
	found := map[string]bool{}
	for _, tp := range types {
		found[tp] = true
	}
	if !found["WebPage"] {
		t.Error("expected WebPage type from JSON-LD")
	}
	if !found["Product"] {
		t.Error("expected Product type from microdata")
	}
}

func TestExtractSchemaTypes_MicrodataDedup(t *testing.T) {
	html := `<html><head>
	<script type="application/ld+json">{"@type": "Product"}</script>
	</head><body>
	<div itemscope itemtype="https://schema.org/Product">
		<span itemprop="name">Widget</span>
	</div>
	</body></html>`
	doc := docFromHTML(html)
	types := extractSchemaTypes(doc)

	if len(types) != 1 {
		t.Fatalf("expected 1 type (dedup across JSON-LD and microdata), got %d: %v", len(types), types)
	}
}

func TestExtractSchemaTypes_NoSchema(t *testing.T) {
	html := `<html><body><p>No schema here</p></body></html>`
	doc := docFromHTML(html)
	types := extractSchemaTypes(doc)

	if len(types) != 0 {
		t.Errorf("expected 0 types, got %d: %v", len(types), types)
	}
}

func TestExtractSchemaTypes_EmptyJSONLD(t *testing.T) {
	html := `<html><head>
	<script type="application/ld+json">{}</script>
	</head><body></body></html>`
	doc := docFromHTML(html)
	types := extractSchemaTypes(doc)

	if len(types) != 0 {
		t.Errorf("expected 0 types for empty JSON-LD, got %d: %v", len(types), types)
	}
}

func TestExtractSchemaTypes_MalformedJSONLD(t *testing.T) {
	html := `<html><head>
	<script type="application/ld+json">not json at all</script>
	</head><body></body></html>`
	doc := docFromHTML(html)
	types := extractSchemaTypes(doc)

	// Should not panic, may return 0 types
	if len(types) != 0 {
		t.Logf("extracted types from malformed JSON-LD: %v (acceptable)", types)
	}
}

// --- extractLang tests ---

func TestExtractLang(t *testing.T) {
	tests := []struct {
		name string
		html string
		want string
	}{
		{
			name: "standard lang",
			html: `<html lang="en"><body></body></html>`,
			want: "en",
		},
		{
			name: "lang with region",
			html: `<html lang="fr-FR"><body></body></html>`,
			want: "fr-FR",
		},
		{
			name: "lang with whitespace",
			html: `<html lang="  de  "><body></body></html>`,
			want: "de",
		},
		{
			name: "no lang attribute",
			html: `<html><body></body></html>`,
			want: "",
		},
		{
			name: "empty lang attribute",
			html: `<html lang=""><body></body></html>`,
			want: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc := docFromHTML(tt.html)
			got := extractLang(doc)
			if got != tt.want {
				t.Errorf("extractLang() = %q, want %q", got, tt.want)
			}
		})
	}
}

// --- countWords tests ---

func TestCountWords(t *testing.T) {
	tests := []struct {
		name string
		html string
		want int
	}{
		{
			name: "simple text",
			html: `<html><body>Hello world</body></html>`,
			want: 2,
		},
		{
			name: "text with punctuation",
			html: `<html><body>Hello, world! How are you?</body></html>`,
			want: 5,
		},
		{
			name: "text with numbers",
			html: `<html><body>There are 42 items</body></html>`,
			want: 4,
		},
		{
			name: "multiple spaces",
			html: `<html><body>Hello    world</body></html>`,
			want: 2,
		},
		{
			name: "empty body",
			html: `<html><body></body></html>`,
			want: 0,
		},
		{
			name: "no body",
			html: `<html></html>`,
			want: 0,
		},
		{
			name: "text in nested elements",
			html: `<html><body><div><p>One two</p><p>three four</p></div></body></html>`,
			want: 3, // goquery merges "two" and "three" into "twothree" (no space between sibling text nodes)
		},
		{
			name: "text with tabs and newlines",
			html: "<html><body>\n\tHello\n\tworld\n</body></html>",
			want: 2,
		},
		{
			name: "unicode text",
			html: `<html><body>Bonjour le monde</body></html>`,
			want: 3,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc := docFromHTML(tt.html)
			got := countWords(doc)
			if got != tt.want {
				t.Errorf("countWords() = %d, want %d", got, tt.want)
			}
		})
	}
}

// --- extractHreflang tests ---

func TestExtractHreflang(t *testing.T) {
	tests := []struct {
		name      string
		html      string
		wantCount int
		wantLang  string // first entry lang
		wantURL   string // first entry URL
	}{
		{
			name: "single hreflang",
			html: `<html><head>
				<link rel="alternate" hreflang="fr" href="https://example.com/fr">
			</head><body></body></html>`,
			wantCount: 1,
			wantLang:  "fr",
			wantURL:   "https://example.com/fr",
		},
		{
			name: "multiple hreflangs",
			html: `<html><head>
				<link rel="alternate" hreflang="en" href="https://example.com/en">
				<link rel="alternate" hreflang="fr" href="https://example.com/fr">
				<link rel="alternate" hreflang="x-default" href="https://example.com/">
			</head><body></body></html>`,
			wantCount: 3,
			wantLang:  "en",
			wantURL:   "https://example.com/en",
		},
		{
			name: "mixed-case rel and hrefLang",
			html: `<html><head>
				<link REL="ALTERNATE" hrefLang="en" HREF="https://example.com/en">
			</head><body></body></html>`,
			wantCount: 1,
			wantLang:  "en",
			wantURL:   "https://example.com/en",
		},
		{
			name: "alternate among rel tokens",
			html: `<html><head>
				<link rel="alternate stylesheet" hreflang="fr" href="https://example.com/fr">
			</head><body></body></html>`,
			wantCount: 1,
			wantLang:  "fr",
			wantURL:   "https://example.com/fr",
		},
		{
			name:      "no hreflang",
			html:      `<html><head></head><body></body></html>`,
			wantCount: 0,
		},
		{
			name: "link without hreflang attr",
			html: `<html><head>
				<link rel="alternate" href="https://example.com/rss" type="application/rss+xml">
			</head><body></body></html>`,
			wantCount: 0,
		},
		{
			name: "empty lang ignored",
			html: `<html><head>
				<link rel="alternate" hreflang="" href="https://example.com/empty">
			</head><body></body></html>`,
			wantCount: 0,
		},
		{
			name: "empty href ignored",
			html: `<html><head>
				<link rel="alternate" hreflang="en" href="">
			</head><body></body></html>`,
			wantCount: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc := docFromHTML(tt.html)
			entries := extractHreflang(doc)
			if len(entries) != tt.wantCount {
				t.Fatalf("extractHreflang() returned %d entries, want %d: %+v", len(entries), tt.wantCount, entries)
			}
			if tt.wantCount > 0 {
				if entries[0].Lang != tt.wantLang {
					t.Errorf("first entry lang = %q, want %q", entries[0].Lang, tt.wantLang)
				}
				if entries[0].URL != tt.wantURL {
					t.Errorf("first entry URL = %q, want %q", entries[0].URL, tt.wantURL)
				}
			}
		})
	}
}

// --- extractMetaProperty tests ---

func TestExtractMetaProperty(t *testing.T) {
	html := `<html><head>
		<meta property="og:title" content="OG Title">
		<meta property="og:description" content="OG Desc">
		<meta property="og:image" content="https://example.com/img.png">
	</head><body></body></html>`
	doc := docFromHTML(html)

	tests := []struct {
		property string
		want     string
	}{
		{"og:title", "OG Title"},
		{"og:description", "OG Desc"},
		{"og:image", "https://example.com/img.png"},
		{"og:nonexistent", ""},
	}

	for _, tt := range tests {
		t.Run(tt.property, func(t *testing.T) {
			got := extractMetaProperty(doc, tt.property)
			if got != tt.want {
				t.Errorf("extractMetaProperty(%q) = %q, want %q", tt.property, got, tt.want)
			}
		})
	}
}

func TestExtractMetaProperty_CaseInsensitive(t *testing.T) {
	html := `<html><head>
		<meta property="OG:Title" content="The Title">
	</head><body></body></html>`
	doc := docFromHTML(html)

	got := extractMetaProperty(doc, "og:title")
	if got != "The Title" {
		t.Errorf("extractMetaProperty case-insensitive = %q, want %q", got, "The Title")
	}
}

// --- extractImages tests ---

func TestExtractImages(t *testing.T) {
	html := `<html><body>
		<img src="/img/photo.jpg" alt="A photo" width="800" height="600">
		<img data-src="/img/lazy.jpg" alt="Lazy loaded">
		<img src="" alt="No source">
	</body></html>`

	data, err := Parse([]byte(html), "https://example.com/page")
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	// img with src, img with data-src (lazy), img with empty src
	if len(data.Images) != 3 {
		t.Fatalf("expected 3 images, got %d: %+v", len(data.Images), data.Images)
	}

	// First image: src resolved
	if data.Images[0].Src != "https://example.com/img/photo.jpg" {
		t.Errorf("image 0 src = %q, want resolved URL", data.Images[0].Src)
	}
	if data.Images[0].Alt != "A photo" {
		t.Errorf("image 0 alt = %q, want %q", data.Images[0].Alt, "A photo")
	}
	if data.Images[0].Width != "800" {
		t.Errorf("image 0 width = %q, want %q", data.Images[0].Width, "800")
	}
	if data.Images[0].Height != "600" {
		t.Errorf("image 0 height = %q, want %q", data.Images[0].Height, "600")
	}

	// Second image: data-src fallback
	if data.Images[1].Src != "https://example.com/img/lazy.jpg" {
		t.Errorf("image 1 src = %q, want resolved lazy URL", data.Images[1].Src)
	}
}

func TestExtractResourcesIncludesImages(t *testing.T) {
	html := `<html><head>
		<link rel="preload" as="image" href="/img/preload.webp">
	</head><body>
		<img src="/img/photo.jpg" srcset="/img/photo-320.jpg 320w, /img/photo-640.jpg 640w" alt="A photo">
		<img data-src="/img/lazy.jpg" data-original="/img/original.jpg" data-lazy-src="/img/lazy-alt.jpg">
		<picture>
			<source srcset="/img/source-1.webp 1x, /img/source-2.webp 2x">
			<img src="/img/fallback.jpg" alt="Fallback">
		</picture>
		<img src="data:image/png;base64,AAAA">
		<img src="blob:https://example.com/id">
		<img src="javascript:alert(1)">
	</body></html>`

	data, err := Parse([]byte(html), "https://example.com/blog/page")
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	got := map[string]string{}
	for _, res := range data.Resources {
		if res.ResourceType == "image" {
			got[res.URL] = res.ResourceType
		}
	}

	want := []string{
		"https://example.com/img/preload.webp",
		"https://example.com/img/photo.jpg",
		"https://example.com/img/photo-320.jpg",
		"https://example.com/img/photo-640.jpg",
		"https://example.com/img/lazy.jpg",
		"https://example.com/img/original.jpg",
		"https://example.com/img/lazy-alt.jpg",
		"https://example.com/img/source-1.webp",
		"https://example.com/img/source-2.webp",
		"https://example.com/img/fallback.jpg",
	}
	for _, u := range want {
		if got[u] != "image" {
			t.Fatalf("missing image resource %q in %#v", u, got)
		}
	}
	for u := range got {
		if strings.HasPrefix(u, "data:") || strings.HasPrefix(u, "blob:") || strings.HasPrefix(u, "javascript:") {
			t.Fatalf("unexpected non-fetchable image resource %q", u)
		}
	}
}
