import { mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';

const api = vi.hoisted(() => ({ getSitemapAudit: vi.fn() }));
vi.mock('../../api.js', () => api);

import SitemapReport from './SitemapReport.svelte';

let component;

afterEach(() => {
  if (component) unmount(component);
  component = undefined;
  document.body.innerHTML = '';
  vi.clearAllMocks();
});

function summary(overrides = {}) {
  return {
    observation_trust: 'partial',
    reason: 'partial_traversal',
    source_session_id: 'source-1',
    fetched_at: '2026-12-08T10:00:00Z',
    valid_empty: false,
    attempted_documents: 3,
    succeeded_documents: 2,
    failed_documents: 1,
    observed_entries: 12,
    sitemap_total: 3,
    crawl_only_total: 2,
    non_present: 2,
    sitemap: { present: 1, missing_404_410: 1, redirect: 0, error: 0, not_crawled: 1 },
    crawl_only: { actionable_missing: 1, expected_exclusion: 1, legacy_unknown: 0 },
    lastmod_verdicts: {
      aligned: 1,
      sitemap_stale: 0,
      sitemap_ahead: 0,
      page_signal_missing: 0,
    },
    lastmod_classifications: { missing: 1, invalid: 0, future: 0 },
    attempted_coverage: 'partial',
    coverage_percent: null,
    ...overrides,
  };
}

describe('SitemapReport', () => {
  it('leads with trust and maps availability, crawl-only, and lastmod cards to exact filters', async () => {
    api.getSitemapAudit.mockResolvedValue(summary());
    const onnavigate = vi.fn();
    component = mount(SitemapReport, {
      target: document.body,
      props: { sessionId: 'sess-1', onnavigate },
    });

    await vi.waitFor(() => expect(document.querySelector('.sitemap-audit-card')).not.toBeNull());
    const text = document.querySelector('.sitemap-audit-report').textContent;
    expect(text.indexOf('Partial observation')).toBeLessThan(text.indexOf('Sitemap URL availability'));
    expect(text).toContain('Counts are observed lower bounds');
    expect(text).toContain('source-1');
    expect(text).toContain('2/3 succeeded; 1 failed');
    expect(text).not.toContain('%');

    const missing = [...document.querySelectorAll('.sitemap-audit-card')].find((card) =>
      card.textContent.includes('Missing (404/410)'),
    );
    missing.click();
    expect(onnavigate).toHaveBeenLastCalledWith('/sessions/sess-1/directives/audit', {
      universe: 'sitemap',
      category: 'missing_404_410',
    });

    const crawlOnly = [...document.querySelectorAll('.sitemap-audit-card')].find((card) =>
      card.textContent.includes('Actionable missing'),
    );
    crawlOnly.click();
    expect(onnavigate).toHaveBeenLastCalledWith('/sessions/sess-1/directives/audit', {
      universe: 'crawl_only',
      category: 'actionable_missing',
    });

    const lastmodCards = document.querySelectorAll('.sitemap-audit-cards')[2];
    const missingLastmod = [...lastmodCards.querySelectorAll('.sitemap-audit-card')].find((card) =>
      card.textContent.includes('Missing'),
    );
    missingLastmod.click();
    expect(onnavigate).toHaveBeenLastCalledWith('/sessions/sess-1/directives/audit', {
      universe: 'sitemap',
      classification: 'missing',
    });
  });

  it('makes valid-empty, unavailable, unknown, and running states explicit', async () => {
    const onnavigate = vi.fn();
    api.getSitemapAudit.mockResolvedValueOnce(
      summary({
        observation_trust: 'complete',
        reason: 'valid_empty',
        valid_empty: true,
        sitemap_total: 0,
        non_present: 0,
        sitemap: {},
        crawl_only: {},
        attempted_coverage: 'complete',
      }),
    );
    component = mount(SitemapReport, {
      target: document.body,
      props: { sessionId: 'sess-1', onnavigate },
    });
    await vi.waitFor(() => expect(document.body.textContent).toContain('Valid empty sitemap'));
    expect(document.body.textContent).toContain('Complete observation');
    expect(document.body.textContent).toContain('Complete same-cohort attempts');
    expect(document.body.textContent).not.toContain('0%');
    const zeroCard = [...document.querySelectorAll('.sitemap-audit-card')].find((card) =>
      card.textContent.includes('Not crawled'),
    );
    zeroCard.click();
    expect(onnavigate).toHaveBeenLastCalledWith('/sessions/sess-1/directives/audit', {
      universe: 'sitemap',
      category: 'not_crawled',
    });
    unmount(component);
    component = undefined;
    document.body.innerHTML = '';

    api.getSitemapAudit.mockResolvedValueOnce(summary({ observation_trust: 'unavailable' }));
    component = mount(SitemapReport, { target: document.body, props: { sessionId: 'sess-1' } });
    await vi.waitFor(() => expect(document.body.textContent).toContain('Observation unavailable'));
    unmount(component);
    component = undefined;
    document.body.innerHTML = '';

    api.getSitemapAudit.mockResolvedValueOnce(summary({ observation_trust: 'unknown', reason: 'legacy_unknown' }));
    component = mount(SitemapReport, { target: document.body, props: { sessionId: 'sess-1' } });
    await vi.waitFor(() => expect(document.body.textContent).toContain('Trust unknown'));
    unmount(component);
    component = undefined;
    document.body.innerHTML = '';

    api.getSitemapAudit.mockResolvedValueOnce(summary({ observation_trust: 'complete' }));
    component = mount(SitemapReport, {
      target: document.body,
      props: { sessionId: 'sess-1', isRunning: true },
    });
    await vi.waitFor(() => expect(document.body.textContent).toContain('Provisional; crawl running'));
    expect(document.body.textContent).toContain('Current counts and row outcomes are provisional');
  });

  it('shows a retryable error when the summary request fails', async () => {
    api.getSitemapAudit.mockRejectedValueOnce(new Error('offline')).mockResolvedValueOnce(summary());
    component = mount(SitemapReport, { target: document.body, props: { sessionId: 'sess-1' } });
    await vi.waitFor(() => expect(document.querySelector('[role="alert"]')?.textContent).toContain('offline'));
    document.querySelector('[role="alert"] button').click();
    await vi.waitFor(() => expect(document.querySelector('.sitemap-audit-card')).not.toBeNull());
    expect(api.getSitemapAudit).toHaveBeenCalledTimes(2);
  });
});
