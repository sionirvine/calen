// Everything that opens on top of the calendar, except the editor.
import { html, useState, useEffect, useRef, useLayoutEffect, api, zone, fmtDate, fmtTime, parseWall, dayOf, dayOfMonth, mon3, year, wd3, openURL, safeURL, DATE_FORMATS, DAY } from './lib.js';
import { S, update, toast, closeToast, fail, ask, login, requestCode, setSettings, setVisible, syncNow, setView, goToday, go, show, openEvent, deleteOcc, openQuick, quickText, quickSave, quickExpand,
  quiet, writable, defaultCalendar, today, boot, key } from './state.js';
import { alertLabel } from './editor.js';
import { Icon } from './icons.js';
import * as push from './push.js';

export function Overlay({ close, children, cls = '' }) {
  return html`<div class=${`overlay ${cls}`} onPointerDown=${e => { if (e.target === e.currentTarget) close(); }}>${children}</div>`;
}
const closeDialog = () => update({ dialog: null });

// useAction runs an async function once at a time and keeps its error.
function useAction(f) {
  const [state, set] = useState({ busy: false, error: '' });
  const run = async (...args) => {
    if (state.busy) return;
    set({ busy: true, error: '' });
    try { await f(...args); set({ busy: false, error: '' }); } catch (e) {
      if (e.status === 401 && S.auth) fail(e);
      set({ busy: false, error: e.message });
    }
  };
  return [run, state];
}

// Signing in takes two steps: an email address, then the code mailed to it.
export function Login() {
  const [email, setEmail] = useState(localStorage.email || '');
  const [code, setCode] = useState('');
  const [sent, setSent] = useState(null); // the server's reply once a code was asked for
  const [failed, setFailed] = useState(null); // the reply whose code was wrong
  const [wait, setWait] = useState(0); // seconds until another code can be asked for
  const input = useRef();
  const [ask, asking] = useAction(async () => {
    const r = await requestCode(email);
    localStorage.email = email.trim();
    setCode(''); setSent(r); setWait(30);
    input.current.focus();
  });
  const [enter, entering] = useAction(async c => {
    try { await login(c); } catch (e) { setCode(''); setFailed(sent); input.current.focus(); throw e; }
  });
  useEffect(() => { input.current.focus(); }, [!!sent]);
  useEffect(() => { if (wait > 0) { const t = setTimeout(() => setWait(wait - 1), 1000); return () => clearTimeout(t); } }, [wait]);
  const typed = v => {
    const c = v.replace(/\D/g, '').slice(0, sent.digits);
    setCode(c);
    if (c.length === sent.digits && c !== code) enter(c);
  };
  const logo = html`<img src="/icon-192.png" width="72" height="72" alt=""/><h1>Calen</h1>`;
  if (!sent) {
    return html`<main class="login"><form key="email" onSubmit=${e => { e.preventDefault(); ask(); }}>${logo}
      <input ref=${input} type="email" name="email" value=${email} onInput=${e => setEmail(e.target.value)} placeholder="Email address" autocomplete="email" aria-label="Email address" required/>
      <button class="primary" disabled=${asking.busy}>${asking.busy ? 'Sending…' : 'Email me a code'}</button>
      ${asking.error && html`<p class="error" role="alert">${asking.error}</p>`}</form></main>`;
  }
  const error = asking.error || (failed === sent && entering.error);
  return html`<main class="login"><form key="code" onSubmit=${e => { e.preventDefault(); if (code.length === sent.digits) enter(code); }}>${logo}
    <p class="muted">If <b>${email.trim()}</b> may sign in, a ${sent.digits}‑digit code is on its way. It works for ${sent.minutes} minutes.</p>
    <input ref=${input} class="code" type="text" inputmode="numeric" name="code" value=${code} onInput=${e => typed(e.target.value)} placeholder=${'0'.repeat(sent.digits)} autocomplete="one-time-code" aria-label="Code from the email" readonly=${entering.busy}/>
    <button class="primary" disabled=${entering.busy || code.length !== sent.digits}>${entering.busy ? 'Signing in…' : 'Sign in'}</button>
    ${error && html`<p class="error" role="alert">${error}</p>`}
    ${sent.trouble && html`<p class="error" role="alert">Calen couldn't send its last email. Check the server's log</p>`}
    <div class="buttons"><button type="button" class="ghost" onClick=${() => { setSent(null); }}>Other address</button>
      <button type="button" class="ghost" disabled=${wait > 0 || asking.busy} onClick=${() => ask()}>${wait > 0 ? `New code in ${wait} s` : 'Send a new code'}</button></div></form></main>`;
}

