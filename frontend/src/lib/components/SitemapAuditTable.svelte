<script>
  import { onMount, untrack } from 'svelte';
  import { buildApiPath, getSitemapAuditRows } from '../api.js';
  import { downloadCSV } from '../utils.js';
  import { t } from '../i18n/index.svelte.js';
  import UrlActions from './UrlActions.svelte';
  import ExportDropdown from './ExportDropdown.svelte';

  let {
    sessionId,
    initialFilters = {},
    initialOffset = 0,
    onpushurl,
    onnavigate,
    onerror,
  } = $props();

  const PAGE_SIZE = 100;
  const SITEMAP_CATEGORIES = ['present', 'missing_404_410', 'redirect', 'error', 'not_crawled'];
  const CRAWL_ONLY_CATEGORIES = ['actionable_missing', 'expected_exclusion', 'legacy_unknown'];
  const VERDICTS = [
    'aligned',
    'sitemap_stale',
    'sitemap_ahead',
    'page_signal_missing',
    'not_comparable',
    'future',
  ];
  const CLASSIFICATIONS = ['missing', 'invalid', 'valid_date', 'valid_datetime', 'future', 'conflicting'];
  const CSV_HEADERS = [
    'Universe',
    'URL',
    'Identity',
    'Sitemap Sources',
    'Lexical URL',
    'Decoded URL',
    'Match Provenance',
    'Category',
    'Page Type',
    'Indexable',
    'Canonical URL',
    'Canonical Is Self',
    'Disposition',
    'Eligibility Reason',
    'Eligibility Source Session',
    'Eligibility Policy Hash',
    'Status',
    'Final Status',
    'Final URL',
    'Reason',
    'Lineage',
    'Outcome Source Session',
    'Outcome Observed At',
    'Lexical Lastmod',
    'Decoded Lastmod',
    'Lastmod Classification',
    'Lastmod Verdict',
    'Page Modified At',
    'Page Modified Source',
    'Page Modified Precision',
    'Date Delta Value',
    'Date Delta Unit',
  ];

  const restored = untrack(() => ({ filters: { ...initialFilters }, offset: initialOffset }));
  let universe = $state(restored.filters.universe === 'crawl_only' ? 'crawl_only' : 'sitemap');
  let category = $state(restored.filters.category || '');
  let source = $state(restored.filters.source || '');
  let query = $state(restored.filters.q || '');
  let verdict = $state(restored.filters.verdict || '');
  let classification = $state(restored.filters.classification || '');
  let lineage = $state(restored.filters.lineage || '');
  let status = $state(restored.filters.status || '');
  let sort = $state(restored.filters.sort === 'category' ? 'category' : 'url');
  let direction = $state(restored.filters.direction === 'desc' ? 'desc' : 'asc');
  let rows = $state([]);
  let total = $state(0);
  let offset = $state(Number(restored.offset) || 0);
  let loading = $state(false);
  let exporting = $state(false);
  let error = $state('');

  const categories = $derived(universe === 'sitemap' ? SITEMAP_CATEGORIES : CRAWL_ONLY_CATEGORIES);
  const apiPath = $derived(
    buildApiPath(`/sessions/${encodeURIComponent(sessionId)}/sitemap-audit/rows`, {
      ...activeFilters(),
      limit: PAGE_SIZE,
      offset: 0,
    }),
  );

  function activeFilters() {
    return {
      universe,
      category,
      source: universe === 'sitemap' ? source : '',
      q: query,
      verdict,
      classification,
      lineage,
      status,
      sort,
      direction,
    };
  }

  function updateURL(nextOffset = offset) {
    onpushurl?.(
      `/sessions/${encodeURIComponent(sessionId)}/directives/audit`,
      activeFilters(),
      nextOffset,
    );
  }

  async function load(nextOffset = 0) {
    if (loading) return;
    loading = true;
    error = '';
    try {
      const data = await getSitemapAuditRows(sessionId, {
        ...activeFilters(),
        limit: PAGE_SIZE,
        offset: nextOffset,
      });
      rows = data?.rows || [];
      total = data?.total || 0;
      offset = data?.offset ?? nextOffset;
      updateURL(offset);
    } catch (e) {
      error = e.message || t('sitemapAuditTable.loadFailed');
      onerror?.(error);
    } finally {
      loading = false;
    }
  }

  function applyFilters() {
    load(0);
  }

  function setUniverse(nextUniverse) {
    if (universe === nextUniverse) return;
    universe = nextUniverse;
    category = '';
    if (nextUniverse === 'crawl_only') {
      source = '';
      verdict = '';
      classification = '';
    }
    load(0);
  }

  function setSort(nextSort) {
    sort = nextSort;
    load(0);
  }

  function setDirection(nextDirection) {
    direction = nextDirection;
    load(0);
  }

  function clearFilters() {
    category = '';
    source = '';
    query = '';
    verdict = '';
    classification = '';
    lineage = '';
    status = '';
    sort = 'url';
    direction = 'asc';
    load(0);
  }

  function rowURL(row) {
    return row.url || row.decoded_loc || '';
  }

  function openPageDetail(event, row) {
    const url = rowURL(row);
    if (!url) return;
    event.preventDefault();
    onnavigate?.(`/sessions/${encodeURIComponent(sessionId)}/url/${encodeURIComponent(url)}`);
  }

  function formatDate(value) {
    if (!value) return t('common.none');
    const date = new Date(value);
    return Number.isNaN(date.valueOf()) ? value : date.toLocaleString();
  }

  function exportRow(row, exportUniverse) {
    return {
      universe: exportUniverse,
      url: row.url,
      identity: row.identity,
      sitemap_sources: row.sitemap_sources?.join('; '),
      lexical_loc: row.lexical_loc,
      decoded_loc: row.decoded_loc,
      match_provenance: row.match_provenance,
      category: row.category,
      page_type: row.page_type,
      indexable: row.indexable,
      canonical_url: row.canonical_url,
      canonical_is_self: row.canonical_is_self,
      disposition: row.disposition,
      eligibility_reason: row.eligibility_reason || (exportUniverse === 'crawl_only' ? row.reason : ''),
      eligibility_source_session_id: row.eligibility_source_session_id,
      eligibility_policy_hash: row.eligibility_policy_hash,
      status: row.status,
      final_status: row.final_status,
      final_url: row.final_url,
      reason: row.reason,
      lineage: row.lineage,
      outcome_source_session_id: row.outcome_source_session_id,
      outcome_observed_at: row.outcome_observed_at,
      lexical_lastmod: row.lexical_lastmod,
      decoded_lastmod: row.decoded_lastmod,
      lastmod_classification: row.lastmod?.classification,
      lastmod_verdict: row.lastmod?.verdict,
      page_modified_at: row.page_modified_at,
      page_modified_source: row.page_modified_source,
      page_modified_precision: row.page_modified_precision,
      delta_value: row.lastmod?.delta_value,
      delta_unit: row.lastmod?.delta_unit,
    };
  }

  async function exportCSV() {
    if (exporting) return;
    exporting = true;
    const filters = activeFilters();
    const exportSession = sessionId;
    try {
      let allRows = [];
      let nextOffset = 0;
      let exportTotal = null;
      while (exportTotal === null || nextOffset < exportTotal) {
        const data = await getSitemapAuditRows(exportSession, {
          ...filters,
          limit: 1000,
          offset: nextOffset,
        });
        const batch = data?.rows || [];
        const batchTotal = data?.total ?? 0;
        if (exportTotal !== null && batchTotal !== exportTotal) break;
        exportTotal = batchTotal;
        if (batch.length === 0) break;
        allRows = allRows.concat(batch);
        nextOffset += batch.length;
      }
      if (allRows.length !== exportTotal) {
        throw new Error(t('sitemapAuditTable.exportIncomplete', { expected: exportTotal, actual: allRows.length }));
      }
      downloadCSV(
        `sitemap-audit-${filters.universe}.csv`,
        CSV_HEADERS,
        [
          'universe',
          'url',
          'identity',
          'sitemap_sources',
          'lexical_loc',
          'decoded_loc',
          'match_provenance',
          'category',
          'page_type',
          'indexable',
          'canonical_url',
          'canonical_is_self',
          'disposition',
          'eligibility_reason',
          'eligibility_source_session_id',
          'eligibility_policy_hash',
          'status',
          'final_status',
          'final_url',
          'reason',
          'lineage',
          'outcome_source_session_id',
          'outcome_observed_at',
          'lexical_lastmod',
          'decoded_lastmod',
          'lastmod_classification',
          'lastmod_verdict',
          'page_modified_at',
          'page_modified_source',
          'page_modified_precision',
          'delta_value',
          'delta_unit',
        ],
        allRows.map((row) => exportRow(row, filters.universe)),
      );
    } catch (e) {
      error = e.message || t('sitemapAuditTable.exportFailed');
      onerror?.(error);
    } finally {
      exporting = false;
    }
  }

  onMount(() => {
    void load(offset);
  });
