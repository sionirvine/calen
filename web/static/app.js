// The page: toolbar, views, keyboard and dropped images.
import { html, render, useEffect, useState, dayOf, dayOfMonth, month, year, MONTHS, mon3, longDate, isImage, DAY } from './lib.js';
import { S, update, onChange, boot, phone, go, shift, setView, goToday, setSettings, syncNow, firstDay, today, occ, key, openQuick, openEvent, newEvent, deleteOcc, undo, save, closeEditor, attach, toast } from './state.js';
import { TimeGrid, MonthGrid } from './grid.js';
import { Sidebar, Item, eventsOn } from './sidebar.js';
import { Editor } from './editor.js';
import { Login, Ask, Account, Storage, Settings, Shortcuts, Menu, Toasts, QuickAdd, Palette, Viewer } from './dialogs.js';
import { Icon } from './icons.js';
import { register } from './push.js';

function SyncPill() {
  const { state, error, pending } = S.status, waiting = pending ? ` · ${pending} waiting` : '';
  if (!S.accounts.length) return html`<button class="ghost pill" onClick=${() => update({ dialog: 'account' })}><${Icon} name="cloud" size=${14}/> <span>Connect calendar</span></button>`;
  if (S.offline) return html`<button class="ghost pill warn"><${Icon} name="cloud_off" size=${14}/> <span>No connection</span></button>`;
  const [icon, text, cls] = {
    syncing: ['cloud', 'Syncing…', ''], offline: ['cloud_off', 'Calendar server unreachable' + waiting, 'warn'], error: ['alert', 'Sync problem' + waiting, 'bad'],
  }[state] || ['check', pending ? `${pending} change${pending === 1 ? '' : 's'} waiting` : 'Synced', ''];
  return html`<button class=${`ghost pill ${cls}`} title=${error || 'Sync now'} onClick=${() => { if (state === 'error') toast(error, { label: 'Try again', run: syncNow }, 15000); else syncNow(); }}><${Icon} name=${icon} size=${14}/> <span>${text}</span></button>`;
}

function title() {
  const d = S.anchor;
  if (S.view === 'day' && !phone()) return longDate(d, S.settings.dateFormat);
  if (S.view === 'week') {
    const a = firstDay(d), b = a + 6;
    return month(a) === month(b) ? `${MONTHS[month(a)]} ${year(a)}` : `${mon3(a)}${year(a) !== year(b) ? ' ' + year(a) : ''} – ${mon3(b)} ${year(b)}`;
  }
  return `${MONTHS[month(d)]} ${year(d)}`;
}

const Views = () => html`<div class="views" role="tablist">${['day', 'week', 'month'].map(v => html`<button key=${v} role="tab" aria-selected=${S.view === v} class=${S.view === v ? 'picked' : 'ghost'} onClick=${() => setView(v)}>${v[0].toUpperCase() + v.slice(1)}</button>`)}</div>`;

function Toolbar({ small, side }) {
  return html`<header class="toolbar">
    ${small ? html`<button class="ghost" aria-label="Menu" onClick=${() => update({ drawer: true })}><${Icon} name="menu" size=${20}/></button>` : !side && html`<button class="ghost" aria-label="Show sidebar" title="Show sidebar" onClick=${() => setSettings({ sidebar: true })}><${Icon} name="sidebar"/></button>`}
    ${!small && html`<button class="ghost" aria-label="Previous" onClick=${() => shift(-1)}><${Icon} name="chevron_left"/></button><button class="ghost" onClick=${goToday}>Today</button><button class="ghost" aria-label="Next" onClick=${() => shift(1)}><${Icon} name="chevron_right"/></button>`}
    <h1>${title()}</h1><span class="grow"></span>
    <${SyncPill}/>
    ${!small && html`<${Views}/>`}
    <button class="ghost" aria-label="Search" title="Search (Ctrl+P)" onClick=${() => update({ palette: { text: '' } })}><${Icon} name="search" size=${small ? 20 : 16}/></button>
    <button class="ghost" aria-label="New event" title="New event (N)" onClick=${() => openQuick(small ? S.anchor : undefined)}><${Icon} name="plus" size=${small ? 22 : 18}/></button>
  </header>`;
}

