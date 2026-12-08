<script>
  let { item, info, now, onretry, onresend, ondelete } = $props();

  const KIND = {
    magnet: { icon: '🧲', label: 'Magnet' },
    torrent: { icon: '📄', label: 'Torrent file' },
    link: { icon: '🔗', label: 'Hoster link' },
  };

  function eta(ts) {
    const s = ts - now;
    if (s <= 5) return 'now';
    if (s < 90) return `${s}s`;
    if (s < 5400) return `${Math.round(s / 60)} min`;
    return `${Math.round(s / 3600)} h`;
  }

  function fmtBytes(n) {
    if (!n) return '';
    const u = ['B', 'KB', 'MB', 'GB', 'TB'];
    const i = Math.min(Math.floor(Math.log(n) / Math.log(1024)), u.length - 1);
    return `${(n / 1024 ** i).toFixed(i ? 1 : 0)} ${u[i]}`;
  }

  // What aria2 does with the item's files; absent for items sent before
  // this was tracked, or while aria2 cannot be reached.
  const dl = $derived(item.state === 'done' ? item.aria2 : undefined);
  const ARIA2 = {
    downloading: { cls: 'run', label: 'Downloading' },
    queued: { cls: 'run', label: 'Queued in aria2' },
    paused: { cls: 'run', label: 'Paused in aria2' },
    complete: { cls: 'ok', label: 'Downloaded' },
    error: { cls: 'bad', label: 'Download failed' },
  };

  const status = $derived.by(() => {
    if (dl && ARIA2[dl.state]) return ARIA2[dl.state];
    if (item.state === 'done') return { cls: 'ok', label: 'Sent to aria2' };
    if (item.state === 'failed') return { cls: 'bad', label: 'Failed' };
    if (item.stage === 'dispatch') return { cls: 'run', label: 'Sending to aria2' };
    if (item.stage === 'wait') return { cls: 'run', label: item.adStatus || 'Waiting for AllDebrid' };
    return { cls: 'run', label: 'Queued' };
  });

  const name = $derived(item.name || item.source);
  // aria2's download progress once sent, else AllDebrid's.
  const showDownload = $derived(!!dl && dl.totalBytes > 0 && dl.state !== 'complete');
  const progress = $derived(showDownload ? (100 * dl.completedBytes) / dl.totalBytes : item.progress);
  const showProgress = $derived(
    showDownload || (item.state === 'pending' && item.stage === 'wait' && item.progress > 0),
  );
  const progressLabel = $derived(showDownload ? 'aria2 download' : 'AllDebrid');
  // Rounded down, so it never reads 100% while still working.
  const percent = $derived(Math.floor(progress));
</script>

<article class={status.cls} data-id={item.id}>
  <div class="head">
    <span class="kind" role="img" aria-label={KIND[item.kind]?.label} title={KIND[item.kind]?.label}>{KIND[item.kind]?.icon}</span>
    <strong class="name" title={item.source}>{name}</strong>
    <span class="badge {status.cls}">{status.label}</span>
  </div>

  <div class="meta">
    {#if showProgress}<span class="percent">{percent}%</span>{/if}
    {#if item.size}<span>{fmtBytes(item.size)}</span>{/if}
    {#if showDownload && dl.speed > 0}<span>{fmtBytes(dl.speed)}/s</span>{/if}
    {#if dl && dl.files > 1}<span>{dl.complete}/{dl.files} downloaded</span>
    {:else if item.filesTotal}<span>{item.filesSent}/{item.filesTotal} files</span>{/if}
    {#if item.state === 'pending' && item.stage === 'wait'}<span>next check in {eta(item.nextAttemptAt)}</span>{/if}
  </div>

  {#if showProgress}
    <div class="bar" role="progressbar" aria-label={`${progressLabel} progress of ${name}`} aria-valuenow={percent} aria-valuemin="0" aria-valuemax="100">
      <div style:width="{progress}%"></div>
    </div>
  {/if}

  {#if dl?.error}
    <p class="error">
      aria2: {dl.error}
      {#if dl.failed > 1}<span class="muted">— {dl.failed} files failed</span>{/if}
    </p>
  {/if}

  {#if item.lastError}
    <p class="error">
      {item.lastError}
      {#if item.state === 'pending' && item.attempts === 0}
        <span class="muted">— paused, no retry used; resuming in {eta(item.nextAttemptAt)}</span>
      {:else if item.state === 'pending'}
        <span class="muted">— attempt {item.attempts}/{info.maxRetries}, retrying in {eta(item.nextAttemptAt)}</span>
      {:else if item.state === 'failed'}
        <span class="muted">— gave up after {item.attempts} attempts</span>
      {/if}
    </p>
  {/if}

  <div class="actions">
    {#if item.state === 'failed'}<button aria-label={`Retry ${name}`} onclick={() => onretry(item)}>Retry</button>{/if}
    {#if item.state === 'done'}<button aria-label={`Resend ${name} to aria2`} title="Send the files to aria2 again" onclick={() => onresend(item)}>Resend</button>{/if}
    <button class="danger" aria-label={`Delete ${name}`} onclick={() => ondelete(item)}>Delete</button>
  </div>
</article>

<style>
  article { padding: 0.85rem 0; border-top: 1px solid var(--border); display: grid; gap: 0.35rem; }
  article:first-child { border-top: 0; }
  .head { display: flex; align-items: baseline; gap: 0.5rem; min-width: 0; }
  .name { flex: 1; min-width: 0; overflow-wrap: anywhere; }
  .badge { font-size: 0.78rem; padding: 0.1rem 0.55rem; border-radius: 999px; white-space: nowrap; }
  .badge.ok { background: var(--ok-soft); color: var(--ok); }
  .badge.bad { background: var(--danger-soft); color: var(--danger); }
  .badge.run { background: var(--accent-soft); color: var(--accent); }
  .meta { display: flex; gap: 0.9rem; color: var(--muted); font-size: 0.85rem; }
  .percent { color: var(--accent); font-weight: 600; font-variant-numeric: tabular-nums; }
  .bar { height: 6px; border-radius: 3px; background: var(--border); overflow: hidden; }
  .bar div { height: 100%; background: var(--accent); transition: width 0.4s; }
  .error { margin: 0; color: var(--danger); font-size: 0.9rem; overflow-wrap: anywhere; }
  .muted { color: var(--muted); }
  .actions { display: flex; gap: 0.5rem; }
  .actions button { font-size: 0.85rem; padding: 0.25rem 0.7rem; }
</style>
