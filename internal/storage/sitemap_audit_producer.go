package storage

import (
	"strings"
	"time"

	"github.com/SEObserver/crawlobserver/internal/fetcher"
	"github.com/SEObserver/crawlobserver/internal/normalizer"
)

// SitemapAuditFromObservation converts the fetcher's raw traversal into the
// durable session summary and one evidence row per URL element.
func SitemapAuditFromObservation(sessionID string, roots []string, observed fetcher.SitemapObservation) (SitemapObservationRow, []SitemapURLEvidenceRow) {
	fetchedAt := observed.FetchedAt
	if fetchedAt.IsZero() {
		fetchedAt = observed.StartedAt
	}
	if fetchedAt.IsZero() {
		fetchedAt = time.Now().UTC()
	}

	trust := SitemapObservationUnavailable
	switch observed.Trust {
	case fetcher.SitemapTrustComplete:
		trust = SitemapObservationComplete
	case fetcher.SitemapTrustPartial:
		trust = SitemapObservationPartial
	case fetcher.SitemapTrustUnavailable:
		trust = SitemapObservationUnavailable
	}

	startedAt := observed.StartedAt
	if startedAt.IsZero() {
		startedAt = fetchedAt
	}
	finishedAt := observed.FinishedAt
	if finishedAt.IsZero() {
		finishedAt = fetchedAt
	}
	row := SitemapObservationRow{
		CrawlSessionID:     sessionID,
		SourceSessionID:    sessionID,
		Trust:              trust,
		ValidEmpty:         observed.ValidEmpty,
		RootSitemapURLs:    append([]string(nil), roots...),
		AttemptedDocuments: uint32(len(observed.AttemptedURLs)),
		ObservedEntries:    0,
		StartedAt:          &startedAt,
		FetchedAt:          fetchedAt,
		FinishedAt:         &finishedAt,
		PersistenceStatus:  "stored",
		SchemaVersion:      1,
	}
	if len(roots) == 0 {
		row.Trust = SitemapObservationUnavailable
		row.ReasonCode = string(fetcher.SitemapFailureNoRoots)
		row.ReasonDetail = "no sitemap URLs were available"
	} else if observed.Failure != nil {
		row.ReasonCode = string(observed.Failure.Kind)
		row.ReasonDetail = observed.Failure.Message
	} else if observed.ValidEmpty {
		row.ReasonCode = "valid_empty"
	} else {
		row.ReasonCode = "complete"
	}

	var evidence []SitemapURLEvidenceRow
	uniqueIdentities := make(map[string]struct{})
	for _, entry := range observed.Entries {
		if entry.Complete {
			row.SucceededDocuments++
		}
		for index, item := range entry.URLs {
			evidenceRow := sitemapEvidenceRow(sessionID, entry.URL, uint32(index), item, fetchedAt)
			evidence = append(evidence, evidenceRow)
			row.ObservedEntries++
			uniqueIdentities[evidenceRow.IdentityKey] = struct{}{}
		}
	}
	if row.AttemptedDocuments > row.SucceededDocuments {
		row.FailedDocuments = row.AttemptedDocuments - row.SucceededDocuments
	}
	row.ObservedIdentities = uint64(len(uniqueIdentities))
	return row, evidence
}

func sitemapEvidenceRow(sessionID, sourceURL string, index uint32, item fetcher.SitemapURL, recordedAt time.Time) SitemapURLEvidenceRow {
	decodedLoc := item.DecodedLoc
	if decodedLoc == "" {
		decodedLoc = item.Loc
	}
	comparisonLoc := strings.TrimSpace(decodedLoc)
	identity := normalizer.BuildSitemapURLIdentityWithPresence(decodedLoc, item.LexicalLoc, item.HasLocElement)
	row := SitemapURLEvidenceRow{
		CrawlSessionID:     sessionID,
		SourceSessionID:    sessionID,
		IdentityKind:       SitemapIdentityKind(identity.Kind),
		IdentityKey:        identity.Key,
		SourceSitemapURL:   sourceURL,
		EntryIndex:         index,
		HasLocElement:      item.HasLocElement,
		LexicalLoc:         item.LexicalLoc,
		DecodedLoc:         decodedLoc,
		ComparisonLoc:      comparisonLoc,
		MatchProvenance:    SitemapMatchProvenance(identity.Provenance),
		NormalizedURL:      identity.NormalizedURL,
		NormalizationError: identity.InvalidReason,
		HasLastModElement:  item.HasLastModElement,
		LexicalLastMod:     item.LexicalLastMod,
		ChangeFreq:         item.ChangeFreq,
		Priority:           item.Priority,
		RecordedAt:         recordedAt,
		SchemaVersion:      1,
	}
	if !item.HasLocElement {
		row.NormalizationError = "missing_loc_element"
	} else if comparisonLoc == "" {
		row.NormalizationError = "empty_loc"
	}

	decodedLastMod := item.DecodedLastMod
	if decodedLastMod == "" {
		decodedLastMod = item.LastMod
	}
	row.DecodedLastMod = decodedLastMod
	row.ComparisonLastMod = strings.TrimSpace(decodedLastMod)
	switch {
	case !item.HasLastModElement || row.ComparisonLastMod == "":
		row.LastModClassification = SitemapLastModMissing
	default:
		parsed, err := fetcher.ParseSitemapLastMod(row.ComparisonLastMod)
		if err != nil {
			row.LastModClassification = SitemapLastModInvalid
		} else if parsed.Time.After(recordedAt) {
			row.LastModClassification = SitemapLastModFuture
		} else if parsed.DateOnly {
			row.LastModClassification = SitemapLastModValidDate
		} else {
			row.LastModClassification = SitemapLastModValidDateTime
		}
	}
	return row
}