export function Ask() {
  const { title, text, buttons, done } = S.ask;
  const first = useRef();
  useEffect(() => { first.current.focus(); }, []);
  return html`<${Overlay} close=${() => done(null)} cls="top"><div class="popover dialog small" role="alertdialog" aria-label=${title}><h2>${title}</h2><p class="muted">${text}</p>
    <div class="buttons"><button class="ghost" ref=${buttons.at(-1).danger ? first : null} onClick=${() => done(null)}>Cancel</button><span class="grow"></span>
      ${buttons.map((b, i) => html`<button key=${b.label} ref=${i === buttons.length - 1 && !b.danger ? first : null} class=${b.primary ? 'primary' : b.danger ? 'ghost danger' : 'ghost'} onClick=${() => done(b.value)}>${b.label}</button>`)}</div></div><//>`;
}

export function Account() {
  const [f, set] = useState({ url: '', username: '', password: '' });
  const [run, { busy, error }] = useAction(async () => {
    const r = await api('POST', 'accounts', f);
    update({ dialog: null });
    toast(`Connected. ${r.calendars} calendar${r.calendars === 1 ? '' : 's'} found`);
  });
  const bind = k => ({ value: f[k], onInput: e => set({ ...f, [k]: e.target.value }), required: true, autocapitalize: 'off', spellcheck: false });
  return html`<${Overlay} close=${closeDialog}><form class="popover dialog" onSubmit=${e => { e.preventDefault(); run(); }} role="dialog" aria-label="Connect a calendar">
    <h2>Connect a calendar</h2><p class="muted">Nextcloud, Fastmail, iCloud or any CalDAV server. Use an app password if your server offers them.</p>
    <label>Server address<input ...${bind('url')} placeholder="https://cloud.example.com" inputmode="url"/></label>
    <label>Username<input ...${bind('username')} autocomplete="off"/></label>
    <label>Password<input ...${bind('password')} type="password" autocomplete="new-password"/></label>
    ${error && html`<p class="error" role="alert">${error}</p>`}
    <div class="buttons"><span class="grow"></span><button type="button" class="ghost" onClick=${closeDialog}>Cancel</button><button class="primary" disabled=${busy}>${busy ? 'Connecting…' : 'Connect'}</button></div></form><//>`;
}

const HOSTS = { off: 'Off', felix: 'img.felixadr.com', imgbb: 'ImgBB', s3: 'S3-compatible storage' };

