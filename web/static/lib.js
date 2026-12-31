// Small helpers: Preact, dates, formatting and the API.
import { h, html, render, useState, useEffect, useLayoutEffect, useRef, useMemo } from './preact.js';
export { h, html, render, useState, useEffect, useLayoutEffect, useRef, useMemo };

// ---------- dates ----------
// A day is a number (days since 1970) and a time is minutes since then, both on
// the wall clock. The server sends wall-clock times, so nothing here converts zones.

const MS = 86400000;
export const DAY = 1440;
export const dayNum = s => Math.round(Date.parse(s.slice(0, 10) + 'T00:00Z') / MS);
export const dayStr = d => new Date(d * MS).toISOString().slice(0, 10);
const utc = d => new Date(d * MS);
export const year = d => utc(d).getUTCFullYear();
export const month = d => utc(d).getUTCMonth();
export const dayOfMonth = d => utc(d).getUTCDate();
export const weekday = d => (((d + 3) % 7) + 7) % 7; // 0 = Monday
export const firstOfMonth = (d, add = 0) => Math.round(Date.UTC(year(d), month(d) + add, 1) / MS);
export const weekStart = (d, start) => d - ((weekday(d) - start + 7) % 7);
export const addMonths = (d, n) => {
  const first = firstOfMonth(d, n);
  return Math.min(first + dayOfMonth(d) - 1, firstOfMonth(first, 1) - 1);
};
export const dayOf = t => Math.floor(t / DAY);
export const minOf = t => t - dayOf(t) * DAY;
export const hhmm = m => String(Math.floor(m / 60)).padStart(2, '0') + ':' + String(m % 60).padStart(2, '0');
export const parseWall = s => dayNum(s) * DAY + (s.length > 10 ? +s.slice(11, 13) * 60 + +s.slice(14, 16) : 0);
export const wall = (t, allDay) => dayStr(dayOf(t)) + (allDay ? '' : 'T' + hhmm(minOf(t)));
export const nowWall = () => {
  const n = new Date();
  return Math.round(Date.UTC(n.getFullYear(), n.getMonth(), n.getDate()) / MS) * DAY + n.getHours() * 60 + n.getMinutes();
};

export const MONTHS = 'January February March April May June July August September October November December'.split(' ');
export const DAYS = 'Monday Tuesday Wednesday Thursday Friday Saturday Sunday'.split(' ');
export const mon3 = d => MONTHS[month(d)].slice(0, 3);
export const wd3 = d => DAYS[weekday(d)].slice(0, 3);

export const DATE_FORMATS = ['DD/MM/YYYY', 'DD/MM/YY', 'DD-MM-YYYY', 'DD MMM YYYY', 'MM/DD/YYYY', 'MM/DD/YY', 'MM-DD-YYYY', 'MMM DD YYYY',
  'MMMM D, YYYY', 'YYYY/MM/DD', 'YYYY-MM-DD', 'DD/MM', 'MM/DD', 'DD MMM', 'MMM DD'];
export const fmtDate = (d, pattern) => pattern.replace(/YYYY|YY|MMMM|MMM|MM|DD|D/g, t => ({
  YYYY: () => year(d), YY: () => String(year(d)).slice(-2), MMMM: () => MONTHS[month(d)], MMM: () => mon3(d),
  MM: () => String(month(d) + 1).padStart(2, '0'), DD: () => String(dayOfMonth(d)).padStart(2, '0'), D: () => dayOfMonth(d),
})[t]());
const monthFirst = p => /^M/.test(p);
export const longDate = (d, pattern) => DAYS[weekday(d)] + ', ' + fmtDate(d, monthFirst(pattern) ? 'MMMM D, YYYY' : 'D MMMM YYYY');

export function fmtTime(t, h24) {
  const m = minOf(t), hr = Math.floor(m / 60), min = m % 60;
  if (h24) return hhmm(m);
  return (hr % 12 || 12) + (min ? ':' + String(min).padStart(2, '0') : '') + (hr < 12 ? 'am' : 'pm');
}

// ---------- API ----------

export const zone = Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC';

export async function api(method, path, body) {
  const headers = { 'X-Calen-TZ': zone };
  if (body !== undefined) { headers['Content-Type'] = 'application/json'; body = JSON.stringify(body); }
  let r;
  try {
    r = await fetch('/api/' + path, { method, headers, body });
  } catch {
    throw Object.assign(new Error("Can't reach the Calen server"), { offline: true });
  }
  return finish(r.status, await r.text());
}

function finish(status, text) {
  let data = null;
  try { data = text ? JSON.parse(text) : null; } catch { /* a proxy's error page */ }
  if (status >= 200 && status < 300) return data;
  throw Object.assign(new Error((data && data.error) || `The server answered ${status}`), { status });
}

// upload sends files with progress (0…1).
export function upload(files, title, onProgress) {
  return new Promise((ok, fail) => {
    const form = new FormData();
    form.append('title', title);
    for (const f of files) form.append('file', f, f.name || 'image');
    const x = new XMLHttpRequest();
    x.open('POST', '/api/images');
    x.setRequestHeader('X-Calen-TZ', zone);
    x.upload.onprogress = e => e.lengthComputable && onProgress(e.loaded / e.total);
    x.onerror = () => fail(new Error('The upload was interrupted'));
    x.onload = () => { try { ok(finish(x.status, x.responseText)); } catch (e) { fail(e); } };
    x.send(form);
  });
}

// ---------- links typed into the editor (saved events are scanned by the server) ----------

const MEET = [
  ['Zoom', /https:\/\/(?:[a-z0-9-]+\.)?zoom\.us\/(?:j|my|w|s)\/[A-Za-z0-9._?=&%/-]+/],
  ['Google Meet', /https:\/\/meet\.google\.com\/[a-z]{3}-[a-z]{4}-[a-z]{3}(?:\?[A-Za-z0-9=&%._-]*)?/],
  ['Microsoft Teams', /https:\/\/teams\.(?:microsoft|live)\.com\/(?:l\/meetup-join|meet)\/[^\s<>]+/],
];
export function findMeeting(text) {
  let best = null;
  for (const [kind, re] of MEET) {
    const m = re.exec(text);
    if (m && (!best || m.index < best.at)) best = { kind, url: m[0].replace(/[.,)\]>"']+$/, ''), at: m.index };
  }
  return best;
}
const MAPS = /https:\/\/(?:(?:www\.)?google\.[a-z.]+\/maps[^\s<>]*|maps\.google\.[a-z.]+\/[^\s<>]*|maps\.app\.goo\.gl\/[A-Za-z0-9]+|goo\.gl\/maps\/[A-Za-z0-9]+)/;
export function mapLink(location, url) {
  const m = MAPS.exec(location) || MAPS.exec(url);
  if (m) return m[0];
  return location.trim() ? 'https://www.google.com/maps/search/?api=1&query=' + encodeURIComponent(location.trim()) : '';
}
export const safeURL = u => /^https?:\/\//i.test(u) ? u : '';
export const openURL = u => { if (safeURL(u)) window.open(u, '_blank', 'noopener,noreferrer'); };
export const isImage = f => f.type.startsWith('image/') || /\.(jpe?g|png|gif|webp|hei[cf]|avif|bmp)$/i.test(f.name);
export const touch = () => matchMedia('(pointer: coarse)').matches;
