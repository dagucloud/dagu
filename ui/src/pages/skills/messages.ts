// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { defineMessages } from '@/features/workflow-workspace/messages/define';

/** The static messages of the Skills pages. */
export const skillMessages = defineMessages({
  en: {
    'This server does not support skill imports. Update the server and try again.':
      'This server does not support skill imports. Update the server and try again.',
    'Sign in again to import skills.': 'Sign in again to import skills.',
    'You do not have permission to import skills in this namespace.':
      'You do not have permission to import skills in this namespace.',
    'Add skill': 'Add skill',
    'Choose folder…': 'Choose folder…',
    'Choose SKILL.md or ZIP…': 'Choose SKILL.md or ZIP…',
    'Import from GitHub': 'Import from GitHub',
    'Create from scratch': 'Create from scratch',
    'Drop a folder, SKILL.md or ZIP to review':
      'Drop a folder, SKILL.md or ZIP to review',
    'Drop a folder, SKILL.md or ZIP here, or use Add skill to import from GitHub or start from scratch.':
      'Drop a folder, SKILL.md or ZIP here, or use Add skill to import from GitHub or start from scratch.',
    'Imported {name}.': 'Imported {name}.',
    'Imported {count} skills.': 'Imported {count} skills.',
    'Import skills': 'Import skills',
    'Public repository or folder URL': 'Public repository or folder URL',
    'Your browser downloads a snapshot directly from GitHub.':
      'Your browser downloads a snapshot directly from GitHub.',
    'Choose the skills to import.': 'Choose the skills to import.',
    'Find skills': 'Find skills',
    'Import ({count})': 'Import ({count})',
    'Selected ({count})': 'Selected ({count})',
    'Select new skills': 'Select new skills',
    'Checking {name}…': 'Checking {name}…',
    'Importing {name}…': 'Importing {name}…',
    'Delete {path}': 'Delete {path}',
    'Already imported': 'Already imported',
    'Replacement deletes files missing from the import.':
      'Replacement deletes files missing from the import.',
    'Could not read the selection.': 'Could not read the selection.',
    'Invalid file path.': 'Invalid file path.',
    'Choose a smaller folder.': 'Choose a smaller folder.',
    'The ZIP is too large.': 'The ZIP is too large.',
    'Links and encrypted files are not supported.':
      'Links and encrypted files are not supported.',
    'Enter a public GitHub repository or folder URL.':
      'Enter a public GitHub repository or folder URL.',
    'GitHub refused the request. Try a ZIP instead.':
      'GitHub refused the request. Try a ZIP instead.',
    'Could not read this public GitHub repository or folder.':
      'Could not read this public GitHub repository or folder.',
    'GitHub returned a partial file list. Use a ZIP instead.':
      'GitHub returned a partial file list. Use a ZIP instead.',
    'The file size changed. Choose the source again.':
      'The file size changed. Choose the source again.',
    'The selection contains duplicate file paths.':
      'The selection contains duplicate file paths.',
    'No SKILL.md found.': 'No SKILL.md found.',
    'A file exceeds 4 MiB.': 'A file exceeds 4 MiB.',
    'The selection exceeds 256 MiB.': 'The selection exceeds 256 MiB.',
    'Select at most 100 skills.': 'Select at most 100 skills.',
    'A skill exceeds 256 files or 16 MiB.':
      'A skill exceeds 256 files or 16 MiB.',
    'SKILL.md is too large.': 'SKILL.md is too large.',
    'Check the YAML front matter in SKILL.md.':
      'Check the YAML front matter in SKILL.md.',
    'SKILL.md needs a name and description in its YAML front matter.':
      'SKILL.md needs a name and description in its YAML front matter.',
    'Invalid skill name in SKILL.md.': 'Invalid skill name in SKILL.md.',
    'Multiple skills have this name.': 'Multiple skills have this name.',
    'The skill changed. Reload the list and try again.':
      'The skill changed. Reload the list and try again.',
    'Instructions in the Agent Skills format that the chat and agent steps of this namespace can load.':
      'Instructions in the Agent Skills format that the chat and agent steps of this namespace can load.',
    "Couldn't load the skills": "Couldn't load the skills",
    'No skills yet': 'No skills yet',
    'Only the first {count} skills are listed.':
      'Only the first {count} skills are listed.',
    'Select all skills': 'Select all skills',
    'Select {name}': 'Select {name}',
    Files: 'Files',
    'Download ({count})': 'Download ({count})',
    'The download failed': 'The download failed',
    'A download holds at most {max} skills. {count} are selected.':
      'A download holds at most {max} skills. {count} are selected.',
    'A file can hold at most {max}.': 'A file can hold at most {max}.',
    'New skill': 'New skill',
    Refused: 'Refused',
    'The name of the skill folder. It cannot change later.':
      'The name of the skill folder. It cannot change later.',
    'Use at most {max} characters.': 'Use at most {max} characters.',
    'Use lower case letters and digits, joined by single hyphens.':
      'Use lower case letters and digits, joined by single hyphens.',
    'A skill named {name} exists.': 'A skill named {name} exists.',
    'The skill was not created.': 'The skill was not created.',
    'Skill not found': 'Skill not found',
    'This namespace has no skill named {name}.':
      'This namespace has no skill named {name}.',
    'Back to skills': 'Back to skills',
    "Couldn't load the skill": "Couldn't load the skill",
    'Read-only: your role cannot change skills.':
      'Read-only: your role cannot change skills.',
    'Delete skill': 'Delete skill',
    'Delete skill {name}?': 'Delete skill {name}?',
    'This deletes the folder of the skill {name} with every file.':
      'This deletes the folder of the skill {name} with every file.',
    'The skill was not deleted.': 'The skill was not deleted.',
    'The skill changed on the server after you opened it. Nothing was saved. Reload to see the current version; this discards your change.':
      'The skill changed on the server after you opened it. Nothing was saved. Reload to see the current version; this discards your change.',
    'Copy my change': 'Copy my change',
    'The server refused the change.': 'The server refused the change.',
    'The change was not saved.': 'The change was not saved.',
    'The file could not be read.': 'The file could not be read.',
    'This file is not shown as text. Size: {size}.':
      'This file is not shown as text. Size: {size}.',
    'Add a file': 'Add a file',
    'Replace {path}': 'Replace {path}',
    'A file lives in references/, assets/ or scripts/. Without a file from the computer, the new file is empty.':
      'A file lives in references/, assets/ or scripts/. Without a file from the computer, the new file is empty.',
    'Pick the file whose content replaces this file.':
      'Pick the file whose content replaces this file.',
    'Start the path with references/, assets/ or scripts/.':
      'Start the path with references/, assets/ or scripts/.',
    'A file with this path exists. Saving replaces it.':
      'A file with this path exists. Saving replaces it.',
    'File from the computer': 'File from the computer',
    'The file was not saved.': 'The file was not saved.',
    'Delete file': 'Delete file',
    'Delete {path}?': 'Delete {path}?',
    'This deletes {path} from the skill {name}.':
      'This deletes {path} from the skill {name}.',
    'The file was not deleted.': 'The file was not deleted.',
  },
  'zh-CN': {
    'This server does not support skill imports. Update the server and try again.':
      '此服务器不支持导入技能。请更新服务器后重试。',
    'Sign in again to import skills.': '请重新登录以导入技能。',
    'You do not have permission to import skills in this namespace.':
      '你无权在此命名空间中导入技能。',
    'Add skill': '添加技能',
    'Choose folder…': '选择文件夹…',
    'Choose SKILL.md or ZIP…': '选择 SKILL.md 或 ZIP…',
    'Import from GitHub': '从 GitHub 导入',
    'Create from scratch': '从头创建',
    'Drop a folder, SKILL.md or ZIP to review':
      '拖放文件夹、SKILL.md 或 ZIP 以预览',
    'Drop a folder, SKILL.md or ZIP here, or use Add skill to import from GitHub or start from scratch.':
      '将文件夹、SKILL.md 或 ZIP 拖放到此处，或选择“添加技能”从 GitHub 导入或从头创建。',
    'Imported {name}.': '已导入 {name}。',
    'Imported {count} skills.': '已导入 {count} 个技能。',
    'Import skills': '导入技能',
    'Public repository or folder URL': '公开仓库或文件夹的网址',
    'Your browser downloads a snapshot directly from GitHub.':
      '浏览器会直接从 GitHub 下载快照。',
    'Choose the skills to import.': '选择要导入的技能。',
    'Find skills': '查找技能',
    'Import ({count})': '导入（{count}）',
    'Selected ({count})': '已选择（{count}）',
    'Select new skills': '选择新技能',
    'Checking {name}…': '正在检查 {name}…',
    'Importing {name}…': '正在导入 {name}…',
    'Delete {path}': '删除 {path}',
    'Already imported': '已导入',
    'Replacement deletes files missing from the import.':
      '替换会删除导入内容中没有的文件。',
    'Could not read the selection.': '无法读取所选内容。',
    'Invalid file path.': '文件路径无效。',
    'Choose a smaller folder.': '请选择更小的文件夹。',
    'The ZIP is too large.': 'ZIP 文件过大。',
    'Links and encrypted files are not supported.':
      '不支持符号链接和加密文件。',
    'Enter a public GitHub repository or folder URL.':
      '请输入公开 GitHub 仓库或文件夹的网址。',
    'GitHub refused the request. Try a ZIP instead.':
      'GitHub 拒绝了请求。请尝试 ZIP 文件。',
    'Could not read this public GitHub repository or folder.':
      '无法读取此公开 GitHub 仓库或文件夹。',
    'GitHub returned a partial file list. Use a ZIP instead.':
      'GitHub 只返回了部分文件列表。请改用 ZIP 文件。',
    'The file size changed. Choose the source again.':
      '文件大小已改变。请重新选择来源。',
    'The selection contains duplicate file paths.':
      '所选内容包含重复的文件路径。',
    'No SKILL.md found.': '未找到 SKILL.md。',
    'A file exceeds 4 MiB.': '有文件超过 4 MiB。',
    'The selection exceeds 256 MiB.': '所选内容超过 256 MiB。',
    'Select at most 100 skills.': '最多可选择 100 个技能。',
    'A skill exceeds 256 files or 16 MiB.': '有技能超过 256 个文件或 16 MiB。',
    'SKILL.md is too large.': 'SKILL.md 过大。',
    'Check the YAML front matter in SKILL.md.':
      '请检查 SKILL.md 的 YAML 头部。',
    'SKILL.md needs a name and description in its YAML front matter.':
      'SKILL.md 的 YAML 头部需要 name 和 description。',
    'Invalid skill name in SKILL.md.': 'SKILL.md 中的技能名称无效。',
    'Multiple skills have this name.': '多个技能使用此名称。',
    'The skill changed. Reload the list and try again.':
      '技能已改变。请刷新列表后重试。',
    'Instructions in the Agent Skills format that the chat and agent steps of this namespace can load.':
      '采用 Agent Skills 格式的说明，本命名空间的聊天步骤和智能体步骤可以加载它们。',
    "Couldn't load the skills": '无法加载技能',
    'No skills yet': '还没有技能',
    'Only the first {count} skills are listed.': '只列出前 {count} 个技能。',
    'Select all skills': '选择所有技能',
    'Select {name}': '选择 {name}',
    Files: '文件',
    'Download ({count})': '下载（{count}）',
    'The download failed': '下载失败',
    'A download holds at most {max} skills. {count} are selected.':
      '一次下载最多包含 {max} 个技能。已选择 {count} 个。',
    'A file can hold at most {max}.': '文件最大为 {max}。',
    'New skill': '新建技能',
    Refused: '已拒绝',
    'The name of the skill folder. It cannot change later.':
      '技能文件夹的名称。之后无法更改。',
    'Use at most {max} characters.': '最多使用 {max} 个字符。',
    'Use lower case letters and digits, joined by single hyphens.':
      '使用小写字母和数字，并用单个连字符连接。',
    'A skill named {name} exists.': '已存在名为 {name} 的技能。',
    'The skill was not created.': '技能未创建。',
    'Skill not found': '未找到技能',
    'This namespace has no skill named {name}.':
      '此命名空间中没有名为 {name} 的技能。',
    'Back to skills': '返回技能',
    "Couldn't load the skill": '无法加载技能',
    'Read-only: your role cannot change skills.':
      '只读：您的角色无法更改技能。',
    'Delete skill': '删除技能',
    'Delete skill {name}?': '删除技能 {name}？',
    'This deletes the folder of the skill {name} with every file.':
      '这会删除技能 {name} 的文件夹及其中的所有文件。',
    'The skill was not deleted.': '技能未删除。',
    'The skill changed on the server after you opened it. Nothing was saved. Reload to see the current version; this discards your change.':
      '您打开此技能后，服务器上的技能已更改。未保存任何内容。重新加载以查看当前版本；这会放弃您的更改。',
    'Copy my change': '复制我的更改',
    'The server refused the change.': '服务器拒绝了此更改。',
    'The change was not saved.': '更改未保存。',
    'The file could not be read.': '无法读取该文件。',
    'This file is not shown as text. Size: {size}.':
      '此文件不以文本显示。大小：{size}。',
    'Add a file': '添加文件',
    'Replace {path}': '替换 {path}',
    'A file lives in references/, assets/ or scripts/. Without a file from the computer, the new file is empty.':
      '文件位于 references/、assets/ 或 scripts/ 中。如果不从计算机选择文件，新文件为空。',
    'Pick the file whose content replaces this file.':
      '选择用其内容替换此文件的文件。',
    'Start the path with references/, assets/ or scripts/.':
      '路径须以 references/、assets/ 或 scripts/ 开头。',
    'A file with this path exists. Saving replaces it.':
      '此路径的文件已存在。保存会替换它。',
    'File from the computer': '计算机中的文件',
    'The file was not saved.': '文件未保存。',
    'Delete file': '删除文件',
    'Delete {path}?': '删除 {path}？',
    'This deletes {path} from the skill {name}.':
      '这会从技能 {name} 中删除 {path}。',
    'The file was not deleted.': '文件未删除。',
  },
  ja: {
    'This server does not support skill imports. Update the server and try again.':
      'このサーバーはスキルのインポートに対応していません。サーバーを更新してから再試行してください。',
    'Sign in again to import skills.':
      'スキルをインポートするには、再度ログインしてください。',
    'You do not have permission to import skills in this namespace.':
      'この名前空間にスキルをインポートする権限がありません。',
    'Add skill': 'スキルを追加',
    'Choose folder…': 'フォルダーを選択…',
    'Choose SKILL.md or ZIP…': 'SKILL.md または ZIP を選択…',
    'Import from GitHub': 'GitHub からインポート',
    'Create from scratch': '新規作成',
    'Drop a folder, SKILL.md or ZIP to review':
      'フォルダー、SKILL.md、ZIP をドロップして確認',
    'Drop a folder, SKILL.md or ZIP here, or use Add skill to import from GitHub or start from scratch.':
      'フォルダー、SKILL.md、ZIP をここにドロップできます。「スキルを追加」から GitHub でのインポートや新規作成もできます。',
    'Imported {name}.': '{name} をインポートしました。',
    'Imported {count} skills.': '{count} 件のスキルをインポートしました。',
    'Import skills': 'スキルをインポート',
    'Public repository or folder URL': '公開リポジトリまたはフォルダーの URL',
    'Your browser downloads a snapshot directly from GitHub.':
      'ブラウザーが GitHub から直接スナップショットを取得します。',
    'Choose the skills to import.': 'インポートするスキルを選択してください。',
    'Find skills': 'スキルを検索',
    'Import ({count})': 'インポート（{count}）',
    'Selected ({count})': '選択中（{count}）',
    'Select new skills': '新しいスキルを選択',
    'Checking {name}…': '{name} を確認中…',
    'Importing {name}…': '{name} をインポート中…',
    'Delete {path}': '{path} を削除',
    'Already imported': 'インポート済み',
    'Replacement deletes files missing from the import.':
      '置き換えると、インポート元にないファイルは削除されます。',
    'Could not read the selection.': '選択した内容を読み取れませんでした。',
    'Invalid file path.': 'ファイルパスが無効です。',
    'Choose a smaller folder.': 'より小さいフォルダーを選択してください。',
    'The ZIP is too large.': 'ZIP ファイルが大きすぎます。',
    'Links and encrypted files are not supported.':
      'シンボリックリンクと暗号化ファイルは使用できません。',
    'Enter a public GitHub repository or folder URL.':
      'GitHub の公開リポジトリまたはフォルダーの URL を入力してください。',
    'GitHub refused the request. Try a ZIP instead.':
      'GitHub がリクエストを拒否しました。ZIP をお試しください。',
    'Could not read this public GitHub repository or folder.':
      'GitHub の公開リポジトリまたはフォルダーを読み取れませんでした。',
    'GitHub returned a partial file list. Use a ZIP instead.':
      'GitHub から取得したファイル一覧が不完全です。ZIP を使用してください。',
    'The file size changed. Choose the source again.':
      'ファイルサイズが変わりました。ソースを選び直してください。',
    'The selection contains duplicate file paths.':
      '選択したファイルのパスが重複しています。',
    'No SKILL.md found.': 'SKILL.md が見つかりません。',
    'A file exceeds 4 MiB.': '4 MiB を超えるファイルがあります。',
    'The selection exceeds 256 MiB.': '選択した内容が 256 MiB を超えています。',
    'Select at most 100 skills.': 'スキルは 100 件まで選択できます。',
    'A skill exceeds 256 files or 16 MiB.':
      'ファイル数が 256 またはサイズが 16 MiB を超えるスキルがあります。',
    'SKILL.md is too large.': 'SKILL.md が大きすぎます。',
    'Check the YAML front matter in SKILL.md.':
      'SKILL.md の YAML ヘッダーを確認してください。',
    'SKILL.md needs a name and description in its YAML front matter.':
      'SKILL.md の YAML ヘッダーに name と description が必要です。',
    'Invalid skill name in SKILL.md.': 'SKILL.md のスキル名が無効です。',
    'Multiple skills have this name.': '同名のスキルが複数あります。',
    'The skill changed. Reload the list and try again.':
      'スキルが変更されました。一覧を再読み込みしてやり直してください。',
    'Instructions in the Agent Skills format that the chat and agent steps of this namespace can load.':
      'この名前空間のチャットステップとエージェントステップが読み込める、Agent Skills 形式の指示です。',
    "Couldn't load the skills": 'スキルを読み込めませんでした',
    'No skills yet': 'スキルはまだありません',
    'Only the first {count} skills are listed.':
      '最初の {count} 個のスキルだけを表示しています。',
    'Select all skills': 'すべてのスキルを選択',
    'Select {name}': '{name} を選択',
    Files: 'ファイル',
    'Download ({count})': 'ダウンロード ({count})',
    'The download failed': 'ダウンロードに失敗しました',
    'A download holds at most {max} skills. {count} are selected.':
      '1 回のダウンロードに含められるスキルは {max} 個までです。{count} 個選択されています。',
    'A file can hold at most {max}.': 'ファイルは {max} までです。',
    'New skill': '新しいスキル',
    Refused: '拒否',
    'The name of the skill folder. It cannot change later.':
      'スキルのフォルダー名です。後から変更できません。',
    'Use at most {max} characters.': '{max} 文字以内にしてください。',
    'Use lower case letters and digits, joined by single hyphens.':
      '小文字と数字を使い、単一のハイフンでつないでください。',
    'A skill named {name} exists.': '{name} という名前のスキルは既にあります。',
    'The skill was not created.': 'スキルは作成されませんでした。',
    'Skill not found': 'スキルが見つかりません',
    'This namespace has no skill named {name}.':
      'この名前空間に {name} という名前のスキルはありません。',
    'Back to skills': 'スキルに戻る',
    "Couldn't load the skill": 'スキルを読み込めませんでした',
    'Read-only: your role cannot change skills.':
      '読み取り専用: あなたのロールではスキルを変更できません。',
    'Delete skill': 'スキルを削除',
    'Delete skill {name}?': 'スキル {name} を削除しますか？',
    'This deletes the folder of the skill {name} with every file.':
      'スキル {name} のフォルダーを、すべてのファイルとともに削除します。',
    'The skill was not deleted.': 'スキルは削除されませんでした。',
    'The skill changed on the server after you opened it. Nothing was saved. Reload to see the current version; this discards your change.':
      '開いた後にサーバー上のスキルが変更されました。何も保存されていません。再読み込みすると現在のバージョンが表示され、あなたの変更は破棄されます。',
    'Copy my change': '自分の変更をコピー',
    'The server refused the change.': 'サーバーが変更を拒否しました。',
    'The change was not saved.': '変更は保存されませんでした。',
    'The file could not be read.': 'ファイルを読み込めませんでした。',
    'This file is not shown as text. Size: {size}.':
      'このファイルはテキストとして表示されません。サイズ: {size}。',
    'Add a file': 'ファイルを追加',
    'Replace {path}': '{path} を置き換え',
    'A file lives in references/, assets/ or scripts/. Without a file from the computer, the new file is empty.':
      'ファイルは references/、assets/、scripts/ のいずれかに置きます。コンピューターのファイルを選ばない場合、新しいファイルは空になります。',
    'Pick the file whose content replaces this file.':
      'このファイルを置き換える内容のファイルを選んでください。',
    'Start the path with references/, assets/ or scripts/.':
      'パスは references/、assets/、scripts/ のいずれかで始めてください。',
    'A file with this path exists. Saving replaces it.':
      'このパスのファイルは既にあります。保存すると置き換えます。',
    'File from the computer': 'コンピューターのファイル',
    'The file was not saved.': 'ファイルは保存されませんでした。',
    'Delete file': 'ファイルを削除',
    'Delete {path}?': '{path} を削除しますか？',
    'This deletes {path} from the skill {name}.':
      'スキル {name} から {path} を削除します。',
    'The file was not deleted.': 'ファイルは削除されませんでした。',
  },
  de: {
    'This server does not support skill imports. Update the server and try again.':
      'Dieser Server unterstützt keinen Skill-Import. Aktualisieren Sie den Server und versuchen Sie es erneut.',
    'Sign in again to import skills.':
      'Melden Sie sich erneut an, um Skills zu importieren.',
    'You do not have permission to import skills in this namespace.':
      'Sie dürfen in diesem Namespace keine Skills importieren.',
    'Add skill': 'Skill hinzufügen',
    'Choose folder…': 'Ordner auswählen…',
    'Choose SKILL.md or ZIP…': 'SKILL.md oder ZIP auswählen…',
    'Import from GitHub': 'Aus GitHub importieren',
    'Create from scratch': 'Neu erstellen',
    'Drop a folder, SKILL.md or ZIP to review':
      'Ordner, SKILL.md oder ZIP zum Prüfen ablegen',
    'Drop a folder, SKILL.md or ZIP here, or use Add skill to import from GitHub or start from scratch.':
      'Legen Sie hier einen Ordner, SKILL.md oder eine ZIP-Datei ab. Über „Skill hinzufügen“ können Sie aus GitHub importieren oder einen Skill erstellen.',
    'Imported {name}.': '{name} wurde importiert.',
    'Imported {count} skills.': '{count} Skills wurden importiert.',
    'Import skills': 'Skills importieren',
    'Public repository or folder URL':
      'URL eines öffentlichen Repositorys oder Ordners',
    'Your browser downloads a snapshot directly from GitHub.':
      'Ihr Browser lädt eine Momentaufnahme direkt von GitHub herunter.',
    'Choose the skills to import.':
      'Wählen Sie die zu importierenden Skills aus.',
    'Find skills': 'Skills suchen',
    'Import ({count})': 'Importieren ({count})',
    'Selected ({count})': 'Ausgewählt ({count})',
    'Select new skills': 'Neue Skills auswählen',
    'Checking {name}…': '{name} wird geprüft…',
    'Importing {name}…': '{name} wird importiert…',
    'Delete {path}': '{path} löschen',
    'Already imported': 'Bereits importiert',
    'Replacement deletes files missing from the import.':
      'Beim Ersetzen werden Dateien gelöscht, die im Import fehlen.',
    'Could not read the selection.': 'Die Auswahl konnte nicht gelesen werden.',
    'Invalid file path.': 'Ungültiger Dateipfad.',
    'Choose a smaller folder.': 'Wählen Sie einen kleineren Ordner.',
    'The ZIP is too large.': 'Die ZIP-Datei ist zu groß.',
    'Links and encrypted files are not supported.':
      'Verknüpfungen und verschlüsselte Dateien werden nicht unterstützt.',
    'Enter a public GitHub repository or folder URL.':
      'Geben Sie die URL eines öffentlichen GitHub-Repositorys oder Ordners ein.',
    'GitHub refused the request. Try a ZIP instead.':
      'GitHub hat die Anfrage abgelehnt. Versuchen Sie es mit einer ZIP-Datei.',
    'Could not read this public GitHub repository or folder.':
      'Das öffentliche GitHub-Repository oder der Ordner konnte nicht gelesen werden.',
    'GitHub returned a partial file list. Use a ZIP instead.':
      'GitHub hat nur einen Teil der Dateien aufgelistet. Verwenden Sie eine ZIP-Datei.',
    'The file size changed. Choose the source again.':
      'Die Dateigröße hat sich geändert. Wählen Sie die Quelle erneut.',
    'The selection contains duplicate file paths.':
      'Die Auswahl enthält doppelte Dateipfade.',
    'No SKILL.md found.': 'Keine SKILL.md gefunden.',
    'A file exceeds 4 MiB.': 'Eine Datei ist größer als 4 MiB.',
    'The selection exceeds 256 MiB.': 'Die Auswahl ist größer als 256 MiB.',
    'Select at most 100 skills.': 'Wählen Sie höchstens 100 Skills aus.',
    'A skill exceeds 256 files or 16 MiB.':
      'Ein Skill hat mehr als 256 Dateien oder ist größer als 16 MiB.',
    'SKILL.md is too large.': 'SKILL.md ist zu groß.',
    'Check the YAML front matter in SKILL.md.':
      'Prüfen Sie den YAML-Kopf von SKILL.md.',
    'SKILL.md needs a name and description in its YAML front matter.':
      'Der YAML-Kopf von SKILL.md muss name und description enthalten.',
    'Invalid skill name in SKILL.md.': 'Ungültiger Skill-Name in SKILL.md.',
    'Multiple skills have this name.': 'Mehrere Skills haben diesen Namen.',
    'The skill changed. Reload the list and try again.':
      'Der Skill wurde geändert. Laden Sie die Liste neu und versuchen Sie es erneut.',
    'Instructions in the Agent Skills format that the chat and agent steps of this namespace can load.':
      'Anweisungen im Agent-Skills-Format, die die Chat- und Agent-Schritte dieses Namespaces laden können.',
    "Couldn't load the skills": 'Die Skills konnten nicht geladen werden',
    'No skills yet': 'Noch keine Skills',
    'Only the first {count} skills are listed.':
      'Nur die ersten {count} Skills werden aufgelistet.',
    'Select all skills': 'Alle Skills auswählen',
    'Select {name}': '{name} auswählen',
    Files: 'Dateien',
    'Download ({count})': 'Herunterladen ({count})',
    'The download failed': 'Der Download ist fehlgeschlagen',
    'A download holds at most {max} skills. {count} are selected.':
      'Ein Download enthält höchstens {max} Skills. {count} sind ausgewählt.',
    'A file can hold at most {max}.':
      'Eine Datei darf höchstens {max} groß sein.',
    'New skill': 'Neuer Skill',
    Refused: 'Abgelehnt',
    'The name of the skill folder. It cannot change later.':
      'Der Name des Skill-Ordners. Er lässt sich später nicht ändern.',
    'Use at most {max} characters.': 'Verwenden Sie höchstens {max} Zeichen.',
    'Use lower case letters and digits, joined by single hyphens.':
      'Verwenden Sie Kleinbuchstaben und Ziffern, verbunden durch einzelne Bindestriche.',
    'A skill named {name} exists.':
      'Ein Skill namens {name} existiert bereits.',
    'The skill was not created.': 'Der Skill wurde nicht angelegt.',
    'Skill not found': 'Skill nicht gefunden',
    'This namespace has no skill named {name}.':
      'Dieser Namespace hat keinen Skill namens {name}.',
    'Back to skills': 'Zurück zu den Skills',
    "Couldn't load the skill": 'Der Skill konnte nicht geladen werden',
    'Read-only: your role cannot change skills.':
      'Schreibgeschützt: Ihre Rolle kann Skills nicht ändern.',
    'Delete skill': 'Skill löschen',
    'Delete skill {name}?': 'Skill {name} löschen?',
    'This deletes the folder of the skill {name} with every file.':
      'Dies löscht den Ordner des Skills {name} mit allen Dateien.',
    'The skill was not deleted.': 'Der Skill wurde nicht gelöscht.',
    'The skill changed on the server after you opened it. Nothing was saved. Reload to see the current version; this discards your change.':
      'Der Skill wurde auf dem Server geändert, nachdem Sie ihn geöffnet haben. Nichts wurde gespeichert. Laden Sie neu, um die aktuelle Version zu sehen; dabei wird Ihre Änderung verworfen.',
    'Copy my change': 'Meine Änderung kopieren',
    'The server refused the change.': 'Der Server hat die Änderung abgelehnt.',
    'The change was not saved.': 'Die Änderung wurde nicht gespeichert.',
    'The file could not be read.': 'Die Datei konnte nicht gelesen werden.',
    'This file is not shown as text. Size: {size}.':
      'Diese Datei wird nicht als Text angezeigt. Größe: {size}.',
    'Add a file': 'Datei hinzufügen',
    'Replace {path}': '{path} ersetzen',
    'A file lives in references/, assets/ or scripts/. Without a file from the computer, the new file is empty.':
      'Eine Datei liegt in references/, assets/ oder scripts/. Ohne eine Datei vom Computer ist die neue Datei leer.',
    'Pick the file whose content replaces this file.':
      'Wählen Sie die Datei, deren Inhalt diese Datei ersetzt.',
    'Start the path with references/, assets/ or scripts/.':
      'Beginnen Sie den Pfad mit references/, assets/ oder scripts/.',
    'A file with this path exists. Saving replaces it.':
      'Eine Datei mit diesem Pfad existiert. Speichern ersetzt sie.',
    'File from the computer': 'Datei vom Computer',
    'The file was not saved.': 'Die Datei wurde nicht gespeichert.',
    'Delete file': 'Datei löschen',
    'Delete {path}?': '{path} löschen?',
    'This deletes {path} from the skill {name}.':
      'Dies löscht {path} aus dem Skill {name}.',
    'The file was not deleted.': 'Die Datei wurde nicht gelöscht.',
  },
  fr: {
    'This server does not support skill imports. Update the server and try again.':
      'Ce serveur ne prend pas en charge l’import de compétences. Mettez-le à jour et réessayez.',
    'Sign in again to import skills.':
      'Reconnectez-vous pour importer des compétences.',
    'You do not have permission to import skills in this namespace.':
      'Vous n’avez pas le droit d’importer des compétences dans cet espace de noms.',
    'Add skill': 'Ajouter une compétence',
    'Choose folder…': 'Choisir un dossier…',
    'Choose SKILL.md or ZIP…': 'Choisir un fichier SKILL.md ou ZIP…',
    'Import from GitHub': 'Importer depuis GitHub',
    'Create from scratch': 'Créer manuellement',
    'Drop a folder, SKILL.md or ZIP to review':
      'Déposez un dossier, un fichier SKILL.md ou un ZIP pour le vérifier',
    'Drop a folder, SKILL.md or ZIP here, or use Add skill to import from GitHub or start from scratch.':
      'Déposez ici un dossier, un fichier SKILL.md ou un ZIP. Avec « Ajouter une compétence », importez depuis GitHub ou créez une compétence.',
    'Imported {name}.': 'Import de {name} terminé.',
    'Imported {count} skills.': '{count} compétences importées.',
    'Import skills': 'Importer des compétences',
    'Public repository or folder URL': 'URL du dépôt public ou du dossier',
    'Your browser downloads a snapshot directly from GitHub.':
      'Le navigateur télécharge une copie directement depuis GitHub.',
    'Choose the skills to import.': 'Choisissez les compétences à importer.',
    'Find skills': 'Rechercher les compétences',
    'Import ({count})': 'Importer ({count})',
    'Selected ({count})': 'Sélection ({count})',
    'Select new skills': 'Sélectionner les nouvelles compétences',
    'Checking {name}…': 'Vérification de {name}…',
    'Importing {name}…': 'Import de {name}…',
    'Delete {path}': 'Supprimer {path}',
    'Already imported': 'Déjà importées',
    'Replacement deletes files missing from the import.':
      'Le remplacement supprime les fichiers absents de l’import.',
    'Could not read the selection.': 'Impossible de lire la sélection.',
    'Invalid file path.': 'Chemin de fichier invalide.',
    'Choose a smaller folder.': 'Choisissez un dossier plus petit.',
    'The ZIP is too large.': 'Le fichier ZIP est trop volumineux.',
    'Links and encrypted files are not supported.':
      'Les liens et les fichiers chiffrés ne sont pas pris en charge.',
    'Enter a public GitHub repository or folder URL.':
      'Saisissez l’URL d’un dépôt GitHub public ou d’un dossier.',
    'GitHub refused the request. Try a ZIP instead.':
      'GitHub a refusé la demande. Essayez un fichier ZIP.',
    'Could not read this public GitHub repository or folder.':
      'Impossible de lire ce dépôt GitHub public ou ce dossier.',
    'GitHub returned a partial file list. Use a ZIP instead.':
      'GitHub a renvoyé une liste de fichiers incomplète. Utilisez un fichier ZIP.',
    'The file size changed. Choose the source again.':
      'La taille du fichier a changé. Sélectionnez à nouveau la source.',
    'The selection contains duplicate file paths.':
      'La sélection contient des chemins de fichiers en double.',
    'No SKILL.md found.': 'Aucun fichier SKILL.md trouvé.',
    'A file exceeds 4 MiB.': 'Un fichier dépasse 4 Mio.',
    'The selection exceeds 256 MiB.': 'La sélection dépasse 256 Mio.',
    'Select at most 100 skills.': 'Sélectionnez au maximum 100 compétences.',
    'A skill exceeds 256 files or 16 MiB.':
      'Une compétence dépasse 256 fichiers ou 16 Mio.',
    'SKILL.md is too large.': 'Le fichier SKILL.md est trop volumineux.',
    'Check the YAML front matter in SKILL.md.':
      'Vérifiez l’en-tête YAML de SKILL.md.',
    'SKILL.md needs a name and description in its YAML front matter.':
      'L’en-tête YAML de SKILL.md doit contenir les champs name et description.',
    'Invalid skill name in SKILL.md.':
      'Nom de compétence invalide dans SKILL.md.',
    'Multiple skills have this name.': 'Plusieurs compétences portent ce nom.',
    'The skill changed. Reload the list and try again.':
      'La compétence a changé. Rechargez la liste et réessayez.',
    'Instructions in the Agent Skills format that the chat and agent steps of this namespace can load.':
      'Des instructions au format Agent Skills que les étapes de chat et d’agent de cet espace de noms peuvent charger.',
    "Couldn't load the skills": 'Impossible de charger les compétences',
    'No skills yet': 'Aucune compétence pour l’instant',
    'Only the first {count} skills are listed.':
      'Seules les {count} premières compétences sont listées.',
    'Select all skills': 'Sélectionner toutes les compétences',
    'Select {name}': 'Sélectionner {name}',
    Files: 'Fichiers',
    'Download ({count})': 'Télécharger ({count})',
    'The download failed': 'Le téléchargement a échoué',
    'A download holds at most {max} skills. {count} are selected.':
      'Un téléchargement contient au plus {max} compétences. {count} sont sélectionnées.',
    'A file can hold at most {max}.': 'Un fichier fait au plus {max}.',
    'New skill': 'Nouvelle compétence',
    Refused: 'Refusée',
    'The name of the skill folder. It cannot change later.':
      'Le nom du dossier de la compétence. Il ne peut plus changer ensuite.',
    'Use at most {max} characters.': 'Utilisez au plus {max} caractères.',
    'Use lower case letters and digits, joined by single hyphens.':
      'Utilisez des minuscules et des chiffres, reliés par des traits d’union simples.',
    'A skill named {name} exists.': 'Une compétence nommée {name} existe déjà.',
    'The skill was not created.': 'La compétence n’a pas été créée.',
    'Skill not found': 'Compétence introuvable',
    'This namespace has no skill named {name}.':
      'Cet espace de noms n’a aucune compétence nommée {name}.',
    'Back to skills': 'Retour aux compétences',
    "Couldn't load the skill": 'Impossible de charger la compétence',
    'Read-only: your role cannot change skills.':
      'Lecture seule : votre rôle ne peut pas modifier les compétences.',
    'Delete skill': 'Supprimer la compétence',
    'Delete skill {name}?': 'Supprimer la compétence {name} ?',
    'This deletes the folder of the skill {name} with every file.':
      'Cela supprime le dossier de la compétence {name} avec tous ses fichiers.',
    'The skill was not deleted.': 'La compétence n’a pas été supprimée.',
    'The skill changed on the server after you opened it. Nothing was saved. Reload to see the current version; this discards your change.':
      'La compétence a changé sur le serveur après son ouverture. Rien n’a été enregistré. Rechargez pour voir la version actuelle ; cela abandonne votre modification.',
    'Copy my change': 'Copier ma modification',
    'The server refused the change.': 'Le serveur a refusé la modification.',
    'The change was not saved.': 'La modification n’a pas été enregistrée.',
    'The file could not be read.': 'Impossible de lire le fichier.',
    'This file is not shown as text. Size: {size}.':
      'Ce fichier n’est pas affiché comme texte. Taille : {size}.',
    'Add a file': 'Ajouter un fichier',
    'Replace {path}': 'Remplacer {path}',
    'A file lives in references/, assets/ or scripts/. Without a file from the computer, the new file is empty.':
      'Un fichier se trouve dans references/, assets/ ou scripts/. Sans fichier de l’ordinateur, le nouveau fichier est vide.',
    'Pick the file whose content replaces this file.':
      'Choisissez le fichier dont le contenu remplace ce fichier.',
    'Start the path with references/, assets/ or scripts/.':
      'Commencez le chemin par references/, assets/ ou scripts/.',
    'A file with this path exists. Saving replaces it.':
      'Un fichier existe à ce chemin. L’enregistrement le remplace.',
    'File from the computer': 'Fichier de l’ordinateur',
    'The file was not saved.': 'Le fichier n’a pas été enregistré.',
    'Delete file': 'Supprimer le fichier',
    'Delete {path}?': 'Supprimer {path} ?',
    'This deletes {path} from the skill {name}.':
      'Cela supprime {path} de la compétence {name}.',
    'The file was not deleted.': 'Le fichier n’a pas été supprimé.',
  },
});
