/** Net price after a percentage discount, in cents (rounded half up). */
export function discounted(cents: number, percent: number): number {
  if (!Number.isInteger(cents) || cents < 0) throw new RangeError('cents must be a non-negative integer');
  if (percent < 0 || percent > 100) throw new RangeError('percent must be between 0 and 100');
  return Math.round((cents * (100 - percent)) / 100);
}

/** Formats cents as 12.34. */
export function format(cents: number): string {
  return `${Math.floor(cents / 100)}.${String(cents % 100).padStart(2, '0')}`;
}
