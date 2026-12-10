import { describe, expect, it, onTestFinished, vi } from 'vitest';
import { messages, translate } from '../messages';
import { staticMessages } from '../staticMessages';
import { translateStatic } from '../translateStatic';
import { preloadStaticCatalogs } from '@/test/catalogs';

preloadStaticCatalogs();

describe('translations', () => {
  it('uses English as the default locale', () => {
    expect(translate('en', 'navigation.overview')).toBe('Overview');
  });

  it('provides Simplified Chinese translations for the initial UI shell', () => {
    expect(translate('zh-CN', 'navigation.overview')).toBe('概览');
    expect(translate('zh-CN', 'auth.signIn')).toBe('登录');
  });

  it('provides Japanese translations for the initial UI shell', () => {
    expect(translate('ja', 'navigation.overview')).toBe('概要');
    expect(translate('ja', 'auth.signIn')).toBe('ログイン');
  });

  it('translates the remaining application shell', () => {
    expect(translate('zh-CN', 'navigation.integrations')).toBe('集成');
    expect(translate('zh-CN', 'navigation.profilesSecrets')).toBe('配置与密钥');
    expect(translate('zh-CN', 'navigation.administration')).toBe('系统管理');
    expect(translate('zh-CN', 'theme.dark')).toBe('深色');
  });

  it('keeps every Chinese catalog key aligned with English', () => {
    expect(Object.keys(messages['zh-CN']).sort()).toEqual(
      Object.keys(messages.en).sort()
    );
  });

  it('keeps every Japanese catalog key aligned with English', () => {
    expect(Object.keys(messages.ja).sort()).toEqual(
      Object.keys(messages.en).sort()
    );
  });

  it('names French in every language', () => {
    expect(translate('en', 'language.french')).toBe('French');
    expect(translate('zh-CN', 'language.french')).toBe('法语');
    expect(translate('ja', 'language.french')).toBe('フランス語');
    expect(translate('de', 'language.french')).toBe('Französisch');
    expect(translate('fr', 'language.french')).toBe('Français');
  });

  it('provides French translations for the shell', () => {
    expect(translate('fr', 'navigation.overview')).toBe('Vue d’ensemble');
    expect(translate('fr', 'auth.signIn')).toBe('Se connecter');
    expect(translate('fr', 'common.selected', { count: 3 })).toBe(
      'Sélection\u00a0: 3'
    );
  });

  it('keeps every French catalog key aligned with English', () => {
    expect(Object.keys(messages.fr).sort()).toEqual(
      Object.keys(messages.en).sort()
    );
  });

  it('interpolates dynamic values', () => {
    expect(translate('ja', 'common.selected', { count: 3 })).toBe('3 件を選択');
  });

  it('keeps every static catalog aligned with English', () => {
    const englishKeys = Object.keys(staticMessages.en).sort();

    expect(Object.keys(staticMessages['zh-CN']).sort()).toEqual(englishKeys);
    expect(Object.keys(staticMessages.ja).sort()).toEqual(englishKeys);
    expect(Object.keys(staticMessages.fr).sort()).toEqual(englishKeys);
  });

  it('translates first-party UI copy into French', () => {
    expect(translateStatic('fr', 'No runs found')).toBe(
      'Aucune exécution trouvée'
    );
    expect(
      translateStatic('fr', 'No runs on {date}', { date: '2026-09-02' })
    ).toBe('Aucune exécution le 2026-09-02');
    expect(translateStatic('fr', '__proto__')).toBe('__proto__');
  });

  it('translates first-party UI copy', () => {
    expect(translateStatic('zh-CN', 'No runs found')).toBe('未找到运行记录');
    expect(translateStatic('ja', 'No runs found')).toBe('実行が見つかりません');
  });

  it('interpolates complete static messages', () => {
    expect(
      translateStatic('zh-CN', 'No runs on {date}', { date: '2026-09-02' })
    ).toBe('2026-09-02 没有运行记录');
    expect(
      translateStatic(
        'ja',
        'Remove {count} missing items from sync tracking? Files remain in the remote repository.',
        { count: 2 }
      )
    ).toBe(
      '同期管理から欠落アイテムを 2 件削除しますか？ファイルはリモートリポジトリに残ります。'
    );
  });

  // The setup file loads every catalog. A fresh module starts without them.
  it('keeps the source text until the catalog loads', async () => {
    vi.resetModules();
    const fresh = await import('../translateStatic');

    expect(fresh.translateStatic('ja', 'No runs found')).toBe('No runs found');
    await fresh.loadStaticMessages('ja');
    expect(fresh.translateStatic('ja', 'No runs found')).toBe(
      '実行が見つかりません'
    );
  });

  // A reader downloads only the catalog of the locale in use. The German
  // module records its import, so a Japanese load that brought every locale
  // fails here even if it kept only Japanese.
  it('loads only the requested locale', async () => {
    vi.resetModules();
    const germanImported = vi.fn();
    vi.doMock('../locales/de', async (importOriginal) => {
      germanImported();
      return importOriginal();
    });
    onTestFinished(() => {
      vi.doUnmock('../locales/de');
    });
    const fresh = await import('../translateStatic');

    await fresh.loadStaticMessages('ja');
    expect(germanImported).not.toHaveBeenCalled();
    expect(fresh.hasStaticMessages('de')).toBe(false);
    expect(fresh.translateStatic('de', 'No runs found')).toBe('No runs found');

    await fresh.loadStaticMessages('de');
    expect(germanImported).toHaveBeenCalledOnce();
    expect(fresh.translateStatic('de', 'No runs found')).toBe(
      'Keine Läufe gefunden'
    );
  });

  // Status chips pass arbitrary text through, so inherited object keys
  // must come back unchanged instead of resolving to prototype members.
  it('returns unknown text unchanged', () => {
    expect(translateStatic('ja', '__proto__')).toBe('__proto__');
    expect(translateStatic('zh-CN', 'constructor')).toBe('constructor');
  });

  it('localizes plural messages without English suffixes', () => {
    expect(translateStatic('zh-CN', '{count} options', { count: 2 })).toBe(
      '2 个选项'
    );
    expect(translateStatic('ja', '{count} results', { count: 2 })).toBe(
      '2 件の結果'
    );
  });
});