</script>

<section class="sitemap-audit-table" aria-label={t('sitemapAuditTable.title')}>
  <div class="sitemap-audit-table-heading">
    <h3>{t('sitemapAuditTable.title')}</h3>
    <ExportDropdown onexportcsv={exportCSV} {exporting} {apiPath} disabled={loading || total === 0} />
  </div>

  <div class="sitemap-audit-universe" role="group" aria-label={t('sitemapAuditTable.universe')}>
    <button class:active={universe === 'sitemap'} onclick={() => setUniverse('sitemap')}>
      {t('sitemapAuditTable.sitemapUniverse')}
    </button>
    <button class:active={universe === 'crawl_only'} onclick={() => setUniverse('crawl_only')}>
      {t('sitemapAuditTable.crawlOnlyUniverse')}
    </button>
  </div>

  <form class="sitemap-audit-filters" onsubmit={(event) => { event.preventDefault(); applyFilters(); }}>
    <label>
      <span>{t('common.search')}</span>
      <input bind:value={query} type="search" placeholder={t('sitemapAuditTable.searchPlaceholder')} />
    </label>
    <label>
      <span>{t('sitemapAuditTable.category')}</span>
      <select bind:value={category}>
        <option value="">{t('sitemapAuditTable.allCategories')}</option>
        {#each categories as item (item)}
          <option value={item}>{t(`sitemapAuditTable.category.${item}`)}</option>
        {/each}
      </select>
    </label>
    <label>
      <span>{t('sitemapAuditTable.sourceSitemap')}</span>
      <input bind:value={source} disabled={universe !== 'sitemap'} type="text" placeholder="https://example.test/sitemap.xml" />
    </label>
    <label>
      <span>{t('sitemapAuditTable.status')}</span>
      <input bind:value={status} type="number" min="100" max="599" inputmode="numeric" />
    </label>
    <label>
      <span>{t('sitemapAuditTable.lastmodVerdict')}</span>
      <select bind:value={verdict} disabled={universe !== 'sitemap'}>
        <option value="">{t('sitemapAuditTable.allVerdicts')}</option>
        {#each VERDICTS as item (item)}
          <option value={item}>{t(`sitemapAuditTable.verdict.${item}`)}</option>
        {/each}
      </select>
    </label>
    <label>
      <span>{t('sitemapAuditTable.lastmodClassification')}</span>
      <select bind:value={classification} disabled={universe !== 'sitemap'}>
        <option value="">{t('sitemapAuditTable.allClassifications')}</option>
        {#each CLASSIFICATIONS as item (item)}
          <option value={item}>{t(`sitemapAuditTable.classification.${item}`)}</option>
        {/each}
      </select>
    </label>
    <label>
      <span>{t('sitemapAuditTable.lineage')}</span>
      <select bind:value={lineage}>
        <option value="">{t('sitemapAuditTable.allLineages')}</option>
        <option value="same_cohort">{t('sitemapAuditTable.lineage.same_cohort')}</option>
        <option value="prior_cohort">{t('sitemapAuditTable.lineage.prior_cohort')}</option>
        <option value="unknown">{t('sitemapAuditTable.lineage.unknown')}</option>
      </select>
    </label>
    <label>
      <span>{t('sitemapAuditTable.sort')}</span>
      <select value={sort} onchange={(event) => setSort(event.currentTarget.value)}>
        <option value="url">{t('sitemapAuditTable.sortURL')}</option>
        <option value="category">{t('sitemapAuditTable.sortCategory')}</option>
      </select>
    </label>
    <label>
      <span>{t('sitemapAuditTable.direction')}</span>
      <select value={direction} onchange={(event) => setDirection(event.currentTarget.value)}>
        <option value="asc">{t('sitemapAuditTable.ascending')}</option>
        <option value="desc">{t('sitemapAuditTable.descending')}</option>
      </select>
    </label>
    <div class="sitemap-audit-filter-actions">
      <button class="btn btn-sm" type="submit">{t('common.filter')}</button>
      <button class="btn btn-sm btn-secondary" type="button" onclick={clearFilters}>
        {t('common.clearFilters')}
      </button>
    </div>
  </form>

  <div class="sitemap-audit-table-status" aria-live="polite">
    {#if loading}
      <span>{t('common.loading')}</span>
    {:else}
      <span>{t('sitemapAuditTable.rowsCount', { count: total })}</span>
    {/if}
    {#if error}
      <span class="sitemap-audit-table-error" role="alert">{error}</span>
      <button class="btn btn-sm" onclick={() => load(offset)} disabled={loading}>{t('common.retry')}</button>
    {/if}
  </div>

  {#if !loading && rows.length === 0}
    <p class="text-muted">{t('sitemapAuditTable.empty')}</p>
  {:else if rows.length > 0}
    <div class="data-table-wrap">
      <table class="data-table-resizable sitemap-audit-data-table">
        <thead>
          <tr>
            <th>{t('common.url')}</th>
            <th>{t('sitemapAuditTable.category')}</th>
            <th>{t('sitemapAuditTable.sources')}</th>
            <th>{t('sitemapAuditTable.statusAndFinal')}</th>
            <th>{t('sitemapAuditTable.eligibility')}</th>
            <th>{t('sitemapAuditTable.lastmod')}</th>
            <th>{t('sitemapAuditTable.pageDate')}</th>
            <th>{t('sitemapAuditTable.lineage')}</th>
          </tr>
        </thead>
        <tbody>
          {#each rows as row (row.identity)}
            {@const url = rowURL(row)}
            <tr>
              <td class="sitemap-audit-url-cell">
                {#if url}
                  <a href={`/sessions/${sessionId}/url/${encodeURIComponent(url)}`} onclick={(event) => openPageDetail(event, row)}>{url}</a>
                  <UrlActions {url} />
                {:else}
                  <span>{row.identity || t('common.none')}</span>
                {/if}
                {#if row.identity && row.identity !== url}<small>{row.identity}</small>{/if}
                {#if row.lexical_loc}<small>{t('sitemapAuditTable.raw')}: {row.lexical_loc}</small>{/if}
                {#if row.decoded_loc && row.decoded_loc !== row.lexical_loc}<small>{t('sitemapAuditTable.decoded')}: {row.decoded_loc}</small>{/if}
                {#if row.match_provenance}<small>{t('sitemapAuditTable.match')}: {row.match_provenance}</small>{/if}
              </td>
              <td>
                <strong>{t(`sitemapAuditTable.category.${row.category}`)}</strong>
                {#if row.page_type}<small>{row.page_type}</small>{/if}
                {#if row.indexable != null}<small>{t('sitemapAuditTable.indexable')}: {row.indexable ? t('common.yes') : t('common.no')}</small>{/if}
                {#if row.canonical_url}<small>{t('sitemapAuditTable.canonical')}: {row.canonical_url}</small>{/if}
                {#if row.canonical_is_self != null}<small>{t('sitemapAuditTable.canonicalSelf')}: {row.canonical_is_self ? t('common.yes') : t('common.no')}</small>{/if}
              </td>
              <td>
                {#if row.sitemap_sources?.length}
                  {#each row.sitemap_sources as sitemapSource (sitemapSource)}<small>{sitemapSource}</small>{/each}
                {:else}
                  <small>{row.eligibility_source_session_id || t('common.none')}</small>
                {/if}
              </td>
              <td>
                <small>{t('common.status')}: {row.status ?? t('common.none')}</small>
                <small>{t('sitemapAuditTable.finalStatus')}: {row.final_status ?? t('common.none')}</small>
                {#if row.final_url}<small>{t('sitemapAuditTable.finalURL')}: {row.final_url}</small>{/if}
                {#if universe === 'sitemap' && row.reason}<small>{t('sitemapAuditTable.reason')}: {row.reason}</small>{/if}
              </td>
              <td>
                {#if row.disposition}<small>{t('sitemapAuditTable.disposition')}: {row.disposition}</small>{/if}
                {#if universe === 'crawl_only' && (row.eligibility_reason || row.reason)}<small>{t('sitemapAuditTable.reason')}: {row.eligibility_reason || row.reason}</small>{/if}
                {#if row.eligibility_policy_hash}<small>{t('sitemapAuditTable.policy')}: {row.eligibility_policy_hash}</small>{/if}
                {#if row.eligibility_source_session_id}<small>{t('sitemapAuditTable.eligibilitySource')}: {row.eligibility_source_session_id}</small>{/if}
              </td>
              <td>
                {#if row.lastmod}
                  <small>{t('sitemapAuditTable.classification')}: {t(`sitemapAuditTable.classification.${row.lastmod.classification}`)}</small>
                  <small>{t('sitemapAuditTable.verdict')}: {t(`sitemapAuditTable.verdict.${row.lastmod.verdict}`)}</small>
                  {#if row.lexical_lastmod}<small>{t('sitemapAuditTable.raw')}: {row.lexical_lastmod}</small>{/if}
                  {#if row.decoded_lastmod && row.decoded_lastmod !== row.lexical_lastmod}<small>{t('sitemapAuditTable.decoded')}: {row.decoded_lastmod}</small>{/if}
                {:else}
                  <small>{t('common.none')}</small>
                {/if}
              </td>
              <td>
                <small>{row.page_modified_at ? formatDate(row.page_modified_at) : t('common.none')}</small>
                {#if row.page_modified_source}<small>{row.page_modified_source}</small>{/if}
                {#if row.page_modified_precision}<small>{row.page_modified_precision}</small>{/if}
                {#if row.lastmod?.delta_value != null}<small>{row.lastmod.delta_value} {row.lastmod.delta_unit}</small>{/if}
              </td>
              <td>
                <strong>{t(`sitemapAuditTable.lineage.${row.lineage}`)}</strong>
                {#if row.outcome_source_session_id}<small>{row.outcome_source_session_id}</small>{/if}
                {#if row.outcome_observed_at}<small>{formatDate(row.outcome_observed_at)}</small>{/if}
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
    {#if total > PAGE_SIZE}
      <div class="pagination">
        <button class="btn btn-sm" onclick={() => load(Math.max(0, offset - PAGE_SIZE))} disabled={offset === 0 || loading}>{t('common.previous')}</button>
        <span class="pagination-info">{offset + 1}–{offset + rows.length} / {total}</span>
        <button class="btn btn-sm" onclick={() => load(offset + PAGE_SIZE)} disabled={offset + rows.length >= total || loading}>{t('common.next')}</button>
      </div>
    {/if}
  {/if}
</section>
