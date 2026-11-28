import { defaultLocale, type Locale } from './ui';

/**
 * Build a path within a locale: the default locale is unprefixed (`/`), the
 * others are prefixed (`/tr/`). Trailing slashes match Astro's directory URLs,
 * which avoids a redirect hop on Cloudflare.
 */
export function localizePath(path: string, locale: Locale): string {
  const clean = path.replace(/^\/+/, '').replace(/\/+$/, '');
  const prefix = locale === defaultLocale ? '' : `/${locale}`;
  return clean === '' ? `${prefix}/` : `${prefix}/${clean}/`;
}
