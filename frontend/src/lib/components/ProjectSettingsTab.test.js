import { mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';

const api = vi.hoisted(() => ({
  cleanupProjectOrphan404s: vi.fn(),
  getProjectOrphan404CleanupPreview: vi.fn(),
  getProjectDeltaSettings: vi.fn(),
  getProjectPageRankRecomputeStatus: vi.fn(),
  getProjectPrimaryRequestPressureSettings: vi.fn(),
  updateProjectDeltaSettings: vi.fn(),
  updateProjectPrimaryRequestPressureSettings: vi.fn(),
}));

vi.mock('../api.js', () => api);

import ProjectSettingsTab from './ProjectSettingsTab.svelte';

let component;

const deltaSettings = {
  blocked_url_patterns: [],
  orphan_404_cleanup_days: 30,
  sitemap_refresh_failure_mode: 'skip',
  include_footer_links_in_pagerank: true,
  footer_selector_patterns: [],
};

const pressureSettings = {
  project_id: 'project-1',
  max_in_flight_per_origin: 2,
  minimum_start_interval_ms: 0,
  failure_window: 20,
  failure_trigger: 3,
  initial_cooldown_ms: 5000,
  maximum_cooldown_ms: 60000,
  recovery_successes: 5,
  updated_at: '0001-01-01T00:00:00Z',
};

afterEach(() => {
  if (component) unmount(component);
  component = undefined;
  document.body.innerHTML = '';
  vi.clearAllMocks();
});

function prepareAPI() {
  api.getProjectDeltaSettings.mockResolvedValue({ ...deltaSettings });
  api.getProjectPrimaryRequestPressureSettings.mockResolvedValue({ ...pressureSettings });
  api.getProjectPageRankRecomputeStatus.mockResolvedValue({ status: 'idle' });
  api.updateProjectPrimaryRequestPressureSettings.mockImplementation(async (_projectId, value) => ({
    ...value,
    updated_at: '2026-12-08T00:00:00Z',
  }));
}

describe('ProjectSettingsTab primary request pressure', () => {
  it('shows global defaults and saves numeric pressure settings for admins', async () => {
    prepareAPI();
    component = mount(ProjectSettingsTab, {
      target: document.body,
      props: { projectId: 'project-1', isAdmin: true, onerror: vi.fn() },
    });

    await vi.waitFor(() => expect(document.body.textContent).toContain('Using global defaults'));
    expect(document.body.textContent).toContain('Per-origin pressure');
    expect(document.body.textContent).toContain('Minimum start interval (ms)');

    const input = Array.from(document.querySelectorAll('.pressure-grid input')).find((node) =>
      node.closest('label')?.textContent.includes('Max in-flight per origin'),
    );
    input.value = '7';
    input.dispatchEvent(new Event('input', { bubbles: true }));
    document.querySelector('.pressure-actions button').click();

    await vi.waitFor(() => expect(api.updateProjectPrimaryRequestPressureSettings).toHaveBeenCalled());
    expect(api.updateProjectPrimaryRequestPressureSettings).toHaveBeenCalledWith(
      'project-1',
      expect.objectContaining({ max_in_flight_per_origin: 7 }),
    );
  });

  it('keeps pressure controls read-only for non-admins', async () => {
    prepareAPI();
    component = mount(ProjectSettingsTab, {
      target: document.body,
      props: { projectId: 'project-1', isAdmin: false, onerror: vi.fn() },
    });

    await vi.waitFor(() => expect(document.body.textContent).toContain('Per-origin pressure'));
    expect(Array.from(document.querySelectorAll('.pressure-grid input')).every((input) => input.disabled)).toBe(true);
    expect(document.querySelector('.pressure-actions button').disabled).toBe(true);
  });
});
