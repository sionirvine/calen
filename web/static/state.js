// Everything the page shows, and the actions that change it.
import { api, upload, parseWall, wall, dayNum, dayOf, dayStr, firstOfMonth, addMonths, weekStart, nowWall, DAY, isImage, minOf } from './lib.js';

export const S = {
  auth: null, // null = not known yet
  accounts: [], calendars: [], settings: null, status: { state: 'idle', pending: 0 }, imageHost: 'off', version: '',
  view: 'week', anchor: dayOf(nowWall()), mini: firstOfMonth(dayOf(nowWall())), now: nowWall(),
  occs: [], range: null, miniOccs: [], miniRange: null,
  selected: null, scrollTo: null,
  drawer: false, showCalendars: false,
  editor: null, quick: null, palette: null, dialog: null, ask: null, menu: null, viewer: null, toasts: [], dropping: null,
  offline: false,
};

let draw = () => {};
let queued = false;
export const onChange = f => { draw = f; };
export function update(patch) {
  Object.assign(S, patch);
  if (queued) return;
  queued = true;
  queueMicrotask(() => { queued = false; draw(); });
}

export const phone = () => matchMedia('(max-width: 720px)').matches;
export const key = o => `${o.cal}|${o.uid}|${o.inst ?? ''}`;
export const today = () => dayOf(S.now);
export const firstDay = d => weekStart(d, S.settings.weekStart);
export const lastDay = o => o.b > o.a ? dayOf(o.b - 1) : dayOf(o.a);
export const occ = k => S.occs.find(o => key(o) === k) || null;
export const writable = () => S.calendars.filter(c => !c.readOnly);
export const defaultCalendar = () => writable().find(c => c.id === S.settings.defaultCalendar) || writable()[0] || null;
export const quiet = () => S.settings.dndUntil < 0 || Date.now() / 1000 < S.settings.dndUntil;

// ---------- messages ----------

let toastId = 0;
export function toast(text, action, keep = 6000) {
  const t = { id: ++toastId, text, action };
  update({ toasts: [...S.toasts.slice(-2), t] });
  if (keep) setTimeout(() => closeToast(t.id), keep);
}
export const closeToast = id => update({ toasts: S.toasts.filter(t => t.id !== id) });

export function fail(e) {
  if (e.status === 401 && S.auth) signedOut();
  else toast(e.message, null, 9000);
}

function signedOut() {
  stopStream();
  update({ auth: false, editor: null, palette: null, quick: null, dialog: null, ask: null, menu: null, viewer: null, occs: [], range: null, miniOccs: [], miniRange: null });
}

// ask shows a question and resolves with the chosen value (null = cancelled).
export const ask = (title, text, buttons) => new Promise(resolve => {
  update({ ask: { title, text, buttons, done: v => { update({ ask: null }); resolve(v); } } });
});

// ---------- loading ----------

export async function boot(first) {
  try {
    const b = await api('GET', 'bootstrap');
    const s = b.settings;
    window.applyTheme(s.theme);
    const p = { ...b, auth: true, offline: false };
    if (first) p.view = phone() ? (localStorage.phoneView || 'day') : s.view;
    update(p);
    startStream();
    load(true);
  } catch (e) {
    if (e.status === 401) signedOut();
    else {
      update({ offline: true });
      setTimeout(() => boot(first), 4000);
    }
  }
}

export const requestCode = email => api('POST', 'login/code', { email });
export async function login(code) {
  await api('POST', 'login', { code });
  await boot(S.auth === null || !S.settings);
}

const parse = list => list.map(o => ({ ...o, a: parseWall(o.start), b: parseWall(o.end) }));
const monthRange = m => { const f = firstDay(m); return [f - 7, f + 49]; };

// load fetches the month around the shown day (and the mini-month's, if another).
// Only one runs at a time; a call made meanwhile makes it go round once more.
let loading = null, again = false, stale = false;
export function load(force) {
  stale ||= !!force;
  again = true;
  loading ||= (async () => {
    try { while (again && S.auth) { again = false; await loadOnce(); } } finally { loading = null; }
  })();
  return loading;
}
async function loadOnce() {
  const force = stale;
  stale = false;
  const main = monthRange(firstOfMonth(S.anchor)), mini = monthRange(S.mini);
  const same = (a, b) => a && a[0] === b[0] && a[1] === b[1];
  const get = async ([from, to]) => parse(await api('GET', `occurrences?from=${dayStr(from)}&to=${dayStr(to)}`));
  try {
    const wantMain = force || !same(S.range, main);
    const wantMini = !same(main, mini) && (force || !same(S.miniRange, mini));
    const [a, b] = await Promise.all([wantMain ? get(main) : null, wantMini ? get(mini) : null]);
    if (stale) return; // changed meanwhile: the next round has the new version
    const p = { offline: false };
    if (a) { p.occs = a; p.range = main; }
    if (b) { p.miniOccs = b; p.miniRange = mini; }
    update(p);
  } catch (e) {
    stale ||= force;
    if (e.offline) update({ offline: true });
    else fail(e);
  }
}

