/** The Aheadloop mark: an open loop with a check leaving it, forward. */
export function LogoMark({ size = 20, className }: { size?: number; className?: string }) {
  return (
    <svg width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth={2.2} strokeLinecap="round" strokeLinejoin="round" aria-hidden className={className}>
      <path d="M15 6.5H8.5a5.5 5.5 0 0 0 0 11H12" />
      <path d="M12.5 12.2l2.6 2.6L21 8.8" />
    </svg>
  );
}

export function Wordmark() {
  return (
    <span className="flex items-center gap-2 text-fg">
      <LogoMark />
      <span className="text-sm font-semibold tracking-[-0.02em]">aheadloop</span>
    </span>
  );
}
