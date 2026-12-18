const CACHE_STATIC = 'static-v1';
const CACHE_IMG = 'img-v1';
const CACHE_API = 'api-v1';

self.addEventListener('install', (e) => {
  e.waitUntil(caches.open(CACHE_STATIC).then(c => c.addAll(['/','/index.html','/sales.html','/admin.html','/manifest.webmanifest'])));
  self.skipWaiting();
});

self.addEventListener('activate', (e) => {
  e.waitUntil(self.clients.claim());
});

self.addEventListener('fetch', (e) => {
  const url = new URL(e.request.url);
  // cache-first for OSM tiles and images
  if (url.hostname.includes('tile.openstreetmap.org') || url.pathname.match(/\.(png|jpg|jpeg|gif|webp)$/i)) {
    e.respondWith(caches.open(CACHE_IMG).then(cache =>
      cache.match(e.request).then(resp => resp || fetch(e.request).then(r => { cache.put(e.request, r.clone()); return r; }).catch(()=>resp))
    ));
    return;
  }
  // network-first for sales page and catalog
  if (url.pathname.startsWith('/sales') || url.pathname.startsWith('/api/sales/catalog')) {
    e.respondWith(fetch(e.request).then(r => { const c = r.clone(); caches.open(CACHE_API).then(cache=>cache.put(e.request,c)); return r; }).catch(() => caches.match(e.request)));
    return;
  }
  // default: network with cache fallback
  e.respondWith(fetch(e.request).catch(() => caches.match(e.request)));
});