export function Storage() {
  const [c, setC] = useState(null), [saved, setSaved] = useState({}), [secret, setSecret] = useState(''), [tested, setTested] = useState('');
  useEffect(() => { api('GET', 'storage').then(r => { setC(r.config); setSaved(r.saved); }, e => { closeDialog(); fail(e); }); }, []);
  const [save, a] = useAction(async () => {
    await api('PUT', 'storage', { config: c, key: secret });
    update({ dialog: null, imageHost: c.host });
    toast(c.host === 'off' ? 'Image uploads are off' : `Images are stored on ${HOSTS[c.host]}`);
  });
  const [test, t] = useAction(async () => { setTested(''); await api('POST', 'storage/test', { config: c, key: secret }); setTested('It works: a test image was uploaded and can be opened by anyone with its link.'); });
  if (!c) return null;
  const s3 = (k, label, placeholder) => html`<label>${label}<input value=${c.s3[k]} placeholder=${placeholder} autocapitalize="off" spellcheck=${false} onInput=${e => setC({ ...c, s3: { ...c.s3, [k]: e.target.value } })}/></label>`;
  const check = (k, label) => html`<label class="check"><input type="checkbox" checked=${c.s3[k]} onChange=${e => setC({ ...c, s3: { ...c.s3, [k]: e.target.checked } })}/>${label}</label>`;
  const keyInput = label => html`<label>${label}<input type="password" value=${secret} autocomplete="new-password" onInput=${e => setSecret(e.target.value)} placeholder=${saved[c.host] ? 'Saved. Leave empty to keep it' : ''}/></label>`;
  return html`<${Overlay} close=${closeDialog}><form class="popover dialog" onSubmit=${e => { e.preventDefault(); save(); }} role="dialog" aria-label="Image storage"><div class="scroll">
    <h2>Image storage</h2><p class="muted">Images are uploaded here, and the event gets a link to them. Anyone with a link can open its image.</p>
    <label>Store images on<select value=${c.host} onChange=${e => { setC({ ...c, host: e.target.value }); setSecret(''); setTested(''); }}>${Object.entries(HOSTS).map(([v, l]) => html`<option key=${v} value=${v}>${l}</option>`)}</select></label>
    ${c.host === 'felix' && html`${keyInput('API key')}<label class="check"><input type="checkbox" checked=${c.public} onChange=${e => setC({ ...c, public: e.target.checked })}/>Public (needed for the images to show here and in other calendar apps)</label>`}
    ${c.host === 'imgbb' && keyInput('API key')}
    ${c.host === 's3' && html`${s3('endpoint', 'Endpoint', 'https://s3.eu-central-1.amazonaws.com')}${s3('region', 'Region', 'us-east-1')}${s3('bucket', 'Bucket')}${s3('accessKeyId', 'Access key ID')}${keyInput('Secret access key')}
      ${s3('prefix', 'Folder (optional)', 'calen/')}${s3('publicUrl', 'Public address (optional)', 'https://img.example.com')}${check('pathStyle', 'Path-style addresses (MinIO and most self-hosted servers)')}${check('publicAcl', 'Mark uploads as public (x-amz-acl)')}`}
    </div>
    ${(a.error || t.error) && html`<p class="error" role="alert">${a.error || t.error}</p>`}${tested && html`<p class="good">${tested}</p>`}
    <div class="buttons">${c.host === 's3' && html`<button type="button" class="ghost" disabled=${t.busy} onClick=${test}>${t.busy ? 'Testing…' : 'Test upload'}</button>`}<span class="grow"></span>
      <button type="button" class="ghost" onClick=${closeDialog}>Cancel</button><button class="primary" disabled=${a.busy}>Save</button></div></form><//>`;
}

const dnd = {
  on: () => setSettings({ dndUntil: -1 }), off: () => setSettings({ dndUntil: 0 }), hours: h => setSettings({ dndUntil: Math.floor(Date.now() / 1000) + h * 3600 }),
  tomorrow: () => { const t = new Date(); t.setDate(t.getDate() + 1); t.setHours(7, 0, 0, 0); setSettings({ dndUntil: Math.floor(t / 1000) }); },
};
const testAlert = async () => { try { const r = await api('POST', 'push/test'); toast(`Test alert sent to ${r.devices} device${r.devices === 1 ? '' : 's'}`); } catch (e) { fail(e); } };
async function removeAccount(a) {
  const ok = await ask('Remove this account?', `${a.name} (${a.username}) is disconnected and its events disappear from here. They stay on the server, except changes that haven't been synced yet.`, [{ label: 'Remove', value: true, danger: true }]);
  if (ok) api('DELETE', `accounts?id=${a.id}`).catch(fail);
}
export async function signOut(everywhere) {
  const ok = await ask(everywhere ? 'Sign out everywhere?' : 'Sign out?', everywhere
    ? 'Every browser and phone is signed out and stops getting reminders. To sign in again, you need a new code from your email.'
    : 'This device stops getting reminders. To sign in again, you need a new code from your email.', [{ label: 'Sign out', value: true, primary: true }]);
  if (!ok) return;
  try {
    await push.turnOff().catch(() => {});
    await api('POST', 'logout', { everywhere });
  } catch (e) { return fail(e); }
  boot(false);
}

