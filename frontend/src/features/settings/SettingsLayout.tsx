import { NavLink, Outlet } from 'react-router';
import { PageHeader } from '@/components/layout/PageHeader';
import { cn } from '@/lib/utils';

const TABS = [
  { to: '/settings/setup', label: 'Setup' },
  { to: '/settings/project', label: 'Project' },
  { to: '/settings/daemon', label: 'Daemon' },
];

export function SettingsLayout() {
  return (
    <>
      <PageHeader title="Settings" />
      <nav aria-label="Settings sections" className="flex flex-wrap gap-x-5 border-b border-line px-6">
        {TABS.map((t) => (
          <NavLink key={t.to} to={t.to} className={({ isActive }) => cn('inline-flex h-9 items-center text-[12.5px] font-medium text-fg-3 hover:text-fg', isActive && 'text-fg shadow-[inset_0_-2px_0_var(--fg)]')}>
            {t.label}
          </NavLink>
        ))}
      </nav>
      <Outlet />
    </>
  );
}
