/**
 * The local install (standalone mode): one machine, one daemon, Docker
 * execution, projects configured by `aheadloop.json`, agents using the CLI.
 */
import type { IsoTimestamp, SessionId } from './common';

export interface ToolStatus {
  found: boolean;
  version: string | null;
  detail: string;
}

export interface DaemonStatus {
  running: boolean;
  version: string | null;
  pid: number | null;
  /** $AHEADLOOP_HOME */
  home: string;
  socket: string;
  startedAt: IsoTimestamp | null;
  lastStart: 'clean' | 'recovered' | null;
  runningChecks: number;
  queuedChecks: number;
  maxParallel: number;
}

export interface MachineStatus {
  os: string;
  supportedOs: boolean;
  docker: ToolStatus;
  /** Optional: makes snapshots respect .gitignore. */
  git: ToolStatus;
  cli: ToolStatus;
  daemon: DaemonStatus;
}

export type NetworkMode = 'none' | 'bridge';

export interface ProjectCheck {
  name: string;
  run: string[];
  dependsOn: string[];
  /** Counts toward the gate. Default true. */
  required: boolean;
  /** May be shared in flight with other sessions. Default true. */
  cacheable: boolean;
  cpus: number;
  memoryMb: number;
  timeoutSeconds: number;
  network: NetworkMode;
  /** Differs from the version pinned by running sessions. */
  changedOnDisk?: boolean;
}

export type ConfigStatus = 'valid' | 'warning' | 'changed' | 'invalid';

export interface ProjectConfig {
  id: string; // aheadloop.json project.id
  repository: string; // matching repository name, if any
  path: string;
  configHash: string;
  status: ConfigStatus;
  warnings: string[];
  /** Set when the file on disk differs from what sessions pinned. */
  drift: { previousHash: string; pinnedSessions: SessionId[] } | null;
  image: string;
  imagePinned: boolean;
  maxParallel: number;
  checks: ProjectCheck[];
  snapshot: { excludes: string[]; maxFileMb: number; maxTotalMb: number };
  caches: { name: string; path: string }[];
}

export interface AgentSetup {
  agent: string; // --agent value
  sessions7d: number;
  /** Repository file where verification instructions were found, if any. */
  instructionsFile: string | null;
  /** Scripts (bots) follow their own code and need no instructions file. */
  kind: 'coding-agent' | 'script';
  /** Claude Code and Codex report through project hooks; anything else uses the CLI. */
  via: 'hooks' | 'cli';
  /** Project file holding the Aheadloop hooks, when `via` is hooks. */
  hooksFile?: string;
}

export interface DaemonEvent {
  at: IsoTimestamp;
  name: string;
  detail: string;
}

export interface DaemonInfo {
  status: DaemonStatus;
  paths: { label: string; value: string }[];
  storageBytes: { caches: number; snapshots: number; logs: number; evidence: number; events: number };
  retentionDays: number;
  defaultLimits: { cpus: number; memoryMb: number; timeoutSeconds: number; network: NetworkMode; readOnlyRootfs: boolean; logCapMb: number };
  events: DaemonEvent[];
}

/* ---- first-run onboarding ---- */

export type OnboardingMilestone = 'daemon' | 'project' | 'session' | 'verification';

export interface DetectedSession {
  id: SessionId;
  agent: string;
  project: string;
  startedAt: IsoTimestamp;
}

export interface FirstCheckResult {
  name: string;
  required: boolean;
  status: 'passed' | 'failed';
  durationSeconds: number;
}

export interface FirstVerification {
  requestId: string;
  snapshot: string;
  filesInSnapshot: number;
  checks: FirstCheckResult[];
  firstFeedbackSeconds: number;
  blockedSeconds: number;
  gate: { status: 'passed' | 'failed' | 'pending' | 'unknown'; snapshot: string; config: string; image: string };
}

/** What the console can detect on this machine right now. */
export interface OnboardingStatus {
  machine: MachineStatus;
  project: ProjectConfig | null;
  session: DetectedSession | null;
  verification: FirstVerification | null;
  baseline: { days: number; requiredDays: number; tasks: number; requiredTasks: number };
}
