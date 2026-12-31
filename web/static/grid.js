// Day/Week time grid and Month grid, with dragging. Port of app/src/views/{week,month,grid}.rs.
import { html, useState, useEffect, useLayoutEffect, useRef, DAY, DAYS, dayOf, minOf, weekday, dayOfMonth, month, mon3, wd3, fmtTime, firstOfMonth, longDate } from './lib.js';
import { S, update, key, today, lastDay, occ, go, openEvent, newEvent, moveOcc, openQuick, firstDay } from './state.js';
import { Icon } from './icons.js';

const HOUR = 52, SNAP = 15, GRIP = 7;
const snap = t => Math.round(t / SNAP) * SNAP;
const isBar = o => o.allDay || o.b - o.a >= DAY;          // drawn above the time grid
const spansDays = o => o.allDay || lastDay(o) !== dayOf(o.a); // drawn as a bar in Month

export const openMenu = (e, o) => { e.preventDefault(); update({ selected: key(o), menu: { o, x: e.clientX, y: e.clientY } }); };

// lanes packs bars into rows. Returns [occurrence, first column, last column, lane].
function lanes(list, first, n) {
  const last = first + n - 1, rows = [], out = [];
  list.filter(o => lastDay(o) >= first && dayOf(o.a) <= last)
    .map(o => [o, Math.max(dayOf(o.a), first) - first, Math.min(lastDay(o), last) - first])
    .sort((x, y) => x[1] - y[1] || (y[2] - y[1]) - (x[2] - x[1]) || x[0].a - y[0].a)
    .forEach(([o, c0, c1]) => {
      let l = 0;
      while (rows[l] && rows[l].slice(c0, c1 + 1).some(Boolean)) l++;
      rows[l] ??= Array(n).fill(false);
      rows[l].fill(true, c0, c1 + 1);
      out.push([o, c0, c1, l]);
    });
  return out;
}

// columns lays out one day's events, side by side where they overlap.
function columns(list, day) {
  const d0 = day * DAY, items = [];
  for (const o of list) {
    if (o.a >= d0 + DAY || Math.max(o.b, o.a + 1) <= d0) continue;
    const s = Math.max(o.a, d0) - d0;
    items.push({ o, s, e: Math.max(Math.min(o.b, d0 + DAY) - d0, s + 20) });
  }
  items.sort((x, y) => x.s - y.s || y.e - x.e);
  let cluster = [], ends = [], until = -1;
  const flush = () => { for (const i of cluster) i.n = ends.length; cluster = []; ends = []; };
  for (const i of items) {
    if (i.s >= until) flush();
    let c = ends.findIndex(e => e <= i.s);
    if (c < 0) c = ends.length;
    ends[c] = i.e;
    i.c = c;
    until = Math.max(until, i.e);
    cluster.push(i);
  }
  flush();
  return items;
}

function Block({ o, s, e, c = 0, n = 1, ghost, faded }) {
  const h24 = S.settings.time24h, top = s / 60 * HOUR + 1, height = Math.max((e - s) / 60 * HOUR - 2, 16);
  const style = { '--c': o.color, top: top + 'px', height: height + 'px', left: `calc(${c / n * 100}% + 1px)`, width: `calc(${100 / n}% - 4px)` };
  const cls = `block ${S.selected === key(o) ? 'sel' : ''} ${ghost ? 'ghost' : ''} ${faded ? 'faded' : ''} ${height < 30 ? 'tiny' : ''} ${S.dropping === key(o) ? 'drop' : ''}`;
  // Only whole lines: the time, the title, then the place if there's room.
  const lines = Math.max(2, Math.floor((height - 2) / 14)), place = o.location && lines > 2;
  const label = `${o.title}, ${fmtTime(o.a, h24)} to ${fmtTime(o.b, h24)}`;
  return html`<div class=${cls} style=${style} data-k=${ghost ? null : key(o)} title=${ghost ? null : label}>
    ${height < 30 ? html`<div class="t"><b>${o.title}</b> <span class="sub">${fmtTime(o.a, h24)}</span></div>` : html`
      <div class="sub when">${fmtTime(o.a, h24)} – ${fmtTime(o.b, h24)}${o.meeting && html`<i class="dot"></i>`}${o.images ? html`<${Icon} name="image" size=${11}/>` : ''}</div>
      <div class="t" style=${{ WebkitLineClamp: String(lines - 1 - (place ? 1 : 0)) }}><b>${o.title}</b></div>
      ${place && html`<div class="sub loc">${o.location}</div>`}`}
    ${!o.readOnly && !ghost && html`<div class="grip"></div>`}
  </div>`;
}

