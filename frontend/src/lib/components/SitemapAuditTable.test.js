import { mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';

const api = vi.hoisted(() => ({
  buildApiPath: vi.fn((path, params) => `${path}?${new URLSearchParams(params)}`),
  getSitemapAuditRows: vi.fn(),
  getServerInfo: vi.fn(),
}));
const utils = vi.hoisted(() => ({ downloadCSV: vi.fn(), copyToClipboard: vi.fn() }));
vi.mock('../api.js', () => api);
vi.mock('../utils.js', async (importOriginal) => ({ ...(await importOriginal()), ...utils }));

import SitemapAuditTable from './SitemapAuditTable.svelte';

let component;

afterEach(() => {
  if (component) unmount(component);
  component = undefined;
  document.body.innerHTML = '';
  vi.clearAllMocks();
});

function row(index = 1) {
  return {
    identity: `https://example.test/page-${index}`,
    url: `https://example.test/page-${index}`,
    category: 'missing_404_410',
    sitemap_sources: ['https://example.test/sitemap.xml'],
    lexical_loc: `https://example.test/page-${index}`,
    decoded_loc: `https://example.test/page-${index}`,
    match_provenance: 'exact',
    status: 404,
    final_status: 404,
    final_url: `https://example.test/page-${index}`,
    reason: 'http_status',
    lineage: 'same_cohort',
    outcome_source_session_id: 'source-1',
    outcome_observed_at: '2026-12-08T10:00:00Z',
    lexical_lastmod: '2026-12-01',
    decoded_lastmod: '2026-12-01',
    lastmod: { classification: 'valid_date', verdict: 'not_comparable', delta_value: null, delta_unit: null },
  };
}

describe('SitemapAuditTable', () => {
  it('restores a deep-linked server filter and opens matching URLs in Page Detail', async () => {
    api.getSitemapAuditRows.mockResolvedValue({ rows: [row()], total: 1, limit: 100, offset: 0 });
    const onpushurl = vi.fn();
    const onnavigate = vi.fn();
    component = mount(SitemapAuditTable, {
      target: document.body,
      props: {
        sessionId: 'sess-1',
        initialFilters: { universe: 'sitemap', category: 'missing_404_410', lineage: 'same_cohort' },
        initialOffset: 0,
        onpushurl,
        onnavigate,
      },
    });

    await vi.waitFor(() => expect(document.querySelector('.sitemap-audit-data-table tbody tr')).not.toBeNull());
    expect(api.getSitemapAuditRows).toHaveBeenCalledWith(
      'sess-1',
      expect.objectContaining({
        universe: 'sitemap',
        category: 'missing_404_410',
        lineage: 'same_cohort',
        limit: 100,
        offset: 0,
      }),
    );
    expect(document.querySelector('.sitemap-audit-data-table').textContent).toContain('http_status');
    document.querySelector('.sitemap-audit-url-cell > a').click();
    expect(onnavigate).toHaveBeenCalledWith(
      '/sessions/sess-1/url/https%3A%2F%2Fexample.test%2Fpage-1',
    );
    expect(onpushurl).toHaveBeenCalledWith(
      '/sessions/sess-1/directives/audit',
      expect.objectContaining({ category: 'missing_404_410', lineage: 'same_cohort' }),
      0,
    );
  });

  it('applies search and category filters on the server, then paginates with stable sorting', async () => {
    api.getSitemapAuditRows.mockResolvedValue({ rows: [row()], total: 250, limit: 100, offset: 0 });
    component = mount(SitemapAuditTable, { target: document.body, props: { sessionId: 'sess-1' } });
    await vi.waitFor(() => expect(api.getSitemapAuditRows).toHaveBeenCalledTimes(1));

    const search = document.querySelector('input[type="search"]');
    search.value = 'page 1';
    search.dispatchEvent(new Event('input', { bubbles: true }));
    const category = document.querySelector('.sitemap-audit-filters select');
    category.value = 'missing_404_410';
    category.dispatchEvent(new Event('change', { bubbles: true }));
    document.querySelector('.sitemap-audit-filters').requestSubmit();
    await vi.waitFor(() => expect(api.getSitemapAuditRows).toHaveBeenCalledTimes(2));
    await vi.waitFor(() => expect(document.querySelector('.sitemap-audit-table-status').textContent).not.toContain('Loading'));
    expect(api.getSitemapAuditRows.mock.calls[1][1]).toMatchObject({
      q: 'page 1',
      category: 'missing_404_410',
      sort: 'url',
      direction: 'asc',
      offset: 0,
    });

    const sort = [...document.querySelectorAll('.sitemap-audit-filters select')].find((select) =>
      [...select.options].some((option) => option.value === 'category'),
    );
    sort.value = 'category';
    sort.dispatchEvent(new Event('change', { bubbles: true }));
    await vi.waitFor(() => expect(api.getSitemapAuditRows).toHaveBeenCalledTimes(3));
    expect(api.getSitemapAuditRows.mock.calls[2][1]).toMatchObject({ sort: 'category', offset: 0 });
    await vi.waitFor(() => expect(document.querySelector('.sitemap-audit-table-status').textContent).not.toContain('Loading'));

    document.querySelector('.pagination button:last-child').click();
    await vi.waitFor(() => expect(api.getSitemapAuditRows).toHaveBeenCalledTimes(4));
    expect(api.getSitemapAuditRows.mock.calls[3][1]).toMatchObject({ sort: 'category', offset: 100 });
  });

  it('exports every server-filtered row across pages, including date delta fields', async () => {
    api.getSitemapAuditRows.mockImplementation((_sessionId, filters) => {
      if (filters.offset === 100) {
        return Promise.resolve({ rows: [row(101)], total: 101, limit: 100, offset: 100 });
      }
      return Promise.resolve({
        rows: Array.from({ length: 100 }, (_, index) => row(index + 1)),
        total: 101,
        limit: 100,
        offset: 0,
      });
    });
    component = mount(SitemapAuditTable, {
      target: document.body,
      props: { sessionId: 'sess-1', initialFilters: { universe: 'sitemap', verdict: 'sitemap_stale' } },
    });
    await vi.waitFor(() => expect(document.querySelector('.export-toggle')?.disabled).toBe(false));

    document.querySelector('.export-toggle').click();
    await vi.waitFor(() => expect(document.querySelector('.export-menu-item')).not.toBeNull());
    document.querySelector('.export-menu-item').click();
    await vi.waitFor(() => expect(utils.downloadCSV).toHaveBeenCalledOnce());

    const [filename, headers, keys, exportedRows] = utils.downloadCSV.mock.calls[0];
    expect(filename).toBe('sitemap-audit-sitemap.csv');
    expect(headers).toContain('Date Delta Value');
    expect(headers).toContain('Date Delta Unit');
    expect(keys).toContain('delta_value');
    expect(exportedRows).toHaveLength(101);
    expect(exportedRows[100]).toMatchObject({
      url: 'https://example.test/page-101',
      lastmod_verdict: 'not_comparable',
    });
    expect(api.getSitemapAuditRows).toHaveBeenCalledWith(
      'sess-1',
      expect.objectContaining({ verdict: 'sitemap_stale', limit: 1000, offset: 100 }),
    );
  });

  it('drops sitemap-only filters when switching to crawled pages', async () => {
    api.getSitemapAuditRows.mockResolvedValue({ rows: [row()], total: 1, limit: 100, offset: 0 });
    component = mount(SitemapAuditTable, {
      target: document.body,
      props: {
        sessionId: 'sess-1',
        initialFilters: { universe: 'sitemap', source: 'https://example.test/sitemap.xml', verdict: 'aligned' },
      },
    });
    await vi.waitFor(() => expect(document.querySelector('.sitemap-audit-data-table tbody tr')).not.toBeNull());
    const toggle = [...document.querySelectorAll('button')].find((button) => button.textContent.includes('Crawl-only'));
    expect(toggle).toBeDefined();
    toggle.click();
    await vi.waitFor(() => expect(api.getSitemapAuditRows).toHaveBeenCalledWith(
      'sess-1', expect.objectContaining({ universe: 'crawl_only', source: '', verdict: '' }),
    ));
  });
});
