// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { defineMessages } from '@/features/workflow-workspace/messages/define';

/** The static messages of the page that shows workers' screens. */
export const workerScreenMessages = defineMessages({
  en: {
    'Worker Screens': 'Worker Screens',
    'All screens': 'All screens',
    Idle: 'Idle',
    'Waiting for the screen': 'Waiting for the screen',
    'No screens to show': 'No screens to show',
    'A worker shows its screen here once worker.share_screen is on. The desktop image turns it on.':
      'A worker shows its screen here once worker.share_screen is on. The desktop image turns it on.',
    'Screens come from workers, which join through a coordinator. None is running or reachable from this server.':
      'Screens come from workers, which join through a coordinator. None is running or reachable from this server.',
  },
  'zh-CN': {
    'Worker Screens': 'Worker 屏幕',
    'All screens': '所有屏幕',
    Idle: '空闲',
    'Waiting for the screen': '正在等待屏幕',
    'No screens to show': '没有可显示的屏幕',
    'A worker shows its screen here once worker.share_screen is on. The desktop image turns it on.':
      '启用 worker.share_screen 后，worker 的屏幕会显示在这里。桌面镜像默认启用。',
    'Screens come from workers, which join through a coordinator. None is running or reachable from this server.':
      '屏幕来自 worker，而 worker 通过协调器加入。目前没有正在运行或此服务器可访问的协调器。',
  },
  ja: {
    'Worker Screens': 'ワーカーの画面',
    'All screens': 'すべての画面',
    Idle: '待機中',
    'Waiting for the screen': '画面を待っています',
    'No screens to show': '表示できる画面がありません',
    'A worker shows its screen here once worker.share_screen is on. The desktop image turns it on.':
      'worker.share_screen をオンにしたワーカーの画面がここに表示されます。デスクトップイメージでは最初からオンです。',
    'Screens come from workers, which join through a coordinator. None is running or reachable from this server.':
      'ここにはワーカーの画面が表示されます。ワーカーはコーディネーターを通して参加しますが、動作中でこのサーバーから到達できるものがありません。',
  },
  de: {
    'Worker Screens': 'Worker-Bildschirme',
    'All screens': 'Alle Bildschirme',
    Idle: 'Inaktiv',
    'Waiting for the screen': 'Warten auf den Bildschirm',
    'No screens to show': 'Keine Bildschirme vorhanden',
    'A worker shows its screen here once worker.share_screen is on. The desktop image turns it on.':
      'Ein Worker zeigt seinen Bildschirm hier, sobald worker.share_screen aktiviert ist. Im Desktop-Image ist es aktiviert.',
    'Screens come from workers, which join through a coordinator. None is running or reachable from this server.':
      'Die Bildschirme stammen von Workern, die über einen Koordinator beitreten. Es läuft keiner, oder dieser Server erreicht ihn nicht.',
  },
  fr: {
    'Worker Screens': 'Écrans des workers',
    'All screens': 'Tous les écrans',
    Idle: 'Inactif',
    'Waiting for the screen': 'En attente de l’écran',
    'No screens to show': 'Aucun écran à afficher',
    'A worker shows its screen here once worker.share_screen is on. The desktop image turns it on.':
      'Un worker affiche son écran ici dès que worker.share_screen est activé. L’image desktop l’active.',
    'Screens come from workers, which join through a coordinator. None is running or reachable from this server.':
      'Les écrans proviennent des workers, qui passent par un coordinateur. Aucun n’est en cours d’exécution ni joignable depuis ce serveur.',
  },
});
