// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { defineMessages } from '@/features/workflow-workspace/messages/define';

/**
 * The static messages of the editor of one file of the DAG directory, and of
 * the links of steps that open it.
 */
export const fileMessages = defineMessages({
  en: {
    '{path} was deleted': '{path} was deleted',
    '{path} changed on the server': '{path} changed on the server',
    'Someone deleted the file after you opened it. Your text is not lost: keep it, and Save creates the file again.':
      'Someone deleted the file after you opened it. Your text is not lost: keep it, and Save creates the file again.',
    'Someone saved the file after you opened it, and the new version is not text. Your text is not lost: keep it to replace that version with Save.':
      'Someone saved the file after you opened it, and the new version is not text. Your text is not lost: keep it to replace that version with Save.',
    'Someone saved the file after you opened it. Your text is not lost: compare the two versions, then keep yours to replace theirs with Save, or use theirs.':
      'Someone saved the file after you opened it. Your text is not lost: compare the two versions, then keep yours to replace theirs with Save, or use theirs.',
    'Discard my changes': 'Discard my changes',
    'Use the saved version': 'Use the saved version',
    'Keep my changes': 'Keep my changes',
    'Someone saved {path} after you opened it, so it was not deleted. Its new version shows now.':
      'Someone saved {path} after you opened it, so it was not deleted. Its new version shows now.',
    'Only people who may edit DAGs can open the text of files.':
      'Only people who may edit DAGs can open the text of files.',
    '{path} was deleted.': '{path} was deleted.',
    '{path} is not there anymore.': '{path} is not there anymore.',
    'Deleted on the server. Save creates the file again.':
      'Deleted on the server. Save creates the file again.',
    'This file is the DAG {name}. Edit it on its page, which checks it.':
      'This file is the DAG {name}. Edit it on its page, which checks it.',
    'Open the DAG': 'Open the DAG',
    'Read-only: publishing is off, so files change only with a pull.':
      'Read-only: publishing is off, so files change only with a pull.',
    'The file is over 1 MB or is not text, so it does not open here. Size: {size}.':
      'The file is over 1 MB or is not text, so it does not open here. Size: {size}.',
    'This deletes the file from the DAG directory, with your unsaved changes.':
      'This deletes the file from the DAG directory, with your unsaved changes.',
    'This deletes the file from the DAG directory.':
      'This deletes the file from the DAG directory.',
    'Files beside the DAG': 'Files beside the DAG',
  },
  'zh-CN': {
    '{path} was deleted': '{path} 已被删除',
    '{path} changed on the server': '{path} 已在服务器上更改',
    'Someone deleted the file after you opened it. Your text is not lost: keep it, and Save creates the file again.':
      '在您打开此文件后，有人删除了它。您的文本没有丢失：保留它，保存时会重新创建该文件。',
    'Someone saved the file after you opened it, and the new version is not text. Your text is not lost: keep it to replace that version with Save.':
      '在您打开此文件后，有人保存了它，而新版本不是文本。您的文本没有丢失：保留它，保存时会替换该版本。',
    'Someone saved the file after you opened it. Your text is not lost: compare the two versions, then keep yours to replace theirs with Save, or use theirs.':
      '在您打开此文件后，有人保存了它。您的文本没有丢失：请比较两个版本，然后保留您的版本并在保存时替换对方的版本，或使用对方的版本。',
    'Discard my changes': '放弃我的更改',
    'Use the saved version': '使用已保存版本',
    'Keep my changes': '保留我的更改',
    'Someone saved {path} after you opened it, so it was not deleted. Its new version shows now.':
      '在您打开 {path} 后，有人保存了它，因此未删除。现在显示的是其新版本。',
    'Only people who may edit DAGs can open the text of files.':
      '只有可以编辑 DAG 的人才能打开文件的文本。',
    '{path} was deleted.': '{path} 已被删除。',
    '{path} is not there anymore.': '{path} 已不存在。',
    'Deleted on the server. Save creates the file again.':
      '已在服务器上删除。保存时会重新创建该文件。',
    'This file is the DAG {name}. Edit it on its page, which checks it.':
      '此文件是 DAG {name}。请在其页面上编辑，该页面会检查它。',
    'Open the DAG': '打开 DAG',
    'Read-only: publishing is off, so files change only with a pull.':
      '只读：发布已关闭，文件只会随拉取而更改。',
    'The file is over 1 MB or is not text, so it does not open here. Size: {size}.':
      '此文件超过 1 MB 或不是文本，因此无法在此打开。大小：{size}。',
    'This deletes the file from the DAG directory, with your unsaved changes.':
      '这会从 DAG 目录中删除该文件，连同您未保存的更改。',
    'This deletes the file from the DAG directory.':
      '这会从 DAG 目录中删除该文件。',
    'Files beside the DAG': 'DAG 旁边的文件',
  },
  ja: {
    '{path} was deleted': '{path} は削除されました',
    '{path} changed on the server': '{path} はサーバー上で変更されました',
    'Someone deleted the file after you opened it. Your text is not lost: keep it, and Save creates the file again.':
      'ファイルを開いた後に、誰かがこのファイルを削除しました。あなたのテキストは失われていません。残しておくと、保存でファイルが作り直されます。',
    'Someone saved the file after you opened it, and the new version is not text. Your text is not lost: keep it to replace that version with Save.':
      'ファイルを開いた後に誰かが保存し、新しいバージョンはテキストではありません。あなたのテキストは失われていません。残しておくと、保存でそのバージョンを置き換えます。',
    'Someone saved the file after you opened it. Your text is not lost: compare the two versions, then keep yours to replace theirs with Save, or use theirs.':
      'ファイルを開いた後に、誰かがこのファイルを保存しました。あなたのテキストは失われていません。2 つのバージョンを比べて、自分のものを残して保存で置き換えるか、相手のものを使ってください。',
    'Discard my changes': '自分の変更を破棄',
    'Use the saved version': '保存済みバージョンを使う',
    'Keep my changes': '自分の変更を残す',
    'Someone saved {path} after you opened it, so it was not deleted. Its new version shows now.':
      '{path} を開いた後に誰かが保存したため、削除しませんでした。新しいバージョンを表示しています。',
    'Only people who may edit DAGs can open the text of files.':
      'ファイルのテキストを開けるのは、DAG を編集できる人だけです。',
    '{path} was deleted.': '{path} は削除されました。',
    '{path} is not there anymore.': '{path} はもうありません。',
    'Deleted on the server. Save creates the file again.':
      'サーバー上で削除されました。保存するとファイルが作り直されます。',
    'This file is the DAG {name}. Edit it on its page, which checks it.':
      'このファイルは DAG {name} です。検証を行うその DAG のページで編集してください。',
    'Open the DAG': 'DAG を開く',
    'Read-only: publishing is off, so files change only with a pull.':
      '読み取り専用: 公開がオフのため、ファイルはプルでのみ変わります。',
    'The file is over 1 MB or is not text, so it does not open here. Size: {size}.':
      'このファイルは 1 MB を超えているかテキストではないため、ここでは開けません。サイズ: {size}。',
    'This deletes the file from the DAG directory, with your unsaved changes.':
      'DAG ディレクトリからファイルを削除します。未保存の変更も失われます。',
    'This deletes the file from the DAG directory.':
      'DAG ディレクトリからファイルを削除します。',
    'Files beside the DAG': 'DAG と同じ場所のファイル',
  },
  de: {
    '{path} was deleted': '{path} wurde gelöscht',
    '{path} changed on the server': '{path} wurde auf dem Server geändert',
    'Someone deleted the file after you opened it. Your text is not lost: keep it, and Save creates the file again.':
      'Jemand hat die Datei gelöscht, nachdem du sie geöffnet hast. Dein Text ist nicht verloren: Behalte ihn, und Speichern legt die Datei neu an.',
    'Someone saved the file after you opened it, and the new version is not text. Your text is not lost: keep it to replace that version with Save.':
      'Jemand hat die Datei gespeichert, nachdem du sie geöffnet hast, und die neue Fassung ist kein Text. Dein Text ist nicht verloren: Behalte ihn, um diese Fassung mit Speichern zu ersetzen.',
    'Someone saved the file after you opened it. Your text is not lost: compare the two versions, then keep yours to replace theirs with Save, or use theirs.':
      'Jemand hat die Datei gespeichert, nachdem du sie geöffnet hast. Dein Text ist nicht verloren: Vergleiche die beiden Fassungen, dann behalte deine, um die andere mit Speichern zu ersetzen, oder nimm die andere.',
    'Discard my changes': 'Meine Änderungen verwerfen',
    'Use the saved version': 'Gespeicherte Fassung verwenden',
    'Keep my changes': 'Meine Änderungen behalten',
    'Someone saved {path} after you opened it, so it was not deleted. Its new version shows now.':
      'Jemand hat {path} gespeichert, nachdem du die Datei geöffnet hast, daher wurde sie nicht gelöscht. Jetzt wird ihre neue Fassung gezeigt.',
    'Only people who may edit DAGs can open the text of files.':
      'Nur wer DAGs bearbeiten darf, kann den Text von Dateien öffnen.',
    '{path} was deleted.': '{path} wurde gelöscht.',
    '{path} is not there anymore.': '{path} gibt es nicht mehr.',
    'Deleted on the server. Save creates the file again.':
      'Auf dem Server gelöscht. Speichern legt die Datei neu an.',
    'This file is the DAG {name}. Edit it on its page, which checks it.':
      'Diese Datei ist der DAG {name}. Bearbeite ihn auf seiner Seite, die ihn prüft.',
    'Open the DAG': 'DAG öffnen',
    'Read-only: publishing is off, so files change only with a pull.':
      'Schreibgeschützt: Veröffentlichen ist aus, daher ändern sich Dateien nur mit einem Pull.',
    'The file is over 1 MB or is not text, so it does not open here. Size: {size}.':
      'Die Datei ist größer als 1 MB oder kein Text und öffnet sich daher hier nicht. Größe: {size}.',
    'This deletes the file from the DAG directory, with your unsaved changes.':
      'Damit wird die Datei aus dem DAG-Verzeichnis gelöscht, mit deinen ungespeicherten Änderungen.',
    'This deletes the file from the DAG directory.':
      'Damit wird die Datei aus dem DAG-Verzeichnis gelöscht.',
    'Files beside the DAG': 'Dateien neben dem DAG',
  },
  fr: {
    '{path} was deleted': '{path} a été supprimé',
    '{path} changed on the server': '{path} a changé sur le serveur',
    'Someone deleted the file after you opened it. Your text is not lost: keep it, and Save creates the file again.':
      'Quelqu’un a supprimé le fichier après que vous l’avez ouvert. Votre texte n’est pas perdu\u00a0: gardez-le, et Enregistrer recrée le fichier.',
    'Someone saved the file after you opened it, and the new version is not text. Your text is not lost: keep it to replace that version with Save.':
      'Quelqu’un a enregistré le fichier après que vous l’avez ouvert, et la nouvelle version n’est pas du texte. Votre texte n’est pas perdu\u00a0: gardez-le pour remplacer cette version avec Enregistrer.',
    'Someone saved the file after you opened it. Your text is not lost: compare the two versions, then keep yours to replace theirs with Save, or use theirs.':
      'Quelqu’un a enregistré le fichier après que vous l’avez ouvert. Votre texte n’est pas perdu\u00a0: comparez les deux versions, puis gardez la vôtre pour remplacer l’autre avec Enregistrer, ou utilisez l’autre.',
    'Discard my changes': 'Abandonner mes modifications',
    'Use the saved version': 'Utiliser la version enregistrée',
    'Keep my changes': 'Garder mes modifications',
    'Someone saved {path} after you opened it, so it was not deleted. Its new version shows now.':
      'Quelqu’un a enregistré {path} après que vous l’avez ouvert, il n’a donc pas été supprimé. Sa nouvelle version s’affiche maintenant.',
    'Only people who may edit DAGs can open the text of files.':
      'Seules les personnes qui peuvent modifier les DAG peuvent ouvrir le texte des fichiers.',
    '{path} was deleted.': '{path} a été supprimé.',
    '{path} is not there anymore.': '{path} n’existe plus.',
    'Deleted on the server. Save creates the file again.':
      'Supprimé sur le serveur. Enregistrer recrée le fichier.',
    'This file is the DAG {name}. Edit it on its page, which checks it.':
      'Ce fichier est le DAG {name}. Modifiez-le sur sa page, qui le vérifie.',
    'Open the DAG': 'Ouvrir le DAG',
    'Read-only: publishing is off, so files change only with a pull.':
      'Lecture seule\u00a0: la publication est désactivée, les fichiers ne changent donc qu’avec un pull.',
    'The file is over 1 MB or is not text, so it does not open here. Size: {size}.':
      'Le fichier dépasse 1 Mo ou n’est pas du texte, il ne s’ouvre donc pas ici. Taille\u00a0: {size}.',
    'This deletes the file from the DAG directory, with your unsaved changes.':
      'Cette action supprime le fichier du répertoire de DAG, avec vos modifications non enregistrées.',
    'This deletes the file from the DAG directory.':
      'Cette action supprime le fichier du répertoire de DAG.',
    'Files beside the DAG': 'Fichiers à côté du DAG',
  },
});
