// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { defineMessages } from '@/features/workflow-workspace/messages/define';

/** The static messages of the Git Sync page and its settings. */
export const gitSyncMessages = defineMessages({
  en: {
    'Loading the settings...': 'Loading the settings...',
    'Git sync settings': 'Git sync settings',
    'Syncs DAGs and Wiki pages with a Git repository. A save takes effect at once, and credentials are stored encrypted.':
      'Syncs DAGs and Wiki pages with a Git repository. A save takes effect at once, and credentials are stored encrypted.',
    'Syncs the DAGs and Wiki pages of {project} with a Git repository. A save takes effect at once, and credentials are stored encrypted.':
      'Syncs the DAGs and Wiki pages of {project} with a Git repository. A save takes effect at once, and credentials are stored encrypted.',
    'Enter the repository URL.': 'Enter the repository URL.',
    'Enter a branch.': 'Enter a branch.',
    'Enter a token to sync.': 'Enter a token to sync.',
    'Paste the private key to sync.': 'Paste the private key to sync.',
    'Enter a whole number of seconds from 1 to {max}, which is one year.':
      'Enter a whole number of seconds from 1 to {max}, which is one year.',
    'Sync with a Git repository': 'Sync with a Git repository',
    'Off keeps the settings and stops pulls and publishes.':
      'Off keeps the settings and stops pulls and publishes.',
    'Folder in the repository': 'Folder in the repository',
    'Empty syncs the whole repository.': 'Empty syncs the whole repository.',
    'Access token over HTTPS': 'Access token over HTTPS',
    'SSH key': 'SSH key',
    'SSH private key': 'SSH private key',
    'Passphrase of the SSH key': 'Passphrase of the SSH key',
    Publishing: 'Publishing',
    'Publish edits made in Dagu to the repository':
      'Publish edits made in Dagu to the repository',
    'Off makes the DAGs read-only here: they change only in the repository.':
      'Off makes the DAGs read-only here: they change only in the repository.',
    'Commit author name': 'Commit author name',
    'Commit author email': 'Commit author email',
    'Pull from the repository on a schedule':
      'Pull from the repository on a schedule',
    'Interval in seconds': 'Interval in seconds',
    'Pull when the server starts': 'Pull when the server starts',
    'Node inventory file': 'Node inventory file',
    'Path from the repository root of a JSON file of node inventories that each pull applies. Empty leaves the inventories alone.':
      'Path from the repository root of a JSON file of node inventories that each pull applies. Empty leaves the inventories alone.',
    'Removed when you save, unless you enter a new one.':
      'Removed when you save, unless you enter a new one.',
    'Set. Leave it empty to keep it, or enter a new one.':
      'Set. Leave it empty to keep it, or enter a new one.',
    'Keep it': 'Keep it',
    'Remove the stored {credential}': 'Remove the stored {credential}',
    'The settings are saved, with a warning':
      'The settings are saved, with a warning',
    'Git sync settings saved': 'Git sync settings saved',
    'Git sync is off': 'Git sync is off',
    'Git sync is off for {project}': 'Git sync is off for {project}',
    '{setting} in the server’s {file} or the {variables} environment variables set these settings. Change them there, or remove them to set them here.':
      '{setting} in the server’s {file} or the {variables} environment variables set these settings. Change them there, or remove them to set them here.',
    '{setting} in the server’s {file} or the {variables} environment variables turn Git sync off. Turn it on there, or remove them to set it up here.':
      '{setting} in the server’s {file} or the {variables} environment variables turn Git sync off. Turn it on there, or remove them to set it up here.',
    'Sync DAGs and Wiki pages with a Git repository, to pull changes from it and publish edits made here.':
      'Sync DAGs and Wiki pages with a Git repository, to pull changes from it and publish edits made here.',
    'An admin can sync DAGs and Wiki pages with a Git repository in the Git sync settings.':
      'An admin can sync DAGs and Wiki pages with a Git repository in the Git sync settings.',
    'Set up Git sync': 'Set up Git sync',
    'skill file': 'skill file',
    'skill files': 'skill files',
    skill: 'skill',
    'Loading GitHub accounts...': 'Loading GitHub accounts...',
    'Connect this server to Dagu Cloud in {settings} to sync with a GitHub account without keeping a token here.':
      'Connect this server to Dagu Cloud in {settings} to sync with a GitHub account without keeping a token here.',
    Settings: 'Settings',
    'No GitHub account is linked to this workspace yet. Link one on GitHub, then return to this window.':
      'No GitHub account is linked to this workspace yet. Link one on GitHub, then return to this window.',
    'Link a GitHub account': 'Link a GitHub account',
    'Link another GitHub account': 'Link another GitHub account',
    'GitHub account': 'GitHub account',
    'Choose an account': 'Choose an account',
    '{login} (needs reconnect)': '{login} (needs reconnect)',
    'Dagu Cloud cannot reach {login}. Reconnect it in {console}.':
      'Dagu Cloud cannot reach {login}. Reconnect it in {console}.',
    'Loading repositories...': 'Loading repositories...',
    'No repository matches the filter.': 'No repository matches the filter.',
    Private: 'Private',
    'Filter repositories': 'Filter repositories',
    'Repositories of {login}': 'Repositories of {login}',
    'Choose a GitHub account.': 'Choose a GitHub account.',
    'Choose a repository.': 'Choose a repository.',
    'The GitHub App reaches no repository of {login}.':
      'The GitHub App reaches no repository of {login}.',
    'The GitHub App no longer reaches {repository}. Pick another one, or choose it again.':
      'The GitHub App no longer reaches {repository}. Pick another one, or choose it again.',
    'Repository source': 'Repository source',
    'Git URL': 'Git URL',
    'The saved settings reach the repository.':
      'The saved settings reach the repository.',
    'Synced {time}': 'Synced {time}',
    'Repository URL': 'Repository URL',
    'More options': 'More options',
    Connect: 'Connect',
    'Choose repositories on GitHub': 'Choose repositories on GitHub',
    'Choose repositories in Dagu Console':
      'Choose repositories in Dagu Console',
  },
  'zh-CN': {
    'Loading the settings...': '正在加载设置...',
    'Git sync settings': 'Git 同步设置',
    'Syncs DAGs and Wiki pages with a Git repository. A save takes effect at once, and credentials are stored encrypted.':
      '将 DAG 和 Wiki 页面与 Git 仓库同步。保存后立即生效，凭据会加密存储。',
    'Syncs the DAGs and Wiki pages of {project} with a Git repository. A save takes effect at once, and credentials are stored encrypted.':
      '将 {project} 的 DAG 和 Wiki 页面与 Git 仓库同步。保存后立即生效，凭据会加密存储。',
    'Enter the repository URL.': '请输入仓库 URL。',
    'Enter a branch.': '请输入分支。',
    'Enter a token to sync.': '同步需要令牌，请输入。',
    'Paste the private key to sync.': '同步需要私钥，请粘贴。',
    'Enter a whole number of seconds from 1 to {max}, which is one year.':
      '请输入 1 到 {max}（即一年）之间的整数秒数。',
    'Sync with a Git repository': '与 Git 仓库同步',
    'Off keeps the settings and stops pulls and publishes.':
      '关闭后保留设置，并停止拉取和发布。',
    'Folder in the repository': '仓库中的文件夹',
    'Empty syncs the whole repository.': '留空则同步整个仓库。',
    'Access token over HTTPS': '通过 HTTPS 使用访问令牌',
    'SSH key': 'SSH 密钥',
    'SSH private key': 'SSH 私钥',
    'Passphrase of the SSH key': 'SSH 密钥的密码短语',
    Publishing: '发布',
    'Publish edits made in Dagu to the repository':
      '将在 Dagu 中所做的编辑发布到仓库',
    'Off makes the DAGs read-only here: they change only in the repository.':
      '关闭后，DAG 在这里为只读：只能在仓库中更改。',
    'Commit author name': '提交作者名称',
    'Commit author email': '提交作者邮箱',
    'Pull from the repository on a schedule': '按计划从仓库拉取',
    'Interval in seconds': '间隔（秒）',
    'Pull when the server starts': '服务器启动时拉取',
    'Node inventory file': '节点清单文件',
    'Path from the repository root of a JSON file of node inventories that each pull applies. Empty leaves the inventories alone.':
      '相对于仓库根目录的节点清单 JSON 文件路径，每次拉取都会应用它。留空则不改动清单。',
    'Removed when you save, unless you enter a new one.':
      '保存时删除，除非输入新的值。',
    'Set. Leave it empty to keep it, or enter a new one.':
      '已设置。留空则保留，或输入新的值。',
    'Keep it': '保留',
    'Remove the stored {credential}': '删除已存储的{credential}',
    'The settings are saved, with a warning': '设置已保存，但有一条警告',
    'Git sync settings saved': 'Git 同步设置已保存',
    'Git sync is off': 'Git 同步已关闭',
    'Git sync is off for {project}': '{project} 的 Git 同步已关闭',
    '{setting} in the server’s {file} or the {variables} environment variables set these settings. Change them there, or remove them to set them here.':
      '这些设置由服务器 {file} 中的 {setting} 或 {variables} 环境变量决定。请在那里修改，或删除它们，即可在此处设置。',
    '{setting} in the server’s {file} or the {variables} environment variables turn Git sync off. Turn it on there, or remove them to set it up here.':
      '服务器 {file} 中的 {setting} 或 {variables} 环境变量关闭了 Git 同步。请在那里开启，或删除它们，即可在此处设置。',
    'Sync DAGs and Wiki pages with a Git repository, to pull changes from it and publish edits made here.':
      '将 DAG 和 Wiki 页面与 Git 仓库同步，从中拉取更改，并发布在这里所做的编辑。',
    'An admin can sync DAGs and Wiki pages with a Git repository in the Git sync settings.':
      '管理员可以在 Git 同步设置中，将 DAG 和 Wiki 页面与 Git 仓库同步。',
    'Set up Git sync': '设置 Git 同步',
    'skill file': '技能文件',
    'skill files': '技能文件',
    skill: '技能',
    'Loading GitHub accounts...': '正在加载 GitHub 账号...',
    'Connect this server to Dagu Cloud in {settings} to sync with a GitHub account without keeping a token here.':
      '在 {settings} 中将此服务器连接到 Dagu Cloud，即可使用 GitHub 账号同步，无需在此保存令牌。',
    Settings: '设置',
    'No GitHub account is linked to this workspace yet. Link one on GitHub, then return to this window.':
      '此工作区尚未关联 GitHub 账号。请在 GitHub 上关联一个，然后返回此窗口。',
    'Link a GitHub account': '关联 GitHub 账号',
    'Link another GitHub account': '关联其他 GitHub 账号',
    'GitHub account': 'GitHub 账号',
    'Choose an account': '选择账号',
    '{login} (needs reconnect)': '{login}（需要重新连接）',
    'Dagu Cloud cannot reach {login}. Reconnect it in {console}.':
      'Dagu Cloud 无法访问 {login}。请在 {console} 中重新连接。',
    'Loading repositories...': '正在加载仓库...',
    'No repository matches the filter.': '没有与筛选条件匹配的仓库。',
    Private: '私有',
    'Filter repositories': '筛选仓库',
    'Repositories of {login}': '{login} 的仓库',
    'Choose a GitHub account.': '请选择 GitHub 账号。',
    'Choose a repository.': '请选择仓库。',
    'The GitHub App reaches no repository of {login}.':
      'GitHub App 无法访问 {login} 的任何仓库。',
    'The GitHub App no longer reaches {repository}. Pick another one, or choose it again.':
      'GitHub App 已无法访问 {repository}。请选择其他仓库，或重新选择它。',
    'Repository source': '仓库来源',
    'Git URL': 'Git URL',
    'The saved settings reach the repository.': '已保存的设置可以访问该仓库。',
    'Synced {time}': '{time}已同步',
    'Repository URL': '仓库 URL',
    'More options': '更多选项',
    Connect: '连接',
    'Choose repositories on GitHub': '在 GitHub 上选择仓库',
    'Choose repositories in Dagu Console': '在 Dagu Console 中选择仓库',
  },
  ja: {
    'Loading the settings...': '設定を読み込んでいます...',
    'Git sync settings': 'Git 同期の設定',
    'Syncs DAGs and Wiki pages with a Git repository. A save takes effect at once, and credentials are stored encrypted.':
      'DAG と Wiki ページを Git リポジトリと同期します。保存するとすぐに反映され、認証情報は暗号化して保存されます。',
    'Syncs the DAGs and Wiki pages of {project} with a Git repository. A save takes effect at once, and credentials are stored encrypted.':
      '{project} の DAG と Wiki ページを Git リポジトリと同期します。保存するとすぐに反映され、認証情報は暗号化して保存されます。',
    'Enter the repository URL.': 'リポジトリの URL を入力してください。',
    'Enter a branch.': 'ブランチを入力してください。',
    'Enter a token to sync.': '同期するにはトークンを入力してください。',
    'Paste the private key to sync.':
      '同期するには秘密鍵を貼り付けてください。',
    'Enter a whole number of seconds from 1 to {max}, which is one year.':
      '1 から {max}（1 年）までの整数の秒数を入力してください。',
    'Sync with a Git repository': 'Git リポジトリと同期する',
    'Off keeps the settings and stops pulls and publishes.':
      'オフにすると、設定は残したまま、プルと公開を止めます。',
    'Folder in the repository': 'リポジトリ内のフォルダー',
    'Empty syncs the whole repository.': '空欄ならリポジトリ全体を同期します。',
    'Access token over HTTPS': 'HTTPS とアクセストークン',
    'SSH key': 'SSH 鍵',
    'SSH private key': 'SSH 秘密鍵',
    'Passphrase of the SSH key': 'SSH 鍵のパスフレーズ',
    Publishing: '公開',
    'Publish edits made in Dagu to the repository':
      'Dagu で行った編集をリポジトリに公開する',
    'Off makes the DAGs read-only here: they change only in the repository.':
      'オフにすると、DAG はここでは読み取り専用になり、リポジトリでのみ変更できます。',
    'Commit author name': 'コミット作成者の名前',
    'Commit author email': 'コミット作成者のメールアドレス',
    'Pull from the repository on a schedule': 'リポジトリから定期的にプルする',
    'Interval in seconds': '間隔（秒）',
    'Pull when the server starts': 'サーバーの起動時にプルする',
    'Node inventory file': 'ノードインベントリファイル',
    'Path from the repository root of a JSON file of node inventories that each pull applies. Empty leaves the inventories alone.':
      'リポジトリのルートからの、ノードインベントリの JSON ファイルのパスです。プルのたびに適用されます。空欄ならインベントリは変更しません。',
    'Removed when you save, unless you enter a new one.':
      '新しい値を入力しない限り、保存すると削除されます。',
    'Set. Leave it empty to keep it, or enter a new one.':
      '設定済みです。空欄のままなら保持し、新しい値を入力すると置き換えます。',
    'Keep it': '保持する',
    'Remove the stored {credential}': '保存済みの{credential}を削除',
    'The settings are saved, with a warning':
      '設定を保存しましたが、警告があります',
    'Git sync settings saved': 'Git 同期の設定を保存しました',
    'Git sync is off': 'Git 同期はオフです',
    'Git sync is off for {project}': '{project} の Git 同期はオフです',
    '{setting} in the server’s {file} or the {variables} environment variables set these settings. Change them there, or remove them to set them here.':
      'この設定はサーバーの {file} にある {setting}、または環境変数 {variables} で決まっています。そちらで変更するか、それらを削除すると、ここで設定できます。',
    '{setting} in the server’s {file} or the {variables} environment variables turn Git sync off. Turn it on there, or remove them to set it up here.':
      'サーバーの {file} にある {setting}、または環境変数 {variables} が Git 同期をオフにしています。そちらでオンにするか、それらを削除すると、ここで設定できます。',
    'Sync DAGs and Wiki pages with a Git repository, to pull changes from it and publish edits made here.':
      'DAG と Wiki ページを Git リポジトリと同期し、変更をプルしたり、ここでの編集を公開したりできます。',
    'An admin can sync DAGs and Wiki pages with a Git repository in the Git sync settings.':
      '管理者は、Git 同期の設定で、DAG と Wiki ページを Git リポジトリと同期できます。',
    'Set up Git sync': 'Git 同期を設定',
    'skill file': 'スキルファイル',
    'skill files': 'スキルファイル',
    skill: 'スキル',
    'Loading GitHub accounts...': 'GitHub アカウントを読み込んでいます...',
    'Connect this server to Dagu Cloud in {settings} to sync with a GitHub account without keeping a token here.':
      '{settings} でこのサーバーを Dagu Cloud に接続すると、ここにトークンを保存せずに GitHub アカウントで同期できます。',
    Settings: '設定',
    'No GitHub account is linked to this workspace yet. Link one on GitHub, then return to this window.':
      'このワークスペースにリンクされた GitHub アカウントはまだありません。GitHub でリンクしてから、このウィンドウに戻ってください。',
    'Link a GitHub account': 'GitHub アカウントをリンク',
    'Link another GitHub account': '別の GitHub アカウントをリンク',
    'GitHub account': 'GitHub アカウント',
    'Choose an account': 'アカウントを選択',
    '{login} (needs reconnect)': '{login}（再接続が必要）',
    'Dagu Cloud cannot reach {login}. Reconnect it in {console}.':
      'Dagu Cloud は {login} にアクセスできません。{console} で再接続してください。',
    'Loading repositories...': 'リポジトリを読み込んでいます...',
    'No repository matches the filter.':
      'フィルターに一致するリポジトリはありません。',
    Private: 'プライベート',
    'Filter repositories': 'リポジトリを絞り込む',
    'Repositories of {login}': '{login} のリポジトリ',
    'Choose a GitHub account.': 'GitHub アカウントを選択してください。',
    'Choose a repository.': 'リポジトリを選択してください。',
    'The GitHub App reaches no repository of {login}.':
      'GitHub App は {login} のリポジトリに一つもアクセスできません。',
    'The GitHub App no longer reaches {repository}. Pick another one, or choose it again.':
      'GitHub App は {repository} にアクセスできなくなりました。別のリポジトリを選ぶか、再度選択してください。',
    'Repository source': 'リポジトリの場所',
    'Git URL': 'Git URL',
    'The saved settings reach the repository.':
      '保存済みの設定でリポジトリにアクセスできます。',
    'Synced {time}': '{time}に同期',
    'Repository URL': 'リポジトリの URL',
    'More options': 'その他のオプション',
    Connect: '接続',
    'Choose repositories on GitHub': 'GitHub でリポジトリを選ぶ',
    'Choose repositories in Dagu Console': 'Dagu Console でリポジトリを選ぶ',
  },
  de: {
    'Loading the settings...': 'Einstellungen werden geladen …',
    'Git sync settings': 'Git-Sync-Einstellungen',
    'Syncs DAGs and Wiki pages with a Git repository. A save takes effect at once, and credentials are stored encrypted.':
      'Synchronisiert DAGs und Wiki-Seiten mit einem Git-Repository. Eine Speicherung wirkt sofort, und Zugangsdaten werden verschlüsselt gespeichert.',
    'Syncs the DAGs and Wiki pages of {project} with a Git repository. A save takes effect at once, and credentials are stored encrypted.':
      'Synchronisiert die DAGs und Wiki-Seiten von {project} mit einem Git-Repository. Eine Speicherung wirkt sofort, und Zugangsdaten werden verschlüsselt gespeichert.',
    'Enter the repository URL.': 'Geben Sie die URL des Repositorys ein.',
    'Enter a branch.': 'Geben Sie einen Branch ein.',
    'Enter a token to sync.':
      'Geben Sie für die Synchronisierung ein Token ein.',
    'Paste the private key to sync.':
      'Fügen Sie für die Synchronisierung den privaten Schlüssel ein.',
    'Enter a whole number of seconds from 1 to {max}, which is one year.':
      'Geben Sie eine ganze Zahl von Sekunden von 1 bis {max} ein, also bis zu einem Jahr.',
    'Sync with a Git repository': 'Mit einem Git-Repository synchronisieren',
    'Off keeps the settings and stops pulls and publishes.':
      'Aus behält die Einstellungen und beendet Pulls und Veröffentlichungen.',
    'Folder in the repository': 'Ordner im Repository',
    'Empty syncs the whole repository.':
      'Leer synchronisiert das ganze Repository.',
    'Access token over HTTPS': 'Zugriffstoken über HTTPS',
    'SSH key': 'SSH-Schlüssel',
    'SSH private key': 'Privater SSH-Schlüssel',
    'Passphrase of the SSH key': 'Passphrase des SSH-Schlüssels',
    Publishing: 'Veröffentlichen',
    'Publish edits made in Dagu to the repository':
      'In Dagu vorgenommene Änderungen im Repository veröffentlichen',
    'Off makes the DAGs read-only here: they change only in the repository.':
      'Aus macht die DAGs hier schreibgeschützt: Sie ändern sich nur im Repository.',
    'Commit author name': 'Name des Commit-Autors',
    'Commit author email': 'E-Mail des Commit-Autors',
    'Pull from the repository on a schedule':
      'Regelmäßig aus dem Repository pullen',
    'Interval in seconds': 'Intervall in Sekunden',
    'Pull when the server starts': 'Beim Start des Servers pullen',
    'Node inventory file': 'Datei der Knoteninventare',
    'Path from the repository root of a JSON file of node inventories that each pull applies. Empty leaves the inventories alone.':
      'Pfad ab dem Stamm des Repositorys zu einer JSON-Datei mit Knoteninventaren, die jeder Pull anwendet. Leer lässt die Inventare unverändert.',
    'Removed when you save, unless you enter a new one.':
      'Wird beim Speichern entfernt, außer Sie geben einen neuen Wert ein.',
    'Set. Leave it empty to keep it, or enter a new one.':
      'Gesetzt. Leer lassen, um es zu behalten, oder einen neuen Wert eingeben.',
    'Keep it': 'Behalten',
    'Remove the stored {credential}':
      'Gespeicherte Angabe „{credential}“ entfernen',
    'The settings are saved, with a warning':
      'Die Einstellungen sind gespeichert, mit einer Warnung',
    'Git sync settings saved': 'Git-Sync-Einstellungen gespeichert',
    'Git sync is off': 'Git-Sync ist aus',
    'Git sync is off for {project}': 'Git-Sync ist für {project} aus',
    '{setting} in the server’s {file} or the {variables} environment variables set these settings. Change them there, or remove them to set them here.':
      '{setting} in der {file} des Servers oder die Umgebungsvariablen {variables} legen diese Einstellungen fest. Ändern Sie sie dort, oder entfernen Sie sie, um sie hier festzulegen.',
    '{setting} in the server’s {file} or the {variables} environment variables turn Git sync off. Turn it on there, or remove them to set it up here.':
      '{setting} in der {file} des Servers oder die Umgebungsvariablen {variables} schalten Git-Sync aus. Schalten Sie es dort ein, oder entfernen Sie sie, um es hier einzurichten.',
    'Sync DAGs and Wiki pages with a Git repository, to pull changes from it and publish edits made here.':
      'Synchronisieren Sie DAGs und Wiki-Seiten mit einem Git-Repository, um Änderungen daraus zu pullen und hier vorgenommene Änderungen zu veröffentlichen.',
    'An admin can sync DAGs and Wiki pages with a Git repository in the Git sync settings.':
      'Ein Administrator kann DAGs und Wiki-Seiten in den Git-Sync-Einstellungen mit einem Git-Repository synchronisieren.',
    'Set up Git sync': 'Git-Sync einrichten',
    'skill file': 'Skill-Datei',
    'skill files': 'Skill-Dateien',
    skill: 'Skill',
    'Loading GitHub accounts...': 'GitHub-Konten werden geladen...',
    'Connect this server to Dagu Cloud in {settings} to sync with a GitHub account without keeping a token here.':
      'Verbinden Sie diesen Server unter {settings} mit Dagu Cloud, um mit einem GitHub-Konto zu synchronisieren, ohne hier ein Token zu speichern.',
    Settings: 'Einstellungen',
    'No GitHub account is linked to this workspace yet. Link one on GitHub, then return to this window.':
      'Mit diesem Workspace ist noch kein GitHub-Konto verknüpft. Verknüpfen Sie eines auf GitHub und kehren Sie dann zu diesem Fenster zurück.',
    'Link a GitHub account': 'GitHub-Konto verknüpfen',
    'Link another GitHub account': 'Weiteres GitHub-Konto verknüpfen',
    'GitHub account': 'GitHub-Konto',
    'Choose an account': 'Konto auswählen',
    '{login} (needs reconnect)': '{login} (erneute Verbindung nötig)',
    'Dagu Cloud cannot reach {login}. Reconnect it in {console}.':
      'Dagu Cloud erreicht {login} nicht. Verbinden Sie es in {console} erneut.',
    'Loading repositories...': 'Repositorys werden geladen...',
    'No repository matches the filter.':
      'Kein Repository entspricht dem Filter.',
    Private: 'Privat',
    'Filter repositories': 'Repositorys filtern',
    'Repositories of {login}': 'Repositorys von {login}',
    'Choose a GitHub account.': 'Wählen Sie ein GitHub-Konto aus.',
    'Choose a repository.': 'Wählen Sie ein Repository aus.',
    'The GitHub App reaches no repository of {login}.':
      'Die GitHub App erreicht kein Repository von {login}.',
    'The GitHub App no longer reaches {repository}. Pick another one, or choose it again.':
      'Die GitHub App erreicht {repository} nicht mehr. Wählen Sie ein anderes aus, oder wählen Sie es erneut aus.',
    'Repository source': 'Quelle des Repositorys',
    'Git URL': 'Git-URL',
    'The saved settings reach the repository.':
      'Die gespeicherten Einstellungen erreichen das Repository.',
    'Synced {time}': 'Synchronisiert {time}',
    'Repository URL': 'Repository-URL',
    'More options': 'Weitere Optionen',
    Connect: 'Verbinden',
    'Choose repositories on GitHub': 'Repositorys auf GitHub auswählen',
    'Choose repositories in Dagu Console':
      'Repositorys in Dagu Console auswählen',
  },
  fr: {
    'Loading the settings...': 'Chargement des réglages…',
    'Git sync settings': 'Réglages de synchronisation Git',
    'Syncs DAGs and Wiki pages with a Git repository. A save takes effect at once, and credentials are stored encrypted.':
      'Synchronise les DAG et les pages Wiki avec un dépôt Git. Un enregistrement prend effet immédiatement, et les identifiants sont stockés chiffrés.',
    'Syncs the DAGs and Wiki pages of {project} with a Git repository. A save takes effect at once, and credentials are stored encrypted.':
      'Synchronise les DAG et les pages Wiki de {project} avec un dépôt Git. Un enregistrement prend effet immédiatement, et les identifiants sont stockés chiffrés.',
    'Enter the repository URL.': 'Saisissez l’URL du dépôt.',
    'Enter a branch.': 'Saisissez une branche.',
    'Enter a token to sync.': 'Saisissez un jeton pour synchroniser.',
    'Paste the private key to sync.': 'Collez la clé privée pour synchroniser.',
    'Enter a whole number of seconds from 1 to {max}, which is one year.':
      'Saisissez un nombre entier de secondes de 1 à {max}, soit un an.',
    'Sync with a Git repository': 'Synchroniser avec un dépôt Git',
    'Off keeps the settings and stops pulls and publishes.':
      'Désactivée, la synchronisation garde les réglages et arrête les récupérations et les publications.',
    'Folder in the repository': 'Dossier du dépôt',
    'Empty syncs the whole repository.':
      'Vide, le dépôt entier est synchronisé.',
    'Access token over HTTPS': 'Jeton d’accès via HTTPS',
    'SSH key': 'Clé SSH',
    'SSH private key': 'Clé privée SSH',
    'Passphrase of the SSH key': 'Phrase secrète de la clé SSH',
    Publishing: 'Publication',
    'Publish edits made in Dagu to the repository':
      'Publier dans le dépôt les modifications faites dans Dagu',
    'Off makes the DAGs read-only here: they change only in the repository.':
      'Désactivée, les DAG sont en lecture seule ici\u00a0: ils ne changent que dans le dépôt.',
    'Commit author name': 'Nom de l’auteur des commits',
    'Commit author email': 'E-mail de l’auteur des commits',
    'Pull from the repository on a schedule':
      'Récupérer depuis le dépôt à intervalle régulier',
    'Interval in seconds': 'Intervalle en secondes',
    'Pull when the server starts': 'Récupérer au démarrage du serveur',
    'Node inventory file': 'Fichier d’inventaire des nœuds',
    'Path from the repository root of a JSON file of node inventories that each pull applies. Empty leaves the inventories alone.':
      'Chemin, depuis la racine du dépôt, d’un fichier JSON d’inventaires de nœuds que chaque récupération applique. Vide, les inventaires restent inchangés.',
    'Removed when you save, unless you enter a new one.':
      'Supprimé à l’enregistrement, sauf si vous saisissez une nouvelle valeur.',
    'Set. Leave it empty to keep it, or enter a new one.':
      'Défini. Laissez vide pour le garder, ou saisissez une nouvelle valeur.',
    'Keep it': 'Le garder',
    'Remove the stored {credential}':
      'Supprimer la valeur enregistrée de «\u00a0{credential}\u00a0»',
    'The settings are saved, with a warning':
      'Les réglages sont enregistrés, avec un avertissement',
    'Git sync settings saved': 'Réglages de synchronisation Git enregistrés',
    'Git sync is off': 'La synchronisation Git est désactivée',
    'Git sync is off for {project}':
      'La synchronisation Git est désactivée pour {project}',
    '{setting} in the server’s {file} or the {variables} environment variables set these settings. Change them there, or remove them to set them here.':
      '{setting} dans le fichier {file} du serveur ou les variables d’environnement {variables} définissent ces paramètres. Modifiez-les là-bas, ou retirez-les pour les définir ici.',
    '{setting} in the server’s {file} or the {variables} environment variables turn Git sync off. Turn it on there, or remove them to set it up here.':
      '{setting} dans le fichier {file} du serveur ou les variables d’environnement {variables} désactivent la synchronisation Git. Activez-la là-bas, ou retirez-les pour la configurer ici.',
    'Sync DAGs and Wiki pages with a Git repository, to pull changes from it and publish edits made here.':
      'Synchronisez les DAG et les pages Wiki avec un dépôt Git, pour en récupérer les changements et y publier les modifications faites ici.',
    'An admin can sync DAGs and Wiki pages with a Git repository in the Git sync settings.':
      'Un administrateur peut synchroniser les DAG et les pages Wiki avec un dépôt Git dans les réglages de synchronisation Git.',
    'Set up Git sync': 'Configurer la synchronisation Git',
    'skill file': 'fichier de compétence',
    'skill files': 'fichiers de compétence',
    skill: 'compétence',
    'Loading GitHub accounts...': 'Chargement des comptes GitHub…',
    'Connect this server to Dagu Cloud in {settings} to sync with a GitHub account without keeping a token here.':
      'Connectez ce serveur à Dagu Cloud dans {settings} pour synchroniser avec un compte GitHub sans conserver de jeton ici.',
    Settings: 'Réglages',
    'No GitHub account is linked to this workspace yet. Link one on GitHub, then return to this window.':
      'Aucun compte GitHub n’est encore lié à cet espace de travail. Liez-en un sur GitHub, puis revenez à cette fenêtre.',
    'Link a GitHub account': 'Lier un compte GitHub',
    'Link another GitHub account': 'Lier un autre compte GitHub',
    'GitHub account': 'Compte GitHub',
    'Choose an account': 'Choisir un compte',
    '{login} (needs reconnect)': '{login} (reconnexion requise)',
    'Dagu Cloud cannot reach {login}. Reconnect it in {console}.':
      'Dagu Cloud ne peut pas accéder à {login}. Reconnectez-le dans {console}.',
    'Loading repositories...': 'Chargement des dépôts…',
    'No repository matches the filter.': 'Aucun dépôt ne correspond au filtre.',
    Private: 'Privé',
    'Filter repositories': 'Filtrer les dépôts',
    'Repositories of {login}': 'Dépôts de {login}',
    'Choose a GitHub account.': 'Choisissez un compte GitHub.',
    'Choose a repository.': 'Choisissez un dépôt.',
    'The GitHub App reaches no repository of {login}.':
      'La GitHub App n’accède à aucun dépôt de {login}.',
    'The GitHub App no longer reaches {repository}. Pick another one, or choose it again.':
      'La GitHub App n’accède plus à {repository}. Choisissez-en un autre, ou sélectionnez-le à nouveau.',
    'Repository source': 'Source du dépôt',
    'Git URL': 'URL Git',
    'The saved settings reach the repository.':
      'Les réglages enregistrés accèdent au dépôt.',
    'Synced {time}': 'Synchronisé {time}',
    'Repository URL': 'URL du dépôt',
    'More options': 'Plus d’options',
    Connect: 'Connecter',
    'Choose repositories on GitHub': 'Choisir les dépôts sur GitHub',
    'Choose repositories in Dagu Console':
      'Choisir les dépôts dans Dagu Console',
  },
});
