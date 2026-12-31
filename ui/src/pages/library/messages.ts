// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { defineMessages } from '@/features/workflow-workspace/messages/define';

/**
 * The warning for a library DAG that sets a schedule, which no namespace runs,
 * as dagu validate gives it.
 */
export const UNSCHEDULED_WARNING =
  'Library DAGs are not scheduled, so the schedule of this DAG never starts a run.';

/** The static messages of the Library pages. */
export const libraryMessages = defineMessages({
  en: {
    'DAGs that every namespace can call with {dagRun}. Each run is recorded in the namespace that starts it. Only admins change them.':
      'DAGs that every namespace can call with {dagRun}. Each run is recorded in the namespace that starts it. Only admins change them.',
    "Couldn't load the library": "Couldn't load the library",
    'No library is set up': 'No library is set up',
    'An admin sets {setting} to the directory of the library. Its DAGs then show here.':
      'An admin sets {setting} to the directory of the library. Its DAGs then show here.',
    'The library has no DAGs': 'The library has no DAGs',
    'Add DAG files to the directory of the library. Every namespace can then call them.':
      'Add DAG files to the directory of the library. Every namespace can then call them.',
    'No library DAG matches {name}.': 'No library DAG matches {name}.',
    'Library DAGs are not scheduled, so the schedule of this DAG never starts a run.':
      'Library DAGs are not scheduled, so the schedule of this DAG never starts a run.',
    'The library is not served through remote servers':
      'The library is not served through remote servers',
    'Select the local node to see the library DAGs.':
      'Select the local node to see the library DAGs.',
    'Library DAG not found': 'Library DAG not found',
    'The library has no DAG named {name}.':
      'The library has no DAG named {name}.',
    'Back to library': 'Back to library',
    "Couldn't load the library DAG": "Couldn't load the library DAG",
    'Read-only: this server does not allow changing DAGs.':
      'Read-only: this server does not allow changing DAGs.',
    'Read-only: every namespace shares library DAGs, so only admins change them. To change this DAG for one namespace, create a DAG of the same name in that namespace.':
      'Read-only: every namespace shares library DAGs, so only admins change them. To change this DAG for one namespace, create a DAG of the same name in that namespace.',
    'The DAG file changed on the server while you were editing.':
      'The DAG file changed on the server while you were editing.',
    'A save changes this DAG for every namespace that calls it.':
      'A save changes this DAG for every namespace that calls it.',
  },
  'zh-CN': {
    'DAGs that every namespace can call with {dagRun}. Each run is recorded in the namespace that starts it. Only admins change them.':
      '每个命名空间都可以通过 {dagRun} 调用的 DAG。每次运行都记录在启动它的命名空间中。只有管理员可以更改它们。',
    "Couldn't load the library": '无法加载工作流库',
    'No library is set up': '尚未设置工作流库',
    'An admin sets {setting} to the directory of the library. Its DAGs then show here.':
      '管理员将 {setting} 设置为工作流库的目录后，其中的 DAG 会显示在这里。',
    'The library has no DAGs': '工作流库中没有 DAG',
    'Add DAG files to the directory of the library. Every namespace can then call them.':
      '将 DAG 文件添加到工作流库的目录后，每个命名空间都可以调用它们。',
    'No library DAG matches {name}.': '没有与 {name} 匹配的库 DAG。',
    'Library DAGs are not scheduled, so the schedule of this DAG never starts a run.':
      '库 DAG 不会被调度，因此此 DAG 的调度永远不会启动运行。',
    'The library is not served through remote servers':
      '工作流库不通过远程服务器提供',
    'Select the local node to see the library DAGs.':
      '选择本地节点以查看库 DAG。',
    'Library DAG not found': '未找到库 DAG',
    'The library has no DAG named {name}.':
      '工作流库中没有名为 {name} 的 DAG。',
    'Back to library': '返回工作流库',
    "Couldn't load the library DAG": '无法加载库 DAG',
    'Read-only: this server does not allow changing DAGs.':
      '只读：此服务器不允许更改 DAG。',
    'Read-only: every namespace shares library DAGs, so only admins change them. To change this DAG for one namespace, create a DAG of the same name in that namespace.':
      '只读：库 DAG 由所有命名空间共享，因此只有管理员可以更改。要只为某个命名空间更改此 DAG，请在该命名空间中创建同名的 DAG。',
    'The DAG file changed on the server while you were editing.':
      '您编辑期间，服务器上的 DAG 文件已更改。',
    'A save changes this DAG for every namespace that calls it.':
      '保存会为调用此 DAG 的所有命名空间更改它。',
  },
  ja: {
    'DAGs that every namespace can call with {dagRun}. Each run is recorded in the namespace that starts it. Only admins change them.':
      'すべての名前空間が {dagRun} で呼び出せる DAG です。各実行は、それを開始した名前空間に記録されます。変更できるのは管理者だけです。',
    "Couldn't load the library": 'ライブラリを読み込めませんでした',
    'No library is set up': 'ライブラリが設定されていません',
    'An admin sets {setting} to the directory of the library. Its DAGs then show here.':
      '管理者が {setting} にライブラリのディレクトリを設定すると、その DAG がここに表示されます。',
    'The library has no DAGs': 'ライブラリに DAG がありません',
    'Add DAG files to the directory of the library. Every namespace can then call them.':
      'ライブラリのディレクトリに DAG ファイルを追加すると、すべての名前空間から呼び出せます。',
    'No library DAG matches {name}.':
      '{name} に一致するライブラリ DAG はありません。',
    'Library DAGs are not scheduled, so the schedule of this DAG never starts a run.':
      'ライブラリの DAG はスケジュールされないため、この DAG のスケジュールで実行が始まることはありません。',
    'The library is not served through remote servers':
      'ライブラリはリモートサーバー経由では提供されません',
    'Select the local node to see the library DAGs.':
      'ライブラリの DAG を見るには、ローカルノードを選択してください。',
    'Library DAG not found': 'ライブラリ DAG が見つかりません',
    'The library has no DAG named {name}.':
      'ライブラリに {name} という名前の DAG はありません。',
    'Back to library': 'ライブラリに戻る',
    "Couldn't load the library DAG": 'ライブラリ DAG を読み込めませんでした',
    'Read-only: this server does not allow changing DAGs.':
      '読み取り専用: このサーバーでは DAG を変更できません。',
    'Read-only: every namespace shares library DAGs, so only admins change them. To change this DAG for one namespace, create a DAG of the same name in that namespace.':
      '読み取り専用: ライブラリの DAG はすべての名前空間で共有されるため、変更できるのは管理者だけです。1 つの名前空間だけでこの DAG を変えるには、その名前空間に同じ名前の DAG を作成してください。',
    'The DAG file changed on the server while you were editing.':
      '編集中にサーバー上の DAG ファイルが変更されました。',
    'A save changes this DAG for every namespace that calls it.':
      '保存すると、この DAG を呼び出すすべての名前空間で変更されます。',
  },
  de: {
    'DAGs that every namespace can call with {dagRun}. Each run is recorded in the namespace that starts it. Only admins change them.':
      'DAGs, die jeder Namespace mit {dagRun} aufrufen kann. Jeder Lauf wird in dem Namespace aufgezeichnet, der ihn startet. Nur Administratoren ändern sie.',
    "Couldn't load the library": 'Die Bibliothek konnte nicht geladen werden',
    'No library is set up': 'Es ist keine Bibliothek eingerichtet',
    'An admin sets {setting} to the directory of the library. Its DAGs then show here.':
      'Ein Administrator setzt {setting} auf das Verzeichnis der Bibliothek. Ihre DAGs erscheinen dann hier.',
    'The library has no DAGs': 'Die Bibliothek enthält keine DAGs',
    'Add DAG files to the directory of the library. Every namespace can then call them.':
      'Legen Sie DAG-Dateien in das Verzeichnis der Bibliothek. Jeder Namespace kann sie dann aufrufen.',
    'No library DAG matches {name}.': 'Kein Bibliotheks-DAG passt zu {name}.',
    'Library DAGs are not scheduled, so the schedule of this DAG never starts a run.':
      'Bibliotheks-DAGs werden nicht geplant, daher startet der Zeitplan dieses DAGs nie einen Lauf.',
    'The library is not served through remote servers':
      'Die Bibliothek wird nicht über entfernte Server bereitgestellt',
    'Select the local node to see the library DAGs.':
      'Wählen Sie den lokalen Knoten, um die Bibliotheks-DAGs zu sehen.',
    'Library DAG not found': 'Bibliotheks-DAG nicht gefunden',
    'The library has no DAG named {name}.':
      'Die Bibliothek hat keinen DAG namens {name}.',
    'Back to library': 'Zurück zur Bibliothek',
    "Couldn't load the library DAG":
      'Der Bibliotheks-DAG konnte nicht geladen werden',
    'Read-only: this server does not allow changing DAGs.':
      'Schreibgeschützt: Dieser Server erlaubt keine Änderungen an DAGs.',
    'Read-only: every namespace shares library DAGs, so only admins change them. To change this DAG for one namespace, create a DAG of the same name in that namespace.':
      'Schreibgeschützt: Alle Namespaces teilen sich die Bibliotheks-DAGs, daher ändern nur Administratoren sie. Um diesen DAG für einen Namespace zu ändern, legen Sie dort einen DAG mit demselben Namen an.',
    'The DAG file changed on the server while you were editing.':
      'Die DAG-Datei wurde auf dem Server geändert, während Sie sie bearbeitet haben.',
    'A save changes this DAG for every namespace that calls it.':
      'Speichern ändert diesen DAG für jeden Namespace, der ihn aufruft.',
  },
  fr: {
    'DAGs that every namespace can call with {dagRun}. Each run is recorded in the namespace that starts it. Only admins change them.':
      'Des DAG que chaque espace de noms peut appeler avec {dagRun}. Chaque exécution est enregistrée dans l’espace de noms qui la lance. Seuls les administrateurs les modifient.',
    "Couldn't load the library": 'Impossible de charger la bibliothèque',
    'No library is set up': 'Aucune bibliothèque n’est configurée',
    'An admin sets {setting} to the directory of the library. Its DAGs then show here.':
      'Un administrateur définit {setting} sur le répertoire de la bibliothèque. Ses DAG s’affichent alors ici.',
    'The library has no DAGs': 'La bibliothèque ne contient aucun DAG',
    'Add DAG files to the directory of the library. Every namespace can then call them.':
      'Ajoutez des fichiers DAG au répertoire de la bibliothèque. Chaque espace de noms pourra alors les appeler.',
    'No library DAG matches {name}.':
      'Aucun DAG de la bibliothèque ne correspond à {name}.',
    'Library DAGs are not scheduled, so the schedule of this DAG never starts a run.':
      'Les DAG de la bibliothèque ne sont pas planifiés\u00a0: la planification de ce DAG ne lance donc jamais d’exécution.',
    'The library is not served through remote servers':
      'La bibliothèque n’est pas servie par les serveurs distants',
    'Select the local node to see the library DAGs.':
      'Sélectionnez le nœud local pour voir les DAG de la bibliothèque.',
    'Library DAG not found': 'DAG de bibliothèque introuvable',
    'The library has no DAG named {name}.':
      'La bibliothèque n’a aucun DAG nommé {name}.',
    'Back to library': 'Retour à la bibliothèque',
    "Couldn't load the library DAG":
      'Impossible de charger le DAG de la bibliothèque',
    'Read-only: this server does not allow changing DAGs.':
      'Lecture seule\u00a0: ce serveur n’autorise pas la modification des DAG.',
    'Read-only: every namespace shares library DAGs, so only admins change them. To change this DAG for one namespace, create a DAG of the same name in that namespace.':
      'Lecture seule\u00a0: tous les espaces de noms partagent les DAG de la bibliothèque, seuls les administrateurs les modifient donc. Pour modifier ce DAG dans un seul espace de noms, créez-y un DAG du même nom.',
    'The DAG file changed on the server while you were editing.':
      'Le fichier du DAG a changé sur le serveur pendant votre modification.',
    'A save changes this DAG for every namespace that calls it.':
      'Un enregistrement modifie ce DAG pour chaque espace de noms qui l’appelle.',
  },
});
