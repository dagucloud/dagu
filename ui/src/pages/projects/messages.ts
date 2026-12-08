// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { defineMessages } from '@/features/workflow-workspace/messages/define';

/** The static messages of the Projects pages. */
export const projectMessages = defineMessages({
  en: {
    "Couldn't load the projects": "Couldn't load the projects",
    'Each project has its own DAGs, runs, settings, and access. Pages show its display name; links and the CLI use its name.':
      'Each project has its own DAGs, runs, settings, and access. Pages show its display name; links and the CLI use its name.',
    'New project': 'New project',
    Project: 'Project',
    'Created project {name}': 'Created project {name}',
    'Deleted project {name}': 'Deleted project {name}',
    'Change display name': 'Change display name',
    'The default project cannot be deleted':
      'The default project cannot be deleted',
    'Finish delete': 'Finish delete',
    Deleting: 'Deleting',
    'Its DAG directory is gone, so it is not scheduled. Its runs, settings, and access stay until the directory returns or you delete the project.':
      'Its DAG directory is gone, so it is not scheduled. Its runs, settings, and access stay until the directory returns or you delete the project.',
    'A delete is running, or stopped after it began removing files. Delete the project again to finish it.':
      'A delete is running, or stopped after it began removing files. Delete the project again to finish it.',
    'The server did not answer in time. Reload the page to see whether the change was made.':
      'The server did not answer in time. Reload the page to see whether the change was made.',
    'Enter a name.': 'Enter a name.',
    'Use 1 to 64 ASCII letters, digits, "-", and "_", starting with a letter or digit.':
      'Use 1 to 64 ASCII letters, digits, "-", and "_", starting with a letter or digit.',
    '"{name}" is a Windows device name, which no directory can have.':
      '"{name}" is a Windows device name, which no directory can have.',
    '"default" is the name of the default project.':
      '"default" is the name of the default project.',
    'A project named "{name}" exists.': 'A project named "{name}" exists.',
    'A project has its own DAGs, runs, settings, and access. Pages show its display name.':
      'A project has its own DAGs, runs, settings, and access. Pages show its display name.',
    'Display name': 'Display name',
    'Payments Team': 'Payments Team',
    'Use at most {count} characters.': 'Use at most {count} characters.',
    'Pages show it. You can change it later.':
      'Pages show it. You can change it later.',
    'The display name has no ASCII letters or digits to make a name from. Type a name.':
      'The display name has no ASCII letters or digits to make a name from. Type a name.',
    'Links, API calls, the CLI, and the project’s directory use the name. It cannot change later.':
      'Links, API calls, the CLI, and the project’s directory use the name. It cannot change later.',
    'When the projects directory already has a directory of this name, such as one a git checkout brought, its DAG files, base config, and wiki become the project’s.':
      'When the projects directory already has a directory of this name, such as one a git checkout brought, its DAG files, base config, and wiki become the project’s.',
    'Create project': 'Create project',
    'Pages show the display name. The name {name}, which links and the CLI use, stays.':
      'Pages show the display name. The name {name}, which links and the CLI use, stays.',
    'Leave it empty to show the name instead.':
      'Leave it empty to show the name instead.',
    'Delete project': 'Delete project',
    'Deleting {project} removes its DAG directory, its runs, logs, and settings, its role grants, and each API key left with no role. It cannot be undone.':
      'Deleting {project} removes its DAG directory, its runs, logs, and settings, its role grants, and each API key left with no role. It cannot be undone.',
    'Type {name} to confirm.': 'Type {name} to confirm.',
    'Waiting for every server, scheduler, and coordinator to let go of the project. This can take up to a minute.':
      'Waiting for every server, scheduler, and coordinator to let go of the project. This can take up to a minute.',
  },
  'zh-CN': {
    "Couldn't load the projects": '无法加载项目',
    'Each project has its own DAGs, runs, settings, and access. Pages show its display name; links and the CLI use its name.':
      '每个项目都有自己的 DAG、运行、设置和访问权限。页面显示其显示名称；链接和 CLI 使用其名称。',
    'New project': '新建项目',
    Project: '项目',
    'Created project {name}': '已创建项目 {name}',
    'Deleted project {name}': '已删除项目 {name}',
    'Change display name': '更改显示名称',
    'The default project cannot be deleted': '默认项目无法删除',
    'Finish delete': '完成删除',
    Deleting: '正在删除',
    'Its DAG directory is gone, so it is not scheduled. Its runs, settings, and access stay until the directory returns or you delete the project.':
      '其 DAG 目录已不存在，因此不会被调度。其运行、设置和访问权限会保留，直到目录恢复或您删除该项目。',
    'A delete is running, or stopped after it began removing files. Delete the project again to finish it.':
      '删除正在进行，或在开始移除文件后中断。再次删除该项目以完成删除。',
    'The server did not answer in time. Reload the page to see whether the change was made.':
      '服务器未及时响应。请重新加载页面，查看更改是否已完成。',
    'Enter a name.': '请输入名称。',
    'Use 1 to 64 ASCII letters, digits, "-", and "_", starting with a letter or digit.':
      '使用 1 到 64 个 ASCII 字母、数字、“-”和“_”，并以字母或数字开头。',
    '"{name}" is a Windows device name, which no directory can have.':
      '“{name}”是 Windows 设备名，任何目录都不能使用。',
    '"default" is the name of the default project.':
      '“default”是默认项目的名称。',
    'A project named "{name}" exists.': '名为“{name}”的项目已存在。',
    'A project has its own DAGs, runs, settings, and access. Pages show its display name.':
      '项目拥有自己的 DAG、运行、设置和访问权限。页面显示其显示名称。',
    'Display name': '显示名称',
    'Payments Team': '支付团队',
    'Use at most {count} characters.': '最多使用 {count} 个字符。',
    'Pages show it. You can change it later.': '页面会显示它。之后可以更改。',
    'The display name has no ASCII letters or digits to make a name from. Type a name.':
      '显示名称中没有可用于生成名称的 ASCII 字母或数字。请输入名称。',
    'Links, API calls, the CLI, and the project’s directory use the name. It cannot change later.':
      '链接、API 调用、CLI 和项目目录都使用该名称。之后无法更改。',
    'When the projects directory already has a directory of this name, such as one a git checkout brought, its DAG files, base config, and wiki become the project’s.':
      '如果项目目录中已有同名目录（例如 git 检出带来的目录），其中的 DAG 文件、基础配置和 Wiki 将归属该项目。',
    'Create project': '创建项目',
    'Pages show the display name. The name {name}, which links and the CLI use, stays.':
      '页面显示显示名称。链接和 CLI 使用的名称 {name} 保持不变。',
    'Leave it empty to show the name instead.': '留空则显示名称。',
    'Delete project': '删除项目',
    'Deleting {project} removes its DAG directory, its runs, logs, and settings, its role grants, and each API key left with no role. It cannot be undone.':
      '删除 {project} 会移除其 DAG 目录、运行、日志和设置、角色授权，以及因此不再有任何角色的 API 密钥。此操作无法撤销。',
    'Type {name} to confirm.': '输入 {name} 以确认。',
    'Waiting for every server, scheduler, and coordinator to let go of the project. This can take up to a minute.':
      '正在等待所有服务器、调度器和协调器释放该项目。最多可能需要一分钟。',
  },
  ja: {
    "Couldn't load the projects": 'プロジェクトを読み込めませんでした',
    'Each project has its own DAGs, runs, settings, and access. Pages show its display name; links and the CLI use its name.':
      '各プロジェクトは独自の DAG、実行、設定、アクセス権を持ちます。ページには表示名が、リンクと CLI には名前が使われます。',
    'New project': '新しいプロジェクト',
    Project: 'プロジェクト',
    'Created project {name}': 'プロジェクト {name} を作成しました',
    'Deleted project {name}': 'プロジェクト {name} を削除しました',
    'Change display name': '表示名を変更',
    'The default project cannot be deleted':
      'デフォルトプロジェクトは削除できません',
    'Finish delete': '削除を完了',
    Deleting: '削除中',
    'Its DAG directory is gone, so it is not scheduled. Its runs, settings, and access stay until the directory returns or you delete the project.':
      'DAG ディレクトリがないため、スケジュールされません。実行、設定、アクセス権は、ディレクトリが戻るかプロジェクトを削除するまで残ります。',
    'A delete is running, or stopped after it began removing files. Delete the project again to finish it.':
      '削除が実行中か、ファイルの削除を始めた後で止まりました。もう一度プロジェクトを削除すると完了します。',
    'The server did not answer in time. Reload the page to see whether the change was made.':
      'サーバーが時間内に応答しませんでした。ページを再読み込みして、変更が行われたか確認してください。',
    'Enter a name.': '名前を入力してください。',
    'Use 1 to 64 ASCII letters, digits, "-", and "_", starting with a letter or digit.':
      'ASCII の英字、数字、「-」、「_」を 1～64 文字で、英字か数字から始めてください。',
    '"{name}" is a Windows device name, which no directory can have.':
      '「{name}」は Windows のデバイス名で、ディレクトリ名に使えません。',
    '"default" is the name of the default project.':
      '「default」はデフォルトプロジェクトの名前です。',
    'A project named "{name}" exists.':
      '「{name}」という名前のプロジェクトがすでにあります。',
    'A project has its own DAGs, runs, settings, and access. Pages show its display name.':
      'プロジェクトは独自の DAG、実行、設定、アクセス権を持ちます。ページには表示名が表示されます。',
    'Display name': '表示名',
    'Payments Team': '決済チーム',
    'Use at most {count} characters.': '{count} 文字以内にしてください。',
    'Pages show it. You can change it later.':
      'ページに表示されます。後で変更できます。',
    'The display name has no ASCII letters or digits to make a name from. Type a name.':
      '表示名に名前の元になる ASCII の英字や数字がありません。名前を入力してください。',
    'Links, API calls, the CLI, and the project’s directory use the name. It cannot change later.':
      'リンク、API 呼び出し、CLI、プロジェクトのディレクトリがこの名前を使います。後から変更できません。',
    'When the projects directory already has a directory of this name, such as one a git checkout brought, its DAG files, base config, and wiki become the project’s.':
      'プロジェクトディレクトリに同じ名前のディレクトリ（git のチェックアウトで入ったものなど）がすでにある場合、その DAG ファイル、ベース設定、Wiki はこのプロジェクトのものになります。',
    'Create project': 'プロジェクトを作成',
    'Pages show the display name. The name {name}, which links and the CLI use, stays.':
      'ページには表示名が表示されます。リンクと CLI が使う名前 {name} は変わりません。',
    'Leave it empty to show the name instead.':
      '空にすると名前が表示されます。',
    'Delete project': 'プロジェクトを削除',
    'Deleting {project} removes its DAG directory, its runs, logs, and settings, its role grants, and each API key left with no role. It cannot be undone.':
      '{project} を削除すると、DAG ディレクトリ、実行、ログ、設定、ロールの付与、そしてロールがなくなる API キーが削除されます。元に戻せません。',
    'Type {name} to confirm.': '確認のため {name} と入力してください。',
    'Waiting for every server, scheduler, and coordinator to let go of the project. This can take up to a minute.':
      'すべてのサーバー、スケジューラー、コーディネーターがプロジェクトを解放するのを待っています。最大 1 分かかることがあります。',
  },
  de: {
    "Couldn't load the projects": 'Die Projekte konnten nicht geladen werden',
    'Each project has its own DAGs, runs, settings, and access. Pages show its display name; links and the CLI use its name.':
      'Jedes Projekt hat eigene DAGs, Läufe, Einstellungen und Zugriffe. Seiten zeigen seinen Anzeigenamen; Links und die CLI verwenden seinen Namen.',
    'New project': 'Neues Projekt',
    Project: 'Projekt',
    'Created project {name}': 'Projekt {name} angelegt',
    'Deleted project {name}': 'Projekt {name} gelöscht',
    'Change display name': 'Anzeigenamen ändern',
    'The default project cannot be deleted':
      'Das Standardprojekt kann nicht gelöscht werden',
    'Finish delete': 'Löschen abschließen',
    Deleting: 'Wird gelöscht',
    'Its DAG directory is gone, so it is not scheduled. Its runs, settings, and access stay until the directory returns or you delete the project.':
      'Sein DAG-Verzeichnis fehlt, daher wird es nicht geplant. Läufe, Einstellungen und Zugriffe bleiben, bis das Verzeichnis zurückkehrt oder Sie das Projekt löschen.',
    'A delete is running, or stopped after it began removing files. Delete the project again to finish it.':
      'Ein Löschvorgang läuft oder wurde abgebrochen, nachdem er begonnen hatte, Dateien zu entfernen. Löschen Sie das Projekt erneut, um ihn abzuschließen.',
    'The server did not answer in time. Reload the page to see whether the change was made.':
      'Der Server hat nicht rechtzeitig geantwortet. Laden Sie die Seite neu, um zu sehen, ob die Änderung vorgenommen wurde.',
    'Enter a name.': 'Geben Sie einen Namen ein.',
    'Use 1 to 64 ASCII letters, digits, "-", and "_", starting with a letter or digit.':
      'Verwenden Sie 1 bis 64 ASCII-Buchstaben, Ziffern, „-“ und „_“, beginnend mit einem Buchstaben oder einer Ziffer.',
    '"{name}" is a Windows device name, which no directory can have.':
      '„{name}“ ist ein Windows-Gerätename, den kein Verzeichnis haben kann.',
    '"default" is the name of the default project.':
      '„default“ ist der Name des Standardprojekts.',
    'A project named "{name}" exists.':
      'Ein Projekt namens „{name}“ existiert bereits.',
    'A project has its own DAGs, runs, settings, and access. Pages show its display name.':
      'Ein Projekt hat eigene DAGs, Läufe, Einstellungen und Zugriffe. Seiten zeigen seinen Anzeigenamen.',
    'Display name': 'Anzeigename',
    'Payments Team': 'Zahlungsteam',
    'Use at most {count} characters.':
      'Verwenden Sie höchstens {count} Zeichen.',
    'Pages show it. You can change it later.':
      'Seiten zeigen ihn an. Sie können ihn später ändern.',
    'The display name has no ASCII letters or digits to make a name from. Type a name.':
      'Der Anzeigename enthält keine ASCII-Buchstaben oder -Ziffern, aus denen sich ein Name bilden ließe. Geben Sie einen Namen ein.',
    'Links, API calls, the CLI, and the project’s directory use the name. It cannot change later.':
      'Links, API-Aufrufe, die CLI und das Verzeichnis des Projekts verwenden den Namen. Er kann später nicht geändert werden.',
    'When the projects directory already has a directory of this name, such as one a git checkout brought, its DAG files, base config, and wiki become the project’s.':
      'Hat das Projektverzeichnis bereits ein Verzeichnis dieses Namens, etwa aus einem Git-Checkout, gehören dessen DAG-Dateien, Grundkonfiguration und Wiki dem Projekt.',
    'Create project': 'Projekt anlegen',
    'Pages show the display name. The name {name}, which links and the CLI use, stays.':
      'Seiten zeigen den Anzeigenamen. Der Name {name}, den Links und die CLI verwenden, bleibt.',
    'Leave it empty to show the name instead.':
      'Leer lassen, um stattdessen den Namen anzuzeigen.',
    'Delete project': 'Projekt löschen',
    'Deleting {project} removes its DAG directory, its runs, logs, and settings, its role grants, and each API key left with no role. It cannot be undone.':
      'Das Löschen von {project} entfernt sein DAG-Verzeichnis, seine Läufe, Logs und Einstellungen, seine Rollenzuweisungen und jeden API-Schlüssel, der danach keine Rolle mehr hat. Dies kann nicht rückgängig gemacht werden.',
    'Type {name} to confirm.': 'Geben Sie zur Bestätigung {name} ein.',
    'Waiting for every server, scheduler, and coordinator to let go of the project. This can take up to a minute.':
      'Warten, bis jeder Server, Scheduler und Koordinator das Projekt freigibt. Das kann bis zu einer Minute dauern.',
  },
  fr: {
    "Couldn't load the projects": 'Impossible de charger les projets',
    'Each project has its own DAGs, runs, settings, and access. Pages show its display name; links and the CLI use its name.':
      'Chaque projet a ses propres DAG, exécutions, paramètres et accès. Les pages affichent son nom d’affichage\u00a0; les liens et la CLI utilisent son nom.',
    'New project': 'Nouveau projet',
    Project: 'Projet',
    'Created project {name}': 'Projet {name} créé',
    'Deleted project {name}': 'Projet {name} supprimé',
    'Change display name': 'Modifier le nom d’affichage',
    'The default project cannot be deleted':
      'Le projet par défaut ne peut pas être supprimé',
    'Finish delete': 'Terminer la suppression',
    Deleting: 'Suppression en cours',
    'Its DAG directory is gone, so it is not scheduled. Its runs, settings, and access stay until the directory returns or you delete the project.':
      'Son répertoire de DAG a disparu, il n’est donc pas planifié. Ses exécutions, paramètres et accès restent jusqu’au retour du répertoire ou à la suppression du projet.',
    'A delete is running, or stopped after it began removing files. Delete the project again to finish it.':
      'Une suppression est en cours, ou s’est arrêtée après avoir commencé à retirer des fichiers. Supprimez à nouveau le projet pour la terminer.',
    'The server did not answer in time. Reload the page to see whether the change was made.':
      'Le serveur n’a pas répondu à temps. Rechargez la page pour voir si la modification a été faite.',
    'Enter a name.': 'Saisissez un nom.',
    'Use 1 to 64 ASCII letters, digits, "-", and "_", starting with a letter or digit.':
      'Utilisez de 1 à 64 lettres ASCII, chiffres, «\u00a0-\u00a0» et «\u00a0_\u00a0», en commençant par une lettre ou un chiffre.',
    '"{name}" is a Windows device name, which no directory can have.':
      '«\u00a0{name}\u00a0» est un nom de périphérique Windows, qu’aucun répertoire ne peut porter.',
    '"default" is the name of the default project.':
      '«\u00a0default\u00a0» est le nom du projet par défaut.',
    'A project named "{name}" exists.':
      'Un projet nommé «\u00a0{name}\u00a0» existe déjà.',
    'A project has its own DAGs, runs, settings, and access. Pages show its display name.':
      'Un projet a ses propres DAG, exécutions, paramètres et accès. Les pages affichent son nom d’affichage.',
    'Display name': 'Nom d’affichage',
    'Payments Team': 'Équipe Paiements',
    'Use at most {count} characters.': 'Utilisez au plus {count} caractères.',
    'Pages show it. You can change it later.':
      'Les pages l’affichent. Vous pourrez le modifier plus tard.',
    'The display name has no ASCII letters or digits to make a name from. Type a name.':
      'Le nom d’affichage n’a ni lettre ni chiffre ASCII dont tirer un nom. Saisissez un nom.',
    'Links, API calls, the CLI, and the project’s directory use the name. It cannot change later.':
      'Les liens, les appels d’API, la CLI et le répertoire du projet utilisent le nom. Il ne pourra pas être modifié.',
    'When the projects directory already has a directory of this name, such as one a git checkout brought, its DAG files, base config, and wiki become the project’s.':
      'Si le répertoire des projets contient déjà un répertoire de ce nom, par exemple issu d’un checkout git, ses fichiers DAG, sa configuration de base et son wiki deviennent ceux du projet.',
    'Create project': 'Créer le projet',
    'Pages show the display name. The name {name}, which links and the CLI use, stays.':
      'Les pages affichent le nom d’affichage. Le nom {name}, qu’utilisent les liens et la CLI, reste le même.',
    'Leave it empty to show the name instead.':
      'Laissez-le vide pour afficher le nom à la place.',
    'Delete project': 'Supprimer le projet',
    'Deleting {project} removes its DAG directory, its runs, logs, and settings, its role grants, and each API key left with no role. It cannot be undone.':
      'Supprimer {project} retire son répertoire de DAG, ses exécutions, journaux et paramètres, ses attributions de rôles et chaque clé d’API qui n’a plus de rôle. Cette action est irréversible.',
    'Type {name} to confirm.': 'Saisissez {name} pour confirmer.',
    'Waiting for every server, scheduler, and coordinator to let go of the project. This can take up to a minute.':
      'Attente que chaque serveur, planificateur et coordinateur libère le projet. Cela peut prendre jusqu’à une minute.',
  },
});
