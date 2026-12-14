// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { defineMessages } from '@/features/workflow-workspace/messages/define';

/** The static messages of the Skills pages. */
export const skillMessages = defineMessages({
  en: {
    'Instructions in the Agent Skills format that the chat and agent steps of this project can load.':
      'Instructions in the Agent Skills format that the chat and agent steps of this project can load.',
    "Couldn't load the skills": "Couldn't load the skills",
    'No skills yet': 'No skills yet',
    'A skill is a folder of the skills directory with a SKILL.md file. Create one here or add the folder to the directory.':
      'A skill is a folder of the skills directory with a SKILL.md file. Create one here or add the folder to the directory.',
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
    'This project has no skill named {name}.':
      'This project has no skill named {name}.',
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
    'Instructions in the Agent Skills format that the chat and agent steps of this project can load.':
      '采用 Agent Skills 格式的说明，本项目的聊天步骤和智能体步骤可以加载它们。',
    "Couldn't load the skills": '无法加载技能',
    'No skills yet': '还没有技能',
    'A skill is a folder of the skills directory with a SKILL.md file. Create one here or add the folder to the directory.':
      '技能是 skills 目录中包含 SKILL.md 文件的文件夹。可以在这里创建，或将文件夹添加到该目录。',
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
    'This project has no skill named {name}.':
      '此项目中没有名为 {name} 的技能。',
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
    'Instructions in the Agent Skills format that the chat and agent steps of this project can load.':
      'このプロジェクトのチャットステップとエージェントステップが読み込める、Agent Skills 形式の指示です。',
    "Couldn't load the skills": 'スキルを読み込めませんでした',
    'No skills yet': 'スキルはまだありません',
    'A skill is a folder of the skills directory with a SKILL.md file. Create one here or add the folder to the directory.':
      'スキルは、SKILL.md ファイルを持つ skills ディレクトリのフォルダーです。ここで作成するか、そのディレクトリにフォルダーを追加してください。',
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
    'This project has no skill named {name}.':
      'このプロジェクトに {name} という名前のスキルはありません。',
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
    'Instructions in the Agent Skills format that the chat and agent steps of this project can load.':
      'Anweisungen im Agent-Skills-Format, die die Chat- und Agent-Schritte dieses Projekts laden können.',
    "Couldn't load the skills": 'Die Skills konnten nicht geladen werden',
    'No skills yet': 'Noch keine Skills',
    'A skill is a folder of the skills directory with a SKILL.md file. Create one here or add the folder to the directory.':
      'Ein Skill ist ein Ordner des Skills-Verzeichnisses mit einer Datei SKILL.md. Legen Sie ihn hier an oder fügen Sie den Ordner dem Verzeichnis hinzu.',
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
    'This project has no skill named {name}.':
      'Dieses Projekt hat keinen Skill namens {name}.',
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
    'Instructions in the Agent Skills format that the chat and agent steps of this project can load.':
      'Des instructions au format Agent Skills que les étapes de chat et d’agent de ce projet peuvent charger.',
    "Couldn't load the skills": 'Impossible de charger les compétences',
    'No skills yet': 'Aucune compétence pour l’instant',
    'A skill is a folder of the skills directory with a SKILL.md file. Create one here or add the folder to the directory.':
      'Une compétence est un dossier du répertoire skills qui contient un fichier SKILL.md. Créez-en une ici ou ajoutez le dossier au répertoire.',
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
    'This project has no skill named {name}.':
      'Ce projet n’a aucune compétence nommée {name}.',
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