export function Settings() {
  const s = S.settings, [on, setOn] = useState(localStorage.push === 'on');
  const [toggle, t] = useAction(async () => { if (on) await push.turnOff(); else await push.turnOn(); setOn(!on); });
  const pick = (label, value, options, set) => html`<label class="row"><span>${label}</span><select value=${String(value)} onChange=${e => set(e.target.value)}>${options.map(([v, l]) => html`<option key=${v} value=${String(v)}>${l}</option>`)}</select></label>`;
  return html`<${Overlay} close=${closeDialog}><div class="popover dialog" role="dialog" aria-label="Settings"><div class="scroll">
    <h2>Settings</h2>
    <h3>Calendar</h3>
    ${pick('Theme', s.theme, [['system', 'Same as device'], ['dark', 'Dark'], ['light', 'Light']], theme => setSettings({ theme }))}
    ${pick('Time', s.time24h, [[true, '24-hour'], [false, '12-hour']], v => setSettings({ time24h: v === 'true' }))}
    ${pick('Week starts on', s.weekStart, [[0, 'Monday'], [6, 'Sunday'], [5, 'Saturday']], v => setSettings({ weekStart: +v }))}
    ${pick('Date format', s.dateFormat, DATE_FORMATS.map(f => [f, fmtDate(today(), f)]), dateFormat => setSettings({ dateFormat }))}
    ${pick('Typed dates', s.monthFirst, [[false, 'day/month (18/11)'], [true, 'month/day (11/18)']], v => setSettings({ monthFirst: v === 'true' }))}
    ${pick('Day view starts at', s.dayStartHour, Array.from({ length: 24 }, (_, h) => [h, fmtTime(h * 60, s.time24h)]), v => setSettings({ dayStartHour: +v }))}
    <h3>New events</h3>
    ${pick('Calendar', (defaultCalendar() || {}).id, writable().map(c => [c.id, c.name]), defaultCalendar => setSettings({ defaultCalendar }))}
    ${pick('Length', s.defaultDuration, [15, 30, 45, 60, 90, 120].map(m => [m, `${m} min`]), v => setSettings({ defaultDuration: +v }))}
    ${pick('Alert', s.defaultAlert, [null, 0, 5, 10, 15, 30, 60].map(m => [m, alertLabel(m)]), v => setSettings({ defaultAlert: v === 'null' ? null : +v }))}
    <h3>Alerts</h3>
    <label class="row"><span>Event alerts</span><input type="checkbox" checked=${s.notifications} onChange=${e => setSettings({ notifications: e.target.checked })}/></label>
    ${push.supported() ? html`<label class="row"><span>Notifications on this device</span><input type="checkbox" checked=${on} disabled=${t.busy} onChange=${e => { e.target.checked = on; toggle(); }}/></label>
      ${on && html`<div class="row"><span></span><button class="ghost" onClick=${testAlert}>Send a test alert</button></div>`}`
      : html`<p class="muted">${push.isIOS() ? 'To get notifications on this iPhone or iPad, tap Share, then “Add to Home Screen”, and open Calen from there.' : "This browser can't show notifications from websites."}</p>`}
    ${t.error && html`<p class="error" role="alert">${t.error}</p>`}
    <div class="row"><span>${quiet() ? 'Do Not Disturb is on' : 'Do Not Disturb'}</span>${quiet() ? html`<button class="ghost" onClick=${dnd.off}>Turn off</button>` : html`<span class="set"><button class="ghost" onClick=${() => dnd.hours(1)}>1 h</button><button class="ghost" onClick=${dnd.tomorrow}>Until tomorrow</button><button class="ghost" onClick=${dnd.on}>On</button></span>`}</div>
    <h3>Accounts</h3>
    ${S.accounts.map(a => html`<div class="row" key=${a.id}><span>${a.name}<small class="muted">${a.username}</small></span><button class="ghost danger" onClick=${() => removeAccount(a)}>Remove</button></div>`)}
    <div class="row"><span></span><button class="ghost" onClick=${() => update({ dialog: 'account' })}><${Icon} name="plus" size=${14}/> Add CalDAV account</button></div>
    <div class="row"><span>Image storage<small class="muted">${HOSTS[S.imageHost]}</small></span><button class="ghost" onClick=${() => update({ dialog: 'storage' })}>Change…</button></div>
    <h3>This device</h3>
    <div class="row"><button class="ghost" onClick=${() => signOut(false)}>Sign out</button><button class="ghost" onClick=${() => signOut(true)}>Sign out everywhere</button></div>
    <p class="muted">Calen Web ${S.version} · times are shown in ${zone.replace(/_/g, ' ')}</p></div>
    <div class="buttons"><span class="grow"></span><button class="primary" onClick=${closeDialog}>Done</button></div></div><//>`;
}

