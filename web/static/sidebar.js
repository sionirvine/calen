// Mini-month, the week's events and the calendar list. Port of app/src/views/sidebar.rs.
import { html, useRef, useLayoutEffect, DAYS, MONTHS, dayOf, dayOfMonth, month, year, mon3, wd3, weekday, firstOfMonth, fmtDate, fmtTime, openURL } from './lib.js';
import { S, update, key, today, lastDay, firstDay, go, shiftMini, show, openEvent, openQuick, setVisible, setSettings, quiet } from './state.js';
import { openMenu, dots } from './grid.js';
import { signOut } from './dialogs.js';
import { Icon } from './icons.js';

function MiniMonth() {
  const m = S.mini, first = firstDay(m);
  const list = m === firstOfMonth(S.anchor) ? S.occs : S.miniOccs;
  return html`<div class="mini">
    <div class="minihead"><h2>${MONTHS[month(m)]} <em>${year(m)}</em></h2>
      <button class="ghost" onClick=${() => shiftMini(-1)} aria-label="Previous month"><${Icon} name="chevron_left"/></button>
      <button class="ghost" onClick=${() => shiftMini(1)} aria-label="Next month"><${Icon} name="chevron_right"/></button></div>
    <div class="miniweek names">${Array.from({ length: 7 }, (_, i) => html`<span key=${i} class=${weekday(first + i) === weekday(today()) ? 'today' : ''}>${wd3(first + i)}</span>`)}</div>
    ${Array.from({ length: 6 }, (_, w) => first + w * 7).map(s => html`<div key=${s} class=${`miniweek ${S.view === 'week' && firstDay(S.anchor) === s ? 'picked' : ''}`}>
      ${Array.from({ length: 7 }, (_, i) => s + i).map(d => html`<button key=${d} class=${`${month(d) !== month(m) ? 'out' : ''} ${d === today() ? 'today' : ''} ${d === S.anchor ? 'picked' : ''}`}
        onClick=${() => go(d, { drawer: false })}>${dayOfMonth(d)}${dots(list, d)}</button>`)}</div>`)}
  </div>`;
}

function heading(d) {
  const date = fmtDate(d, S.settings.dateFormat), t = today();
  return `${d === t ? 'Today' : d === t + 1 ? 'Tomorrow' : DAYS[weekday(d)]}  ${date}`;
}

function when(o, d) {
  const h24 = S.settings.time24h, s = dayOf(o.a) === d, e = lastDay(o) === d;
  return s && e ? `${fmtTime(o.a, h24)} – ${fmtTime(o.b, h24)}` : s ? `${fmtTime(o.a, h24)} →` : e ? `→ ${fmtTime(o.b, h24)}` : 'all day';
}

export function Item({ o, day, tap }) {
  const over = o.b <= S.now, soon = o.a - S.now < 15;
  const props = {
    'data-k': key(o), tabindex: 0, role: 'button', onClick: () => tap ? openEvent(o) : show(o), onDblClick: () => openEvent(o), onContextMenu: e => openMenu(e, o),
    onKeyDown: e => { if (e.key === 'Enter' && e.target === e.currentTarget) { e.stopPropagation(); openEvent(o); } }, style: { '--c': o.color },
  };
  const cls = `${S.selected === key(o) ? 'sel' : ''} ${S.dropping === key(o) ? 'drop' : ''}`;
  if (o.allDay) return html`<div class=${'item chip ' + cls} ...${props}><b>${o.title}</b></div>`;
  return html`<div class=${'item ' + cls} ...${props}><i class="dot"></i>
    <div class="what"><span class="muted">${when(o, day)} ${o.meeting && html`<${Icon} name="video" size=${12}/>`} ${o.images ? html`<${Icon} name="image" size=${12}/>` : ''}</span>
      <b>${o.title}</b>${o.location && html`<span class="muted">${o.location}</span>`}</div>
    ${o.meeting && !over && html`<button class=${`join ${soon ? '' : 'outline'}`} onClick=${e => { e.stopPropagation(); openURL(o.meeting.url); }}>Join</button>`}
  </div>`;
}

