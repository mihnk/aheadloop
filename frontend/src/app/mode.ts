/**
 * Data mode, fixed at build time. `live` (default, and the only mode the
 * product build ships) reads the local engine through `aheadloop ui`.
 * `demo` serves synthetic data for frontend development
 * (`pnpm dev:demo`); it is always labelled as demo data.
 */
export type DataMode = 'live' | 'demo';

export const DATA_MODE: DataMode = import.meta.env.VITE_DATA_MODE === 'demo' ? 'demo' : 'live';
