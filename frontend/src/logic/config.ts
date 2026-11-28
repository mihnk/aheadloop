import type { ProjectConfig } from '@/domain';

/** Render a project configuration in the `aheadloop.json` file format. */
export function configToJson(p: ProjectConfig): string {
  const defaults = { cpus: 2, memoryMb: 2048, timeoutSeconds: 600, network: 'none' };
  const doc = {
    version: 1,
    project: { id: p.id },
    defaults: { image: p.image, timeout_seconds: defaults.timeoutSeconds, cpus: defaults.cpus, memory_mb: defaults.memoryMb, network: defaults.network },
    concurrency: { max_parallel: p.maxParallel },
    snapshot: { exclude: p.snapshot.excludes, max_file_mb: p.snapshot.maxFileMb, max_total_mb: p.snapshot.maxTotalMb },
    caches: p.caches,
    checks: p.checks.map((c) => ({
      name: c.name,
      run: c.run,
      ...(c.dependsOn.length ? { depends_on: c.dependsOn } : {}),
      ...(c.required ? {} : { required: false }),
      ...(c.cacheable ? {} : { cacheable: false }),
      ...(c.cpus !== defaults.cpus ? { cpus: c.cpus } : {}),
      ...(c.memoryMb !== defaults.memoryMb ? { memory_mb: c.memoryMb } : {}),
      ...(c.timeoutSeconds !== defaults.timeoutSeconds ? { timeout_seconds: c.timeoutSeconds } : {}),
      ...(c.network !== defaults.network ? { network: c.network } : {}),
    })),
  };
  return JSON.stringify(doc, null, 2);
}

export function formatMemory(mb: number): string {
  return mb >= 1024 ? `${Number((mb / 1024).toFixed(1))} GiB` : `${mb} MiB`;
}

export function formatLimits(c: { cpus: number; memoryMb: number; timeoutSeconds: number }): string {
  return `${c.cpus} CPU · ${formatMemory(c.memoryMb)} · ${c.timeoutSeconds}s`;
}