export const eventsOn = d => S.occs.filter(o => dayOf(o.a) <= d && lastDay(o) >= d);

function Agenda() {
  const start = firstDay(S.anchor), end = start + 6, list = useRef();
  useLayoutEffect(() => {
    const el = list.current.querySelector('.picked');
    if (el) list.current.scrollTop = el.offsetTop - list.current.offsetTop;
  }, [S.anchor, S.range && S.range[0], S.occs.length > 0]);
  const label = month(start) === month(end) ? `Week of ${dayOfMonth(start)} – ${dayOfMonth(end)} ${MONTHS[month(end)]}` : `Week of ${dayOfMonth(start)} ${mon3(start)} – ${dayOfMonth(end)} ${mon3(end)}`;
  return html`<h3>${label}</h3><div class="list" ref=${list}>
    ${Array.from({ length: 7 }, (_, i) => start + i).map(d => {
      const items = eventsOn(d), picked = d === S.anchor;
      if (!items.length && !picked && d !== today()) return null;
      return html`<section key=${d}><h4 class=${`${picked ? 'picked' : ''} ${d === today() ? 'today' : ''}`}>${heading(d)}</h4>
        ${items.length ? items.map(o => html`<${Item} key=${key(o)} o=${o} day=${d}/>`) : html`<p class="muted">Nothing scheduled</p>`}</section>`;
    })}<div class="room"></div></div>`;
}

function Calendars() {
  return html`<h3>Calendars</h3><div class="list">${S.accounts.map(a => html`<section key=${a.id}><h4>${a.name}</h4>
    ${S.calendars.filter(c => c.account === a.id).map(c => html`<label key=${c.id} class="cal" style=${{ '--c': c.color }}>
      <input type="checkbox" checked=${c.visible} onChange=${e => setVisible(c, e.target.checked)}/><span>${c.name}</span>${c.readOnly && html`<small>read-only</small>`}</label>`)}</section>`)}
    <button class="ghost wide" onClick=${() => update({ dialog: 'account' })}><${Icon} name="plus" size=${14}/> Add account</button></div>`;
}

export function Sidebar() {
  const q = quiet();
  return html`<aside class="sidebar">
    <div class="sidetop"><button class="ghost" title="Hide sidebar" aria-label="Hide sidebar" onClick=${() => S.drawer ? update({ drawer: false }) : setSettings({ sidebar: false })}><${Icon} name="sidebar"/></button>
      <span class="grow"></span><button class="ghost" title="New event (N)" aria-label="New event" onClick=${() => openQuick()}><${Icon} name="plus" size=${18}/></button></div>
    <${MiniMonth}/>
    ${S.showCalendars ? html`<${Calendars}/>` : html`<${Agenda}/>`}
    <div class="sidefoot">
      <button class=${`ghost ${q ? 'on' : ''}`} onClick=${() => setSettings({ dndUntil: q ? 0 : -1 })}><${Icon} name=${q ? 'bell_off' : 'bell'} size=${15}/> ${q ? 'Do Not Disturb' : 'Alerts on'}</button>
      <span class="grow"></span>
      <button class="ghost" onClick=${() => update({ showCalendars: !S.showCalendars })}>${S.showCalendars ? 'Agenda' : 'Calendars'} <${Icon} name="chevron_down" size=${12}/></button>
      <button class="ghost" title="Settings (Ctrl+,)" aria-label="Settings" onClick=${() => update({ dialog: 'settings', drawer: false })}><${Icon} name="settings" size=${15}/></button>
      <button class="ghost" title="Sign out" aria-label="Sign out" onClick=${() => signOut(false)}><${Icon} name="sign_out" size=${15}/></button>
    </div></aside>`;
}
