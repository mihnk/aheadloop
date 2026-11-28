// Checks that every internal link and asset in the built site exists.
//
// Scans dist/**/*.html for href, src and srcset values. External URLs
// (any scheme or protocol-relative), mailto:, tel:, data: and fragment-only
// links are ignored. Root-relative paths resolve against dist/, relative
// paths against the page's directory; `/x/` means `/x/index.html`.
// Exits 1 and lists every missing target. Node standard library only.
import { existsSync, readdirSync, readFileSync, statSync } from 'node:fs';
import { dirname, join, relative, resolve, sep } from 'node:path';
import { fileURLToPath } from 'node:url';

const dist = resolve(dirname(fileURLToPath(import.meta.url)), '..', 'dist');
if (!existsSync(dist) || !statSync(dist).isDirectory()) {
  console.error(`check:links: ${dist} does not exist; run npm run build first`);
  process.exit(2);
}

function htmlFiles(dir) {
  const out = [];
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const p = join(dir, entry.name);
    if (entry.isDirectory()) out.push(...htmlFiles(p));
    else if (entry.isFile() && entry.name.endsWith('.html')) out.push(p);
  }
  return out;
}

const attr = /\s(?:href|src|srcset)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>]+))/gi;
const decode = (v) =>
  v
    .replace(/&amp;/g, '&')
    .replace(/&quot;/g, '"')
    .replace(/&#39;/g, "'")
    .replace(/&#x27;/g, "'");

function targets(name, raw) {
  const value = decode(raw).trim();
  // srcset: comma-separated "url [descriptor]" candidates.
  if (/\ssrcset\s*=/i.test(name)) {
    return value
      .split(',')
      .map((c) => c.trim().split(/\s+/)[0])
      .filter(Boolean);
  }
  return [value];
}

// Empty, fragment-only, protocol-relative or with a scheme (http:, https:,
// mailto:, tel:, data:, ...).
function isExternal(url) {
  return (
    url === '' || url.startsWith('#') || url.startsWith('//') || /^[a-z][a-z0-9+.-]*:/i.test(url)
  );
}

function resolveTarget(page, url) {
  const path = url.split('#')[0].split('?')[0];
  if (path === '') return null; // "?query" or "#anchor" on the same page
  let decoded;
  try {
    decoded = decodeURIComponent(path);
  } catch {
    decoded = path;
  }
  const base = decoded.startsWith('/') ? dist : dirname(page);
  let file = join(base, decoded.startsWith('/') ? decoded.slice(1) : decoded);
  if (decoded.endsWith('/')) file = join(file, 'index.html');
  return file;
}

const missing = [];
let checked = 0;
const pages = htmlFiles(dist);
for (const page of pages) {
  const html = readFileSync(page, 'utf8');
  for (const m of html.matchAll(attr)) {
    for (const url of targets(m[0], m[1] ?? m[2] ?? m[3] ?? '')) {
      if (isExternal(url)) continue;
      const file = resolveTarget(page, url);
      if (file === null) continue;
      checked++;
      const inside = file === dist || file.startsWith(dist + sep);
      if (!inside || !existsSync(file) || !statSync(file).isFile()) {
        missing.push(`${relative(dist, page)}: ${url}`);
      }
    }
  }
}

if (missing.length > 0) {
  console.error(`check:links: ${missing.length} missing target(s):`);
  for (const m of missing) console.error(`  ${m}`);
  process.exit(1);
}
console.log(`check:links: ${checked} internal links in ${pages.length} pages, all present`);
