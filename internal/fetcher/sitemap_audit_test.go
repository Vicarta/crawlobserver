package fetcher

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type sitemapRoundTripper func(*http.Request) (*http.Response, error)

func (fn sitemapRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	return fn(request)
}

func sitemapResponse(request *http.Request, status int, body []byte) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     make(http.Header),
		Body:       io.NopCloser(bytes.NewReader(body)),
		Request:    request,
	}
}

func TestFetchSitemapPreservesLexicalAndDecodedEvidence(t *testing.T) {
	body := []byte(`<?xml version="1.0"?><urlset>` +
		`<url><loc>  https://example.com/a&amp;b  </loc><lastmod> 2026-01-02 </lastmod></url>` +
		`<url><loc><![CDATA[https://example.com/c]]></loc><lastmod></lastmod></url>` +
		`<url><lastmod>2026-01-03</lastmod></url>` +
		`</urlset>`)
	client := &http.Client{Transport: sitemapRoundTripper(func(request *http.Request) (*http.Response, error) {
		return sitemapResponse(request, http.StatusOK, body), nil
	})}
	entry := FetchSitemap(context.Background(), client, "https://example.test/sitemap.xml", "TestBot")
	if !entry.Complete || len(entry.URLs) != 3 {
		t.Fatalf("entry = %+v, want complete urlset with three entries", entry)
	}

	first := entry.URLs[0]
	if first.Loc != "  https://example.com/a&b  " || first.RawLoc != first.Loc || first.DecodedLoc != first.Loc {
		t.Fatalf("legacy/decoded loc fields changed: %+v", first)
	}
	if first.TrimmedLoc != "https://example.com/a&b" || first.LexicalLoc != "  https://example.com/a&amp;b  " || !first.HasLocElement {
		t.Fatalf("loc evidence = %+v", first)
	}
	if first.LastMod != "2026-01-02" || first.DecodedLastMod != " 2026-01-02 " || first.LexicalLastMod != " 2026-01-02 " || !first.HasLastModElement {
		t.Fatalf("lastmod evidence = %+v", first)
	}

	second := entry.URLs[1]
	if second.DecodedLoc != "https://example.com/c" || !strings.Contains(second.LexicalLoc, "<![CDATA[") {
		t.Fatalf("CDATA evidence = %+v", second)
	}
	if !second.HasLocElement || !second.HasLastModElement || second.LastMod != "" {
		t.Fatalf("empty lastmod evidence = %+v", second)
	}

	third := entry.URLs[2]
	if third.HasLocElement || third.DecodedLoc != "" || !third.HasLastModElement {
		t.Fatalf("missing loc evidence = %+v", third)
	}
}

func TestFetchSitemapDecodesDeclaredXMLCharset(t *testing.T) {
	latin1 := []byte(`<?xml version="1.0" encoding="ISO-8859-1"?><urlset><url><loc>https://example.com/caf`)
	latin1 = append(latin1, 0xe9)
	latin1 = append(latin1, []byte(`</loc></url></urlset>`)...)
	client := &http.Client{Transport: sitemapRoundTripper(func(request *http.Request) (*http.Response, error) {
		return sitemapResponse(request, http.StatusOK, latin1), nil
	})}
	entry := FetchSitemap(context.Background(), client, "https://example.test/sitemap.xml", "TestBot")
	if !entry.Complete || len(entry.URLs) != 1 {
		t.Fatalf("entry = %+v, want parsed non-UTF-8 sitemap", entry)
	}
	if entry.URLs[0].DecodedLoc != "https://example.com/café" || entry.URLs[0].LexicalLoc != "https://example.com/café" {
		t.Fatalf("decoded/lexical loc = %+v", entry.URLs[0])
	}
}

func TestObserveSitemapsClassifiesTrustIncludingZeroAndPartial(t *testing.T) {
	noRoots := ObserveSitemaps(context.Background(), http.DefaultClient, "TestBot", nil)
	if noRoots.Trust != SitemapTrustUnavailable || noRoots.Complete || noRoots.Failure == nil {
		t.Fatalf("no-root observation = %+v", noRoots)
	}

	emptyClient := &http.Client{Transport: sitemapRoundTripper(func(request *http.Request) (*http.Response, error) {
		return sitemapResponse(request, http.StatusOK, []byte(`<urlset></urlset>`)), nil
	})}
	empty := ObserveSitemaps(context.Background(), emptyClient, "TestBot", []string{"https://example.test/empty.xml"})
	if empty.Trust != SitemapTrustComplete || !empty.ValidEmpty || empty.URLCount != 0 {
		t.Fatalf("valid-empty observation = %+v", empty)
	}

	partialClient := &http.Client{Transport: sitemapRoundTripper(func(request *http.Request) (*http.Response, error) {
		if strings.HasSuffix(request.URL.Path, "/index.xml") {
			return sitemapResponse(request, http.StatusOK, []byte(`<sitemapindex><sitemap><loc>https://example.test/missing.xml</loc></sitemap></sitemapindex>`)), nil
		}
		return sitemapResponse(request, http.StatusBadGateway, nil), nil
	})}
	partial := ObserveSitemaps(context.Background(), partialClient, "TestBot", []string{"https://example.test/index.xml"})
	if partial.Trust != SitemapTrustPartial || partial.Complete || partial.Failure == nil {
		t.Fatalf("partial observation = %+v", partial)
	}
}
