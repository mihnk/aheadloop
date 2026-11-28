import type { ReactNode } from 'react';
import { Link } from 'react-router';
import { Moon, Sun } from 'lucide-react';
import { useTheme } from '@/app/theme';
import { Button } from '@/components/ui/button';

interface PageHeaderProps {
  title: ReactNode;
  /** Breadcrumb parent, e.g. { label: 'Agent Sessions', to: '/sessions' }. */
  parent?: { label: string; to: string };
  meta?: ReactNode;
  children?: ReactNode;
}

export function PageHeader({ title, parent, meta, children }: PageHeaderProps) {
  const { theme, toggle } = useTheme();
  return (
    <header className="flex min-h-12 flex-wrap items-center gap-x-3 gap-y-1 border-b border-line py-1.5 pl-6 pr-4">
      <h1 className="m-0 flex items-baseline gap-2 text-sm font-semibold">
        {parent ? (
          <>
            <Link to={parent.to} className="font-medium text-fg-3 hover:text-fg">
              {parent.label}
            </Link>
            <span className="text-fg-3" aria-hidden>
              /
            </span>
          </>
        ) : null}
        {title}
      </h1>
      {meta}
      <div className="ml-auto flex flex-wrap items-center gap-1">
        {children}
        <Button variant="ghost" size="icon" onClick={toggle} aria-label={theme === 'dark' ? 'Switch to light theme' : 'Switch to dark theme'}>
          {theme === 'dark' ? <Sun aria-hidden /> : <Moon aria-hidden />}
        </Button>
      </div>
    </header>
  );
}

export function SectionHeader({ title, meta, children }: { title: ReactNode; meta?: ReactNode; children?: ReactNode }) {
  return (
    <div className="flex min-h-11 flex-wrap items-center gap-x-3 gap-y-1 px-6">
      <h2 className="m-0 text-[13px] font-semibold">{title}</h2>
      {meta ? <span className="text-xs text-fg-3">{meta}</span> : null}
      {children ? <div className="ml-auto flex flex-wrap items-center gap-3">{children}</div> : null}
    </div>
  );
}
