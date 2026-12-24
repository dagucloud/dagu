// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { defineMessages } from '@/features/workflow-workspace/messages/define';

/** The static messages of the Sandboxes page and of the sandbox of a step. */
export const sandboxMessages = defineMessages({
  en: {
    "Couldn't load the sandboxes": "Couldn't load the sandboxes",
    Image: 'Image',
    'Named sandboxes on the host of this server. The DAGs that use them describe their settings.':
      'Named sandboxes on the host of this server. The DAGs that use them describe their settings.',
    'Open terminal': 'Open terminal',
    'Read the sandboxes and check the host again':
      'Read the sandboxes and check the host again',
    'A person opened a shell in it, which can hold a sign-in, so Dagu never deletes it by itself.':
      'A person opened a shell in it, which can hold a sign-in, so Dagu never deletes it by itself.',
    Kept: 'Kept',
    Deleted: 'Deleted',
    'This namespace no longer exists. A namespace created again under its name has none of its sandboxes.':
      'This namespace no longer exists. A namespace created again under its name has none of its sandboxes.',
    'This host cannot run a sandbox': 'This host cannot run a sandbox',
    'Each sandboxed step fails here until the host has what is missing.':
      'Each sandboxed step fails here until the host has what is missing.',
    'Copy the commands': 'Copy the commands',
    'No sandboxes yet': 'No sandboxes yet',
    'A step that names a sandbox makes it when it first runs, and the steps that name it later share it:':
      'A step that names a sandbox makes it when it first runs, and the steps that name it later share it:',
    'Delete sandbox {name}': 'Delete sandbox {name}',
    'Stop sandbox {name}': 'Stop sandbox {name}',
    'This deletes its files, with the tools installed in it and the sign-ins in it. The next step that names it makes it anew.':
      'This deletes its files, with the tools installed in it and the sign-ins in it. The next step that names it makes it anew.',
    'This stops it and keeps its files. The next step that names it starts it again.':
      'This stops it and keeps its files. The next step that names it starts it again.',
    'It belongs to the deleted namespace {namespace}.':
      'It belongs to the deleted namespace {namespace}.',
    'Open a terminal in a sandbox': 'Open a terminal in a sandbox',
    'A shell in the sandbox, to look around or to sign a CLI in. If there is no sandbox of the name, the terminal makes one with the defaults of the field sandbox.':
      'A shell in the sandbox, to look around or to sign a CLI in. If there is no sandbox of the name, the terminal makes one with the defaults of the field sandbox.',
    '1 to 63 lowercase letters, digits, and -, starting with a letter or a digit.':
      '1 to 63 lowercase letters, digits, and -, starting with a letter or a digit.',
    'Image (optional)': 'Image (optional)',
    'The image of a new sandbox. The terminal fails for a sandbox made from another image.':
      'The image of a new sandbox. The terminal fails for a sandbox made from another image.',
    'The web terminal is off. Set {setting} on the server to open terminals.':
      'The web terminal is off. Set {setting} on the server to open terminals.',
    Sandbox: 'Sandbox',
    'A sandbox of the run': 'A sandbox of the run',
    'Reached its memory limit': 'Reached its memory limit',
    'Reached its disk limit': 'Reached its disk limit',
    'Refused destinations ({count})': 'Refused destinations ({count})',
    'Open the sandbox terminal to sign in':
      'Open the sandbox terminal to sign in',
    'Shell in the sandbox {name}. Dagu keeps this sandbox until a person deletes it.':
      'Shell in the sandbox {name}. Dagu keeps this sandbox until a person deletes it.',
    'Open a shell in this sandbox?': 'Open a shell in this sandbox?',
    'A link opened this page. If there is no sandbox of this name, the terminal makes one.':
      'A link opened this page. If there is no sandbox of this name, the terminal makes one.',
    'Open shell': 'Open shell',
    'The terminal opens on this server, not on {node}. Open the UI of {node} for a terminal in its sandboxes.':
      'The terminal opens on this server, not on {node}. Open the UI of {node} for a terminal in its sandboxes.',
  },
  'zh-CN': {
    "Couldn't load the sandboxes": '无法加载沙箱',
    Image: '镜像',
    'Named sandboxes on the host of this server. The DAGs that use them describe their settings.':
      '此服务器所在主机上的命名沙箱。它们的设置由使用它们的 DAG 描述。',
    'Open terminal': '打开终端',
    'Read the sandboxes and check the host again': '重新读取沙箱并再次检查主机',
    'A person opened a shell in it, which can hold a sign-in, so Dagu never deletes it by itself.':
      '有人在其中打开过 shell，其中可能保存了登录信息，因此 Dagu 从不自行删除它。',
    Kept: '已保留',
    Deleted: '已删除',
    'This namespace no longer exists. A namespace created again under its name has none of its sandboxes.':
      '此命名空间已不存在。以其名称重新创建的命名空间不含它的任何沙箱。',
    'This host cannot run a sandbox': '此主机无法运行沙箱',
    'Each sandboxed step fails here until the host has what is missing.':
      '在主机补齐缺少的内容之前，这里的每个沙箱步骤都会失败。',
    'Copy the commands': '复制命令',
    'No sandboxes yet': '还没有沙箱',
    'A step that names a sandbox makes it when it first runs, and the steps that name it later share it:':
      '指定沙箱名称的步骤会在首次运行时创建它，之后指定同一名称的步骤会共享它：',
    'Delete sandbox {name}': '删除沙箱 {name}',
    'Stop sandbox {name}': '停止沙箱 {name}',
    'This deletes its files, with the tools installed in it and the sign-ins in it. The next step that names it makes it anew.':
      '这会删除它的文件，包括其中安装的工具和登录信息。下一个指定它的步骤会重新创建它。',
    'This stops it and keeps its files. The next step that names it starts it again.':
      '这会停止它并保留其文件。下一个指定它的步骤会再次启动它。',
    'It belongs to the deleted namespace {namespace}.':
      '它属于已删除的命名空间 {namespace}。',
    'Open a terminal in a sandbox': '在沙箱中打开终端',
    'A shell in the sandbox, to look around or to sign a CLI in. If there is no sandbox of the name, the terminal makes one with the defaults of the field sandbox.':
      '沙箱中的 shell，用于查看内容或登录 CLI。如果没有该名称的沙箱，终端会按字段 sandbox 的默认值创建一个。',
    '1 to 63 lowercase letters, digits, and -, starting with a letter or a digit.':
      '1 到 63 个小写字母、数字和 -，以字母或数字开头。',
    'Image (optional)': '镜像（可选）',
    'The image of a new sandbox. The terminal fails for a sandbox made from another image.':
      '新沙箱的镜像。对于由其他镜像创建的沙箱，终端会失败。',
    'The web terminal is off. Set {setting} on the server to open terminals.':
      'Web 终端已关闭。请在服务器上设置 {setting} 以打开终端。',
    Sandbox: '沙箱',
    'A sandbox of the run': '本次运行的沙箱',
    'Reached its memory limit': '达到内存上限',
    'Reached its disk limit': '达到磁盘上限',
    'Refused destinations ({count})': '被拒绝的目标（{count}）',
    'Open the sandbox terminal to sign in': '打开沙箱终端以登录',
    'Shell in the sandbox {name}. Dagu keeps this sandbox until a person deletes it.':
      '沙箱 {name} 中的 shell。Dagu 会保留此沙箱，直到有人删除它。',
    'Open a shell in this sandbox?': '要在此沙箱中打开 shell 吗？',
    'A link opened this page. If there is no sandbox of this name, the terminal makes one.':
      '此页面由链接打开。如果没有此名称的沙箱，终端会创建一个。',
    'Open shell': '打开 shell',
    'The terminal opens on this server, not on {node}. Open the UI of {node} for a terminal in its sandboxes.':
      '终端在此服务器上打开，而不是在 {node} 上。要在其沙箱中打开终端，请打开 {node} 的界面。',
  },
  ja: {
    "Couldn't load the sandboxes": 'サンドボックスを読み込めませんでした',
    Image: 'イメージ',
    'Named sandboxes on the host of this server. The DAGs that use them describe their settings.':
      'このサーバーのホストにある名前付きサンドボックスです。設定は、それを使う DAG に記述します。',
    'Open terminal': 'ターミナルを開く',
    'Read the sandboxes and check the host again':
      'サンドボックスを読み直し、ホストを再確認する',
    'A person opened a shell in it, which can hold a sign-in, so Dagu never deletes it by itself.':
      '人がシェルを開いたため、サインイン情報を保持している可能性があります。Dagu が自動で削除することはありません。',
    Kept: '保持',
    Deleted: '削除済み',
    'This namespace no longer exists. A namespace created again under its name has none of its sandboxes.':
      'この名前空間はもう存在しません。同じ名前で作り直した名前空間には、そのサンドボックスはありません。',
    'This host cannot run a sandbox':
      'このホストではサンドボックスを実行できません',
    'Each sandboxed step fails here until the host has what is missing.':
      '不足しているものをホストに追加するまで、サンドボックスを使うステップはここですべて失敗します。',
    'Copy the commands': 'コマンドをコピー',
    'No sandboxes yet': 'サンドボックスはまだありません',
    'A step that names a sandbox makes it when it first runs, and the steps that name it later share it:':
      'サンドボックスの名前を指定したステップが最初の実行時にそれを作成し、後で同じ名前を指定したステップはそれを共有します：',
    'Delete sandbox {name}': 'サンドボックス {name} を削除',
    'Stop sandbox {name}': 'サンドボックス {name} を停止',
    'This deletes its files, with the tools installed in it and the sign-ins in it. The next step that names it makes it anew.':
      'ファイルを削除します。中にインストールしたツールとサインイン情報も削除されます。次にこの名前を指定したステップが新しく作成します。',
    'This stops it and keeps its files. The next step that names it starts it again.':
      '停止して、ファイルは残します。次にこの名前を指定したステップが再び起動します。',
    'It belongs to the deleted namespace {namespace}.':
      'このサンドボックスは削除された名前空間 {namespace} のものです。',
    'Open a terminal in a sandbox': 'サンドボックスでターミナルを開く',
    'A shell in the sandbox, to look around or to sign a CLI in. If there is no sandbox of the name, the terminal makes one with the defaults of the field sandbox.':
      'サンドボックス内のシェルで、中を確認したり CLI にサインインしたりできます。その名前のサンドボックスがなければ、ターミナルがフィールド sandbox の既定値で作成します。',
    '1 to 63 lowercase letters, digits, and -, starting with a letter or a digit.':
      '小文字、数字、- を 1〜63 文字。先頭は文字か数字です。',
    'Image (optional)': 'イメージ（任意）',
    'The image of a new sandbox. The terminal fails for a sandbox made from another image.':
      '新しいサンドボックスのイメージです。別のイメージから作ったサンドボックスでは、ターミナルは失敗します。',
    'The web terminal is off. Set {setting} on the server to open terminals.':
      'Web ターミナルはオフです。ターミナルを開くには、サーバーで {setting} を設定してください。',
    Sandbox: 'サンドボックス',
    'A sandbox of the run': '実行のサンドボックス',
    'Reached its memory limit': 'メモリ上限に達しました',
    'Reached its disk limit': 'ディスク上限に達しました',
    'Refused destinations ({count})': '拒否した宛先（{count}）',
    'Open the sandbox terminal to sign in':
      'サンドボックスのターミナルを開いてサインイン',
    'Shell in the sandbox {name}. Dagu keeps this sandbox until a person deletes it.':
      'サンドボックス {name} のシェルです。Dagu はこのサンドボックスを、人が削除するまで残します。',
    'Open a shell in this sandbox?': 'このサンドボックスでシェルを開きますか？',
    'A link opened this page. If there is no sandbox of this name, the terminal makes one.':
      'このページはリンクから開かれました。この名前のサンドボックスがなければ、ターミナルが作成します。',
    'Open shell': 'シェルを開く',
    'The terminal opens on this server, not on {node}. Open the UI of {node} for a terminal in its sandboxes.':
      'ターミナルは {node} ではなく、このサーバーで開きます。{node} のサンドボックスでターミナルを開くには、{node} の UI を開いてください。',
  },
  de: {
    "Couldn't load the sandboxes": 'Die Sandboxes konnten nicht geladen werden',
    Image: 'Image',
    'Named sandboxes on the host of this server. The DAGs that use them describe their settings.':
      'Benannte Sandboxes auf dem Host dieses Servers. Ihre Einstellungen beschreiben die DAGs, die sie verwenden.',
    'Open terminal': 'Terminal öffnen',
    'Read the sandboxes and check the host again':
      'Sandboxes neu lesen und den Host erneut prüfen',
    'A person opened a shell in it, which can hold a sign-in, so Dagu never deletes it by itself.':
      'Eine Person hat darin eine Shell geöffnet, die eine Anmeldung enthalten kann. Daher löscht Dagu sie nie von selbst.',
    Kept: 'Behalten',
    Deleted: 'Gelöscht',
    'This namespace no longer exists. A namespace created again under its name has none of its sandboxes.':
      'Dieser Namespace existiert nicht mehr. Ein unter seinem Namen neu erstellter Namespace hat keine seiner Sandboxes.',
    'This host cannot run a sandbox':
      'Dieser Host kann keine Sandbox ausführen',
    'Each sandboxed step fails here until the host has what is missing.':
      'Jeder Schritt mit Sandbox schlägt hier fehl, bis der Host hat, was fehlt.',
    'Copy the commands': 'Befehle kopieren',
    'No sandboxes yet': 'Noch keine Sandboxes',
    'A step that names a sandbox makes it when it first runs, and the steps that name it later share it:':
      'Ein Schritt, der eine Sandbox benennt, erstellt sie bei seiner ersten Ausführung, und spätere Schritte mit demselben Namen teilen sie:',
    'Delete sandbox {name}': 'Sandbox {name} löschen',
    'Stop sandbox {name}': 'Sandbox {name} stoppen',
    'This deletes its files, with the tools installed in it and the sign-ins in it. The next step that names it makes it anew.':
      'Dies löscht ihre Dateien, mit den darin installierten Werkzeugen und Anmeldungen. Der nächste Schritt, der sie benennt, erstellt sie neu.',
    'This stops it and keeps its files. The next step that names it starts it again.':
      'Dies stoppt sie und behält ihre Dateien. Der nächste Schritt, der sie benennt, startet sie wieder.',
    'It belongs to the deleted namespace {namespace}.':
      'Sie gehört zum gelöschten Namespace {namespace}.',
    'Open a terminal in a sandbox': 'Terminal in einer Sandbox öffnen',
    'A shell in the sandbox, to look around or to sign a CLI in. If there is no sandbox of the name, the terminal makes one with the defaults of the field sandbox.':
      'Eine Shell in der Sandbox, um sich umzusehen oder eine CLI anzumelden. Gibt es keine Sandbox dieses Namens, erstellt das Terminal eine mit den Standardwerten des Felds sandbox.',
    '1 to 63 lowercase letters, digits, and -, starting with a letter or a digit.':
      '1 bis 63 Kleinbuchstaben, Ziffern und -, beginnend mit einem Buchstaben oder einer Ziffer.',
    'Image (optional)': 'Image (optional)',
    'The image of a new sandbox. The terminal fails for a sandbox made from another image.':
      'Das Image einer neuen Sandbox. Für eine Sandbox aus einem anderen Image schlägt das Terminal fehl.',
    'The web terminal is off. Set {setting} on the server to open terminals.':
      'Das Web-Terminal ist aus. Setzen Sie {setting} auf dem Server, um Terminals zu öffnen.',
    Sandbox: 'Sandbox',
    'A sandbox of the run': 'Eine Sandbox des Laufs',
    'Reached its memory limit': 'Speicherlimit erreicht',
    'Reached its disk limit': 'Datenträgerlimit erreicht',
    'Refused destinations ({count})': 'Abgelehnte Ziele ({count})',
    'Open the sandbox terminal to sign in':
      'Sandbox-Terminal zum Anmelden öffnen',
    'Shell in the sandbox {name}. Dagu keeps this sandbox until a person deletes it.':
      'Shell in der Sandbox {name}. Dagu behält diese Sandbox, bis eine Person sie löscht.',
    'Open a shell in this sandbox?': 'Eine Shell in dieser Sandbox öffnen?',
    'A link opened this page. If there is no sandbox of this name, the terminal makes one.':
      'Ein Link hat diese Seite geöffnet. Gibt es keine Sandbox dieses Namens, erstellt das Terminal eine.',
    'Open shell': 'Shell öffnen',
    'The terminal opens on this server, not on {node}. Open the UI of {node} for a terminal in its sandboxes.':
      'Das Terminal öffnet sich auf diesem Server, nicht auf {node}. Öffnen Sie die Oberfläche von {node} für ein Terminal in dessen Sandboxes.',
  },
  fr: {
    "Couldn't load the sandboxes": 'Impossible de charger les bacs à sable',
    Image: 'Image',
    'Named sandboxes on the host of this server. The DAGs that use them describe their settings.':
      'Bacs à sable nommés sur l’hôte de ce serveur. Les DAG qui les utilisent décrivent leurs réglages.',
    'Open terminal': 'Ouvrir un terminal',
    'Read the sandboxes and check the host again':
      'Relire les bacs à sable et vérifier de nouveau l’hôte',
    'A person opened a shell in it, which can hold a sign-in, so Dagu never deletes it by itself.':
      'Une personne y a ouvert un shell, qui peut contenir une connexion. Dagu ne le supprime donc jamais de lui-même.',
    Kept: 'Conservé',
    Deleted: 'Supprimé',
    'This namespace no longer exists. A namespace created again under its name has none of its sandboxes.':
      'Cet espace de noms n’existe plus. Un espace de noms recréé sous son nom n’a aucun de ses bacs à sable.',
    'This host cannot run a sandbox':
      'Cet hôte ne peut pas exécuter de bac à sable',
    'Each sandboxed step fails here until the host has what is missing.':
      'Chaque étape en bac à sable échoue ici tant que l’hôte n’a pas ce qui manque.',
    'Copy the commands': 'Copier les commandes',
    'No sandboxes yet': 'Aucun bac à sable pour l’instant',
    'A step that names a sandbox makes it when it first runs, and the steps that name it later share it:':
      'Une étape qui nomme un bac à sable le crée à sa première exécution, et les étapes qui le nomment ensuite le partagent\u00a0:',
    'Delete sandbox {name}': 'Supprimer le bac à sable {name}',
    'Stop sandbox {name}': 'Arrêter le bac à sable {name}',
    'This deletes its files, with the tools installed in it and the sign-ins in it. The next step that names it makes it anew.':
      'Cela supprime ses fichiers, avec les outils installés et les connexions qu’il contient. La prochaine étape qui le nomme le recrée.',
    'This stops it and keeps its files. The next step that names it starts it again.':
      'Cela l’arrête et garde ses fichiers. La prochaine étape qui le nomme le redémarre.',
    'It belongs to the deleted namespace {namespace}.':
      'Il appartient à l’espace de noms supprimé {namespace}.',
    'Open a terminal in a sandbox': 'Ouvrir un terminal dans un bac à sable',
    'A shell in the sandbox, to look around or to sign a CLI in. If there is no sandbox of the name, the terminal makes one with the defaults of the field sandbox.':
      'Un shell dans le bac à sable, pour regarder ou connecter une CLI. S’il n’y a pas de bac à sable de ce nom, le terminal en crée un avec les valeurs par défaut du champ sandbox.',
    '1 to 63 lowercase letters, digits, and -, starting with a letter or a digit.':
      '1 à 63 lettres minuscules, chiffres et -, en commençant par une lettre ou un chiffre.',
    'Image (optional)': 'Image (facultative)',
    'The image of a new sandbox. The terminal fails for a sandbox made from another image.':
      'L’image d’un nouveau bac à sable. Le terminal échoue pour un bac à sable créé à partir d’une autre image.',
    'The web terminal is off. Set {setting} on the server to open terminals.':
      'Le terminal web est désactivé. Définissez {setting} sur le serveur pour ouvrir des terminaux.',
    Sandbox: 'Bac à sable',
    'A sandbox of the run': 'Un bac à sable de l’exécution',
    'Reached its memory limit': 'Limite de mémoire atteinte',
    'Reached its disk limit': 'Limite de disque atteinte',
    'Refused destinations ({count})': 'Destinations refusées ({count})',
    'Open the sandbox terminal to sign in':
      'Ouvrir le terminal du bac à sable pour se connecter',
    'Shell in the sandbox {name}. Dagu keeps this sandbox until a person deletes it.':
      'Shell dans le bac à sable {name}. Dagu garde ce bac à sable jusqu’à ce qu’une personne le supprime.',
    'Open a shell in this sandbox?':
      'Ouvrir un shell dans ce bac à sable\u00a0?',
    'A link opened this page. If there is no sandbox of this name, the terminal makes one.':
      'Un lien a ouvert cette page. S’il n’y a pas de bac à sable de ce nom, le terminal en crée un.',
    'Open shell': 'Ouvrir le shell',
    'The terminal opens on this server, not on {node}. Open the UI of {node} for a terminal in its sandboxes.':
      'Le terminal s’ouvre sur ce serveur, pas sur {node}. Ouvrez l’interface de {node} pour un terminal dans ses bacs à sable.',
  },
});
