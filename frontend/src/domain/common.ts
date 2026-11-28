/**
 * Shared domain primitives.
 *
 * Everything in `src/domain` is pure type definitions: no React, no data,
 * no I/O. The service layer and the UI both depend on these, never the reverse.
 */

/** ISO-8601 timestamp string, e.g. "2026-11-25T14:50:12+03:00". */
export type IsoTimestamp = string;

/** Duration in whole seconds. */
export type Seconds = number;

export type RepositoryId = string; // "acme/payments-api"
export type SessionId = string; // "ses_7f3a21"
export type SnapshotId = string; // "ses_7f3a21:s6"
export type RunId = string;
export type BackendId = string;
export type PolicyId = string;
export type IntegrationId = string;

export type AgentProvider = 'claude-code' | 'codex' | 'cursor' | 'cli-api';

export const AGENT_PROVIDERS: readonly AgentProvider[] = ['claude-code', 'codex', 'cursor', 'cli-api'];

export const AGENT_PROVIDER_LABEL: Record<AgentProvider, string> = {
  'claude-code': 'Claude Code',
  codex: 'Codex',
  cursor: 'Cursor',
  'cli-api': 'Generic CLI',
};

/**
 * Where a number comes from. Every metric shown in the UI carries one, so the
 * interface can never present an estimate as a measurement.
 *
 * - measured:    observed directly from run and session events
 * - estimated:   derived with a stated method (method is required)
 * - unavailable: an input is missing; the value is withheld, not guessed
 */
export type Provenance =
  | { kind: 'measured' }
  | { kind: 'estimated'; method: string }
  | { kind: 'unavailable'; reason: string };

export interface Metric<T = number> {
  value: T | null;
  provenance: Provenance;
}

/** A value compared with its pre-adoption baseline. */
export interface ComparedMetric<T = number> extends Metric<T> {
  baseline: T | null;
  /** Why no baseline exists, when `baseline` is null. */
  baselineMissingReason?: string;
}

export interface Repository {
  id: RepositoryId;
  name: string; // short name, "payments-api"
  language: string;
  connectedAt: IsoTimestamp;
  /** Days of pre-adoption history available for baseline comparison. */
  baselineDays: number;
  baselineRequiredDays: number;
}

export interface TimeWindow {
  from: IsoTimestamp;
  to: IsoTimestamp;
}

export type TimeRange = '24h' | '7d' | '30d';

/** Aggregate filter used by most list screens. `'all'` means unfiltered. */
export interface ScopeFilter {
  repository: RepositoryId | 'all';
  provider: AgentProvider | 'all';
  range: TimeRange;
}
