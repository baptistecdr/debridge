<script>
  import { addItems } from './api.js';

  let { onadded, onerror } = $props();

  let links = $state('');
  let files = $state([]);
  let dragging = $state(false);
  let busy = $state(false);
  let results = $state([]);
  let picker;

  const canSubmit = $derived(!busy && (links.trim() !== '' || files.length > 0));

  function addFiles(list) {
    const known = new Set(files.map((f) => `${f.name}:${f.size}`));
    for (const f of list) if (!known.has(`${f.name}:${f.size}`)) files.push(f);
  }

  function drop(e) {
    e.preventDefault();
    dragging = false;
    addFiles(e.dataTransfer.files);
  }

  async function submit(e) {
    e.preventDefault();
    if (!canSubmit) return;
    busy = true;
    try {
      const res = await addItems(links, files);
      results = res.results;
      // Keep only what was not accepted, so the user can fix it.
      if (results.every((r) => r.status !== 'rejected')) {
        links = '';
        files = [];
      }
      onadded();
    } catch (err) {
      onerror(err);
    } finally {
      busy = false;
    }
  }

  const problems = $derived(results.filter((r) => r.status !== 'queued'));
  const queued = $derived(results.filter((r) => r.status === 'queued').length);
</script>

<form class="card" onsubmit={submit}>
  <h2>Add downloads</h2>

  <textarea
    rows="4"
    placeholder="Paste magnet links or hoster URLs, one per line"
    bind:value={links}
    aria-label="Magnet links and URLs"
  ></textarea>

  <div
    class="drop"
    class:over={dragging}
    role="button"
    tabindex="0"
    ondragover={(e) => { e.preventDefault(); dragging = true; }}
    ondragleave={() => (dragging = false)}
    ondrop={drop}
    onclick={() => picker.click()}
    onkeydown={(e) => (e.key === 'Enter' || e.key === ' ') && (e.preventDefault(), picker.click())}
  >
    Drop <strong>.torrent</strong> files, or text files listing magnets/links — or click to choose
    <input
      bind:this={picker}
      type="file"
      multiple
      accept=".torrent,.magnet,.txt,.list,text/plain"
      hidden
      onchange={(e) => { addFiles(e.currentTarget.files); e.currentTarget.value = ''; }}
    />
  </div>

  {#if files.length}
    <ul class="files">
      {#each files as f, i (f.name + f.size)}
        <li>
          <span class="fname">{f.name}</span>
          <button type="button" class="link" aria-label={`Remove ${f.name}`} onclick={() => files.splice(i, 1)}>✕</button>
        </li>
      {/each}
    </ul>
  {/if}

  <div class="row">
    <button class="primary" disabled={!canSubmit}>{busy ? 'Sending…' : 'Send to AllDebrid'}</button>
    {#if queued && !problems.length}<span class="ok">{queued} added</span>{/if}
  </div>

  {#if problems.length}
    <ul class="problems">
      {#if queued}<li class="ok">{queued} added</li>{/if}
      {#each problems as p}
        <li class:dup={p.status === 'duplicate'}><strong>{p.name}</strong>: {p.error}</li>
      {/each}
    </ul>
  {/if}
</form>

<style>
  .card { background: var(--card); border: 1px solid var(--border); border-radius: 12px; padding: 1rem; display: grid; gap: 0.75rem; }
  h2 { margin: 0; font-size: 1.05rem; }
  .drop {
    border: 2px dashed var(--border);
    border-radius: 10px;
    padding: 1.1rem;
    text-align: center;
    color: var(--muted);
    cursor: pointer;
    transition: border-color 0.15s, background 0.15s;
  }
  .drop:hover, .drop.over { border-color: var(--accent); background: var(--accent-soft); color: var(--text); }
  .files, .problems { list-style: none; margin: 0; padding: 0; display: grid; gap: 0.3rem; font-size: 0.9rem; }
  .files li { display: flex; justify-content: space-between; align-items: center; gap: 0.5rem; background: var(--bg); border-radius: 6px; padding: 0.2rem 0.3rem 0.2rem 0.6rem; }
  .fname { overflow-wrap: anywhere; }
  .link { border: 0; background: none; padding: 0.2rem 0.5rem; color: var(--muted); }
  .row { display: flex; align-items: center; gap: 0.75rem; }
  .ok { color: var(--ok); font-size: 0.9rem; }
  .problems li { color: var(--danger); overflow-wrap: anywhere; }
  .problems li.dup { color: var(--warn); }
  .problems li.ok { color: var(--ok); }
</style>
