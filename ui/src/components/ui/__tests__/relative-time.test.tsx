// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import RelativeTime from '../relative-time';
import { UserPreferencesProvider } from '@/contexts/UserPreference';
import { I18nProvider } from '@/i18n/I18nProvider';
import { preloadStaticCatalogs } from '@/test/catalogs';

preloadStaticCatalogs();

const NOW = new Date('2026-07-12T12:00:00Z');

function secondsAgo(seconds: number): string {
  return new Date(NOW.getTime() - seconds * 1000).toISOString();
}

describe('RelativeTime', () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.setSystemTime(NOW);
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  it('renders the fallback for absent and invalid timestamps', () => {
    const { rerender } = render(
      <RelativeTime timestamp={null} fallback="Never" />
    );
    expect(screen.getByText('Never')).toBeInTheDocument();

    rerender(<RelativeTime timestamp="not-a-time" fallback="Unknown" />);
    expect(screen.getByText('Unknown')).toBeInTheDocument();
  });

  it.each([
    [5, '5s'],
    [60, '1m'],
    [3_600, '1h'],
    [86_400, '1d'],
  ])('formats the compact boundary at %i seconds', (seconds, expected) => {
    render(<RelativeTime timestamp={secondsAgo(seconds)} compact />);
    expect(screen.getByText(expected)).toBeInTheDocument();
  });

  it('adds "ago" to the compact label when asked', () => {
    const { rerender } = render(
      <RelativeTime timestamp={secondsAgo(19 * 60)} compact ago />
    );
    expect(screen.getByText('19m ago')).toBeInTheDocument();

    // It rounds as the long form does: 2 h 48 min is "3h ago", as "3 hours ago".
    rerender(
      <RelativeTime timestamp={secondsAgo(2 * 3600 + 48 * 60)} compact ago />
    );
    expect(screen.getByText('3h ago')).toBeInTheDocument();

    rerender(<RelativeTime timestamp={secondsAgo(59 * 60 + 40)} compact ago />);
    expect(screen.getByText('1h ago')).toBeInTheDocument();

    // Under five seconds it says "Now", which needs no suffix.
    rerender(<RelativeTime timestamp={secondsAgo(2)} compact ago />);
    expect(screen.getByText('Now')).toBeInTheDocument();
  });

  it('counts down to a timestamp ahead with "until"', () => {
    const { rerender } = render(
      <RelativeTime timestamp={secondsAgo(-19 * 60)} compact until />
    );
    expect(screen.getByText('in 19m')).toBeInTheDocument();

    rerender(<RelativeTime timestamp={secondsAgo(-2)} compact until />);
    expect(screen.getByText('Now')).toBeInTheDocument();
  });

  // A countdown left mounted past its deadline must not read as a future time.
  it('reads "Now" once a countdown passes its timestamp', () => {
    const { rerender } = render(
      <RelativeTime timestamp={secondsAgo(-3)} compact until />
    );
    act(() => vi.advanceTimersByTime(10_000));
    expect(screen.getByText('Now')).toBeInTheDocument();

    rerender(<RelativeTime timestamp={secondsAgo(30 * 60)} compact until />);
    expect(screen.getByText('Now')).toBeInTheDocument();
  });

  // "in 9s" keeps the width of "in 99s", so the text next to it never moves.
  it('keeps the width of the words around a stable countdown', () => {
    render(<RelativeTime timestamp={secondsAgo(-9)} compact until stable />);
    expect(screen.getByText('in 9s')).toHaveStyle({ minWidth: '6ch' });
  });

  it('updates the compact label when its interval ticks', () => {
    render(<RelativeTime timestamp={secondsAgo(4)} compact absolute={null} />);
    const value = screen.getByText('Now');
    expect(value).toHaveAttribute('title');

    act(() => vi.advanceTimersByTime(1_000));
    expect(screen.getByText('5s')).toBeInTheDocument();
  });

  it('formats relative time in Japanese', () => {
    localStorage.setItem('user_preferences', JSON.stringify({ locale: 'ja' }));

    render(
      <UserPreferencesProvider>
        <I18nProvider>
          <RelativeTime timestamp={secondsAgo(180)} />
        </I18nProvider>
      </UserPreferencesProvider>
    );

    expect(screen.getByText('3分前')).toBeInTheDocument();
  });

  it('formats relative time in French', () => {
    localStorage.setItem('user_preferences', JSON.stringify({ locale: 'fr' }));

    render(
      <UserPreferencesProvider>
        <I18nProvider>
          <RelativeTime timestamp={secondsAgo(180)} />
        </I18nProvider>
      </UserPreferencesProvider>
    );

    expect(screen.getByText('il y a 3 minutes')).toBeInTheDocument();
    localStorage.clear();
  });

  it.each([
    ['ja', 5 * 3600, '5時間前'],
    ['ja', 3 * 60, '3分前'],
    ['ja', 2 * 86400, '2日前'],
    ['zh-CN', 5 * 3600, '5小时前'],
    ['zh-CN', 3 * 60, '3分钟前'],
    ['zh-CN', 30, '30秒前'],
  ])('writes the compact %s form with a unit word', (locale, seconds, text) => {
    localStorage.setItem('user_preferences', JSON.stringify({ locale }));

    render(
      <UserPreferencesProvider>
        <I18nProvider>
          <RelativeTime timestamp={secondsAgo(seconds)} compact ago />
        </I18nProvider>
      </UserPreferencesProvider>
    );

    expect(screen.getByText(text)).toBeInTheDocument();
    localStorage.clear();
  });

  it.each([
    ['ja', '3分後'],
    ['zh-CN', '3分钟后'],
  ])('writes the compact %s countdown with a unit word', (locale, text) => {
    localStorage.setItem('user_preferences', JSON.stringify({ locale }));

    render(
      <UserPreferencesProvider>
        <I18nProvider>
          <RelativeTime timestamp={secondsAgo(-3 * 60)} compact until />
        </I18nProvider>
      </UserPreferencesProvider>
    );

    expect(screen.getByText(text)).toBeInTheDocument();
    localStorage.clear();
  });

  // French puts a no-break space before its unit symbol and writes j for
  // jour; the matcher reads that space as a space.
  it.each([
    [5 * 3600, 'il y a 5 h'],
    [3 * 60, 'il y a 3 min'],
    [2 * 86400, 'il y a 2 j'],
    [30, 'il y a 30 s'],
  ])('writes the compact French form of %i seconds', (seconds, text) => {
    localStorage.setItem('user_preferences', JSON.stringify({ locale: 'fr' }));

    render(
      <UserPreferencesProvider>
        <I18nProvider>
          <RelativeTime timestamp={secondsAgo(seconds)} compact ago />
        </I18nProvider>
      </UserPreferencesProvider>
    );

    expect(screen.getByText(text)).toBeInTheDocument();
    localStorage.clear();
  });

  it('writes the compact French countdown', () => {
    localStorage.setItem('user_preferences', JSON.stringify({ locale: 'fr' }));

    render(
      <UserPreferencesProvider>
        <I18nProvider>
          <RelativeTime timestamp={secondsAgo(-3 * 60)} compact until />
        </I18nProvider>
      </UserPreferencesProvider>
    );

    expect(screen.getByText('dans 3 min')).toBeInTheDocument();
    localStorage.clear();
  });

  it('writes the long Chinese form as a unit word', () => {
    localStorage.setItem(
      'user_preferences',
      JSON.stringify({ locale: 'zh-CN' })
    );

    render(
      <UserPreferencesProvider>
        <I18nProvider>
          <RelativeTime timestamp={secondsAgo(5 * 3600)} />
        </I18nProvider>
      </UserPreferencesProvider>
    );

    expect(screen.getByText('5小时前')).toBeInTheDocument();
    localStorage.clear();
  });
});
