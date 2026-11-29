// Writes dist/THIRD_PARTY_NOTICES.txt after `astro build`: the built site
// ships the Inter, JetBrains Mono and League Spartan web fonts (SIL Open Font
// License 1.1),
// whose license must accompany them. Every third-party package whose files
// are copied into dist/ is listed in `shipped`, with the license files it
// ships; a missing license file fails the build. Node standard library only.
import { existsSync, readFileSync, readdirSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

const shipped = [
  {
    name: '@fontsource-variable/inter',
    what: 'Inter variable web fonts (dist/_astro/inter-*.woff2)',
  },
  {
    name: '@fontsource/jetbrains-mono',
    what: 'JetBrains Mono web fonts (dist/_astro/jetbrains-mono-*)',
  },
  {
    name: '@fontsource/league-spartan',
    what: 'League Spartan web fonts, weights 500 and 600 (dist/_astro/league-spartan-*)',
  },
];

const dist = new URL('../dist/', import.meta.url).pathname;
if (!existsSync(dist)) throw new Error('run astro build first');
const rule = '-'.repeat(79);
const out = [
  'Third-party software in the aheadloop.mihnk.org website',
  '=======================================================',
  '',
  'The built site contains the third-party files below. Each entry lists the',
  'package, its version, its declared license, what is included and the',
  'complete license files shipped with the package.',
  '',
];
for (const s of shipped) {
  const root = new URL(`../node_modules/${s.name}/`, import.meta.url).pathname;
  const meta = JSON.parse(readFileSync(join(root, 'package.json'), 'utf8'));
  const files = readdirSync(root)
    .filter((f) => /^(licen[cs]e|copying|notice)([-._].*)?$/i.test(f))
    .sort();
  if (files.length === 0) throw new Error(`${s.name} ships no license file`);
  out.push(
    rule,
    `${meta.name} ${meta.version}`,
    `License: ${meta.license}`,
    `Included: ${s.what}`,
    '',
  );
  for (const f of files) out.push(`--- ${f} ---`, readFileSync(join(root, f), 'utf8').trim(), '');
}
out.push(rule, '');
writeFileSync(join(dist, 'THIRD_PARTY_NOTICES.txt'), out.join('\n'));
console.log(`third-party notices: ${shipped.length} packages -> dist/THIRD_PARTY_NOTICES.txt`);