let reloadTimer = 0;
const reload = () => { clearTimeout(reloadTimer); reloadTimer = setTimeout(refresh, 80); };
async function refresh() {
  try {
    const b = await api('GET', 'bootstrap');
    update({ accounts: b.accounts, calendars: b.calendars, imageHost: b.imageHost, status: b.status });
  } catch (e) { if (!e.offline) fail(e); }
  load(true);
}

// ---------- live updates ----------

let stream = null;
function startStream() {
  if (stream) return;
  let opened = false;
  stream = new EventSource('/api/stream');
  const on = (name, f) => stream.addEventListener(name, e => f(JSON.parse(e.data)));
  stream.onopen = () => { if (opened) reload(); opened = true; if (S.offline) update({ offline: false }); };
  stream.onerror = () => {
    if (stream && stream.readyState === EventSource.CLOSED) { stream = null; setTimeout(() => boot(false), 3000); }
  };
  on('status', status => update({ status }));
  on('data', reload);
  on('note', text => toast(text, null, 12000));
  on('settings', s => { window.applyTheme(s.theme); update({ settings: s }); });
  on('alert', n => {
    if (localStorage.push === 'on') return; // this device shows a notification
    toast(`${n.title} — ${n.body}`, n.join ? { label: 'Join', url: n.join } : null, 60000);
  });
}
function stopStream() { if (stream) stream.close(); stream = null; }

// Phones suspend hidden pages, so catch up when one comes back.
let hiddenAt = 0;
document.addEventListener('visibilitychange', () => {
  if (document.hidden) { hiddenAt = Date.now(); return; }
  update({ now: nowWall() });
  if (S.auth && Date.now() - hiddenAt > 20000) { stopStream(); boot(false); }
});
setInterval(() => { const now = nowWall(); if (now !== S.now) update({ now }); }, 5000);

// ---------- moving around ----------

export function go(day, extra) {
  update({ anchor: day, mini: firstOfMonth(day), ...extra });
  load();
}
export function shift(n) {
  go(S.view === 'day' ? S.anchor + n : S.view === 'week' ? S.anchor + 7 * n : addMonths(S.anchor, n));
}
export function shiftMini(n) { update({ mini: firstOfMonth(S.mini, n) }); load(); }
export function setView(view) {
  update({ view });
  if (phone()) localStorage.phoneView = view;
  else setSettings({ view });
}
export const goToday = () => go(today(), { scrollTo: S.now });
export function show(o) { go(dayOf(o.a), { selected: key(o), scrollTo: o.allDay ? null : o.a, drawer: false }); }

export async function setSettings(p) {
  update({ settings: { ...S.settings, ...p } });
  if (p.theme) window.applyTheme(p.theme);
  try { await api('PUT', 'settings', p); } catch (e) { fail(e); }
  if ('weekStart' in p) load();
}
export async function setVisible(c, visible) {
  update({ calendars: S.calendars.map(x => x.id === c.id ? { ...x, visible } : x) });
  try { await api('POST', 'calendars', { id: c.id, visible }); } catch (e) { fail(e); }
}
export const syncNow = () => api('POST', 'sync').catch(fail);

// ---------- changing events ----------

export async function undo() {
  dropUndo();
  try { toast(`Undone: ${(await api('POST', 'undo')).label}`); } catch (e) { fail(e); }
}
// Undo takes back the newest change, so only the newest message offers it.
const dropUndo = () => update({ toasts: S.toasts.filter(t => !t.action || t.action.run !== undo) });
const undoable = text => { dropUndo(); toast(text, { label: 'Undo', run: undo }); };

async function scope(o, verb) {
  if (!o.recurring) return 'all';
  return ask(`${verb} a repeating event`, `“${o.title}” repeats. Apply this to:`, [
    { label: 'All events', value: 'all' }, { label: 'This event only', value: 'one', primary: true }]);
}

// moveOcc changes the times of an event (a drag). Shown at once, saved behind.
export async function moveOcc(o, a, b, allDay = o.allDay) {
  if (a === o.a && b === o.b && allDay === o.allDay) return;
  const put = (x, y, z) => update({ occs: S.occs.map(e => key(e) === key(o) ? { ...e, a: x, b: y, allDay: z } : e) });
  put(a, b, allDay);
  const which = await scope(o, 'Change');
  if (!which) return put(o.a, o.b, o.allDay);
  try {
    await api('POST', 'event/change', { cal: o.cal, uid: o.uid, inst: o.inst, rev: o.rev, all: which === 'all', kind: 'times', start: wall(a, allDay), end: wall(b, allDay), allDay });
    undoable(`Moved “${o.title}”`);
  } catch (e) { fail(e); }
  load(true);
}

