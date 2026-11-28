import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import '@fontsource-variable/inter';
import '@fontsource/jetbrains-mono/400.css';
import '@fontsource/jetbrains-mono/500.css';
import './styles/globals.css';
import { ThemeProvider } from './app/theme';

const root = document.getElementById('root');
if (!root) throw new Error('#root missing');

// The product build is always live: the demo (synthetic data) is compiled
// only into `pnpm dev:demo` / `pnpm build:demo` and is labelled as such.
async function app() {
  // Compared literally so the build drops the demo code from the live bundle.
  if (import.meta.env.VITE_DATA_MODE === 'demo') {
    const [{ RouterProvider }, { router }, { ServicesProvider }] = await Promise.all([import('react-router'), import('./app/router'), import('./app/services')]);
    return (
      <ServicesProvider>
        <RouterProvider router={router} />
      </ServicesProvider>
    );
  }
  const { LiveApp } = await import('./live/LiveApp');
  return <LiveApp />;
}

void app().then((tree) =>
  createRoot(root).render(
    <StrictMode>
      <ThemeProvider>{tree}</ThemeProvider>
    </StrictMode>,
  ),
);
