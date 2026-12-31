// Shows event reminders, also when Calen isn't open.
self.addEventListener('install', () => self.skipWaiting());
self.addEventListener('activate', e => e.waitUntil(self.clients.claim()));

self.addEventListener('push', e => {
  let n = {};
  try { n = e.data.json(); } catch { /* shown as a plain reminder */ }
  const actions = [];
  if (n.join) actions.push({ action: 'join', title: 'Join' });
  if (n.key && n.key !== 'test') actions.push({ action: 'snooze', title: 'Snooze 5 min' });
  e.waitUntil(self.registration.showNotification(n.title || 'Calen', {
    body: n.body || 'You have an event', icon: '/icon-192.png', badge: '/badge.png', tag: n.key || 'calen', renotify: true, requireInteraction: true, actions, data: n,
  }));
});

self.addEventListener('notificationclick', e => {
  const n = e.notification.data || {};
  e.notification.close();
  if (e.action === 'snooze') {
    e.waitUntil(fetch('/api/alerts/snooze', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ key: n.key }) }));
  } else if (e.action === 'join' && /^https:\/\//.test(n.join || '')) {
    e.waitUntil(self.clients.openWindow(n.join));
  } else {
    e.waitUntil(self.clients.matchAll({ type: 'window' }).then(l => l.length ? l[0].focus() : self.clients.openWindow('/')));
  }
});
