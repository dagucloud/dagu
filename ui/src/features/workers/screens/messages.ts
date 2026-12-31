// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { defineMessages } from '@/features/workflow-workspace/messages/define';

/** The static messages of the page that shows workers' screens. */
export const workerScreenMessages = defineMessages({
  en: {
    Screens: 'Screens',
    'All screens': 'All screens',
    Idle: 'Idle',
    'Waiting for the screen': 'Waiting for the screen',
    'No screens to show': 'No screens to show',
    'A worker shows its screen here once worker.share_screen is on. The desktop image turns it on.':
      'A worker shows its screen here once worker.share_screen is on. The desktop image turns it on.',
    'Screens come from workers. No worker can join while no coordinator is running.':
      'Screens come from workers. No worker can join while no coordinator is running.',
  },
  'zh-CN': {
    Screens: '屏幕',
    'All screens': '所有屏幕',
    Idle: '空闲',
    'Waiting for the screen': '正在等待屏幕',
    'No screens to show': '没有可显示的屏幕',
    'A worker shows its screen here once worker.share_screen is on. The desktop image turns it on.':
      '启用 worker.share_screen 后，worker 的屏幕会显示在这里。桌面镜像默认启用。',
    'Screens come from workers. No worker can join while no coordinator is running.':
      '屏幕来自 worker。没有运行中的协调器时，worker 无法加入。',
  },
  ja: {
    Screens: '画面',
    'All screens': 'すべての画面',
    Idle: '待機中',
    'Waiting for the screen': '画面を待っています',
    'No screens to show': '表示できる画面がありません',
    'A worker shows its screen here once worker.share_screen is on. The desktop image turns it on.':
      'worker.share_screen をオンにしたワーカーの画面がここに表示されます。デスクトップイメージでは最初からオンです。',
    'Screens come from workers. No worker can join while no coordinator is running.':
      'ここにはワーカーの画面が表示されます。コーディネーターが動いていない間は、ワーカーは参加できません。',
  },
  de: {
    Screens: 'Bildschirme',
    'All screens': 'Alle Bildschirme',
    Idle: 'Inaktiv',
    'Waiting for the screen': 'Warten auf den Bildschirm',
    'No screens to show': 'Keine Bildschirme vorhanden',
    'A worker shows its screen here once worker.share_screen is on. The desktop image turns it on.':
      'Ein Worker zeigt seinen Bildschirm hier, sobald worker.share_screen aktiviert ist. Im Desktop-Image ist es aktiviert.',
    'Screens come from workers. No worker can join while no coordinator is running.':
      'Die Bildschirme stammen von Workern. Ohne laufenden Koordinator kann kein Worker beitreten.',
  },
  fr: {
    Screens: 'Écrans',
    'All screens': 'Tous les écrans',
    Idle: 'Inactif',
    'Waiting for the screen': 'En attente de l’écran',
    'No screens to show': 'Aucun écran à afficher',
    'A worker shows its screen here once worker.share_screen is on. The desktop image turns it on.':
      'Un worker affiche son écran ici dès que worker.share_screen est activé. L’image desktop l’active.',
    'Screens come from workers. No worker can join while no coordinator is running.':
      'Les écrans proviennent des workers. Aucun worker ne peut se joindre tant qu’aucun coordinateur ne fonctionne.',
  },
});