const Bar = ({ o, style, ghost, faded }) => html`<div class=${`bar ${S.selected === key(o) ? 'sel' : ''} ${ghost ? 'ghost' : ''} ${faded ? 'faded' : ''} ${S.dropping === key(o) ? 'drop' : ''}`}
  style=${{ '--c': o.color, ...style }} data-k=${ghost ? null : key(o)} title=${o.title}>${o.title}</div>`;

// drag follows a pointer that went down on the grid. With a finger it starts
// after a long press, so that scrolling keeps working. begin() is called when
// the drag starts, move(event) on every movement and end(event, moved) at the end.
let dragging = false;
function drag(e, { begin, move, end, tap }) {
  const finger = e.pointerType !== 'mouse', x0 = e.clientX, y0 = e.clientY, target = e.currentTarget;
  let started = false, moved = false, last = e;
  const start = () => { started = dragging = true; begin(finger); if (finger && navigator.vibrate) navigator.vibrate(15); };
  const timer = finger && setTimeout(start, 380);
  const scroller = target.closest('.scroller');
  // Near an edge, scroll along.
  const edge = setInterval(() => {
    if (!started || !moved || !scroller) return;
    const r = scroller.getBoundingClientRect(), top = r.top + (scroller.querySelector('.head')?.offsetHeight || 0);
    const by = last.clientY < top + 28 ? -10 : last.clientY > r.bottom - 28 ? 10 : 0;
    if (by) { scroller.scrollTop += by; move(last); }
  }, 30);
  const onMove = ev => {
    if (ev.pointerId !== e.pointerId) return;
    last = ev;
    const far = Math.hypot(ev.clientX - x0, ev.clientY - y0) > (finger ? 8 : 4);
    if (!started) {
      if (!far) return;
      if (finger) return stop(); // it's a scroll
      start();
    }
    if (far) moved = true;
    if (moved) move(ev);
  };
  const stop = () => {
    clearTimeout(timer); clearInterval(edge);
    removeEventListener('pointermove', onMove); removeEventListener('pointerup', onUp); removeEventListener('pointercancel', cancel); removeEventListener('keydown', onKey, true);
    dragging = false;
  };
  const cancel = () => { stop(); if (started) end(null, false); };
  const onUp = ev => {
    if (ev.pointerId !== e.pointerId) return;
    stop();
    if (started) end(ev, moved); else if (tap) tap(ev, finger);
  };
  const onKey = ev => { if (ev.key === 'Escape' && started) { ev.stopPropagation(); ev.preventDefault(); cancel(); } };
  addEventListener('pointermove', onMove); addEventListener('pointerup', onUp); addEventListener('pointercancel', cancel); addEventListener('keydown', onKey, true);
}
// Once a long press became a drag, the page must not scroll under the finger.
addEventListener('touchmove', e => { if (dragging) e.preventDefault(); }, { passive: false });

const select = o => update({ selected: o ? key(o) : null });
const hit = e => { const el = e.target.closest('[data-k]'); return el ? occ(el.dataset.k) : null; };
const contextMenu = e => { const o = hit(e); if (o && !dragging && e.pointerType !== 'touch') openMenu(e, o); else e.preventDefault(); };

// useSwipe calls back with -1 or 1 on a horizontal swipe.
function useSwipe(by) {
  const from = useRef(null);
  return {
    onTouchStart: e => { from.current = e.touches.length === 1 ? [e.touches[0].clientX, e.touches[0].clientY, Date.now()] : null; },
    onTouchEnd: e => {
      if (!from.current || dragging) return;
      const [x, y, t] = from.current, dx = e.changedTouches[0].clientX - x, dy = e.changedTouches[0].clientY - y;
      if (Math.abs(dx) > 60 && Math.abs(dx) > 2 * Math.abs(dy) && Date.now() - t < 600) by(dx < 0 ? 1 : -1);
    },
  };
}

