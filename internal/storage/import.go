package storage

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/SEObserver/crawlobserver/internal/config"
	"github.com/google/uuid"
)

const importPageBatch = 1000
const importLinkBatch = 5000

// ImportSession reads a gzipped JSONL stream and inserts the session with a new UUID.
func (s *Store) ImportSession(ctx context.Context, r io.Reader) (*CrawlSession, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("opening gzip: %w", err)
	}
	defer gz.Close()

	scanner := bufio.NewScanner(gz)
	scanner.Buffer(make([]byte, 0, 4*1024*1024), 16*1024*1024) // up to 16 MB per line for body_html

	// First line must be meta
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return nil, fmt.Errorf("reading meta line: %w", err)
		}
		return nil, fmt.Errorf("empty export file")
	}

	var meta exportRecord
	if err := json.Unmarshal(scanner.Bytes(), &meta); err != nil {
		return nil, fmt.Errorf("decoding meta line: %w", err)
	}
	if meta.Type != RecordMeta || meta.Session == nil {
		return nil, fmt.Errorf("first line must be meta record with session data")
	}
	if meta.Version > ExportFormatVersion {
		return nil, fmt.Errorf("unsupported export format version %d (max %d)", meta.Version, ExportFormatVersion)
	}

	newID := uuid.New().String()
	sess := &CrawlSession{
		ID:           newID,
		StartedAt:    meta.Session.StartedAt,
		FinishedAt:   meta.Session.FinishedAt,
		Status:       "imported",
		SeedURLs:     meta.Session.SeedURLs,
		Config:       config.RedactSensitiveConfigJSON(meta.Session.Config),
		PagesCrawled: meta.Session.PagesCrawled,
		UserAgent:    meta.Session.UserAgent,
		ProjectID:    meta.Session.ProjectID,
	}

	if err := s.InsertSession(ctx, sess); err != nil {
		return nil, fmt.Errorf("inserting session: %w", err)
	}

	var pageBuf []PageRow
	var linkBuf []LinkRow
	var robotsBuf []RobotsRow
	var sitemapBuf []SitemapRow
	var sitemapURLBuf []SitemapURLRow
	var sitemapObservationBuf []SitemapObservationRow
	var sitemapEvidenceBuf []SitemapURLEvidenceRow
	var sitemapDispositionBuf []SitemapDispositionRow
	hasSitemapObservation := false

	flushPages := func() error {
		if len(pageBuf) == 0 {
			return nil
		}
		if err := s.InsertPages(ctx, pageBuf); err != nil {
			return fmt.Errorf("inserting pages batch: %w", err)
		}
		pageBuf = pageBuf[:0]
		return nil
	}
	flushLinks := func() error {
		if len(linkBuf) == 0 {
			return nil
		}
		if err := s.InsertLinks(ctx, linkBuf); err != nil {
			return fmt.Errorf("inserting links batch: %w", err)
		}
		linkBuf = linkBuf[:0]
		return nil
	}
	flushSitemapObservations := func() error {
		if len(sitemapObservationBuf) == 0 {
			return nil
		}
		for _, observation := range sitemapObservationBuf {
			if err := s.InsertSitemapObservation(ctx, observation); err != nil {
				return fmt.Errorf("inserting sitemap observation: %w", err)
			}
		}
		sitemapObservationBuf = sitemapObservationBuf[:0]
		return nil
	}
	flushSitemapEvidence := func() error {
		if len(sitemapEvidenceBuf) == 0 {
			return nil
		}
		if err := s.InsertSitemapURLEvidence(ctx, sitemapEvidenceBuf); err != nil {
			return fmt.Errorf("inserting sitemap evidence batch: %w", err)
		}
		sitemapEvidenceBuf = sitemapEvidenceBuf[:0]
		return nil
	}
	flushSitemapDispositions := func() error {
		if len(sitemapDispositionBuf) == 0 {
			return nil
		}
		if err := s.InsertSitemapURLDispositions(ctx, sitemapDispositionBuf); err != nil {
			return fmt.Errorf("inserting sitemap dispositions batch: %w", err)
		}
		sitemapDispositionBuf = sitemapDispositionBuf[:0]
		return nil
	}

	for scanner.Scan() {
		var rec exportRecord
		if err := json.Unmarshal(scanner.Bytes(), &rec); err != nil {
			return nil, fmt.Errorf("decoding record: %w", err)
		}

		switch rec.Type {
		case RecordPage:
			var p exportPage
			if err := json.Unmarshal(rec.Data, &p); err != nil {
				return nil, fmt.Errorf("decoding page: %w", err)
			}
			pageBuf = append(pageBuf, pageFromExport(newID, &p))
			if len(pageBuf) >= importPageBatch {
				if err := flushPages(); err != nil {
					return nil, err
				}
			}

		case RecordLink:
			var l exportLink
			if err := json.Unmarshal(rec.Data, &l); err != nil {
				return nil, fmt.Errorf("decoding link: %w", err)
			}
			linkBuf = append(linkBuf, linkFromExport(newID, &l))
			if len(linkBuf) >= importLinkBatch {
				if err := flushLinks(); err != nil {
					return nil, err
				}
			}

		case RecordRobots:
			var r exportRobots
			if err := json.Unmarshal(rec.Data, &r); err != nil {
				return nil, fmt.Errorf("decoding robots: %w", err)
			}
			robotsBuf = append(robotsBuf, RobotsRow{
				CrawlSessionID: newID,
				Host:           r.Host,
				StatusCode:     r.StatusCode,
				Content:        r.Content,
				FetchedAt:      r.FetchedAt,
			})

		case RecordSitemap:
			var sm exportSitemap
			if err := json.Unmarshal(rec.Data, &sm); err != nil {
				return nil, fmt.Errorf("decoding sitemap: %w", err)
			}
			sitemapBuf = append(sitemapBuf, SitemapRow{
				CrawlSessionID: newID,
				URL:            sm.URL,
				Type:           sm.Type,
				URLCount:       sm.URLCount,
				ParentURL:      sm.ParentURL,
				StatusCode:     sm.StatusCode,
				FetchedAt:      sm.FetchedAt,
			})

		case RecordSitemapURL:
			var su exportSitemapURL
			if err := json.Unmarshal(rec.Data, &su); err != nil {
				return nil, fmt.Errorf("decoding sitemap_url: %w", err)
			}
			sitemapURLBuf = append(sitemapURLBuf, SitemapURLRow{
				CrawlSessionID: newID,
				SitemapURL:     su.SitemapURL,
				Loc:            su.Loc,
				LastMod:        su.LastMod,
				ChangeFreq:     su.ChangeFreq,
				Priority:       su.Priority,
			})

		case RecordSitemapObservation:
			var observation exportSitemapObservation
			if err := json.Unmarshal(rec.Data, &observation); err != nil {
				return nil, fmt.Errorf("decoding sitemap observation: %w", err)
			}
			sitemapObservationBuf = append(sitemapObservationBuf, sitemapObservationFromExport(newID, &observation))
			hasSitemapObservation = true
			if len(sitemapObservationBuf) >= 500 {
				if err := flushSitemapObservations(); err != nil {
					return nil, err
				}
			}

		case RecordSitemapEvidence:
			var evidence exportSitemapEvidence
			if err := json.Unmarshal(rec.Data, &evidence); err != nil {
				return nil, fmt.Errorf("decoding sitemap evidence: %w", err)
			}
			sitemapEvidenceBuf = append(sitemapEvidenceBuf, sitemapEvidenceFromExport(newID, &evidence))
			if len(sitemapEvidenceBuf) >= 1000 {
				if err := flushSitemapEvidence(); err != nil {
					return nil, err
				}
			}

		case RecordSitemapDisposition:
			var disposition exportSitemapDisposition
			if err := json.Unmarshal(rec.Data, &disposition); err != nil {
				return nil, fmt.Errorf("decoding sitemap disposition: %w", err)
			}
			sitemapDispositionBuf = append(sitemapDispositionBuf, sitemapDispositionFromExport(newID, &disposition))
			if len(sitemapDispositionBuf) >= 1000 {
				if err := flushSitemapDispositions(); err != nil {
					return nil, err
				}
			}

		case RecordMeta:
			// ignore duplicate meta lines
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scanning records: %w", err)
	}

	// Flush remaining buffers
	if err := flushPages(); err != nil {
		return nil, err
	}
	if err := flushLinks(); err != nil {
		return nil, err
	}
	if err := s.InsertRobotsData(ctx, robotsBuf); err != nil {
		return nil, fmt.Errorf("inserting robots: %w", err)
	}
	if err := s.InsertSitemaps(ctx, sitemapBuf); err != nil {
		return nil, fmt.Errorf("inserting sitemaps: %w", err)
	}
	if err := s.InsertSitemapURLs(ctx, sitemapURLBuf); err != nil {
		return nil, fmt.Errorf("inserting sitemap urls: %w", err)
	}
	if !hasSitemapObservation {
		if err := s.InsertSitemapObservation(ctx, legacyUnknownSitemapObservation(newID, sess.FinishedAt, sess.StartedAt)); err != nil {
			return nil, fmt.Errorf("inserting legacy unknown sitemap observation: %w", err)
		}
	}
	if err := flushSitemapObservations(); err != nil {
		return nil, err
	}
	if err := flushSitemapEvidence(); err != nil {
		return nil, err
	}
	if err := flushSitemapDispositions(); err != nil {
		return nil, err
	}

	return sess, nil
}

