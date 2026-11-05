<script>
  import { onMount } from 'svelte';
  import * as api from './api.js';
  import UploadForm from './UploadForm.svelte';
  import ItemRow from './ItemRow.svelte';

  let user = $state(null);
  let items = $state([]);
  let outage = $state(null);
  let loaded = $state(false);
  let error = $state('');
  let filter = $state('all');
  let now = $state(Math.floor(Date.now() / 1000));

  const FILTERS = [
    ['all', 'All'],
    ['pending', 'In progress'],
    ['done', 'Done'],
    ['failed', 'Failed'],
  ];
  const counts = $derived({
    all: items.length,
    pending: items.filter((i) => i.state === 'pending').length,
    done: items.filter((i) => i.state === 'done').length,
    failed: items.filter((i) => i.state === 'failed').length,
  });
  const shown = $derived(filter === 'all' ? items : items.filter((i) => i.state === filter));

  async function refresh() {
    try {
      const [list, st] = await Promise.all([api.listItems(), api.status()]);
      items = list;
      outage = st.outage ? st : null;
      error = '';
    } catch (e) {
      error = e.message;
    } finally {
      loaded = true;
      now = Math.floor(Date.now() / 1000);
    }
  }

  async function act(fn, item) {
    try {
      await fn(item.id);
    } catch (e) {
      error = e.message;
    }
    refresh();
  }

  async function retryAll() {
    try {
      await api.retryFailed();
      filter = 'pending';
    } catch (e) {
      error = e.message;
    }
    refresh();
  }

  function resumeIn(until) {
    const s = Math.max(0, Math.round((new Date(until).getTime() - Date.now()) / 1000));
    return s < 90 ? `${s}s` : `${Math.round(s / 60)} min`;
  }

  onMount(() => {
    api.me().then((u) => (user = u)).catch((e) => (error = e.message));
    refresh();
    const poll = setInterval(refresh, 3000);
    const tick = setInterval(() => (now = Math.floor(Date.now() / 1000)), 1000);
    return () => { clearInterval(poll); clearInterval(tick); };
  });
</script>

<main>
  <header>
    <h1>Debridge</h1>
    {#if user}<span class="user">{user.email}</span>{/if}
  </header>

  {#if error}
    <div class="banner" role="alert">
      {error}
      <button onclick={() => location.reload()}>Reload</button>
    </div>
  {/if}

  {#if outage}
    <div class="banner warn" role="status">
      <div>
        <strong>Paused:</strong> {outage.outage}
        <div class="sub">Resuming in {resumeIn(outage.pausedUntil)}. Items keep their retries while paused.</div>
      </div>
    </div>
  {/if}

  <UploadForm onadded={refresh} onerror={(e) => (error = e.message)} />

  <section class="card">
    <div class="tabs" role="tablist">
      {#each FILTERS as [key, label]}
        <button role="tab" aria-selected={filter === key} class:active={filter === key} onclick={() => (filter = key)}>
          {label} <span class="count">{counts[key]}</span>
        </button>
      {/each}
      {#if counts.failed > 0}
        <button class="retry-all" onclick={retryAll}>Retry all failed ({counts.failed})</button>
      {/if}
    </div>

    {#if !loaded}
      <p class="empty">Loading…</p>
    {:else if shown.length === 0}
      <p class="empty">{items.length ? 'Nothing here.' : 'No downloads yet. Add some above.'}</p>
    {/if}

    {#each shown as item (item.id)}
      <ItemRow
        {item}
        info={user ?? { maxRetries: 0 }}
        {now}
        onretry={(i) => act(api.retryItem, i)}
        ondelete={(i) => act(api.deleteItem, i)}
      />
    {/each}

    {#if user}
      <p class="footnote">
        Finished and failed items are removed after {user.retentionDays} days. Failed items stop retrying after {user.maxRetries} attempts.
      </p>
    {/if}
  </section>

  {#if user}
    <footer>Debridge {user.version === 'dev' ? 'dev' : `v${user.version}`}</footer>
  {/if}
</main>

<style>
  main { max-width: 820px; margin: 0 auto; padding: 1rem 1rem 3rem; display: grid; gap: 1rem; }
  header { display: flex; justify-content: space-between; align-items: baseline; gap: 1rem; }
  h1 { margin: 0; font-size: 1.5rem; }
  .user { color: var(--muted); font-size: 0.9rem; overflow-wrap: anywhere; }
  .card { background: var(--card); border: 1px solid var(--border); border-radius: 12px; padding: 0.5rem 1rem 1rem; }
  .banner { display: flex; justify-content: space-between; align-items: center; gap: 1rem; background: var(--danger-soft); color: var(--danger); border-radius: 10px; padding: 0.6rem 0.9rem; overflow-wrap: anywhere; }
  .banner.warn { background: var(--warn-soft); color: var(--warn); }
  .banner .sub { font-size: 0.85rem; opacity: 0.85; }
  .retry-all { margin-left: auto; font-size: 0.85rem; padding: 0.25rem 0.7rem; }
  .tabs { display: flex; gap: 0.25rem; flex-wrap: wrap; padding: 0.5rem 0; border-bottom: 1px solid var(--border); }
  .tabs button { border: 0; background: none; color: var(--muted); padding: 0.3rem 0.7rem; border-radius: 999px; }
  .tabs button.active { background: var(--accent-soft); color: var(--accent); font-weight: 600; }
  .count { opacity: 0.7; font-variant-numeric: tabular-nums; }
  .empty { color: var(--muted); text-align: center; padding: 1.5rem 0 0.5rem; }
  .footnote { color: var(--muted); font-size: 0.82rem; margin: 1rem 0 0; }
  footer { color: var(--muted); font-size: 0.78rem; text-align: center; }
</style>
