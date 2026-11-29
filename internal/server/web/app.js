'use strict';

const $ = id => document.getElementById(id);
const state = { results: [], selected: null, nextOffset: null, abort: null, readerAbort: null, context: null, searchOptions: null };
let toastTimer;

function node(tag, text, className) {
  const element = document.createElement(tag);
  if (text !== undefined) element.textContent = text;
  if (className) element.className = className;
  return element;
}
function snippetNode(text) {
  const paragraph = node('p', undefined, 'result-snippet');
  // FTS supplies [matched words]. Create text nodes and marks, never HTML.
  const matches = text.matchAll(/\[([^\[\]]+)\]/g);
  let end = 0;
  for (const match of matches) {
    paragraph.append(document.createTextNode(text.slice(end, match.index)), node('mark', match[1]));
    end = match.index + match[0].length;
  }
  paragraph.append(document.createTextNode(text.slice(end)));
  return paragraph;
}
function notify(message) {
  clearTimeout(toastTimer);
  $('toast').textContent = message;
  $('toast').hidden = false;
  toastTimer = setTimeout(() => { $('toast').hidden = true; }, 3000);
}
function notice(message, isError = false) {
  $('notice').textContent = message || '';
  $('notice').classList.toggle('error', isError);
  $('notice').hidden = !message;
}
function prettyDate(value) {
  if (!value) return '';
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? '' : date.toLocaleDateString(undefined, { year: 'numeric', month: 'short', day: 'numeric' });
}
async function request(path, options = {}) {
  const response = await fetch(path, { ...options, credentials: 'same-origin' });
  let body;
  try { body = await response.json(); } catch { throw new Error('The local server returned an unreadable response.'); }
  if (!response.ok) throw new Error(body.error?.message || `Request failed (${response.status}).`);
  return body;
}
function options() {
  return { query: $('query').value.trim(), mode: $('mode').value, role: $('role').value, branch: $('branch').value, project: $('project').value.trim(), source: $('source').value, limit: 20, offset: 0 };
}
async function refreshStats() {
  try {
    const stats = await request('/api/stats');
    const list = $('stats'); list.replaceChildren();
    for (const [key, title] of [['conversations', 'Conversations'], ['messages', 'Messages'], ['chunks', 'Indexed passages'], ['embeddings', 'Embeddings']]) {
      const row = node('div'); row.append(node('dt', title), node('dd', Number(stats[key] || 0).toLocaleString())); list.append(row);
    }
  } catch (error) { notice(error.message, true); }
}
async function search(append = false) {
  state.abort?.abort();
  state.abort = new AbortController();
  const controller = state.abort;
  const opts = append && state.searchOptions ? { ...state.searchOptions, offset: state.nextOffset || 0 } : options();
  if (!append) {
    state.searchOptions = opts; state.selected = null; state.results = []; state.nextOffset = null;
    closeSource(); renderResults(); $('loadMore').hidden = true; $('empty').hidden = true;
    $('resultCount').textContent = '';
  }
  const params = new URLSearchParams({ q: opts.query, mode: opts.mode, limit: opts.limit, offset: opts.offset, branch: opts.branch });
  if (opts.role) params.set('role', opts.role);
  if (opts.project) params.set('project', opts.project);
  if (opts.source) params.set('source', opts.source);
  $('results').setAttribute('aria-busy', 'true');
  $('searchButton').disabled = true; $('loadMore').disabled = true;
  notice('Searching your archive…');
  try {
    const data = await request(`/api/search?${params}`, { signal: controller.signal });
    state.results = append ? [...state.results, ...(data.results || [])] : (data.results || []);
    state.nextOffset = data.next_offset ?? null;
    renderResults();
    $('resultsTitle').textContent = opts.query ? 'Search results' : 'Your archive';
    $('resultCount').textContent = `${Number(data.total || 0).toLocaleString()} passages`;
    $('loadMore').hidden = state.nextOffset === null;
    const empty = state.results.length === 0;
    $('empty').hidden = !empty;
    $('emptyTitle').textContent = opts.query ? 'No matching passages yet.' : 'Your archive is ready to explore.';
    $('emptyBody').textContent = opts.query ? 'Try fewer words, remove a filter, or include all conversation branches.' : 'Import a conversation export using the CLI, then refresh this page.';
    notice((data.warnings || []).join('\n'));
  } catch (error) {
    if (error.name !== 'AbortError') { notice(error.message, true); $('loadMore').hidden = true; }
  } finally {
    if (state.abort === controller) { $('results').setAttribute('aria-busy', 'false'); $('searchButton').disabled = false; $('loadMore').disabled = false; }
  }
}
function renderResults() {
  const fragment = document.createDocumentFragment();
  for (const result of state.results) {
    const button = node('button', undefined, 'result'); button.type = 'button';
    button.classList.toggle('selected', state.selected?.id === result.id);
    button.setAttribute('aria-pressed', String(state.selected?.id === result.id));
    const top = node('div', undefined, 'result-top');
    top.append(node('span', result.title || 'Untitled conversation', 'result-title'), node('span', `#${result.rank}`, 'result-rank'));
    const meta = node('div', undefined, 'result-meta');
    meta.append(node('span', result.role || 'unknown', 'badge'), node('span', result.source?.provider || 'archive', 'badge'));
    if (!result.active) meta.append(node('span', 'Alternate branch', 'badge branch'));
    if (result.created_at) meta.append(node('span', prettyDate(result.created_at), 'badge'));
    const snippet = result.snippet || result.text || '[Non-text content]';
    button.append(top, snippetNode(snippet), meta);
    button.addEventListener('click', () => selectResult(result));
    fragment.append(button);
  }
  $('results').replaceChildren(fragment);
}
function closeSource() {
  state.readerAbort?.abort();
  $('sourceEmpty').hidden = false; $('sourceContent').hidden = true; $('closeSource').hidden = true;
  document.querySelector('.workbench').classList.remove('has-selection');
}
function setSourceMeta(role, date, active) {
  const meta = $('sourceMeta'); meta.replaceChildren(node('span', role || 'Source', 'role'));
  if (date) meta.append(node('span', prettyDate(date)));
  if (typeof active === 'boolean') meta.append(node('span', active ? 'Active path' : 'Alternate branch', 'badge'));
}
function addDetail(label, value) {
  if (value === undefined || value === null || value === '') return;
  $('sourceDetails').append(node('dt', label), node('dd', String(value)));
}
async function selectResult(result) {
  state.readerAbort?.abort(); state.readerAbort = new AbortController();
  const controller = state.readerAbort;
  state.selected = result; renderResults();
  $('sourceEmpty').hidden = true; $('sourceContent').hidden = false; $('closeSource').hidden = false;
  document.querySelector('.workbench').classList.add('has-selection');
  $('sourceTitle').textContent = result.title || 'Untitled conversation';
  setSourceMeta(result.role, result.created_at, result.active);
  $('sourceText').textContent = result.text || result.snippet || '[Non-text content]';
  $('sourceDetails').replaceChildren();
  const source = result.source || {};
  addDetail('Reference', source.uri); addDetail('Message', result.message_id); addDetail('Conversation', result.conversation_id);
  addDetail('Revision', source.content_hash); addDetail('Text range', `${source.start ?? 0}–${source.end ?? 0}`);
  $('openConversation').disabled = !result.conversation_id;
  delete $('openConversation').dataset.mode;
  $('openConversation').textContent = 'Read conversation';
  if (window.innerWidth <= 900) $('sourcePane').scrollIntoView({ behavior: 'smooth', block: 'start' });
  try {
    const message = await request(`/api/item/${encodeURIComponent(result.message_id)}`, { signal: controller.signal });
    if (state.selected?.id !== result.id) return;
    $('sourceText').textContent = message.text || '[Non-text content]';
    setSourceMeta(message.role, message.created_at, message.active);
  } catch (error) {
    if (error.name !== 'AbortError') $('sourceText').append(node('p', `The full message could not be loaded: ${error.message}`, 'notice error'));
  }
}
async function openConversation() {
  const selected = state.selected;
  if (!selected) return;
  if ($('openConversation').dataset.mode === 'passage') {
    delete $('openConversation').dataset.mode;
    return selectResult(selected);
  }
  state.readerAbort?.abort(); state.readerAbort = new AbortController();
  const controller = state.readerAbort;
  $('openConversation').disabled = true;
  try {
    const conversation = await request(`/api/item/${encodeURIComponent(selected.conversation_id)}`, { signal: controller.signal });
    if (state.selected?.id !== selected.id) return;
    $('sourceTitle').textContent = conversation.title || selected.title;
    setSourceMeta('Conversation', conversation.updated_at || conversation.created_at);
    const fragment = document.createDocumentFragment();
    for (const message of conversation.messages || []) {
      const article = node('section', undefined, 'message-card');
      if (message.id === selected.message_id) article.classList.add('selected-message');
      const head = node('div', undefined, 'message-heading');
      head.append(node('strong', message.role), node('span', `${prettyDate(message.created_at)}${message.active ? '' : ' · Alternate branch'}`));
      article.append(head, node('p', message.text || '[Non-text content]', 'message-text'));
      if (message.parent_id) article.append(node('p', `Parent: ${message.parent_id}`, 'small'));
      fragment.append(article);
    }
    $('sourceText').replaceChildren(fragment);
    $('openConversation').textContent = 'Back to passage';
    $('openConversation').dataset.mode = 'passage';
  } catch (error) { if (error.name !== 'AbortError') notify(error.message); }
  finally { if (state.selected?.id === selected.id) $('openConversation').disabled = false; }
}
async function copy(text) {
  try { await navigator.clipboard.writeText(text); notify('Copied to clipboard.'); }
  catch { notify('Clipboard access is unavailable. Select the text or use Download.'); }
}
async function buildContext() {
  $('buildContext').disabled = true;
  $('buildContext').textContent = 'Building context…';
  try {
    const data = await request('/api/context', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ search: { ...(state.searchOptions || options()), offset: 0, limit: 12 }, max_tokens: 4000, neighbors: 1 }) });
    state.context = data;
    $('contextPanel').hidden = false;
    $('contextText').textContent = data.markdown || '';
    $('contextMeta').textContent = `${(data.items || []).length} sources · ${Number(data.estimated_tokens || 0).toLocaleString()} / ${Number(data.max_tokens || 4000).toLocaleString()} budget bytes (not exact model tokens). ${(data.warnings || []).join(' ')}`;
    $('contextPanel').scrollIntoView({ behavior: 'smooth', block: 'start' });
  } catch (error) { notice(error.message, true); }
  finally { $('buildContext').disabled = false; $('buildContext').textContent = 'Build context package'; }
}