export function TimeGrid({ days, strip }) {
  const scroller = useRef(), cols = useRef(), head = useRef();
  const [ghost, setGhost] = useState(null); // { o, a, b } or { create, a, b } or { bar, o, a, b }
  const n = days.length, h24 = S.settings.time24h, now = S.now;
  const bars = S.occs.filter(isBar), timed = S.occs.filter(o => !isBar(o));
  const packed = lanes(bars, days[0], n), laneCount = packed.reduce((m, x) => Math.max(m, x[3] + 1), 0);

  useLayoutEffect(() => { scroller.current.scrollTop = Math.max(0, S.settings.dayStartHour * HOUR - 6); }, []);
  useEffect(() => {
    if (S.scrollTo === null) return;
    const y = minOf(S.scrollTo) / 60 * HOUR, el = scroller.current, view = el.clientHeight - head.current.offsetHeight;
    if (y < el.scrollTop + 20 || y > el.scrollTop + view - 60) el.scrollTo({ top: y - view / 3, behavior: 'smooth' });
    update({ scrollTo: null });
  }, [S.scrollTo]);

  // at is the day column and time under the pointer.
  const at = e => {
    const r = cols.current.getBoundingClientRect();
    const i = Math.min(n - 1, Math.max(0, Math.floor((e.clientX - r.left) / r.width * n)));
    return { day: days[i], t: days[i] * DAY + Math.min(DAY, Math.max(0, (e.clientY - r.top) / HOUR * 60)) };
  };

  const down = e => {
    if (e.button !== 0 || e.target.closest('button, a')) return;
    const o = hit(e), p = at(e);
    const tap = (ev, finger) => { if (o && finger) openEvent(o); else select(o); };
    if (o && o.readOnly) return drag(e, { begin() {}, move() {}, end: () => select(o), tap });
    if (o && e.target.closest('.grip')) {
      let b = o.b;
      return drag(e, {
        begin: () => { select(o); setGhost({ o, a: o.a, b }); },
        move: ev => { b = Math.max(o.a + SNAP, snap(at(ev).t)); setGhost({ o, a: o.a, b }); },
        end: (ev, moved) => { setGhost(null); if (ev && moved) moveOcc(o, o.a, b); }, tap,
      });
    }
    if (o) {
      const grab = p.t - o.a;
      let a = o.a;
      return drag(e, {
        begin: () => { select(o); setGhost({ o, a, b: o.b }); },
        move: ev => {
          a = Math.min(Math.max(snap(at(ev).t - grab), days[0] * DAY), days[n - 1] * DAY + DAY - SNAP);
          setGhost({ o, a, b: a + o.b - o.a });
        },
        end: (ev, moved) => { setGhost(null); if (!ev) return; if (moved) moveOcc(o, a, a + o.b - o.a); else update({ menu: { o, x: ev.clientX, y: ev.clientY } }); }, tap,
      });
    }
    // Empty space: draw a new event.
    const day0 = p.day * DAY, anchor = Math.min(snap(p.t), day0 + DAY - SNAP);
    let range = null;
    drag(e, {
      begin: finger => { select(null); if (finger) { const a = Math.floor((p.t) / 30) * 30; range = [a, a + 60]; setGhost({ create: true, a, b: a + 60 }); } },
      move: ev => {
        const t = Math.min(Math.max(snap(day0 + minOf(at(ev).t === day0 + DAY ? day0 + DAY - 1 : at(ev).t)), day0), day0 + DAY);
        range = t < anchor ? [t, anchor] : [anchor, Math.max(t, anchor + SNAP)];
        setGhost({ create: true, a: range[0], b: range[1] });
      },
      end: ev => { setGhost(null); if (ev && range) newEvent(range[0], range[1], false); }, tap,
    });
  };
  const double = e => {
    const o = hit(e);
    if (o) return openEvent(o);
    const a = Math.floor(at(e).t / 30) * 30;
    newEvent(a, a + S.settings.defaultDuration, false);
  };

  const barDown = e => {
    const o = hit(e);
    if (e.button !== 0) return;
    const tap = (ev, finger) => { if (o && finger) openEvent(o); else select(o); };
    if (!o || o.readOnly) return drag(e, { begin() {}, move() {}, end: () => select(o), tap });
    const from = at(e).day;
    let by = 0;
    drag(e, {
      begin: () => { select(o); setGhost({ bar: true, o, a: o.a, b: o.b }); },
      move: ev => { by = (at(ev).day - from) * DAY; setGhost({ bar: true, o, a: o.a + by, b: o.b + by }); },
      end: (ev, moved) => { setGhost(null); if (ev && moved) moveOcc(o, o.a + by, o.b + by); else if (ev) update({ menu: { o, x: ev.clientX, y: ev.clientY } }); }, tap,
    });
  };
  const barDouble = e => {
    const o = hit(e), d = at(e).day;
    if (o) openEvent(o); else newEvent(d * DAY, d * DAY + DAY, true);
  };

  const g = ghost, dropSlot = S.dropping && S.dropping.a !== undefined ? S.dropping : null;
  const swipe = useSwipe(by => strip && go(S.anchor + by));
  const pct = c => `${c / n * 100}%`;
  const barStyle = (c0, c1, l) => ({ left: `calc(${pct(c0)} + 2px)`, width: `calc(${pct(c1 - c0 + 1)} - 5px)`, top: l * 21 + 3 + 'px' });
  const ghostBar = g && g.bar && lanes([{ ...g.o, a: g.a, b: g.b }], days[0], n)[0];
  const nowDay = days.indexOf(dayOf(now)), nowY = minOf(now) / 60 * HOUR;

  return html`<div class="scroller timegrid" ref=${scroller} ...${swipe}>
    <div class="head" ref=${head}>
      ${strip ? html`<${Strip}/>` : html`<div class="daynames"><div class="gutter"></div>${days.map(d => html`
        <button key=${d} class=${`dayname ${d === today() ? 'today' : ''} ${d === S.anchor ? 'picked' : ''}`} onClick=${() => go(d)}><span>${wd3(d)}</span><b>${dayOfMonth(d)}</b></button>`)}</div>`}
      <div class="alldayrow"><div class="gutter">all-day</div>
        <div class="allday" style=${{ height: Math.max(1, laneCount) * 21 + 7 + 'px' }} data-allday onPointerDown=${barDown} onDblClick=${barDouble} onContextMenu=${contextMenu}>
          ${days.map((d, i) => i > 0 && html`<i key=${d} class="vline" style=${{ left: pct(i) }}></i>`)}
          ${packed.map(([o, c0, c1, l]) => html`<${Bar} key=${key(o)} o=${o} style=${barStyle(c0, c1, l)} faded=${g && g.o && key(g.o) === key(o)}/>`)}
          ${ghostBar && html`<${Bar} key="ghost" ghost o=${g.o} style=${barStyle(ghostBar[1], ghostBar[2], 0)}/>`}
        </div></div>
    </div>
    <div class="body" style=${{ height: HOUR * 24 + 'px' }}>
      <div class="hours">${Array.from({ length: 23 }, (_, i) => i + 1).map(h => html`<span key=${h} style=${{ top: h * HOUR + 'px' }} class=${nowDay >= 0 && Math.abs(h * HOUR - nowY) < 14 ? 'hidden' : ''}>${h24 ? String(h).padStart(2, '0') + ':00' : h === 12 ? 'noon' : h < 12 ? h + ' AM' : h - 12 + ' PM'}</span>`)}
        ${nowDay >= 0 && html`<em style=${{ top: nowY + 'px' }}>${fmtTime(now, h24)}</em>`}</div>
      <div class="cols" ref=${cols} data-cols=${days[0]} data-n=${n} onPointerDown=${down} onDblClick=${double} onContextMenu=${contextMenu}>
        ${days.map((d, i) => html`<div key=${d} class=${`col ${d === today() ? 'today' : weekday(d) > 4 ? 'weekend' : ''}`} style=${{ left: pct(i), width: pct(1) }}>
          ${columns(timed, d).map(x => html`<${Block} key=${key(x.o)} ...${x} faded=${g && g.o && key(g.o) === key(x.o)}/>`)}
          ${g && !g.bar && columns([{ ...(g.o || {}), a: g.a, b: g.b }], d).map(x => g.create
            ? html`<div key="new" class="newslot" style=${{ top: x.s / 60 * HOUR + 'px', height: (x.e - x.s) / 60 * HOUR + 'px' }}>${fmtTime(g.a, h24)} – ${fmtTime(g.b, h24)}</div>`
            : html`<${Block} key="ghost" ghost ...${x}/>`)}
          ${dropSlot && columns([dropSlot], d).map(x => html`<div key="drop" class="newslot" style=${{ top: x.s / 60 * HOUR + 'px', height: (x.e - x.s) / 60 * HOUR + 'px' }}>New event with image</div>`)}
        </div>`)}
        ${nowDay >= 0 && html`<div class="nowline" style=${{ top: nowY + 'px' }}><i style=${{ left: pct(nowDay), width: pct(1) }}></i></div>`}
      </div>
    </div>
  </div>`;
}

