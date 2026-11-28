import { createBrowserRouter, Navigate } from 'react-router';
import { AppShell } from '@/components/layout/AppShell';
import { LoadingRows } from '@/components/data/States';
import { NotFoundPage } from '@/features/NotFoundPage';
import { OverviewPage } from '@/features/overview/OverviewPage';

// Feature routes are code-split; Overview ships in the main bundle.
export const router = createBrowserRouter([
  // First-run onboarding: full screen, outside the app shell.
  { path: 'welcome/:step?', lazy: async () => ({ Component: (await import('@/features/onboarding/OnboardingPage')).OnboardingPage }) },
  {
    element: <AppShell />,
    hydrateFallbackElement: <LoadingRows />,
    children: [
      { index: true, element: <OverviewPage /> },
      { path: 'sessions', lazy: async () => ({ Component: (await import('@/features/sessions/SessionsPage')).SessionsPage }) },
      { path: 'sessions/:sessionId', lazy: async () => ({ Component: (await import('@/features/sessions/SessionDetailPage')).SessionDetailPage }) },
      { path: 'verifications', lazy: async () => ({ Component: (await import('@/features/verifications/VerificationsPage')).VerificationsPage }) },
      { path: 'analytics', lazy: async () => ({ Component: (await import('@/features/analytics/AnalyticsPage')).AnalyticsPage }) },
      { path: 'execution', lazy: async () => ({ Component: (await import('@/features/execution/ExecutionPage')).ExecutionPage }) },
      { path: 'policies/:policyId?', lazy: async () => ({ Component: (await import('@/features/policies/PoliciesPage')).PoliciesPage }) },
      { path: 'integrations/:integrationId?', lazy: async () => ({ Component: (await import('@/features/integrations/IntegrationsPage')).IntegrationsPage }) },
      {
        path: 'settings',
        lazy: async () => ({ Component: (await import('@/features/settings/SettingsLayout')).SettingsLayout }),
        children: [
          { index: true, element: <Navigate to="/settings/setup" replace /> },
          { path: 'setup', lazy: async () => ({ Component: (await import('@/features/settings/SetupPage')).SetupPage }) },
          { path: 'project/:projectId?', lazy: async () => ({ Component: (await import('@/features/settings/ProjectSettingsPage')).ProjectSettingsPage }) },
          { path: 'daemon', lazy: async () => ({ Component: (await import('@/features/settings/DaemonSettingsPage')).DaemonSettingsPage }) },
        ],
      },
      { path: '*', element: <NotFoundPage /> },
    ],
  },
]);
