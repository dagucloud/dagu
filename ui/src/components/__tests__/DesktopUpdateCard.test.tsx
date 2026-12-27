import { act, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { DesktopUpdateCard } from '@/components/DesktopUpdateCard';
import type { DesktopUpdate, DesktopUpdateStage } from '@/lib/desktopSession';
import { useHoldUnsavedEdits } from '@/lib/unsavedEdits';
import userEvent from '@/test/userEvent';

const updateApp = vi.fn(() => Promise.resolve());
const showUpdate = vi.fn(() => Promise.resolve());
const dismissUpdate = vi.fn(() => Promise.resolve());
let tell: (
  stage: DesktopUpdateStage,
  rest?: Partial<Pick<DesktopUpdate, 'shown' | 'updatedTo'>>
) => void;

// Stands in for the bridge of the Dagu Desktop window.
beforeEach(() => {
  updateApp.mockClear();
  showUpdate.mockClear();
  dismissUpdate.mockClear();
  const listeners = new Set<() => void>();
  let update: DesktopUpdate | undefined;
  window.daguDesktop = {
    openEventSource: vi.fn(),
    openWebSocket: vi.fn(),
    updateApp,
    showUpdate,
    dismissUpdate,
    get update() {
      return update;
    },
    followUpdate(listener: () => void) {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
  } as unknown as NonNullable<typeof window.daguDesktop>;
  tell = (stage, rest) =>
    act(() => {
      update = { ...stage, shown: true, updatedTo: null, ...rest };
      listeners.forEach((listener) => listener());
    });
});

afterEach(() => {
  delete window.daguDesktop;
  vi.useRealTimers();
});

const card = () => screen.queryByTestId('desktop-update');
const ready: DesktopUpdateStage = { stage: 'ready', version: '2.33.0' };

describe('DesktopUpdateCard', () => {
  it('follows an update from the check to the install', () => {
    render(<DesktopUpdateCard />);
    expect(card()).not.toBeInTheDocument();

    tell({ stage: 'checking' });
    expect(card()).toHaveTextContent('Checking for updates…');

    tell({
      stage: 'downloading',
      version: '2.33.0',
      downloadedBytes: 73 * 1024 * 1024,
      totalBytes: 175 * 1024 * 1024,
    });
    expect(card()).toHaveTextContent('Downloading Dagu Desktop 2.33.0');
    expect(screen.getByRole('progressbar')).toHaveAttribute(
      'aria-valuenow',
      '41'
    );
    expect(card()).toHaveTextContent('73 MB / 175 MB');

    tell(ready);
    expect(card()).toHaveTextContent('Dagu Desktop 2.33.0 is ready');

    tell({ stage: 'installing', version: '2.33.0' });
    expect(card()).toHaveTextContent('Installing Dagu Desktop 2.33.0…');
    expect(screen.queryByRole('button')).not.toBeInTheDocument();
  });

  it('stays away from a check that the user did not ask for', () => {
    render(<DesktopUpdateCard />);

    tell({ stage: 'checking' }, { shown: false });

    expect(card()).not.toBeInTheDocument();
  });

  it('restarts with the update, or later', async () => {
    render(<DesktopUpdateCard />);
    tell(ready);

    await userEvent.click(
      screen.getByRole('button', { name: 'Restart to update' })
    );
    expect(updateApp).toHaveBeenCalledOnce();

    await userEvent.click(screen.getByRole('button', { name: 'Later' }));
    expect(dismissUpdate).toHaveBeenCalledOnce();
  });

  it('asks before a restart that loses edits', async () => {
    function Editor() {
      useHoldUnsavedEdits(true);
      return null;
    }
    render(
      <>
        <Editor />
        <DesktopUpdateCard />
      </>
    );
    tell(ready);

    await userEvent.click(
      screen.getByRole('button', { name: 'Restart to update' })
    );
    expect(updateApp).not.toHaveBeenCalled();

    await userEvent.click(
      screen.getByRole('button', { name: 'Discard and restart' })
    );
    expect(updateApp).toHaveBeenCalledOnce();
  });

  // An update may get ready as the user clicks, and updateApp would restart
  // with it.
  it('says why an update failed and tries again', async () => {
    render(<DesktopUpdateCard />);
    tell({ stage: 'failed', message: 'Cannot reach the update server.' });

    expect(card()).toHaveTextContent('Cannot reach the update server.');
    await userEvent.click(screen.getByRole('button', { name: 'Try again' }));
    expect(showUpdate).toHaveBeenCalledOnce();
    expect(updateApp).not.toHaveBeenCalled();
  });

  it('takes the up-to-date note away by itself', () => {
    vi.useFakeTimers();
    render(<DesktopUpdateCard />);
    tell({ stage: 'upToDate', version: '2.33.0' });
    expect(card()).toHaveTextContent('Dagu Desktop is up to date');

    vi.advanceTimersByTime(5000);

    expect(dismissUpdate).toHaveBeenCalledOnce();
  });

  it('links to what is new after an update', () => {
    render(<DesktopUpdateCard />);

    tell({ stage: 'idle' }, { shown: false, updatedTo: '2.33.0' });

    expect(card()).toHaveTextContent('Dagu Desktop was updated to 2.33.0');
    expect(screen.getByRole('link', { name: "What's new" })).toHaveAttribute(
      'href',
      'https://github.com/dagucloud/dagu/releases/tag/v2.33.0'
    );
  });
});
