// The event editor. Port of app/src/views/editor.rs.
import { html, useRef, useEffect, fmtTime, findMeeting, mapLink, openURL, touch, dayNum, dayStr, DAY } from './lib.js';
import { S, update, edit, save, closeEditor, deleteOcc, attach, writable, time } from './state.js';
import { Icon } from './icons.js';

export const alertLabel = m => m === null ? 'None' : m === 0 ? 'At start' : m % 1440 === 0 ? `${m / 1440} day${m > 1440 ? 's' : ''} before` : m % 60 === 0 ? `${m / 60} h before` : `${m} min before`;
const ALERTS = [null, 0, 5, 10, 15, 30, 60, 120, 1440];
const REPEATS = [['', 'Never'], ['FREQ=DAILY', 'Every day'], ['FREQ=WEEKLY;BYDAY=MO,TU,WE,TH,FR', 'Every weekday'], ['FREQ=WEEKLY', 'Every week'],
  ['FREQ=WEEKLY;INTERVAL=2', 'Every 2 weeks'], ['FREQ=MONTHLY', 'Every month'], ['FREQ=YEARLY', 'Every year']];

export function Editor() {
  const e = S.editor, title = useRef(), file = useRef();
  useEffect(() => { if (!touch() || (e.isNew && !e.uploads.length)) title.current.focus(); }, [e.id]);
  const set = (p, extra) => edit({ ...p, dirty: true, error: null, ...extra });
  const ro = e.readOnly;

  // Moving the start keeps the length.
  const minutes = s => +s.slice(0, 2) * 60 + +s.slice(3, 5);
  const start = p => {
    const n = { ...e, ...p }, out = { ...p };
    if (n.sd && n.ed && e.sd && n.st && e.st && e.et) {
      const at = x => dayNum(x.sd) * DAY + (x.allDay ? 0 : minutes(x.st)), end = dayNum(e.ed) * DAY + (e.allDay ? 0 : minutes(e.et));
      const len = end - at(e), b = at(n) + len;
      if (len >= 0) { out.ed = dayStr(Math.floor(b / DAY)); if (!e.allDay) out.et = time(b); }
    }
    set(out);
  };
  const allDay = on => {
    const p = { allDay: on };
    if (!on && e.st === e.et && e.sd === e.ed) { p.st = '09:00'; p.et = time(540 + S.settings.defaultDuration); }
    if (e.isNew && !e.alertTouched) p.alert = on ? null : S.settings.defaultAlert;
    set(p);
  };

  const meet = findMeeting(`${e.url}\n${e.location}\n${e.notes}`), map = mapLink(e.location, e.url);
  const cals = writable(), color = (S.calendars.find(c => c.id === e.cal) || {}).color || e.color;
  const manyAlerts = !e.isNew && e.alerts > 1 && !e.alertTouched;
  const alerts = ALERTS.includes(e.alert) ? ALERTS : [...ALERTS, e.alert].sort((a, b) => (a ?? -1) - (b ?? -1));
  const uploading = e.uploads.length > 0;
  const progress = uploading ? e.uploads.reduce((n, u) => n + u.progress * u.count, 0) / e.uploads.reduce((n, u) => n + u.count, 0) : 0;
  const submit = ev => { ev.preventDefault(); save(); };

  return html`<div class="overlay editorlayer" onPointerDown=${ev => { if (ev.target === ev.currentTarget && !e.dirty) closeEditor(); }}>
    <form class=${`editor popover ${S.dropping === 'editor' ? 'drop' : ''}`} onSubmit=${submit} role="dialog" aria-label=${e.isNew ? 'New event' : 'Event'}>
      <div class="scroll">
      <input class="title" ref=${title} value=${e.title} placeholder="New event" readonly=${ro} onInput=${ev => set({ title: ev.target.value })} maxlength="500" aria-label="Title"/>
      <div class="line"><${Icon} name="map_pin" size=${15}/><input value=${e.location} placeholder="Add location or paste a Google Maps link" readonly=${ro} onInput=${ev => set({ location: ev.target.value })} aria-label="Location"/>
        ${map && html`<button type="button" class="link" onClick=${() => openURL(map)}>Map ↗</button>`}</div>
      <div class="line"><${Icon} name="video" size=${15}/><input value=${e.url} placeholder="Add URL or meeting link" readonly=${ro} onInput=${ev => set({ url: ev.target.value })} inputmode="url" autocapitalize="off" aria-label="Link"/>
        ${meet ? html`<button type="button" class="join" onClick=${() => openURL(meet.url)}>Join ${meet.kind}</button>` : /^https?:\/\//.test(e.url) && html`<button type="button" class="link" onClick=${() => openURL(e.url)}>Open ↗</button>`}</div>
      <hr/>
      <fieldset disabled=${ro}>
        <label><span>all-day</span><input type="checkbox" checked=${e.allDay} onChange=${ev => allDay(ev.target.checked)}/></label>
        <div class="field"><span>starts</span><input type="date" value=${e.sd} required onChange=${ev => start({ sd: ev.target.value })} aria-label="Start date"/>
          ${!e.allDay && html`<input type="time" value=${e.st} required onChange=${ev => start({ st: ev.target.value })} aria-label="Start time"/>`}</div>
        <div class="field"><span>ends</span><input type="date" value=${e.ed} required onChange=${ev => set({ ed: ev.target.value })} aria-label="End date"/>
          ${!e.allDay && html`<input type="time" value=${e.et} required onChange=${ev => set({ et: ev.target.value })} aria-label="End time"/>`}</div>
        <label><span>calendar</span><i class="dot" style=${{ '--c': color }}></i>
          <select value=${e.cal} onChange=${ev => set({ cal: ev.target.value })}>${(ro ? S.calendars : cals).map(c => html`<option key=${c.id} value=${c.id}>${c.name}</option>`)}</select></label>
        <label><span>alert</span><select value=${manyAlerts ? 'many' : String(e.alert)} onChange=${ev => set({ alert: ev.target.value === 'null' ? null : +ev.target.value, alertTouched: true })}>
          ${manyAlerts && html`<option value="many">${e.alerts} alerts</option>`}
          ${alerts.map(m => html`<option key=${m} value=${String(m)}>${alertLabel(m)}</option>`)}</select></label>
        <label><span>repeat</span><select value=${e.rule} onChange=${ev => set({ rule: ev.target.value })}>
          ${REPEATS.map(([v, l]) => html`<option key=${v} value=${v}>${l}</option>`)}
          ${[...new Set([e.ruleWas, e.rule])].filter(r => r && !REPEATS.some(x => x[0] === r)).map(r => html`<option key=${r} value=${r} title=${r}>Custom</option>`)}</select></label>
      </fieldset>
      <textarea value=${e.notes} placeholder="Notes" readonly=${ro} onInput=${ev => set({ notes: ev.target.value })} rows="4" aria-label="Notes"></textarea>
      ${(e.images.length > 0 || uploading) && html`<div class="thumbs">
        ${e.images.map((u, i) => html`<div key=${u} class="thumb"><button type="button" onClick=${() => update({ viewer: { images: e.images, i } })} aria-label=${`Open image ${i + 1}`}><${Thumb} url=${u}/></button>
          ${!ro && html`<button type="button" class="x" title="Remove from the event" aria-label="Remove image" onClick=${() => set({ images: e.images.filter(x => x !== u) })}><${Icon} name="close" size=${10}/></button>`}</div>`)}
        ${e.uploads.flatMap(u => Array.from({ length: u.count }, (_, i) => html`<div key=${u.batch + i} class="thumb wait"><i style=${{ width: u.progress * 100 + '%' }}></i>${Math.round(u.progress * 100)}%</div>`))}</div>`}
      ${!ro && html`<div><input ref=${file} type="file" accept="image/*" multiple hidden onChange=${ev => { attach(ev.target.files); ev.target.value = ''; }}/>
        <button type="button" class="ghost add" onClick=${() => S.imageHost === 'off' ? update({ dialog: 'storage' }) : file.current.click()}><${Icon} name="image" size=${14}/>
          ${S.imageHost === 'off' ? 'Set up image uploads…' : S.dropping === 'editor' ? 'Drop to attach' : touch() ? 'Add image' : 'Add image, or drop or paste one here'}</button></div>`}
      </div>
      ${e.error && html`<p class="error" role="alert">${e.error}</p>`}
      <div class="buttons">
        ${!e.isNew && !ro && html`<button type="button" class="ghost danger" onClick=${() => deleteOcc({ ...e.occ, rev: e.rev })}><${Icon} name="trash" size=${14}/> Delete</button>`}
        <span class="grow"></span>
        <button type="button" class="ghost" onClick=${closeEditor}>${ro ? 'Close' : 'Cancel'}</button>
        ${!ro && html`<button class="primary" disabled=${e.saving || e.waiting}>${e.waiting ? `Uploading ${Math.round(progress * 100)}%…` : e.saving ? 'Saving…' : e.isNew ? 'Add Event' : 'Save'}</button>`}
      </div>
    </form></div>`;
}

const Thumb = ({ url }) => html`<img src=${url} alt="" loading="lazy" referrerpolicy="no-referrer" draggable=${false} onError=${ev => ev.target.parentNode.classList.add('broken')}/>`;
