// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { defineMessages } from '@/features/workflow-workspace/messages/define';

/** The static messages of the Connect an AI agent dialog. */
export const mcpClientMessages = defineMessages({
  en: {
    'Connect an AI agent': 'Connect an AI agent',
    'Connect an agent': 'Connect an agent',
    'Claude Code, Codex, Cursor, and other agents that can reach this server connect with a key of their own.':
      'Claude Code, Codex, Cursor, and other agents that can reach this server connect with a key of their own.',
    'Your agent gets the Dagu MCP tools: it reads, writes, and runs workflows, and explains failed runs.':
      'Your agent gets the Dagu MCP tools: it reads, writes, and runs workflows, and explains failed runs.',
    'Open Dagu in a browser to connect an agent. Settings in Dagu Desktop shows its web address.':
      'Open Dagu in a browser to connect an agent. Settings in Dagu Desktop shows its web address.',
    'For another client, open Dagu in a browser. Settings in Dagu Desktop shows its web address.':
      'For another client, open Dagu in a browser. Settings in Dagu Desktop shows its web address.',
    'ChatGPT, Claude, and other apps on the web connect through Dagu Cloud.':
      'ChatGPT, Claude, and other apps on the web connect through Dagu Cloud.',
    'Coding agents': 'Coding agents',
    'Editors and apps': 'Editors and apps',
    'Not used yet': 'Not used yet',
    'Key expired': 'Key expired',
    'On this computer': 'On this computer',
    'Other MCP client': 'Other MCP client',
    'your MCP client': 'your MCP client',
    'Choose what the agent may do': 'Choose what the agent may do',
    'Run {client} once on this computer, then connect it.':
      'Run {client} once on this computer, then connect it.',
    '{client} has a key already. A new key replaces it, and the old one stops working.':
      '{client} has a key already. A new key replaces it, and the old one stops working.',
    'Could not connect {client}.': 'Could not connect {client}.',
    'Open API keys': 'Open API keys',
    Connect: 'Connect',
    'Replace key': 'Replace key',
    'Add Dagu to the agent': 'Add Dagu to the agent',
    'Run this in a terminal:': 'Run this in a terminal:',
    'Add the dagu server to {path}:': 'Add the dagu server to {path}:',
    'Copy configuration': 'Copy configuration',
    'Add to Goose Desktop': 'Add to Goose Desktop',
    'Paste this into your agent, which adds Dagu to its client:':
      'Paste this into your agent, which adds Dagu to its client:',
    'The key shows only now. It acts on this server with its role, so keep it out of shared files.':
      'The key shows only now. It acts on this server with its role, so keep it out of shared files.',
    'Restart {client} if it is open.': 'Restart {client} if it is open.',
    'Ask the agent': 'Ask the agent',
    'Waiting for the first call': 'Waiting for the first call',
    '{client} called Dagu': '{client} called Dagu',
    'Ask {client} something, such as:': 'Ask {client} something, such as:',
    'Copy prompt': 'Copy prompt',
    'List my Dagu workflows and when each last ran.':
      'List my Dagu workflows and when each last ran.',
    'Why did the last failed Dagu run fail?':
      'Why did the last failed Dagu run fail?',
    'Turn my crontab into Dagu workflows.':
      'Turn my crontab into Dagu workflows.',
  },
  'zh-CN': {
    'Connect an AI agent': '连接 AI 智能体',
    'Connect an agent': '连接智能体',
    'Claude Code, Codex, Cursor, and other agents that can reach this server connect with a key of their own.':
      'Claude Code、Codex、Cursor 以及其他能访问此服务器的智能体，各自使用自己的密钥连接。',
    'Your agent gets the Dagu MCP tools: it reads, writes, and runs workflows, and explains failed runs.':
      '你的智能体将获得 Dagu MCP 工具：读取、编写和运行工作流，并解释失败的运行。',
    'Open Dagu in a browser to connect an agent. Settings in Dagu Desktop shows its web address.':
      '请在浏览器中打开 Dagu 来连接智能体。Dagu Desktop 的设置中显示其网址。',
    'For another client, open Dagu in a browser. Settings in Dagu Desktop shows its web address.':
      '要连接其他客户端，请在浏览器中打开 Dagu。Dagu Desktop 的设置中显示其网址。',
    'ChatGPT, Claude, and other apps on the web connect through Dagu Cloud.':
      'ChatGPT、Claude 等网页应用通过 Dagu Cloud 连接。',
    'Coding agents': '编程智能体',
    'Editors and apps': '编辑器和应用',
    'Not used yet': '尚未使用',
    'Key expired': '密钥已过期',
    'On this computer': '在此电脑上',
    'Other MCP client': '其他 MCP 客户端',
    'your MCP client': '你的 MCP 客户端',
    'Choose what the agent may do': '选择智能体可执行的操作',
    'Run {client} once on this computer, then connect it.':
      '请先在此电脑上运行一次 {client}，再进行连接。',
    '{client} has a key already. A new key replaces it, and the old one stops working.':
      '{client} 已有密钥。新密钥会替换它，旧密钥将失效。',
    'Could not connect {client}.': '无法连接 {client}。',
    'Open API keys': '打开 API 密钥',
    Connect: '连接',
    'Replace key': '替换密钥',
    'Add Dagu to the agent': '将 Dagu 添加到智能体',
    'Run this in a terminal:': '在终端中运行：',
    'Add the dagu server to {path}:': '将 dagu 服务器添加到 {path}：',
    'Copy configuration': '复制配置',
    'Add to Goose Desktop': '添加到 Goose Desktop',
    'Paste this into your agent, which adds Dagu to its client:':
      '将以下内容粘贴到你的智能体中，它会把 Dagu 添加到其客户端：',
    'The key shows only now. It acts on this server with its role, so keep it out of shared files.':
      '密钥仅在此时显示。它以其角色在此服务器上操作，请勿放入共享文件。',
    'Restart {client} if it is open.': '如果 {client} 已打开，请重新启动它。',
    'Ask the agent': '向智能体提问',
    'Waiting for the first call': '等待首次调用',
    '{client} called Dagu': '{client} 调用了 Dagu',
    'Ask {client} something, such as:': '向 {client} 提问，例如：',
    'Copy prompt': '复制提示词',
    'List my Dagu workflows and when each last ran.':
      '列出我的 Dagu 工作流以及每个工作流的上次运行时间。',
    'Why did the last failed Dagu run fail?':
      '上一次失败的 Dagu 运行为什么失败？',
    'Turn my crontab into Dagu workflows.':
      '把我的 crontab 转换为 Dagu 工作流。',
  },
  ja: {
    'Connect an AI agent': 'AI エージェントを接続',
    'Connect an agent': 'エージェントを接続',
    'Claude Code, Codex, Cursor, and other agents that can reach this server connect with a key of their own.':
      'Claude Code、Codex、Cursor など、このサーバーに届くエージェントは、それぞれ専用のキーで接続します。',
    'Your agent gets the Dagu MCP tools: it reads, writes, and runs workflows, and explains failed runs.':
      'エージェントが Dagu の MCP ツールを使えるようになります。ワークフローを読み、書き、実行し、失敗した実行の原因を説明します。',
    'Open Dagu in a browser to connect an agent. Settings in Dagu Desktop shows its web address.':
      'エージェントを接続するには、ブラウザーで Dagu を開いてください。Web アドレスは Dagu Desktop の設定に表示されます。',
    'For another client, open Dagu in a browser. Settings in Dagu Desktop shows its web address.':
      'ほかのクライアントは、ブラウザーで Dagu を開いて接続してください。Web アドレスは Dagu Desktop の設定に表示されます。',
    'ChatGPT, Claude, and other apps on the web connect through Dagu Cloud.':
      'ChatGPT や Claude などの Web アプリは Dagu Cloud 経由で接続します。',
    'Coding agents': 'コーディングエージェント',
    'Editors and apps': 'エディターとアプリ',
    'Not used yet': '未使用',
    'Key expired': 'キーの期限切れ',
    'On this computer': 'このコンピューターにあり',
    'Other MCP client': 'その他の MCP クライアント',
    'your MCP client': 'お使いの MCP クライアント',
    'Choose what the agent may do': 'エージェントに許可する操作を選ぶ',
    'Run {client} once on this computer, then connect it.':
      '{client} をこのコンピューターで一度起動してから接続してください。',
    '{client} has a key already. A new key replaces it, and the old one stops working.':
      '{client} にはすでにキーがあります。新しいキーに置き換えると、古いキーは使えなくなります。',
    'Could not connect {client}.': '{client} を接続できませんでした。',
    'Open API keys': 'API キーを開く',
    Connect: '接続',
    'Replace key': 'キーを置き換え',
    'Add Dagu to the agent': 'エージェントに Dagu を追加',
    'Run this in a terminal:': 'ターミナルで実行します:',
    'Add the dagu server to {path}:': '{path} に dagu サーバーを追加します:',
    'Copy configuration': '設定をコピー',
    'Add to Goose Desktop': 'Goose Desktop に追加',
    'Paste this into your agent, which adds Dagu to its client:':
      'これをエージェントに貼り付けると、エージェントが自分のクライアントに Dagu を追加します:',
    'The key shows only now. It acts on this server with its role, so keep it out of shared files.':
      'キーが表示されるのは今だけです。このキーはそのロールでこのサーバーを操作できるため、共有するファイルには入れないでください。',
    'Restart {client} if it is open.':
      '{client} を開いている場合は再起動してください。',
    'Ask the agent': 'エージェントに頼む',
    'Waiting for the first call': '最初の呼び出しを待っています',
    '{client} called Dagu': '{client} が Dagu を呼び出しました',
    'Ask {client} something, such as:':
      '{client} に次のように頼んでみてください:',
    'Copy prompt': 'プロンプトをコピー',
    'List my Dagu workflows and when each last ran.':
      '私の Dagu ワークフローと、それぞれが最後に実行された日時を一覧にして。',
    'Why did the last failed Dagu run fail?':
      '最後に失敗した Dagu の実行はなぜ失敗したの？',
    'Turn my crontab into Dagu workflows.':
      '私の crontab を Dagu ワークフローに変換して。',
  },
  de: {
    'Connect an AI agent': 'KI-Agenten verbinden',
    'Connect an agent': 'Agenten verbinden',
    'Claude Code, Codex, Cursor, and other agents that can reach this server connect with a key of their own.':
      'Claude Code, Codex, Cursor und andere Agenten, die diesen Server erreichen, verbinden sich jeweils mit einem eigenen Schlüssel.',
    'Your agent gets the Dagu MCP tools: it reads, writes, and runs workflows, and explains failed runs.':
      'Ihr Agent erhält die MCP-Werkzeuge von Dagu: Er liest, schreibt und startet Workflows und erklärt fehlgeschlagene Ausführungen.',
    'Open Dagu in a browser to connect an agent. Settings in Dagu Desktop shows its web address.':
      'Öffnen Sie Dagu in einem Browser, um einen Agenten zu verbinden. Die Einstellungen von Dagu Desktop zeigen die Webadresse.',
    'For another client, open Dagu in a browser. Settings in Dagu Desktop shows its web address.':
      'Für einen anderen Client öffnen Sie Dagu in einem Browser. Die Einstellungen von Dagu Desktop zeigen die Webadresse.',
    'ChatGPT, Claude, and other apps on the web connect through Dagu Cloud.':
      'ChatGPT, Claude und andere Web-Apps verbinden sich über Dagu Cloud.',
    'Coding agents': 'Coding-Agenten',
    'Editors and apps': 'Editoren und Apps',
    'Not used yet': 'Noch nicht verwendet',
    'Key expired': 'Schlüssel abgelaufen',
    'On this computer': 'Auf diesem Computer',
    'Other MCP client': 'Anderer MCP-Client',
    'your MCP client': 'Ihr MCP-Client',
    'Choose what the agent may do': 'Festlegen, was der Agent darf',
    'Run {client} once on this computer, then connect it.':
      'Starten Sie {client} einmal auf diesem Computer und verbinden Sie es dann.',
    '{client} has a key already. A new key replaces it, and the old one stops working.':
      '{client} hat bereits einen Schlüssel. Ein neuer Schlüssel ersetzt ihn, und der alte funktioniert nicht mehr.',
    'Could not connect {client}.': '{client} konnte nicht verbunden werden.',
    'Open API keys': 'API-Schlüssel öffnen',
    Connect: 'Verbinden',
    'Replace key': 'Schlüssel ersetzen',
    'Add Dagu to the agent': 'Dagu zum Agenten hinzufügen',
    'Run this in a terminal:': 'Führen Sie dies in einem Terminal aus:',
    'Add the dagu server to {path}:':
      'Fügen Sie den Server dagu zu {path} hinzu:',
    'Copy configuration': 'Konfiguration kopieren',
    'Add to Goose Desktop': 'Zu Goose Desktop hinzufügen',
    'Paste this into your agent, which adds Dagu to its client:':
      'Fügen Sie dies in Ihren Agenten ein; er fügt Dagu zu seinem Client hinzu:',
    'The key shows only now. It acts on this server with its role, so keep it out of shared files.':
      'Der Schlüssel wird nur jetzt angezeigt. Er handelt auf diesem Server mit seiner Rolle, also gehört er nicht in geteilte Dateien.',
    'Restart {client} if it is open.':
      'Starten Sie {client} neu, falls es geöffnet ist.',
    'Ask the agent': 'Den Agenten fragen',
    'Waiting for the first call': 'Warten auf den ersten Aufruf',
    '{client} called Dagu': '{client} hat Dagu aufgerufen',
    'Ask {client} something, such as:': 'Fragen Sie {client} zum Beispiel:',
    'Copy prompt': 'Prompt kopieren',
    'List my Dagu workflows and when each last ran.':
      'Liste meine Dagu-Workflows auf und wann jeder zuletzt lief.',
    'Why did the last failed Dagu run fail?':
      'Warum ist die letzte fehlgeschlagene Dagu-Ausführung fehlgeschlagen?',
    'Turn my crontab into Dagu workflows.':
      'Mach aus meiner crontab Dagu-Workflows.',
  },
  fr: {
    'Connect an AI agent': 'Connecter un agent IA',
    'Connect an agent': 'Connecter un agent',
    'Claude Code, Codex, Cursor, and other agents that can reach this server connect with a key of their own.':
      'Claude Code, Codex, Cursor et les autres agents qui atteignent ce serveur se connectent chacun avec leur propre clé.',
    'Your agent gets the Dagu MCP tools: it reads, writes, and runs workflows, and explains failed runs.':
      'Votre agent reçoit les outils MCP de Dagu : il lit, écrit et lance des workflows, et explique les exécutions en échec.',
    'Open Dagu in a browser to connect an agent. Settings in Dagu Desktop shows its web address.':
      'Ouvrez Dagu dans un navigateur pour connecter un agent. Les réglages de Dagu Desktop indiquent son adresse web.',
    'For another client, open Dagu in a browser. Settings in Dagu Desktop shows its web address.':
      'Pour un autre client, ouvrez Dagu dans un navigateur. Les réglages de Dagu Desktop indiquent son adresse web.',
    'ChatGPT, Claude, and other apps on the web connect through Dagu Cloud.':
      'ChatGPT, Claude et les autres applications web se connectent via Dagu Cloud.',
    'Coding agents': 'Agents de code',
    'Editors and apps': 'Éditeurs et applications',
    'Not used yet': 'Pas encore utilisé',
    'Key expired': 'Clé expirée',
    'On this computer': 'Sur cet ordinateur',
    'Other MCP client': 'Autre client MCP',
    'your MCP client': 'votre client MCP',
    'Choose what the agent may do': 'Choisir ce que l’agent peut faire',
    'Run {client} once on this computer, then connect it.':
      'Lancez {client} une fois sur cet ordinateur, puis connectez-le.',
    '{client} has a key already. A new key replaces it, and the old one stops working.':
      '{client} a déjà une clé. Une nouvelle clé la remplace, et l’ancienne cesse de fonctionner.',
    'Could not connect {client}.': 'Impossible de connecter {client}.',
    'Open API keys': 'Ouvrir les clés d’API',
    Connect: 'Connecter',
    'Replace key': 'Remplacer la clé',
    'Add Dagu to the agent': 'Ajouter Dagu à l’agent',
    'Run this in a terminal:': 'Exécutez ceci dans un terminal :',
    'Add the dagu server to {path}:': 'Ajoutez le serveur dagu à {path} :',
    'Copy configuration': 'Copier la configuration',
    'Add to Goose Desktop': 'Ajouter à Goose Desktop',
    'Paste this into your agent, which adds Dagu to its client:':
      'Collez ceci dans votre agent, qui ajoute Dagu à son client :',
    'The key shows only now. It acts on this server with its role, so keep it out of shared files.':
      'La clé ne s’affiche que maintenant. Elle agit sur ce serveur avec son rôle : gardez-la hors des fichiers partagés.',
    'Restart {client} if it is open.': 'Redémarrez {client} s’il est ouvert.',
    'Ask the agent': 'Interroger l’agent',
    'Waiting for the first call': 'En attente du premier appel',
    '{client} called Dagu': '{client} a appelé Dagu',
    'Ask {client} something, such as:':
      'Demandez quelque chose à {client}, par exemple :',
    'Copy prompt': 'Copier le prompt',
    'List my Dagu workflows and when each last ran.':
      'Liste mes workflows Dagu et la date de leur dernière exécution.',
    'Why did the last failed Dagu run fail?':
      'Pourquoi la dernière exécution Dagu en échec a-t-elle échoué ?',
    'Turn my crontab into Dagu workflows.':
      'Transforme ma crontab en workflows Dagu.',
  },
});
