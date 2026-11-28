import type { IntegrationId, IsoTimestamp } from './common';
import type { ConnectionStatus } from './execution';

export type IntegrationGroup = 'coding-agent' | 'execution' | 'unavailable';

export interface InstallStep {
  title: string;
  command: string;
}

export interface ConnectionCheck {
  name: string;
  ok: boolean;
  detail: string;
  durationMs: number | null;
}

export interface Integration {
  id: IntegrationId;
  group: IntegrationGroup;
  name: string;
  via: string;
  status: ConnectionStatus;
  description: string;
  install: InstallStep[];
  config: { key: string; value: string }[];
  /** Shown instead of install steps for planned / unsupported integrations. */
  availabilityNote?: string;
}

export interface ConnectionTestResult {
  integrationId: IntegrationId;
  ranAt: IsoTimestamp;
  checks: ConnectionCheck[];
  ok: boolean;
}
