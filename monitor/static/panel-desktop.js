// The desktop browser's private, tab-scoped session. This compiled bootstrap
// renders the owning Panel's documents after an exact-origin fetch.
(async () => {
  const key = 'openabstractions.desktop-panel.session';
  const start = JSON.parse(document.getElementById('desktop-panel-start').textContent);
  const origin = location.origin;
  if (start) {
    const landing = new URL(start.landing, location.href);
    if (landing.protocol !== location.protocol || landing.origin !== origin || landing.username || landing.password || !/^[0-9a-f]{64}$/.test(start.session)) throw new Error();
    sessionStorage.setItem(key, start.session);
    location.replace(landing.href);
    return;
  }

  const session = sessionStorage.getItem(key);
  if (!/^[0-9a-f]{64}$/.test(session || '')) throw new Error();
  const fetchResource = window.fetch.bind(window);
  const fetchPanel = (input, init) => {
    const request = new Request(input, init);
    const target = new URL(request.url);
    if (target.protocol !== location.protocol || target.origin !== origin) return fetchResource(request);
    const headers = new Headers(request.headers);
    headers.set('Authorization', 'Bearer ' + session);
    // Fetch's same-origin mode refuses cross-origin redirects. Cookies and
    // other automatic credentials are outside this private envelope.
    return fetchResource(new Request(request, { headers, mode: 'same-origin', credentials: 'omit', cache: 'no-store' }));
  };

  const requested = new URL(location.href);
  const response = await fetchPanel(requested.href);
  const page = new URL(response.url);
  if (!response.ok || page.protocol !== location.protocol || page.origin !== origin || !response.headers.get('Content-Type')?.startsWith('text/html')) throw new Error();
  const html = await response.text();
  page.hash = requested.hash;
  if (page.href !== location.href) history.replaceState(null, '', page.href);
  window.fetch = fetchPanel;
  window.oaDesktopPanel = true;
  document.open();
  document.write(html);
  document.close();
  if (page.hash) {
    const id = decodeURIComponent(page.hash.slice(1));
    const target = document.getElementById(id);
    if (target) target.scrollIntoView();
  }
})().catch(() => {
  const status = document.getElementById('desktop-panel-status');
  if (status) status.textContent = 'Open OpenAbstractions Panel again from the desktop.';
});