function DayList() {
  const list = eventsOn(S.anchor);
  return html`<div class="daylist sidebar"><h4 class=${S.anchor === today() ? 'today' : ''}>${longDate(S.anchor, S.settings.dateFormat)}</h4>
    ${list.length ? list.map(o => html`<${Item} key=${key(o)} o=${o} day=${S.anchor} tap/>`) : html`<p class="muted">Nothing scheduled</p>`}</div>`;
}

function App() {
  const [small, setSmall] = useState(phone());
  useEffect(() => { const f = () => setSmall(phone()); addEventListener('resize', f); return () => removeEventListener('resize', f); }, []);
  if (S.auth === null) return html`<main class="login">${S.offline && html`<p class="muted">Can't reach the Calen server. Trying again…</p>`}</main>`;
  if (!S.auth) return html`<${Login}/>`;
  const side = small ? S.drawer : S.settings.sidebar, d = S.anchor;
  const Dialog = { account: Account, storage: Storage, settings: Settings, shortcuts: Shortcuts }[S.dialog];
  return html`<div class=${`app ${small ? 'phone' : ''}`}>
    ${side && html`${small && html`<div class="shade" onClick=${() => update({ drawer: false })}></div>`}<${Sidebar}/>`}
    <main><${Toolbar} small=${small} side=${side}/>
      ${!S.accounts.length && html`<div class="welcome"><p>Connect your CalDAV server to see your calendar here.</p><button class="primary" onClick=${() => update({ dialog: 'account' })}>Connect calendar</button></div>`}
      ${S.view === 'month' ? html`<${MonthGrid} small=${small}/>${small && html`<${DayList}/>`}`
        : S.view === 'week' ? html`<${TimeGrid} key="week" days=${Array.from({ length: 7 }, (_, i) => firstDay(d) + i)}/>` : html`<${TimeGrid} key="day" days=${[d]} strip=${small}/>`}
      ${small && html`<nav class="tabs"><button class="ghost" onClick=${goToday}>Today</button><${Views}/></nav>`}
    </main>
    ${S.editor && html`<${Editor}/>`}
    ${S.quick && html`<${QuickAdd}/>`}${S.palette && html`<${Palette}/>`}${Dialog && html`<${Dialog}/>`}
    ${S.menu && html`<${Menu}/>`}${S.viewer && html`<${Viewer}/>`}${S.ask && html`<${Ask}/>`}
    <${Toasts}/></div>`;
}

const draw = () => render(html`<${App}/>`, document.body);
document.body.textContent = '';
onChange(draw);
draw();
boot(true);
register();

// ---------- keyboard ----------

function nextEvent(n) {
  const list = S.occs, i = list.findIndex(o => key(o) === S.selected);
  let j = i < 0 ? list.findIndex(o => o.a >= Math.max(S.now, S.anchor * DAY)) : i + n;
  const o = list[j];
  if (o) go(dayOf(o.a), { selected: key(o), scrollTo: o.allDay ? null : o.a });
}

addEventListener('keydown', e => {
  if (!S.auth || e.defaultPrevented) return;
  const ctrl = e.ctrlKey || e.metaKey, k = e.key.length === 1 ? e.key.toLowerCase() : e.key;
  const typing = e.target.closest('input, textarea, select');
  const stop = f => { e.preventDefault(); f(); };
  if (k === 'Escape') {
    if (S.ask) return stop(() => S.ask.done(null));
    for (const x of ['viewer', 'menu', 'palette', 'quick', 'dialog']) if (S[x]) return stop(() => update({ [x]: null }));
    if (S.editor) return stop(closeEditor);
    if (S.drawer) return stop(() => update({ drawer: false }));
    return update({ selected: null });
  }
  if (S.ask || S.viewer || S.menu) return;
  if (S.editor) { if (ctrl && (k === 's' || k === 'Enter')) stop(save); return; }
  if (ctrl && !e.altKey && (k === 'p' || k === 'k' || k === 'f')) return stop(() => update({ palette: { text: e.shiftKey ? '>' : '' }, quick: null, dialog: null }));
  if (ctrl && k === ',') return stop(() => update({ dialog: 'settings', palette: null, quick: null }));
  if (typing || S.dialog || S.palette || S.quick) return;
  if (ctrl) { if (k === 'z' && !e.shiftKey) stop(undo); return; }
  if (e.altKey) return;
  const sel = S.selected && occ(S.selected);
  if ((k === 'Enter' || k === ' ') && e.target.closest('button, a, [role=button]')) return;
  const run = {
    n: () => openQuick(), t: goToday, d: () => setView('day'), w: () => setView('week'), m: () => setView('month'), ArrowLeft: () => shift(-1), ArrowRight: () => shift(1),
    j: () => nextEvent(1), k: () => nextEvent(-1), '/': () => update({ palette: { text: '' } }), '>': () => update({ palette: { text: '>' } }), '?': () => update({ dialog: 'shortcuts' }),
    Enter: sel && (() => openEvent(sel)), Delete: sel && (() => deleteOcc(sel)), Backspace: sel && (() => deleteOcc(sel)),
  }[k];
  if (run) stop(run);
});