func legacyUnknownSitemapObservation(sessionID string, finishedAt, startedAt time.Time) SitemapObservationRow {
	fetchedAt := finishedAt
	if fetchedAt.IsZero() {
		fetchedAt = startedAt
	}
	if fetchedAt.IsZero() {
		fetchedAt = time.Unix(0, 0).UTC()
	}
	return SitemapObservationRow{
		CrawlSessionID:    sessionID,
		Trust:             SitemapObservationUnknown,
		ReasonCode:        "legacy_unknown",
		FetchedAt:         fetchedAt,
		PersistenceStatus: "stored",
		SchemaVersion:     1,
	}
}

func sitemapObservationFromExport(sessionID string, observation *exportSitemapObservation) SitemapObservationRow {
	return SitemapObservationRow{
		CrawlSessionID: sessionID, SourceSessionID: observation.SourceSessionID,
		Trust: observation.Trust, ReasonCode: observation.ReasonCode, ReasonDetail: observation.ReasonDetail,
		ValidEmpty: observation.ValidEmpty, RootSitemapURLs: observation.RootSitemapURLs,
		AttemptedDocuments: observation.AttemptedDocuments, SucceededDocuments: observation.SucceededDocuments,
		FailedDocuments: observation.FailedDocuments, ObservedEntries: observation.ObservedEntries,
		ObservedIdentities: observation.ObservedIdentities, StartedAt: observation.StartedAt,
		FetchedAt: observation.FetchedAt, FinishedAt: observation.FinishedAt,
		PersistenceStatus: observation.PersistenceStatus, SchemaVersion: observation.SchemaVersion,
	}
}