// Strip is the week above the Day view on a phone.
function Strip() {
  const first = firstDay(S.anchor);
  return html`<div class="strip">${Array.from({ length: 7 }, (_, i) => first + i).map(d => html`
    <button key=${d} class=${`${d === S.anchor ? 'picked' : ''} ${d === today() ? 'today' : ''}`} onClick=${() => go(d)} aria-label=${longDate(d, S.settings.dateFormat)}>
      <span>${DAYS[weekday(d)][0]}</span><b>${dayOfMonth(d)}</b>${dots(S.occs, d)}</button>`)}</div>`;
}

export function dots(list, d) {
  const colors = [];
  for (const o of list) {
    if (dayOf(o.a) <= d && lastDay(o) >= d && !colors.includes(o.color)) colors.push(o.color);
    if (colors.length === 3) break;
  }
  return html`<i class="dots">${colors.map(c => html`<i key=${c} style=${{ background: c }}></i>`)}</i>`;
}

const LANE = 20, TOP = 27;

export function MonthGrid({ small }) {
  const box = useRef();
  const [rowH, setRowH] = useState(100);
  const [ghost, setGhost] = useState(null);
  const m = firstOfMonth(S.anchor), first = firstDay(m), h24 = S.settings.time24h;
  useLayoutEffect(() => {
    const measure = () => setRowH(box.current.clientHeight / 6);
    const ro = new ResizeObserver(measure);
    ro.observe(box.current);
    measure();
    return () => ro.disconnect();
  }, []);
  const swipe = useSwipe(by => go(firstOfMonth(S.anchor, by)));

  const dayAt = e => {
    const r = box.current.getBoundingClientRect();
    const c = Math.min(6, Math.max(0, Math.floor((e.clientX - r.left) / r.width * 7))), w = Math.min(5, Math.max(0, Math.floor((e.clientY - r.top) / r.height * 6)));
    return first + w * 7 + c;
  };
  const down = e => {
    if (e.button !== 0) return;
    const o = hit(e), day = dayAt(e);
    const tap = (ev, finger) => {
      if (o && finger) openEvent(o);
      else if (o) select(o);
      else if (month(day) !== month(m) && small) go(day);
      else go(day, { selected: null });
    };
    if (small || !o || o.readOnly) return drag(e, { begin() {}, move() {}, end: ev => ev && tap(ev, false), tap });
    let by = 0;
    drag(e, {
      begin: () => { select(o); setGhost({ o, by: 0 }); },
      move: ev => { by = dayAt(ev) - day; setGhost({ o, by }); },
      end: (ev, moved) => { setGhost(null); if (ev && moved) moveOcc(o, o.a + by * DAY, o.b + by * DAY); else if (ev) update({ menu: { o, x: ev.clientX, y: ev.clientY } }); }, tap,
    });
  };
  const double = e => { const o = hit(e); if (o) openEvent(o); else openQuick(dayAt(e)); };

  const fit = Math.max(1, Math.floor((rowH - TOP - 2) / LANE));
  const items = [], pos = (c0, c1, w, l) => ({ left: `calc(${c0 / 7 * 100}% + 3px)`, width: `calc(${(c1 - c0 + 1) / 7 * 100}% - 6px)`, top: w * rowH + TOP + l * LANE + 'px' });
  if (!small) {
    const spanning = S.occs.filter(spansDays), single = S.occs.filter(o => !spansDays(o));
    for (let w = 0; w < 6; w++) {
      const start = first + w * 7, used = Array.from({ length: 7 }, () => []), hidden = Array(7).fill(0);
      const all = lanes(spanning, start, 7), byDay = Array.from({ length: 7 }, (_, c) => single.filter(o => dayOf(o.a) === start + c).sort((x, y) => x.a - y.a));
      // A day whose events don't all fit keeps its last lane for "+N more".
      const full = byDay.map((l, c) => l.length + all.filter(x => x[1] <= c && x[2] >= c).length > fit);
      for (const [o, c0, c1, l] of all) {
        const lim = full.slice(c0, c1 + 1).some(Boolean) ? fit - 1 : fit;
        if (l >= lim) { for (let c = c0; c <= c1; c++) hidden[c]++; continue; }
        for (let c = c0; c <= c1; c++) used[c][l] = true;
        items.push(html`<${Bar} key=${key(o) + w} o=${o} style=${pos(c0, c1, w, l)} faded=${ghost && key(ghost.o) === key(o)}/>`);
      }
      for (let c = 0; c < 7; c++) {
        let l = 0;
        for (const o of byDay[c]) {
          while (used[c][l]) l++;
          if (l >= (full[c] || hidden[c] ? fit - 1 : fit)) { hidden[c]++; continue; }
          used[c][l] = true;
          items.push(html`<div key=${key(o) + w} class=${`mrow ${S.selected === key(o) ? 'sel' : ''} ${S.dropping === key(o) ? 'drop' : ''}`} style=${{ '--c': o.color, ...pos(c, c, w, l) }} data-k=${key(o)}
            title=${o.title}><i class="dot"></i><b>${o.title}</b><span>${fmtTime(o.a, h24)}</span></div>`);
        }
        if (hidden[c]) items.push(html`<button key=${'more' + w + c} class="more" style=${pos(c, c, w, fit - 1)} onPointerDown=${e => e.stopPropagation()} onDblClick=${e => e.stopPropagation()}
          onClick=${() => go(start + c, { view: 'day' })}>+${hidden[c]} more</button>`);
      }
    }
    if (ghost) {
      const o = { ...ghost.o, a: ghost.o.a + ghost.by * DAY, b: ghost.o.b + ghost.by * DAY };
      for (let w = 0; w < 6; w++) for (const [, c0, c1] of lanes([o], first + w * 7, 7)) items.push(html`<${Bar} key=${'ghost' + w} ghost o=${o} style=${pos(c0, c1, w, 0)}/>`);
    }
  }
  return html`<div class=${`month ${small ? 'small' : ''}`}>
    <div class="weekdays">${Array.from({ length: 7 }, (_, i) => html`<span key=${i}>${small ? DAYS[weekday(first + i)][0] : wd3(first + i)}</span>`)}</div>
    <div class="cells" ref=${box} data-month=${first} onPointerDown=${down} onDblClick=${double} onContextMenu=${contextMenu} ...${swipe}>
      ${Array.from({ length: 42 }, (_, i) => first + i).map(d => html`<div key=${d} class=${`cell ${month(d) !== month(m) ? 'out' : weekday(d) > 4 ? 'weekend' : ''} ${d === today() ? 'today' : ''} ${d === S.anchor ? 'picked' : ''} ${S.dropping && S.dropping.day === d ? 'drop' : ''}`}>
        <b>${dayOfMonth(d) === 1 && !small ? mon3(d) + ' 1' : dayOfMonth(d)}</b>${small && dots(S.occs, d)}</div>`)}
      ${items}
    </div>
  </div>`;
}