// ---------- dropped and pasted images ----------

const hasFiles = e => e.dataTransfer && [...e.dataTransfer.types].includes('Files');

// dropTarget is what an image would land on: 'editor', an event's key, a time
// slot { a, b } or a day { day }.
function dropTarget(e) {
  if (S.editor) return S.editor.readOnly ? null : 'editor';
  if (S.dialog || S.palette || S.quick || S.ask || S.viewer) return null;
  const at = e.target.closest ? e.target : e.target.parentElement;
  const el = at.closest('[data-k]');
  if (el) { const o = occ(el.dataset.k); return o && !o.readOnly ? el.dataset.k : null; }
  const cols = at.closest('[data-cols]'), cells = at.closest('[data-month]'), row = at.closest('[data-allday]');
  if (cols) {
    const r = cols.getBoundingClientRect(), n = +cols.dataset.n, d = +cols.dataset.cols + Math.min(n - 1, Math.floor((e.clientX - r.left) / r.width * n));
    const a = d * DAY + Math.min(47, Math.max(0, Math.floor((e.clientY - r.top) / r.height * 48))) * 30;
    return { a, b: a + S.settings.defaultDuration };
  }
  if (cells) {
    const r = cells.getBoundingClientRect();
    return { day: +cells.dataset.month + Math.min(5, Math.floor((e.clientY - r.top) / r.height * 6)) * 7 + Math.min(6, Math.floor((e.clientX - r.left) / r.width * 7)) };
  }
  if (row) {
    const g = document.querySelector('[data-cols]'), r = row.getBoundingClientRect(), n = +g.dataset.n;
    return { day: +g.dataset.cols + Math.min(n - 1, Math.floor((e.clientX - r.left) / r.width * n)) };
  }
  return null;
}

let leaving = 0;
addEventListener('dragover', e => {
  if (!hasFiles(e)) return;
  e.preventDefault(); // otherwise the browser would open the file
  clearTimeout(leaving);
  leaving = setTimeout(() => update({ dropping: null }), 400); // dragover stops when the pointer leaves
  const t = S.auth ? dropTarget(e) : null;
  e.dataTransfer.dropEffect = t ? 'copy' : 'none';
  if (JSON.stringify(t) !== JSON.stringify(S.dropping)) update({ dropping: t });
});
addEventListener('drop', async e => {
  if (!hasFiles(e)) return;
  e.preventDefault();
  clearTimeout(leaving);
  const t = S.auth ? dropTarget(e) : null, files = [...e.dataTransfer.files];
  update({ dropping: null });
  if (!t) return;
  if (!files.some(isImage)) return toast("That isn't an image");
  if (t === 'editor') return attach(files);
  if (typeof t === 'string') { const o = occ(t); if (o && await openEvent(o)) attach(files); return; }
  if (t.day !== undefined ? newEvent(t.day * DAY, t.day * DAY + DAY, true) : newEvent(t.a, t.b, false)) attach(files);
});
addEventListener('paste', async e => {
  const files = [...(e.clipboardData ? e.clipboardData.files : [])].filter(isImage);
  if (!files.length || !S.auth || S.dialog || S.palette || S.quick) return;
  e.preventDefault();
  if (S.editor) return attach(files);
  const o = S.selected && occ(S.selected);
  if (!o) return toast('Select or open an event first, then paste the image');
  if (await openEvent(o)) attach(files);
});
