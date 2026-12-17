import {
  createContext,
  startTransition,
  use,
  useContext,
  useEffect,
  useMemo,
} from 'react';
import { useUserPreferences, type Locale } from '@/contexts/UserPreference';
import { desktopBridge } from '@/lib/desktopSession';
import {
  translate,
  type TranslationKey,
  type TranslationValues,
} from './messages';
import {
  hasStaticMessages,
  loadStaticMessages,
  translateStatic,
  type StaticTranslationValues,
} from './translateStatic';

type I18nContextValue = {
  locale: Locale;
  /** The static text of the locale failed to load and shows in English. */
  catalogFailed: boolean;
  setLocale: (locale: Locale) => void;
  t: (key: TranslationKey, values?: TranslationValues) => string;
  ts: (source: string, values?: StaticTranslationValues) => string;
};

const defaultI18nContext: I18nContextValue = {
  locale: 'en',
  catalogFailed: false,
  setLocale: () => {},
  t: (key, values) => translate('en', key, values),
  ts: (source, values) => translateStatic('en', source, values),
};

const I18nContext = createContext<I18nContextValue>(defaultI18nContext);

export function I18nProvider({ children }: { children: React.ReactNode }) {
  const { preferences, updatePreference } = useUserPreferences();

  // Suspends until the catalog loads, so no text shows in English first. A
  // switch is a transition: the current language stays on screen meanwhile.
  const catalogFailed =
    !hasStaticMessages(preferences.locale) &&
    !use(loadStaticMessages(preferences.locale));

  useEffect(() => {
    document.documentElement.lang = preferences.locale;
  }, [preferences.locale]);

  // Dagu Desktop shows its menus and notices in the language that the user
  // picks here.
  useEffect(() => {
    const desktop = desktopBridge();
    if (
      preferences.localeChosen &&
      desktop?.setLocale &&
      desktop.locale !== preferences.locale
    ) {
      desktop.setLocale(preferences.locale).catch(() => {});
    }
  }, [preferences.locale, preferences.localeChosen]);

  const value = useMemo<I18nContextValue>(
    () => ({
      locale: preferences.locale,
      catalogFailed,
      setLocale: (locale) =>
        startTransition(() => {
          updatePreference('locale', locale);
          updatePreference('localeChosen', true);
        }),
      t: (key, values) => translate(preferences.locale, key, values),
      ts: (source, values) =>
        translateStatic(preferences.locale, source, values),
    }),
    [preferences.locale, catalogFailed, updatePreference]
  );

  return <I18nContext.Provider value={value}>{children}</I18nContext.Provider>;
}

export function useI18n(): I18nContextValue {
  return useContext(I18nContext);
}
