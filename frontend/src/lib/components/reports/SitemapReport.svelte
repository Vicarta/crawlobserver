<script>
  import { onMount } from 'svelte';
  import { fmtN } from '../../utils.js';
  import { t } from '../../i18n/index.svelte.js';
  import { getSitemapAudit } from '../../api.js';

  let { sessionId, isRunning = false, onnavigate } = $props();

  let audit = $state(null);
  let loading = $state(false);
  let error = $state('');

  const availabilityCards = [
    { key: 'present', label: 'report.sitemapAudit.present' },
    { key: 'missing_404_410', label: 'report.sitemapAudit.missing' },
    { key: 'redirect', label: 'report.sitemapAudit.redirect' },
    { key: 'error', label: 'report.sitemapAudit.error' },
    { key: 'not_crawled', label: 'report.sitemapAudit.notCrawled' },
  ];
  const crawlOnlyCards = [
    { key: 'actionable_missing', label: 'report.sitemapAudit.actionableMissing' },
    { key: 'expected_exclusion', label: 'report.sitemapAudit.expectedExclusions' },
    { key: 'legacy_unknown', label: 'report.sitemapAudit.legacyUnknown' },
  ];
  const lastmodCards = [
    { label: 'report.sitemapAudit.aligned', count: (data) => data?.lastmod_verdicts?.aligned, filters: { verdict: 'aligned' } },
    { label: 'report.sitemapAudit.sitemapStale', count: (data) => data?.lastmod_verdicts?.sitemap_stale, filters: { verdict: 'sitemap_stale' } },
    { label: 'report.sitemapAudit.sitemapAhead', count: (data) => data?.lastmod_verdicts?.sitemap_ahead, filters: { verdict: 'sitemap_ahead' } },
    { label: 'report.sitemapAudit.lastmodMissing', count: (data) => data?.lastmod_classifications?.missing, filters: { classification: 'missing' } },
    { label: 'report.sitemapAudit.invalid', count: (data) => data?.lastmod_classifications?.invalid, filters: { classification: 'invalid' } },
    { label: 'report.sitemapAudit.future', count: (data) => data?.lastmod_classifications?.future, filters: { classification: 'future' } },
    { label: 'report.sitemapAudit.pageDateUnavailable', count: (data) => data?.lastmod_verdicts?.page_signal_missing, filters: { verdict: 'page_signal_missing' } },
  ];

  const stateLabel = $derived(
    t(`report.sitemapAudit.trust.${isRunning ? 'provisional' : audit?.observation_trust || 'unknown'}`),
  );
  const stateTone = $derived(isRunning ? 'provisional' : audit?.observation_trust || 'unknown');

  function reasonLabel(reason) {
    if (!reason) return t('report.sitemapAudit.reasonUnknown');
    const key = `report.sitemapAudit.reason.${reason}`;
    const translated = t(key);
    return translated === key ? reason.replaceAll('_', ' ') : translated;
  }

  function formatDate(value) {
    if (!value) return t('common.none');
    const date = new Date(value);
    return Number.isNaN(date.valueOf()) ? value : date.toLocaleString();
  }

  async function load() {
    if (loading) return;
    loading = true;
    error = '';
    try {
      audit = await getSitemapAudit(sessionId);
    } catch (e) {
      error = e.message || t('report.sitemapAudit.loadFailed');
    } finally {
      loading = false;
    }
  }

  function openRows(universe, filters = {}) {
    onnavigate?.(`/sessions/${encodeURIComponent(sessionId)}/directives/audit`, {
      universe,
      ...filters,
    });
  }

  function openSitemapCategory(category) {
    openRows('sitemap', category ? { category } : {});
  }

  function openCrawlOnlyCategory(category) {
    openRows('crawl_only', { category });
  }

  onMount(() => {
    void load();
  });
</script>