const KEYS = [['N', 'New event'], ['Enter', 'Open the selected event'], ['Delete', 'Delete the selected event'], ['Ctrl+Z', 'Undo'], ['J / K', 'Next / previous event'], ['T', 'Today'], ['← / →', 'Previous / next'],
  ['D / W / M', 'Day, week or month'], ['/ or Ctrl+P', 'Search events'], ['> in search', 'Commands and settings'], ['Ctrl+,', 'Settings'], ['Ctrl+S or Ctrl+Enter', 'Save in the editor'], ['Esc', 'Close, or cancel a drag']];
export const Shortcuts = () => html`<${Overlay} close=${closeDialog}><div class="popover dialog small" role="dialog" aria-label="Keyboard shortcuts"><h2>Keyboard shortcuts</h2>
  <dl>${KEYS.map(([k, l]) => html`<dt key=${k}>${k}</dt><dd>${l}</dd>`)}</dl><div class="buttons"><span class="grow"></span><button class="primary" onClick=${closeDialog}>Close</button></div></div><//>`;

export function Menu() {
  const { o, x, y } = S.menu, box = useRef(), close = () => update({ menu: null });
  useLayoutEffect(() => {
    const r = box.current.getBoundingClientRect();
    box.current.style.left = Math.max(4, Math.min(x, innerWidth - r.width - 6)) + 'px';
    box.current.style.top = Math.max(4, y + r.height + 6 > innerHeight ? y - r.height : y) + 'px';
  });
  const item = (icon, label, run, cls = '') => html`<button class=${`ghost ${cls}`} role="menuitem" onClick=${() => { close(); run(); }}><${Icon} name=${icon} size=${14}/> ${label}</button>`;
  return html`<${Overlay} close=${close} cls="clear"><div class="popover menu" ref=${box} role="menu" onContextMenu=${e => e.preventDefault()}>
    ${item('pencil', o.readOnly ? 'Open…' : 'Edit…', () => openEvent(o))}
    ${o.meeting && item('video', `Join ${o.meeting.kind}`, () => openURL(o.meeting.url))}
    ${!o.readOnly && item('trash', 'Delete', () => deleteOcc(o), 'danger')}</div><//>`;
}

export function Toasts() {
  return html`<div class="toasts" role="status">${S.toasts.map(t => html`<div key=${t.id} class="popover toast"><span>${t.text}</span>
    ${t.action && html`<button class="link" onClick=${() => { closeToast(t.id); t.action.url ? openURL(t.action.url) : t.action.run(); }}>${t.action.label}</button>`}
    <button class="ghost" aria-label="Close" onClick=${() => closeToast(t.id)}><${Icon} name="close" size=${12}/></button></div>`)}</div>`;
}

const short = t => { const d = dayOf(t); return `${wd3(d)} ${dayOfMonth(d)} ${mon3(d)}${year(d) !== year(today()) ? ' ' + year(d) : ''}`; };
const ruleLabel = r => ({ 'FREQ=DAILY': 'every day', 'FREQ=WEEKLY;BYDAY=MO,TU,WE,TH,FR': 'every weekday', 'FREQ=WEEKLY': 'every week', 'FREQ=WEEKLY;INTERVAL=2': 'every 2 weeks', 'FREQ=MONTHLY': 'every month', 'FREQ=YEARLY': 'every year' })[r] || 'repeats';