export async function deleteOcc(o) {
  if (o.readOnly) return toast('This calendar is read-only');
  const which = await scope(o, 'Delete');
  if (!which) return;
  try {
    await api('POST', 'event/change', { cal: o.cal, uid: o.uid, inst: o.inst, rev: o.rev, all: which === 'all', kind: 'delete' });
    update({ selected: null, editor: null });
    undoable(`Deleted “${o.title}”`);
  } catch (e) { fail(e); }
  load(true);
}

// ---------- editor ----------

const rand = () => Math.random().toString(36).slice(2);
export const edit = p => S.editor && update({ editor: { ...S.editor, ...p } });

export function newEvent(a, b, allDay, extra) {
  const c = defaultCalendar();
  if (!c) { update({ dialog: 'account' }); return false; }
  update({
    quick: null, palette: null, menu: null, drawer: false,
    editor: {
      id: rand(), isNew: true, cal: c.id, title: '', location: '', url: '', notes: '', images: [], allDay, a, b,
      sd: dayStr(dayOf(a)), st: time(a), ed: dayStr(allDay ? dayOf(b) - 1 : dayOf(b)), et: time(b),
      alert: allDay ? null : S.settings.defaultAlert, alertTouched: false, rule: '', uploads: [], dirty: false, ...extra,
    },
  });
  return true;
}
export const time = t => new Date(minOf(t) * 60000).toISOString().slice(11, 16);

export async function openEvent(o) {
  update({ selected: key(o), menu: null, palette: null, quick: null, drawer: false });
  try {
    const q = new URLSearchParams({ cal: o.cal, uid: o.uid });
    if (o.inst !== null && o.inst !== undefined) q.set('inst', o.inst);
    const e = await api('GET', 'event?' + q);
    const a = parseWall(e.start), b = parseWall(e.end);
    update({
      editor: {
        ...e, id: rand(), isNew: false, from: e.cal, a, b, rule: e.rule, ruleWas: e.rule,
        sd: dayStr(dayOf(a)), st: time(a), ed: dayStr(e.allDay ? dayOf(b) - 1 : dayOf(b)), et: time(b),
        alertTouched: false, uploads: [], dirty: false, occ: o,
      },
    });
    return true;
  } catch (e) { fail(e); load(true); return false; }
}

// times reads the editor's date and time inputs, or throws.
export function times(e) {
  const day = (s, which) => { if (!/^\d{4,}-\d\d-\d\d$/.test(s)) throw new Error(`Enter the ${which} date`); return dayNum(s); };
  const min = (s, which) => { if (!/^\d\d:\d\d/.test(s)) throw new Error(`Enter the ${which} time`); return +s.slice(0, 2) * 60 + +s.slice(3, 5); };
  const sd = day(e.sd, 'start'), ed = day(e.ed, 'end');
  const a = sd * DAY + (e.allDay ? 0 : min(e.st, 'start'));
  const b = e.allDay ? (ed + 1) * DAY : ed * DAY + min(e.et, 'end');
  if (b < a || (e.allDay && b <= a)) throw new Error('The event ends before it starts');
  return [a, b];
}

export async function save() {
  const e = S.editor;
  if (!e || e.saving || e.readOnly) return;
  let a, b;
  try { [a, b] = times(e); } catch (err) { return edit({ error: err.message }); }
  if (e.uploads.length) return edit({ waiting: true, error: null }); // saved when they finish
  const body = {
    title: e.title, location: e.location, url: e.url, notes: e.notes, images: e.images, start: wall(a, e.allDay), end: wall(b, e.allDay), allDay: e.allDay,
    setAlert: e.isNew || e.alertTouched, alert: e.alert,
  };
  let which = 'all';
  if (e.isNew) {
    if (e.rule) body.rrule = e.rule;
  } else {
    const whole = e.rule !== e.ruleWas || e.cal !== e.from;
    if (e.rule !== e.ruleWas) body.rrule = e.rule;
    if (e.recurring) {
      which = whole
        ? await ask('Change a repeating event', `“${e.title || e.occ.title}” repeats. A new calendar or repeat setting applies to all of its events.`, [{ label: 'Change all events', value: 'all', primary: true }])
        : await scope({ recurring: true, title: e.title || e.occ.title }, 'Change');
      if (!which) return edit({ waiting: false });
    }
  }
  edit({ saving: true, error: null });
  try {
    if (e.isNew) {
      const r = await api('POST', 'event', { cal: e.cal, ...body });
      update({ editor: null, selected: `${r.cal}|${r.uid}|` });
      undoable(`Added “${e.title.trim() || 'New event'}”`);
      if (S.view !== 'month') go(dayOf(a), { scrollTo: e.allDay ? null : a });
    } else {
      await api('POST', 'event/change', { cal: e.from, uid: e.uid, inst: e.inst, rev: e.rev, all: which === 'all', kind: 'fields', to: e.cal, ...body });
      update({ editor: null });
      undoable(`Changed “${e.title.trim() || e.occ.title}”`);
    }
    load(true);
  } catch (err) {
    if (err.status === 401) return fail(err);
    // Someone else changed it: keep what was typed, so it can be copied.
    edit({ saving: false, waiting: false, error: err.status === 409 ? 'This event was changed elsewhere. Close and open it again to edit the new version' : err.message });
    if (err.status === 409) load(true);
  }
}