{#if loading && !audit}
  <p class="text-muted" role="status">{t('report.sitemapAudit.loading')}</p>
{:else if error && !audit}
  <div class="sitemap-audit-error" role="alert">
    <span>{t('report.sitemapAudit.loadFailed', { error })}</span>
    <button class="btn btn-sm" onclick={load} disabled={loading}>{t('common.retry')}</button>
  </div>
{:else if audit}
  <div class="sitemap-audit-report">
    <section class="report-section" aria-labelledby="sitemap-audit-trust-title">
      <div class="sitemap-audit-trust">
        <span class="sitemap-audit-state" class:state-complete={stateTone === 'complete' && !isRunning} class:state-partial={stateTone === 'partial'} class:state-unavailable={stateTone === 'unavailable'} class:state-provisional={isRunning}>
          {stateLabel}
        </span>
        <h3 id="sitemap-audit-trust-title">{t('report.sitemapAudit.observation')}</h3>
      </div>
      <p class="sitemap-audit-description">
        {isRunning
          ? t('report.sitemapAudit.provisionalDescription')
          : t(`report.sitemapAudit.description.${audit.observation_trust || 'unknown'}`)}
      </p>
      <p class="sitemap-audit-reason">
        <strong>{t('report.sitemapAudit.reasonLabel')}:</strong> {reasonLabel(audit.reason)}
        {#if audit.valid_empty}
          <span class="sitemap-audit-inline-state">{t('report.sitemapAudit.validEmpty')}</span>
        {:else if audit.sitemap_total === 0 && audit.reason === 'no_roots'}
          <span class="sitemap-audit-inline-state">{t('report.sitemapAudit.noRoots')}</span>
        {:else if audit.sitemap_total === 0}
          <span class="sitemap-audit-inline-state">{t('report.sitemapAudit.zeroObserved')}</span>
        {/if}
      </p>
      <div class="sitemap-audit-meta">
        <span><strong>{t('report.sitemapAudit.sourceCohort')}:</strong> {audit.source_session_id || t('common.none')}</span>
        <span><strong>{t('report.sitemapAudit.fetchedAt')}:</strong> {formatDate(audit.fetched_at)}</span>
        <span><strong>{t('report.sitemapAudit.documents')}:</strong> {fmtN(audit.succeeded_documents || 0)}/{fmtN(audit.attempted_documents || 0)} {t('report.sitemapAudit.succeeded')}; {fmtN(audit.failed_documents || 0)} {t('report.sitemapAudit.failed')}</span>
        <span><strong>{t('report.sitemapAudit.observedEntries')}:</strong> {fmtN(audit.observed_entries || 0)}</span>
      </div>
      <p class="sitemap-audit-coverage">
        <strong>{t('report.sitemapAudit.attemptedCoverage')}:</strong>
        {#if audit.attempted_coverage === 'complete'}
          {t('report.sitemapAudit.coverageComplete')}
          {#if audit.coverage_percent != null} ({audit.coverage_percent}%){/if}
        {:else if audit.coverage_percent != null}
          {t('report.sitemapAudit.observedCoverage', { percent: audit.coverage_percent })}
        {:else}
          {t(`report.sitemapAudit.coverage.${audit.attempted_coverage || 'unknown'}`)}
        {/if}
      </p>
    </section>

    <section class="report-section" aria-labelledby="sitemap-audit-availability-title">
      <div class="sitemap-audit-section-heading">
        <h3 id="sitemap-audit-availability-title">{t('report.sitemapAudit.availability')}</h3>
        <span>{fmtN(audit.sitemap_total || 0)} {t('report.sitemapAudit.urls')}; {fmtN(audit.non_present || 0)} {t('report.sitemapAudit.nonPresent')}</span>
      </div>
      <div class="sitemap-audit-cards">
        {#each availabilityCards as card (card.key)}
          <button class="sitemap-audit-card" onclick={() => openSitemapCategory(card.key)}>
            <strong>{fmtN(audit.sitemap?.[card.key] || 0)}</strong>
            <span>{t(card.label)}</span>
          </button>
        {/each}
        <button class="sitemap-audit-card sitemap-audit-card-total" onclick={() => openSitemapCategory('')}>
          <strong>{fmtN(audit.sitemap_total || 0)}</strong>
          <span>{t('report.sitemapAudit.totalSitemapUrls')}</span>
        </button>
      </div>
    </section>

    <section class="report-section" aria-labelledby="sitemap-audit-crawl-only-title">
      <div class="sitemap-audit-section-heading">
        <h3 id="sitemap-audit-crawl-only-title">{t('report.sitemapAudit.crawlOnly')}</h3>
        <span>{fmtN(audit.crawl_only_total || 0)} {t('report.sitemapAudit.urls')}</span>
      </div>
      <div class="sitemap-audit-cards sitemap-audit-cards-compact">
        {#each crawlOnlyCards as card (card.key)}
          <button class="sitemap-audit-card" onclick={() => openCrawlOnlyCategory(card.key)}>
            <strong>{fmtN(audit.crawl_only?.[card.key] || 0)}</strong>
            <span>{t(card.label)}</span>
          </button>
        {/each}
      </div>
    </section>

    <section class="report-section" aria-labelledby="sitemap-audit-lastmod-title">
      <div class="sitemap-audit-section-heading">
        <h3 id="sitemap-audit-lastmod-title">{t('report.sitemapAudit.lastmod')}</h3>
        <span>{t('report.sitemapAudit.lastmodNote')}</span>
      </div>
      <div class="sitemap-audit-cards sitemap-audit-cards-compact">
        {#each lastmodCards as card (card.label)}
          <button class="sitemap-audit-card" onclick={() => openRows('sitemap', card.filters)}>
            <strong>{fmtN(card.count(audit) || 0)}</strong>
            <span>{t(card.label)}</span>
          </button>
        {/each}
      </div>
    </section>
  </div>
{/if}
