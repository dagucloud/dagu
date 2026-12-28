// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { defineMessages } from '@/features/workflow-workspace/messages/define';

/** The static messages of the web terminal. */
export const terminalMessages = defineMessages({
  en: {
    'Open again': 'Open again',
    "Couldn't connect to the terminal.": "Couldn't connect to the terminal.",
    'You closed the terminal.': 'You closed the terminal.',
    'The shell ended.': 'The shell ended.',
    'The connection to the terminal was lost.':
      'The connection to the terminal was lost.',
  },
  'zh-CN': {
    'Open again': '重新打开',
    "Couldn't connect to the terminal.": '无法连接到终端。',
    'You closed the terminal.': '你已关闭终端。',
    'The shell ended.': 'shell 已结束。',
    'The connection to the terminal was lost.': '与终端的连接已断开。',
  },
  ja: {
    'Open again': 'もう一度開く',
    "Couldn't connect to the terminal.": 'ターミナルに接続できませんでした。',
    'You closed the terminal.': 'ターミナルを閉じました。',
    'The shell ended.': 'シェルが終了しました。',
    'The connection to the terminal was lost.':
      'ターミナルとの接続が切れました。',
  },
  de: {
    'Open again': 'Erneut öffnen',
    "Couldn't connect to the terminal.":
      'Keine Verbindung zum Terminal möglich.',
    'You closed the terminal.': 'Sie haben das Terminal geschlossen.',
    'The shell ended.': 'Die Shell wurde beendet.',
    'The connection to the terminal was lost.':
      'Die Verbindung zum Terminal ist abgebrochen.',
  },
  fr: {
    'Open again': 'Rouvrir',
    "Couldn't connect to the terminal.":
      'Impossible de se connecter au terminal.',
    'You closed the terminal.': 'Vous avez fermé le terminal.',
    'The shell ended.': 'Le shell s’est terminé.',
    'The connection to the terminal was lost.':
      'La connexion au terminal a été perdue.',
  },
});