export function QuickAdd() {
  const q = S.quick, p = q.preview, input = useRef(), close = () => update({ quick: null });
  useEffect(() => { input.current.focus(); }, []);
  const keys = e => {
    if (e.key === 'Enter' && !e.isComposing) { e.preventDefault(); quickSave(); }
    if (e.key === 'Tab' && !e.shiftKey) { e.preventDefault(); quickExpand(); }
  };
  let info = null;
  if (p) {
    const a = parseWall(p.start), b = parseWall(p.end), h24 = S.settings.time24h, last = dayOf(b - 1);
    const time = p.allDay ? (last > dayOf(a) ? `${short(a)} – ${short(b - 1)}` : `${short(a)} · all day`) : `${short(a)} · ${fmtTime(a, h24)} – ${last > dayOf(a) ? short(b) + ' ' : ''}${fmtTime(b, h24)}`;
    info = [['calendar', time], p.location && ['map_pin', p.location], p.url && ['video', p.url], p.rule && ['undo', ruleLabel(p.rule)], p.alert !== null && ['bell', alertLabel(p.alert)]].filter(Boolean);
  }
  return html`<${Overlay} close=${close} cls="high"><div class="popover quick" role="dialog" aria-label="Quick add">
    <input ref=${input} value=${q.text} onInput=${e => quickText(e.target.value)} onKeyDown=${keys} placeholder="Lunch with Sam tomorrow 12:30 at Café Luna /work !15m" enterkeyhint="done" aria-label="New event"/>
    ${p && html`<div class="preview"><b>${p.title}</b>${info.map(([i, t]) => html`<span key=${i}><${Icon} name=${i} size=${13}/> ${t}</span>`)}<span><i class="dot" style=${{ '--c': p.color }}></i> ${p.calName}</span></div>`}
    ${q.error && html`<p class="error">${q.error}</p>`}
    <div class="buttons"><small class="muted keys">Enter to add · Tab for all details</small><span class="grow"></span><button class="ghost" onClick=${quickExpand}>All details…</button><button class="primary" disabled=${!q.text.trim() || q.busy} onClick=${quickSave}>Add</button></div></div><//>`;
}

// ---------- command palette ----------

function commands() {
  const s = S.settings, cur = b => b ? 'current' : '', list = [
    [`Do Not Disturb: turn ${quiet() ? 'off' : 'on'}`, 'Pause event alerts', quiet() ? dnd.off : dnd.on],
    ['Do Not Disturb: for 1 hour', '', () => dnd.hours(1)], ['Do Not Disturb: for 3 hours', '', () => dnd.hours(3)], ['Do Not Disturb: until tomorrow morning', '', dnd.tomorrow],
    ['New event', 'N', () => openQuick()], ['Go to today', 'T', goToday],
    ['View: Day', 'D', () => setView('day')], ['View: Week', 'W', () => setView('week')], ['View: Month', 'M', () => setView('month')],
    ['Toggle sidebar', '', () => setSettings({ sidebar: !s.sidebar })], ['Sync now', '', syncNow], ['Add CalDAV account…', 'Nextcloud, Fastmail, iCloud…', () => update({ dialog: 'account' })],
    ['Settings', 'Ctrl+,', () => update({ dialog: 'settings' })],
    ...[['system', 'System'], ['dark', 'Dark'], ['light', 'Light']].map(([v, l]) => [`Theme: ${l}`, cur(s.theme === v), () => setSettings({ theme: v })]),
    ['Notifications: send a test alert', '', testAlert],
    [`Event alerts: turn ${s.notifications ? 'off' : 'on'}`, `Currently ${s.notifications ? 'on' : 'off'}`, () => setSettings({ notifications: !s.notifications })],
    ['Time format: 24-hour', cur(s.time24h), () => setSettings({ time24h: true })], ['Time format: 12-hour', cur(!s.time24h), () => setSettings({ time24h: false })],
    ...[[0, 'Monday'], [6, 'Sunday'], [5, 'Saturday']].map(([v, l]) => [`Week starts on ${l}`, cur(s.weekStart === v), () => setSettings({ weekStart: v })]),
    ['Typed dates: day/month (18/11)', cur(!s.monthFirst), () => setSettings({ monthFirst: false })], ['Typed dates: month/day (11/18)', cur(s.monthFirst), () => setSettings({ monthFirst: true })],
    ['Image storage: set up uploads…', `Currently: ${HOSTS[S.imageHost]}`, () => update({ dialog: 'storage' })],
    ['Keyboard shortcuts', '', () => update({ dialog: 'shortcuts' })],
    ...DATE_FORMATS.map(f => [`Date format: ${f} (${fmtDate(today(), f)})`, cur(s.dateFormat === f), () => setSettings({ dateFormat: f })]),
    ...[null, 0, 5, 10, 15, 30, 60].map(m => [`Default alert: ${alertLabel(m).toLowerCase()}`, cur(s.defaultAlert === m), () => setSettings({ defaultAlert: m })]),
    ...[15, 30, 45, 60, 90, 120].map(m => [`Default event length: ${m} min`, cur(s.defaultDuration === m), () => setSettings({ defaultDuration: m })]),
    ...S.calendars.map(c => [`${c.visible ? 'Hide' : 'Show'} calendar: ${c.name}`, '', () => setVisible(c, !c.visible)]),
    ...writable().map(c => [`Default calendar: ${c.name}`, cur((defaultCalendar() || {}).id === c.id), () => setSettings({ defaultCalendar: c.id })]),
    ...S.accounts.map(a => [`Remove account: ${a.name} (${a.username})`, '', () => removeAccount(a)]),
    ['Sign out', '', () => signOut(false)],
  ];
  return list.map(([title, detail, run]) => ({ title, detail, run }));
}

