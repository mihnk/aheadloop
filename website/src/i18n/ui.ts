import { en, type Copy } from './en';
import { tr } from './tr';

export const locales = ['en', 'tr'] as const;
export type Locale = (typeof locales)[number];
export const defaultLocale: Locale = 'en';

/** BCP 47 tags for `<html lang>` and `hreflang`. */
export const localeTags: Record<Locale, string> = { en: 'en', tr: 'tr' };

/** Shown in the language switcher, each in its own language. */
export const localeNames: Record<Locale, string> = { en: 'English', tr: 'Türkçe' };

const copies: Record<Locale, Copy> = { en, tr };

export function getCopy(locale: Locale): Copy {
  return copies[locale];
}

/** The site's pages, by path without locale prefix. */
export const pages = ['', 'product', 'agents', 'evidence', 'start', 'roadmap'] as const;
export type PagePath = (typeof pages)[number];
