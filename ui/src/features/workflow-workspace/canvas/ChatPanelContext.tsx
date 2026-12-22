// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  createContext,
  useCallback,
  useContext,
  useMemo,
  useState,
  type ReactNode,
} from 'react';

/** The chat of a step in the right column of the workflow page. */
export interface ChatPanelValue {
  /** The right column can show a chat; without it the dock shows chats. */
  available: boolean;
  /** The step whose chat has a tab in the column. */
  step: string | null;
  /** The tab of the chat is the selected one. */
  shown: boolean;
  open(step: string): void;
  /** Shows another tab; the chat keeps its own. */
  hide(): void;
  setAvailable(available: boolean): void;
}

const noop = () => {};
const ChatPanelContext = createContext<ChatPanelValue>({
  available: false,
  step: null,
  shown: false,
  open: noop,
  hide: noop,
  setAvailable: noop,
});

export function ChatPanelProvider({ children }: { children: ReactNode }) {
  const [available, setAvailable] = useState(false);
  const [step, setStep] = useState<string | null>(null);
  const [shown, setShown] = useState(false);
  const open = useCallback((name: string) => {
    setStep(name);
    setShown(true);
  }, []);
  const hide = useCallback(() => setShown(false), []);
  const value = useMemo(
    () => ({ available, step, shown, open, hide, setAvailable }),
    [available, step, shown, open, hide]
  );
  return (
    <ChatPanelContext.Provider value={value}>
      {children}
    </ChatPanelContext.Provider>
  );
}

export function useChatPanel(): ChatPanelValue {
  return useContext(ChatPanelContext);
}