export function Palette() {
  const [q, setQ] = useState(S.palette.text), [hits, setHits] = useState([]), [sel, setSel] = useState(0);
  const input = useRef(), list = useRef(), seq = useRef(0), close = () => update({ palette: null });
  const cmd = q.startsWith('>'), h24 = S.settings.time24h;
  useEffect(() => { input.current.focus(); input.current.setSelectionRange(99, 99); }, []);
  useEffect(() => {
    if (cmd) return;
    const n = ++seq.current;
    api('GET', 'search?q=' + encodeURIComponent(q.trim())).then(r => { if (n === seq.current) setHits(r); }, fail);
  }, [q]);
  const words = q.slice(1).toLowerCase().split(/\s+/).filter(Boolean);
  const items = cmd ? commands().filter(c => words.every(w => c.title.toLowerCase().includes(w))) : hits.map(o => {
    const a = parseWall(o.start), d = dayOf(a);
    return { o, title: o.title, detail: `${wd3(d)} ${dayOfMonth(d)} ${mon3(d)} ${year(d)}${o.allDay ? '' : ' · ' + fmtTime(a, h24)}${o.location ? ' · ' + o.location : ''}`, run: () => show({ ...o, a, b: parseWall(o.end) }) };
  });
  const at = Math.min(sel, items.length - 1);
  useLayoutEffect(() => { const el = list.current.children[at]; if (el) el.scrollIntoView({ block: 'nearest' }); }, [at]);
  const run = i => { if (items[i]) { close(); items[i].run(); } };
  const keys = e => {
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') { e.preventDefault(); setSel(Math.max(0, Math.min(items.length - 1, at + (e.key === 'ArrowDown' ? 1 : -1)))); }
    if (e.key === 'Enter' && !e.isComposing) { e.preventDefault(); run(at); }
  };
  return html`<${Overlay} close=${close} cls="high"><div class="popover palette" role="dialog" aria-label="Search">
    <input ref=${input} value=${q} onInput=${e => { setQ(e.target.value); setSel(0); }} onKeyDown=${keys} placeholder="Search events, or type > for commands" autocapitalize="off" spellcheck=${false} aria-label="Search"/>
    <div class="results" ref=${list}>${items.map((it, i) => html`<button key=${it.o ? key(it.o) : it.title} class=${i === at ? 'sel' : ''} onClick=${() => run(i)} tabindex="-1">
      ${it.o && html`<i class="dot" style=${{ '--c': it.o.color }}></i>`}<span>${it.title}</span><small>${it.detail}</small></button>`)}
      ${!items.length && html`<p class="muted">${q.trim() ? 'Nothing found' : 'No upcoming events'}</p>`}</div></div><//>`;
}