func sitemapEvidenceFromExport(sessionID string, evidence *exportSitemapEvidence) SitemapURLEvidenceRow {
	return SitemapURLEvidenceRow{
		CrawlSessionID: sessionID, SourceSessionID: evidence.SourceSessionID,
		IdentityKey: evidence.IdentityKey, IdentityKind: evidence.IdentityKind,
		SourceSitemapURL: evidence.SourceSitemapURL, EntryIndex: evidence.EntryIndex,
		HasLocElement: evidence.HasLocElement, LexicalLoc: evidence.LexicalLoc,
		DecodedLoc: evidence.DecodedLoc, ComparisonLoc: evidence.ComparisonLoc,
		NormalizedURL: evidence.NormalizedURL, NormalizationError: evidence.NormalizationError,
		MatchProvenance: evidence.MatchProvenance, HasLastModElement: evidence.HasLastModElement,
		LexicalLastMod: evidence.LexicalLastMod, DecodedLastMod: evidence.DecodedLastMod,
		ComparisonLastMod: evidence.ComparisonLastMod, LastModClassification: evidence.LastModClassification,
		ChangeFreq: evidence.ChangeFreq, Priority: evidence.Priority,
		RecordedAt: evidence.RecordedAt, SchemaVersion: evidence.SchemaVersion,
	}
}

func sitemapDispositionFromExport(sessionID string, disposition *exportSitemapDisposition) SitemapDispositionRow {
	return SitemapDispositionRow{
		CrawlSessionID: sessionID, IdentityKey: disposition.IdentityKey, Revision: disposition.Revision,
		State: disposition.State, ReasonCode: disposition.ReasonCode,
		SourceSessionID: disposition.SourceSessionID, ObservedAt: disposition.ObservedAt,
		SchemaVersion: disposition.SchemaVersion,
	}
}

