// Applies the saved theme before first paint. A file (not an inline script)
// so the UI can be served with a strict Content-Security-Policy.
try {
  var t = localStorage.getItem('aheadloop.theme');
  if (!t) t = matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark';
  document.documentElement.classList.toggle('dark', t === 'dark');
} catch (e) {
  document.documentElement.classList.add('dark');
}