$('searchForm').addEventListener('submit', event => { event.preventDefault(); search(); });
$('loadMore').addEventListener('click', () => search(true));
$('refreshStats').addEventListener('click', () => { refreshStats(); search(); });
$('closeSource').addEventListener('click', () => { state.selected = null; closeSource(); renderResults(); });
$('openConversation').addEventListener('click', openConversation);
$('copySource').addEventListener('click', () => { if (state.selected) copy(`${state.selected.source?.uri || state.selected.message_id}\ncontent_hash: ${state.selected.source?.content_hash || ''}`); });
$('buildContext').addEventListener('click', buildContext);
$('copyContext').addEventListener('click', () => { if (state.context) copy(state.context.markdown); });
$('closeContext').addEventListener('click', () => { $('contextPanel').hidden = true; });
$('downloadContext').addEventListener('click', () => {
  if (!state.context) return;
  const url = URL.createObjectURL(new Blob([state.context.markdown], { type: 'text/markdown;charset=utf-8' }));
  const link = node('a'); link.href = url; link.download = 'cav-context.md'; link.click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
});
$('mode').addEventListener('change', () => {
  $('modeHint').textContent = $('mode').value === 'lexical' ? 'Full-text search works offline and uses exact words and phrases.' : 'Semantic retrieval uses the embedding model configured for this workspace.';
});
document.addEventListener('keydown', event => {
  const editing = ['INPUT', 'TEXTAREA', 'SELECT'].includes(document.activeElement?.tagName) || document.activeElement?.isContentEditable;
  if (event.key === '/' && !editing) { event.preventDefault(); $('query').focus(); }
  if (event.key === 'Escape' && document.activeElement === $('query')) $('query').blur();
});
function setTheme(theme) { document.documentElement.dataset.theme = theme; }
try { setTheme(localStorage.getItem('cav-theme') || (matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light')); } catch { setTheme('light'); }
$('theme').addEventListener('click', () => {
  const theme = document.documentElement.dataset.theme === 'dark' ? 'light' : 'dark'; setTheme(theme);
  try { localStorage.setItem('cav-theme', theme); } catch { /* Browsing still works when storage is disabled. */ }
});
refreshStats();
search();