export async function closeEditor() {
  const e = S.editor;
  if (!e) return;
  if (e.dirty || e.uploads.length) {
    const ok = await ask('Discard your changes?', e.isNew ? "This event hasn't been added yet." : 'The changes to this event will be lost.', [{ label: 'Discard', value: true, danger: true }]);
    if (!ok) return;
  }
  update({ editor: null });
}

// ---------- images ----------

export async function attach(files) {
  const list = [...files].filter(isImage);
  if (!list.length) { if (files.length) toast("That isn't an image"); return; }
  if (!S.editor || S.editor.readOnly) return toast('This calendar is read-only');
  if (S.imageHost === 'off') { update({ dialog: 'storage' }); return toast('Choose where to store images first'); }
  if (list.reduce((n, f) => n + f.size, 0) > 90 * 1024 * 1024) return toast("That's more than 90 MB at once. Add fewer images at a time");
  const id = S.editor.id, batch = rand();
  const mine = () => S.editor && S.editor.id === id;
  edit({ uploads: [...S.editor.uploads, { batch, count: list.length, progress: 0 }], dirty: true, error: null });
  let error = null, urls = [];
  try {
    const r = await upload(list, S.editor.title.trim() || 'Calen', progress => {
      if (mine()) edit({ uploads: S.editor.uploads.map(u => u.batch === batch ? { ...u, progress } : u) });
    });
    urls = r.urls || [];
    error = r.error || null;
  } catch (e) {
    if (e.status === 401) return fail(e);
    error = e.message;
  }
  if (!mine()) return;
  edit({ uploads: S.editor.uploads.filter(u => u.batch !== batch), images: [...S.editor.images, ...urls], error });
  if (S.editor.waiting) {
    if (error) edit({ waiting: false });
    else if (!S.editor.uploads.length) save();
  }
}

// ---------- quick add ----------

export function openQuick(day) {
  if (!defaultCalendar()) return update({ dialog: 'account' });
  update({ quick: { text: '', preview: null, day: day ?? null }, palette: null, menu: null, drawer: false });
}
let quickSeq = 0;
export async function quickText(text) {
  update({ quick: { ...S.quick, text, error: null } });
  const n = ++quickSeq;
  if (!text.trim()) return update({ quick: { ...S.quick, preview: null } });
  try {
    const preview = await api('POST', 'quickadd', { text, date: S.quick.day === null ? '' : dayStr(S.quick.day) });
    if (n === quickSeq && S.quick) update({ quick: { ...S.quick, preview } });
  } catch (e) { if (n === quickSeq && S.quick) update({ quick: { ...S.quick, error: e.message } }); }
}
export async function quickSave() {
  const q = S.quick;
  if (!q || !q.text.trim() || q.busy) return;
  update({ quick: { ...q, busy: true } });
  try {
    const r = await api('POST', 'quickadd', { text: q.text, date: q.day === null ? '' : dayStr(q.day), create: true });
    const a = parseWall(r.start);
    update({ quick: null });
    undoable('Event added');
    go(dayOf(a), { selected: `${r.cal}|${r.uid}|`, scrollTo: r.start.length > 10 ? a : null });
    load(true);
  } catch (e) {
    if (e.status === 401) return fail(e);
    update({ quick: { ...S.quick, busy: false, error: e.message } });
  }
}
// quickExpand carries the line over into the full editor.
export async function quickExpand() {
  const q = S.quick;
  let p = null;
  if (q.text.trim()) {
    try { p = await api('POST', 'quickadd', { text: q.text, date: q.day === null ? '' : dayStr(q.day) }); } catch (e) { return fail(e); }
  }
  if (!p) return newEvent(...nextSlot(q.day));
  newEvent(parseWall(p.start), parseWall(p.end), p.allDay, { title: p.title === 'New event' ? '' : p.title, location: p.location, url: p.url, cal: p.cal, alert: p.alert, rule: p.rule, dirty: true });
}
// nextSlot is the next full hour today, or 9:00 on another day.
export function nextSlot(day) {
  const a = day === null || day === undefined || day === today() ? (Math.floor(S.now / 60) + 1) * 60 : day * DAY + 540;
  return [a, a + S.settings.defaultDuration, false];
}
