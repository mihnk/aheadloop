import { createBrowserRouter, Navigate, RouterProvider } from 'react-router';
import { Wordmark } from '@/components/layout/Logo';
import { CommandBlock } from '@/components/data/CommandBlock';
import { LoadingRows } from '@/components/data/States';
import { NotFoundPage } from '@/features/NotFoundPage';
import { LiveShell } from './components';
import { useLiveContext } from './context';
import { LiveProvider } from './LiveProvider';
import { OverviewPage } from './pages/OverviewPage';

const lazy = <K extends string>(load: () => Promise<Record<K, React.ComponentType>>, name: K) => async () => ({ Component: (await load())[name] });

const router = createBrowserRouter([
  { path: 'welcome/*', element: <Navigate to="/settings/setup" replace /> },
  {
    element: <LiveShell />,
    hydrateFallbackElement: <LoadingRows />,
    children: [
      { index: true, element: <OverviewPage /> },
      { path: 'sessions', lazy: lazy(() => import('./pages/SessionsPage'), 'SessionsPage') },
      { path: 'sessions/:sessionId', lazy: lazy(() => import('./pages/SessionDetailPage'), 'SessionDetailPage') },
      { path: 'verifications', lazy: lazy(() => import('./pages/VerificationsPage'), 'VerificationsPage') },
      { path: 'analytics', lazy: lazy(() => import('./pages/AnalyticsPage'), 'AnalyticsPage') },
      { path: 'execution', lazy: lazy(() => import('./pages/ExecutionPage'), 'ExecutionPage') },
      { path: 'workers', lazy: lazy(() => import('./pages/WorkersPage'), 'WorkersPage') },
      { path: 'organization', lazy: lazy(() => import('./pages/OrganizationPage'), 'OrganizationPage') },
      { path: 'audit', lazy: lazy(() => import('./pages/AuditPage'), 'AuditPage') },
      { path: 'policies/:policyId?', lazy: lazy(() => import('./pages/PoliciesPage'), 'PoliciesPage') },
      { path: 'integrations/:integrationId?', lazy: lazy(() => import('./pages/IntegrationsPage'), 'IntegrationsPage') },
      {
        path: 'settings',
        lazy: lazy(() => import('./pages/SettingsPages'), 'SettingsLayout'),
        children: [
          { index: true, element: <Navigate to="/settings/setup" replace /> },
          { path: 'setup', lazy: lazy(() => import('./pages/SettingsPages'), 'SetupPage') },
          { path: 'daemon', lazy: lazy(() => import('./pages/SettingsPages'), 'DaemonPage') },
          { path: '*', element: <Navigate to="/settings/setup" replace /> },
        ],
      },
      { path: '*', element: <NotFoundPage /> },
    ],
  },
]);

function SignIn({ invalid, message }: { invalid: boolean; message: string | null }) {
  return (
    <main className="mx-auto flex min-h-screen max-w-xl flex-col justify-center gap-4 px-6">
      <Wordmark />
      <h1 className="m-0 text-lg font-semibold">{invalid ? 'This sign-in link is no longer valid' : 'Sign in from your terminal'}</h1>
      <p className="m-0 text-fg-2">
        The Aheadloop console is served on this machine only. Open it with the one-time link that <code>aheadloop ui</code> prints (links expire after two minutes and work once). Running it again
        while the UI is up prints a new link.
      </p>
      <p className="m-0 text-xs text-fg-3">
        The sign-in is kept in this tab&apos;s memory only (no cookie, nothing stored), so reloading or opening a new tab needs a new link.
      </p>
      {message ? <p className="m-0 text-xs text-fail">{message}</p> : null}
      <CommandBlock command="aheadloop ui" />
    </main>
  );
}

function Gate() {
  const { auth, authMessage } = useLiveContext();
  if (auth === 'checking') return <LoadingRows rows={4} label="Connecting" />;
  if (auth !== 'signed-in') return <SignIn invalid={auth === 'link-invalid'} message={authMessage} />;
  return <RouterProvider router={router} />;
}

export function LiveApp() {
  return (
    <LiveProvider>
      <Gate />
    </LiveProvider>
  );
}