func pageFromExport(sessionID string, p *exportPage) PageRow {
	hreflang := p.Hreflang
	if hreflang == nil {
		hreflang = []HreflangRow{}
	}
	chain := p.RedirectChain
	if chain == nil {
		chain = []RedirectHopRow{}
	}
	headers := p.Headers
	if headers == nil {
		headers = map[string]string{}
	}
	h1 := p.H1
	if h1 == nil {
		h1 = []string{}
	}
	h2 := p.H2
	if h2 == nil {
		h2 = []string{}
	}
	h3 := p.H3
	if h3 == nil {
		h3 = []string{}
	}
	h4 := p.H4
	if h4 == nil {
		h4 = []string{}
	}
	h5 := p.H5
	if h5 == nil {
		h5 = []string{}
	}
	h6 := p.H6
	if h6 == nil {
		h6 = []string{}
	}
	schemaTypes := p.SchemaTypes
	if schemaTypes == nil {
		schemaTypes = []string{}
	}
	modifiedSource := p.PageModifiedSource
	if modifiedSource == "" {
		modifiedSource = "unknown"
	}
	modifiedPrecision := p.PageModifiedPrecision
	if modifiedPrecision == "" {
		modifiedPrecision = "unknown"
	}
	eligibilityState := p.SitemapEligibilityState
	if eligibilityState == "" {
		eligibilityState = "unknown"
	}
	eligibilityReason := p.SitemapEligibilityReason
	if eligibilityReason == "" {
		eligibilityReason = "legacy_unknown"
	}
	var outcomeObservedAt time.Time
	if p.OutcomeObservedAt != nil {
		outcomeObservedAt = *p.OutcomeObservedAt
	} else {
		outcomeObservedAt = p.CrawledAt
	}

	return PageRow{
		CrawlSessionID:                    sessionID,
		URL:                               p.URL,
		FinalURL:                          p.FinalURL,
		StatusCode:                        p.StatusCode,
		ContentType:                       p.ContentType,
		Title:                             p.Title,
		TitleLength:                       p.TitleLength,
		Canonical:                         p.Canonical,
		CanonicalIsSelf:                   p.CanonicalIsSelf,
		IsIndexable:                       p.IsIndexable,
		IndexReason:                       p.IndexReason,
		MetaRobots:                        p.MetaRobots,
		MetaDescription:                   p.MetaDescription,
		MetaDescLength:                    p.MetaDescLength,
		MetaKeywords:                      p.MetaKeywords,
		H1:                                h1,
		H2:                                h2,
		H3:                                h3,
		H4:                                h4,
		H5:                                h5,
		H6:                                h6,
		WordCount:                         p.WordCount,
		InternalLinksOut:                  p.InternalLinksOut,
		ExternalLinksOut:                  p.ExternalLinksOut,
		ImagesCount:                       p.ImagesCount,
		ImagesNoAlt:                       p.ImagesNoAlt,
		Hreflang:                          hreflang,
		Lang:                              p.Lang,
		OGTitle:                           p.OGTitle,
		OGDescription:                     p.OGDescription,
		OGImage:                           p.OGImage,
		SchemaTypes:                       schemaTypes,
		PageCreatedAt:                     p.PageCreatedAt,
		PageModifiedAt:                    p.PageModifiedAt,
		PageModifiedSource:                modifiedSource,
		PageModifiedPrecision:             modifiedPrecision,
		PageModifiedProvenance:            p.PageModifiedProvenance,
		SitemapEligibilityState:           eligibilityState,
		SitemapEligibilityReason:          eligibilityReason,
		SitemapEligibilitySourceSessionID: p.SitemapEligibilitySourceSessionID,
		SitemapEligibilityPolicyJSON:      p.SitemapEligibilityPolicyJSON,
		SitemapEligibilityPolicyHash:      p.SitemapEligibilityPolicyHash,
		OutcomeSourceSessionID:            p.OutcomeSourceSessionID,
		SitemapObservationCohortID:        p.SitemapObservationCohortID,
		OutcomeObservedAt:                 outcomeObservedAt,
		OutcomeStatusCode:                 p.OutcomeStatusCode,
		OutcomeFinalStatusCode:            p.OutcomeFinalStatusCode,
		RequestedURL:                      p.RequestedURL,
		Headers:                           headers,
		RedirectChain:                     chain,
		BodySize:                          p.BodySize,
		FetchDurationMs:                   p.FetchDurationMs,
		ContentEncoding:                   p.ContentEncoding,
		XRobotsTag:                        p.XRobotsTag,
		Error:                             p.Error,
		Depth:                             p.Depth,
		FoundOn:                           p.FoundOn,
		PageRank:                          p.PageRank,
		BodyHTML:                          p.BodyHTML,
		BodyTruncated:                     p.BodyTruncated,
		CrawledAt:                         p.CrawledAt,
	}
}

func linkFromExport(sessionID string, l *exportLink) LinkRow {
	crawledAt := l.CrawledAt
	if crawledAt.IsZero() {
		crawledAt = time.Now()
	}
	return LinkRow{
		CrawlSessionID: sessionID,
		SourceURL:      l.SourceURL,
		TargetURL:      l.TargetURL,
		AnchorText:     l.AnchorText,
		Rel:            l.Rel,
		IsInternal:     l.IsInternal,
		Tag:            l.Tag,
		LinkLocation:   normalizeLinkLocation(l.LinkLocation),
		Landmark:       l.Landmark,
		XPath:          l.XPath,
		Depth:          l.Depth,
		DocumentIndex:  l.DocumentIndex,
		BlockSignature: l.BlockSignature,
		CrawledAt:      crawledAt,
	}
}
