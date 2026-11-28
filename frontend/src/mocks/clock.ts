/**
 * The demo workspace is frozen at a fixed instant so every number on every
 * screen stays internally consistent (Wed 25 Nov 2026, 14:50 Istanbul).
 */
export const DEMO_NOW = new Date('2026-11-25T11:50:00.000Z');

/** ISO timestamp `minutes` before DEMO_NOW. */
export function minutesAgo(minutes: number): string {
  return new Date(DEMO_NOW.getTime() - minutes * 60_000).toISOString();
}

/** ISO timestamp `minutes` after `base`. */
export function plusMinutes(base: string, minutes: number): string {
  return new Date(Date.parse(base) + minutes * 60_000).toISOString();
}

/** Deterministic short hex hash (FNV-1a) for fake SHAs and input hashes. */
export function fakeHash(input: string, length = 7): string {
  let h = 0x811c9dc5;
  for (let i = 0; i < input.length; i++) {
    h ^= input.charCodeAt(i);
    h = Math.imul(h, 0x01000193);
  }
  let out = '';
  let x = h >>> 0;
  while (out.length < length) {
    out += (x & 0xf).toString(16);
    x = x >>> 4 || Math.imul(x ^ out.length, 0x9e3779b1) >>> 0 || 0x1234567;
  }
  return out;
}