// ---------- image viewer ----------

export function Viewer() {
  const { images, i } = S.viewer, [v, setV] = useState({ z: 1, x: 0, y: 0 }), [bad, setBad] = useState(false), pts = useRef(new Map()), box = useRef();
  const url = images[i], close = () => update({ viewer: null });
  const move = n => update({ viewer: { images, i: (i + n + images.length) % images.length } });
  useEffect(() => { setV({ z: 1, x: 0, y: 0 }); setBad(false); }, [i]);
  useEffect(() => {
    const keys = e => { if (e.key === 'ArrowLeft') move(-1); else if (e.key === 'ArrowRight') move(1); };
    addEventListener('keydown', keys);
    return () => removeEventListener('keydown', keys);
  }, [i]);
  // zoom keeps the point under the pointer in place.
  const zoom = (f, cx, cy) => setV(o => {
    const z = Math.min(8, Math.max(1, o.z * f)), r = box.current.getBoundingClientRect(), px = cx - r.left - r.width / 2, py = cy - r.top - r.height / 2, k = z / o.z;
    return z === 1 ? { z, x: 0, y: 0 } : { z, x: px - (px - o.x) * k, y: py - (py - o.y) * k };
  });
  useEffect(() => {
    const el = box.current, wheel = e => { e.preventDefault(); zoom(Math.exp(-e.deltaY / 400), e.clientX, e.clientY); };
    el.addEventListener('wheel', wheel, { passive: false });
    return () => el.removeEventListener('wheel', wheel);
  }, []);
  const down = e => { pts.current.set(e.pointerId, [e.clientX, e.clientY]); e.currentTarget.setPointerCapture(e.pointerId); pts.start = [e.clientX, e.clientY]; };
  const drag = e => {
    const p = pts.current, old = p.get(e.pointerId);
    if (!old) return;
    const now = [e.clientX, e.clientY];
    if (p.size === 2) {
      const other = [...p].find(([id]) => id !== e.pointerId)[1], dist = q => Math.hypot(q[0] - other[0], q[1] - other[1]);
      zoom(dist(now) / Math.max(1, dist(old)), (now[0] + other[0]) / 2, (now[1] + other[1]) / 2);
    } else if (v.z > 1) setV(o => ({ ...o, x: o.x + now[0] - old[0], y: o.y + now[1] - old[1] }));
    p.set(e.pointerId, now);
  };
  const up = e => {
    const one = pts.current.size === 1;
    pts.current.delete(e.pointerId);
    if (!one || e.type !== 'pointerup' || v.z > 1 || !pts.start) return;
    const dx = e.clientX - pts.start[0];
    if (Math.abs(dx) > 60 && images.length > 1) move(dx < 0 ? 1 : -1);
  };
  return html`<div class="viewer" role="dialog" aria-label="Image">
    <div class="stage" ref=${box} onPointerDown=${down} onPointerMove=${drag} onPointerUp=${up} onPointerCancel=${up} onDblClick=${e => v.z > 1 ? setV({ z: 1, x: 0, y: 0 }) : zoom(2.5, e.clientX, e.clientY)}>
      ${bad ? html`<p>This image can't be loaded.</p>` : html`<img key=${url} src=${url} alt="" draggable=${false} referrerpolicy="no-referrer" onError=${() => setBad(true)} style=${{ transform: `translate(${v.x}px, ${v.y}px) scale(${v.z})` }}/>`}</div>
    <div class="vtop"><span>${images.length > 1 ? `${i + 1} of ${images.length}` : ''}</span><span class="grow"></span>
      ${safeURL(url) && html`<button class="ghost" onClick=${() => openURL(url)}><${Icon} name="external"/> Open original</button>`}<button class="ghost" onClick=${close} aria-label="Close"><${Icon} name="close"/></button></div>
    ${images.length > 1 && html`<button class="ghost prev" onClick=${() => move(-1)} aria-label="Previous image"><${Icon} name="chevron_left" size=${24}/></button><button class="ghost next" onClick=${() => move(1)} aria-label="Next image"><${Icon} name="chevron_right" size=${24}/></button>`}</div>`;
}
