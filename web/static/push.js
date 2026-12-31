// Reminders on this device (Web Push).
import { api } from './lib.js';

export const supported = () => 'serviceWorker' in navigator && 'PushManager' in window && 'Notification' in window;
export const isIOS = () => /iPhone|iPad/.test(navigator.userAgent) || (navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1);

export async function register() {
  if (!('serviceWorker' in navigator)) return;
  try {
    const reg = await navigator.serviceWorker.register('/sw.js');
    const sub = supported() && await reg.pushManager.getSubscription();
    localStorage.push = sub && Notification.permission === 'granted' ? 'on' : 'off';
    if (sub) await api('POST', 'push/subscribe', sub.toJSON()); // in case the server lost it
  } catch { /* alerts just stay off */ }
}

const bytes = s => Uint8Array.from(atob(s.replace(/-/g, '+').replace(/_/g, '/')), c => c.charCodeAt(0));

export async function turnOn() {
  if (await Notification.requestPermission() !== 'granted') throw new Error("Notifications are blocked for this site. Allow them in the browser's site settings");
  const reg = await navigator.serviceWorker.ready;
  const { key } = await api('POST', 'push/subscribe');
  const old = await reg.pushManager.getSubscription();
  if (old) await old.unsubscribe(); // it may belong to an older server key
  const sub = await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: bytes(key) });
  await api('POST', 'push/subscribe', sub.toJSON());
  localStorage.push = 'on';
}

export async function turnOff() {
  localStorage.push = 'off';
  if (!supported()) return;
  const reg = await navigator.serviceWorker.getRegistration();
  const sub = reg && await reg.pushManager.getSubscription();
  if (!sub) return;
  await api('POST', 'push/unsubscribe', { endpoint: sub.endpoint });
  await sub.unsubscribe();
}
