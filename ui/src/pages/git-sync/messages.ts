// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { defineMessages } from '@/features/workflow-workspace/messages/define';

/** The static messages of the Files page and its Git sync settings. */
export const gitSyncMessages = defineMessages({
  en: {
    'Loading the settings...': 'Loading the settings...',
    'Git sync settings': 'Git sync settings',
    'Syncs DAGs and Wiki pages with a Git repository. A save takes effect at once, and credentials are stored encrypted.':
      'Syncs DAGs and Wiki pages with a Git repository. A save takes effect at once, and credentials are stored encrypted.',
    'Syncs the DAGs and Wiki pages of {namespace} with a Git repository. A save takes effect at once, and credentials are stored encrypted.':
      'Syncs the DAGs and Wiki pages of {namespace} with a Git repository. A save takes effect at once, and credentials are stored encrypted.',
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
    'Git sync is off for {namespace}': 'Git sync is off for {namespace}',
    '{setting} in the server’s {file} or the {variables} environment variables set these settings. Change them there, or remove them to set them here.':
      '{setting} in the server’s {file} or the {variables} environment variables set these settings. Change them there, or remove them to set them here.',
    '{setting} in the server’s {file} or the {variables} environment variables turn Git sync off. Turn it on there, or remove them to set it up here.':
      '{setting} in the server’s {file} or the {variables} environment variables turn Git sync off. Turn it on there, or remove them to set it up here.',
    'Sync DAGs and Wiki pages with a Git repository, to pull changes from it and publish edits made here.':
      'Sync DAGs and Wiki pages with a Git repository, to pull changes from it and publish edits made here.',
    'An admin can sync DAGs and Wiki pages with a Git repository in the Git sync settings.':
      'An admin can sync DAGs and Wiki pages with a Git repository in the Git sync settings.',
    'Set up Git sync': 'Set up Git sync',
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
    'All types': 'All types',
    Calendar: 'Calendar',
    Attachment: 'Attachment',
    'Skill file': 'Skill file',
    'Supporting file': 'Supporting file',
    Conflicts: 'Conflicts',
    'Changed here and in the repository': 'Changed here and in the repository',
    'Changed here since the last sync': 'Changed here since the last sync',
    'Not in the repository yet': 'Not in the repository yet',
    'Deleted here, still in the repository':
      'Deleted here, still in the repository',
    'Same as the repository': 'Same as the repository',
    'Filter files': 'Filter files',
    'File type': 'File type',
    'Select {item}': 'Select {item}',
    'Select all {section}': 'Select all {section}',
    'No files to sync yet': 'No files to sync yet',
    'DAGs and Wiki pages made here, and files pulled from the repository, show here.':
      'DAGs and Wiki pages made here, and files pulled from the repository, show here.',
    'No files match “{query}”': 'No files match “{query}”',
    'No files of this type': 'No files of this type',
    'Everything is in sync with {branch}':
      'Everything is in sync with {branch}',
    'Select a file to see how it differs from the repository.':
      'Select a file to see how it differs from the repository.',
    'How the file differs from the repository':
      'How the file differs from the repository',
    Pull: 'Pull',
    'Pull from {branch}': 'Pull from {branch}',
    'Pulls every {interval}': 'Pulls every {interval}',
    'The last sync failed': 'The last sync failed',
    'Switching to the folder {path}. Publishing, deleting and moving wait until a pull of it finishes.':
      'Switching to the folder {path}. Publishing, deleting and moving wait until a pull of it finishes.',
    'Some new files are not listed: Git sync stopped looking after too many folders. Add the folders that do not belong in Git to {gitignore}.':
      'Some new files are not listed: Git sync stopped looking after too many folders. Add the folders that do not belong in Git to {gitignore}.',
    'Some new files are not listed: Git sync stopped looking after too many files. Add the folders that do not belong in Git to {gitignore}.':
      'Some new files are not listed: Git sync stopped looking after too many files. Add the folders that do not belong in Git to {gitignore}.',
    '{files} have one name in Git sync, and a pull fails while the branch has more than one of them, so the new ones are not listed. Rename one of them.':
      '{files} have one name in Git sync, and a pull fails while the branch has more than one of them, so the new ones are not listed. Rename one of them.',
    'Not listed, since Git sync cannot read them: {paths}':
      'Not listed, since Git sync cannot read them: {paths}',
    'Publishing is off: this server pulls from the repository and changes nothing in it.':
      'Publishing is off: this server pulls from the repository and changes nothing in it.',
    'Turn on publishing': 'Turn on publishing',
    'Stop tracking': 'Stop tracking',
    Ignore: 'Ignore',
    'Ignore the folder {folder}': 'Ignore the folder {folder}',
    'Added {line} to .gitignore': 'Added {line} to .gitignore',
    '{path} is ignored already': '{path} is ignored already',
    'Could not add {line} to .gitignore': 'Could not add {line} to .gitignore',
    'The .gitignore is over 1 MiB or is not UTF-8 text. Add the line to it in the repository.':
      'The .gitignore is over 1 MiB or is not UTF-8 text. Add the line to it in the repository.',
    'Someone else kept changing the .gitignore. Try again.':
      'Someone else kept changing the .gitignore. Try again.',
    'Stop tracking all missing files': 'Stop tracking all missing files',
    'Stop tracking missing files': 'Stop tracking missing files',
    'Stopping...': 'Stopping...',
    'Delete all missing files from the repository':
      'Delete all missing files from the repository',
    'Delete from the repository': 'Delete from the repository',
    'Move or rename': 'Move or rename',
    'Publish mine': 'Publish mine',
    'Use the repository version': 'Use the repository version',
    'Discarded changes to {item}': 'Discarded changes to {item}',
    'Diff layout': 'Diff layout',
    'Side by side': 'Side by side',
    Inline: 'Inline',
    'Loading the file...': 'Loading the file...',
    'You do not have permission to read the base config.':
      'You do not have permission to read the base config.',
    'A new file can be read before it is published only by those who may edit DAGs.':
      'A new file can be read before it is published only by those who may edit DAGs.',
    'Changed here {time}': 'Changed here {time}',
    'Changed here {time}, from {commit} in the repository':
      'Changed here {time}, from {commit} in the repository',
    'Not in the repository yet. Publish it to add it.':
      'Not in the repository yet. Publish it to add it.',
    'Changed here and in the repository by {author} at {commit}':
      'Changed here and in the repository by {author} at {commit}',
    'Deleted here and changed in the repository by {author} at {commit}':
      'Deleted here and changed in the repository by {author} at {commit}',
    someone: 'someone',
    earlier: 'earlier',
    'Deleted here {time}. The repository still has it.':
      'Deleted here {time}. The repository still has it.',
    'Same as the repository at {commit}, synced {time}':
      'Same as the repository at {commit}, synced {time}',
    'Repository at {commit}': 'Repository at {commit}',
    'This server': 'This server',
    'Deleted in the repository.': 'Deleted in the repository.',
    'Show {count} unchanged line': 'Show {count} unchanged line',
    'Show {count} unchanged lines': 'Show {count} unchanged lines',
    'Commit message': 'Commit message',
    'Select files to publish': 'Select files to publish',
    'Publish {count} file to {branch}': 'Publish {count} file to {branch}',
    'Publish {count} files to {branch}': 'Publish {count} files to {branch}',
    'Deletes {file} from {branch}': 'Deletes {file} from {branch}',
    'Deletes {count} files from {branch}: {files}':
      'Deletes {count} files from {branch}: {files}',
    'Selection actions': 'Selection actions',
    'Delete {count} file from the repository…':
      'Delete {count} file from the repository…',
    'Delete {count} files from the repository…':
      'Delete {count} files from the repository…',
    'Update {items}': 'Update {items}',
    'Update {items} and {count} more': 'Update {items} and {count} more',
    'Commits the file to {branch} and pushes it.':
      'Commits the file to {branch} and pushes it.',
    'The repository changed this file too. Publishing replaces its version with the one here.':
      'The repository changed this file too. Publishing replaces its version with the one here.',
    'Replace and publish': 'Replace and publish',
    '{count} file selected': '{count} file selected',
    '{count} files selected': '{count} files selected',
    'Some files were not published': 'Some files were not published',
    Changes: 'Changes',
    Diff: 'Diff',
    'Add file': 'Add file',
    'A path in the DAG directory, such as scripts/load.sh. The file starts empty, and missing folders are made.':
      'A path in the DAG directory, such as scripts/load.sh. The file starts empty, and missing folders are made.',
    '{path} already exists.': '{path} already exists.',
    'Select a file to open it.': 'Select a file to open it.',
    'Empty folder': 'Empty folder',
    'The DAG directory is empty.': 'The DAG directory is empty.',
    'Open the Wiki page': 'Open the Wiki page',
    'Open the skill': 'Open the skill',
    'Open the calendar': 'Open the calendar',
    'Open the base config': 'Open the base config',
  },
  'zh-CN': {
    'Loading the settings...': '正在加载设置...',
    'Git sync settings': 'Git 同步设置',
    'Syncs DAGs and Wiki pages with a Git repository. A save takes effect at once, and credentials are stored encrypted.':
      '将 DAG 和 Wiki 页面与 Git 仓库同步。保存后立即生效，凭据会加密存储。',
    'Syncs the DAGs and Wiki pages of {namespace} with a Git repository. A save takes effect at once, and credentials are stored encrypted.':
      '将 {namespace} 的 DAG 和 Wiki 页面与 Git 仓库同步。保存后立即生效，凭据会加密存储。',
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
    'Git sync is off for {namespace}': '{namespace} 的 Git 同步已关闭',
    '{setting} in the server’s {file} or the {variables} environment variables set these settings. Change them there, or remove them to set them here.':
      '这些设置由服务器 {file} 中的 {setting} 或 {variables} 环境变量决定。请在那里修改，或删除它们，即可在此处设置。',
    '{setting} in the server’s {file} or the {variables} environment variables turn Git sync off. Turn it on there, or remove them to set it up here.':
      '服务器 {file} 中的 {setting} 或 {variables} 环境变量关闭了 Git 同步。请在那里开启，或删除它们，即可在此处设置。',
    'Sync DAGs and Wiki pages with a Git repository, to pull changes from it and publish edits made here.':
      '将 DAG 和 Wiki 页面与 Git 仓库同步，从中拉取更改，并发布在这里所做的编辑。',
    'An admin can sync DAGs and Wiki pages with a Git repository in the Git sync settings.':
      '管理员可以在 Git 同步设置中，将 DAG 和 Wiki 页面与 Git 仓库同步。',
    'Set up Git sync': '设置 Git 同步',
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
    'All types': '所有类型',
    Calendar: '业务日历',
    Attachment: '附件',
    'Skill file': '技能文件',
    'Supporting file': '支持文件',
    Conflicts: '冲突',
    'Changed here and in the repository': '此处和仓库中都有更改',
    'Changed here since the last sync': '自上次同步后在此处更改',
    'Not in the repository yet': '尚未在仓库中',
    'Deleted here, still in the repository': '已在此处删除，仓库中仍存在',
    'Same as the repository': '与仓库一致',
    'Filter files': '筛选文件',
    'File type': '文件类型',
    'Select {item}': '选择 {item}',
    'Select all {section}': '全选{section}',
    'No files to sync yet': '暂无可同步的文件',
    'DAGs and Wiki pages made here, and files pulled from the repository, show here.':
      '在此创建的 DAG 和 Wiki 页面，以及从仓库拉取的文件，会显示在这里。',
    'No files match “{query}”': '没有与“{query}”匹配的文件',
    'No files of this type': '没有此类型的文件',
    'Everything is in sync with {branch}': '已与 {branch} 完全同步',
    'Select a file to see how it differs from the repository.':
      '选择一个文件，查看它与仓库的差异。',
    'How the file differs from the repository': '文件与仓库的差异',
    Pull: '拉取',
    'Pull from {branch}': '从 {branch} 拉取',
    'Pulls every {interval}': '每 {interval} 拉取一次',
    'The last sync failed': '上次同步失败',
    'Switching to the folder {path}. Publishing, deleting and moving wait until a pull of it finishes.':
      '正在切换到文件夹 {path}。发布、删除和移动会等到该文件夹拉取完成后进行。',
    'Some new files are not listed: Git sync stopped looking after too many folders. Add the folders that do not belong in Git to {gitignore}.':
      '部分新文件未列出：文件夹过多，Git 同步已停止查找。请将不属于 Git 的文件夹添加到 {gitignore}。',
    'Some new files are not listed: Git sync stopped looking after too many files. Add the folders that do not belong in Git to {gitignore}.':
      '部分新文件未列出：文件过多，Git 同步已停止查找。请将不属于 Git 的文件夹添加到 {gitignore}。',
    '{files} have one name in Git sync, and a pull fails while the branch has more than one of them, so the new ones are not listed. Rename one of them.':
      '{files} 在 Git 同步中同名，分支中有多个同名文件时拉取会失败，因此新文件未列出。请重命名其中一个。',
    'Not listed, since Git sync cannot read them: {paths}':
      '未列出，因为 Git 同步无法读取：{paths}',
    'Publishing is off: this server pulls from the repository and changes nothing in it.':
      '发布已关闭：此服务器只从仓库拉取，不会更改仓库中的任何内容。',
    'Turn on publishing': '开启发布',
    'Stop tracking': '停止跟踪',
    Ignore: '忽略',
    'Ignore the folder {folder}': '忽略文件夹 {folder}',
    'Added {line} to .gitignore': '已将 {line} 添加到 .gitignore',
    '{path} is ignored already': '{path} 已被忽略',
    'Could not add {line} to .gitignore': '无法将 {line} 添加到 .gitignore',
    'The .gitignore is over 1 MiB or is not UTF-8 text. Add the line to it in the repository.':
      '.gitignore 超过 1 MiB 或不是 UTF-8 文本。请在仓库中向其添加这一行。',
    'Someone else kept changing the .gitignore. Try again.':
      '其他人一直在修改 .gitignore。请重试。',
    'Stop tracking all missing files': '停止跟踪所有缺失文件',
    'Stop tracking missing files': '停止跟踪缺失文件',
    'Stopping...': '正在停止...',
    'Delete all missing files from the repository': '从仓库中删除所有缺失文件',
    'Delete from the repository': '从仓库中删除',
    'Move or rename': '移动或重命名',
    'Publish mine': '发布我的版本',
    'Use the repository version': '使用仓库版本',
    'Discarded changes to {item}': '已放弃对 {item} 的更改',
    'Diff layout': '差异布局',
    'Side by side': '并排',
    Inline: '内联',
    'Loading the file...': '正在加载文件...',
    'You do not have permission to read the base config.':
      '你没有查看基础配置的权限。',
    'A new file can be read before it is published only by those who may edit DAGs.':
      '新文件发布前，只有可以编辑 DAG 的人才能查看其内容。',
    'Changed here {time}': '{time}在此处更改',
    'Changed here {time}, from {commit} in the repository':
      '{time}在此处更改，基于仓库中的 {commit}',
    'Not in the repository yet. Publish it to add it.':
      '尚未在仓库中。发布即可添加。',
    'Changed here and in the repository by {author} at {commit}':
      '此处已更改，仓库中也由 {author} 在 {commit} 更改',
    'Deleted here and changed in the repository by {author} at {commit}':
      '此处已删除，仓库中由 {author} 在 {commit} 更改',
    someone: '某人',
    earlier: '之前',
    'Deleted here {time}. The repository still has it.':
      '{time}已在此处删除。仓库中仍有该文件。',
    'Same as the repository at {commit}, synced {time}':
      '与仓库 {commit} 一致，{time}同步',
    'Repository at {commit}': '仓库 {commit}',
    'This server': '此服务器',
    'Deleted in the repository.': '已在仓库中删除。',
    'Show {count} unchanged line': '显示 {count} 行未更改的内容',
    'Show {count} unchanged lines': '显示 {count} 行未更改的内容',
    'Commit message': '提交信息',
    'Select files to publish': '选择要发布的文件',
    'Publish {count} file to {branch}': '发布 {count} 个文件到 {branch}',
    'Publish {count} files to {branch}': '发布 {count} 个文件到 {branch}',
    'Deletes {file} from {branch}': '从 {branch} 删除 {file}',
    'Deletes {count} files from {branch}: {files}':
      '从 {branch} 删除 {count} 个文件：{files}',
    'Selection actions': '所选项操作',
    'Delete {count} file from the repository…': '从仓库中删除 {count} 个文件…',
    'Delete {count} files from the repository…': '从仓库中删除 {count} 个文件…',
    'Update {items}': '更新 {items}',
    'Update {items} and {count} more': '更新 {items} 及另外 {count} 项',
    'Commits the file to {branch} and pushes it.':
      '将文件提交到 {branch} 并推送。',
    'The repository changed this file too. Publishing replaces its version with the one here.':
      '仓库中也更改了此文件。发布会用此处的版本替换仓库中的版本。',
    'Replace and publish': '替换并发布',
    '{count} file selected': '已选择 {count} 个文件',
    '{count} files selected': '已选择 {count} 个文件',
    'Some files were not published': '部分文件未发布',
    Changes: '更改',
    Diff: '差异',
    'Add file': '添加文件',
    'A path in the DAG directory, such as scripts/load.sh. The file starts empty, and missing folders are made.':
      'DAG 目录中的路径，例如 scripts/load.sh。文件创建时为空，缺少的文件夹会一并创建。',
    '{path} already exists.': '{path} 已存在。',
    'Select a file to open it.': '选择一个文件以打开它。',
    'Empty folder': '空文件夹',
    'The DAG directory is empty.': 'DAG 目录为空。',
    'Open the Wiki page': '打开 Wiki 页面',
    'Open the skill': '打开技能',
    'Open the calendar': '打开业务日历',
    'Open the base config': '打开基础配置',
  },
  ja: {
    'Loading the settings...': '設定を読み込んでいます...',
    'Git sync settings': 'Git 同期の設定',
    'Syncs DAGs and Wiki pages with a Git repository. A save takes effect at once, and credentials are stored encrypted.':
      'DAG と Wiki ページを Git リポジトリと同期します。保存するとすぐに反映され、認証情報は暗号化して保存されます。',
    'Syncs the DAGs and Wiki pages of {namespace} with a Git repository. A save takes effect at once, and credentials are stored encrypted.':
      '{namespace} の DAG と Wiki ページを Git リポジトリと同期します。保存するとすぐに反映され、認証情報は暗号化して保存されます。',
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
    'Git sync is off for {namespace}': '{namespace} の Git 同期はオフです',
    '{setting} in the server’s {file} or the {variables} environment variables set these settings. Change them there, or remove them to set them here.':
      'この設定はサーバーの {file} にある {setting}、または環境変数 {variables} で決まっています。そちらで変更するか、それらを削除すると、ここで設定できます。',
    '{setting} in the server’s {file} or the {variables} environment variables turn Git sync off. Turn it on there, or remove them to set it up here.':
      'サーバーの {file} にある {setting}、または環境変数 {variables} が Git 同期をオフにしています。そちらでオンにするか、それらを削除すると、ここで設定できます。',
    'Sync DAGs and Wiki pages with a Git repository, to pull changes from it and publish edits made here.':
      'DAG と Wiki ページを Git リポジトリと同期し、変更をプルしたり、ここでの編集を公開したりできます。',
    'An admin can sync DAGs and Wiki pages with a Git repository in the Git sync settings.':
      '管理者は、Git 同期の設定で、DAG と Wiki ページを Git リポジトリと同期できます。',
    'Set up Git sync': 'Git 同期を設定',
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
    'All types': 'すべての種類',
    Calendar: '営業日カレンダー',
    Attachment: '添付ファイル',
    'Skill file': 'スキルファイル',
    'Supporting file': '補助ファイル',
    Conflicts: '競合',
    'Changed here and in the repository':
      'ここでもリポジトリでも変更されています',
    'Changed here since the last sync': '前回の同期以降にここで変更されました',
    'Not in the repository yet': 'まだリポジトリにありません',
    'Deleted here, still in the repository':
      'ここでは削除済み、リポジトリには残っています',
    'Same as the repository': 'リポジトリと同じ',
    'Filter files': 'ファイルを絞り込む',
    'File type': 'ファイルの種類',
    'Select {item}': '{item} を選択',
    'Select all {section}': '{section}をすべて選択',
    'No files to sync yet': '同期するファイルはまだありません',
    'DAGs and Wiki pages made here, and files pulled from the repository, show here.':
      'ここで作成した DAG と Wiki ページ、リポジトリからプルしたファイルがここに表示されます。',
    'No files match “{query}”': '「{query}」に一致するファイルはありません',
    'No files of this type': 'この種類のファイルはありません',
    'Everything is in sync with {branch}': 'すべて {branch} と同期しています',
    'Select a file to see how it differs from the repository.':
      'ファイルを選択すると、リポジトリとの差分が表示されます。',
    'How the file differs from the repository': 'ファイルとリポジトリの差分',
    Pull: 'プル',
    'Pull from {branch}': '{branch} からプル',
    'Pulls every {interval}': '{interval}ごとにプル',
    'The last sync failed': '前回の同期に失敗しました',
    'Switching to the folder {path}. Publishing, deleting and moving wait until a pull of it finishes.':
      'フォルダー {path} に切り替えています。公開、削除、移動は、そのプルが終わるまで待機します。',
    'Some new files are not listed: Git sync stopped looking after too many folders. Add the folders that do not belong in Git to {gitignore}.':
      '一部の新しいファイルは一覧にありません。フォルダーが多すぎるため、Git 同期は探すのをやめました。Git に入れないフォルダーを {gitignore} に追加してください。',
    'Some new files are not listed: Git sync stopped looking after too many files. Add the folders that do not belong in Git to {gitignore}.':
      '一部の新しいファイルは一覧にありません。ファイルが多すぎるため、Git 同期は探すのをやめました。Git に入れないフォルダーを {gitignore} に追加してください。',
    '{files} have one name in Git sync, and a pull fails while the branch has more than one of them, so the new ones are not listed. Rename one of them.':
      '{files} は Git 同期で同じ名前になり、ブランチにそのうち 2 つ以上があるとプルが失敗するため、新しいファイルは一覧にありません。どれかの名前を変えてください。',
    'Not listed, since Git sync cannot read them: {paths}':
      'Git 同期が読めないため、一覧にありません: {paths}',
    'Publishing is off: this server pulls from the repository and changes nothing in it.':
      '公開はオフです。このサーバーはリポジトリからプルするだけで、リポジトリを変更しません。',
    'Turn on publishing': '公開をオンにする',
    'Stop tracking': '追跡を停止',
    Ignore: '無視',
    'Ignore the folder {folder}': 'フォルダー {folder} を無視',
    'Added {line} to .gitignore': '.gitignore に {line} を追加しました',
    '{path} is ignored already': '{path} はすでに無視されています',
    'Could not add {line} to .gitignore':
      '.gitignore に {line} を追加できませんでした',
    'The .gitignore is over 1 MiB or is not UTF-8 text. Add the line to it in the repository.':
      '.gitignore が 1 MiB を超えているか、UTF-8 のテキストではありません。リポジトリでこの行を追加してください。',
    'Someone else kept changing the .gitignore. Try again.':
      '他のユーザーが .gitignore を変更し続けています。もう一度お試しください。',
    'Stop tracking all missing files':
      '欠落しているすべてのファイルの追跡を停止',
    'Stop tracking missing files': '欠落ファイルの追跡を停止',
    'Stopping...': '停止中...',
    'Delete all missing files from the repository':
      '欠落しているすべてのファイルをリポジトリから削除',
    'Delete from the repository': 'リポジトリから削除',
    'Move or rename': '移動または名前を変更',
    'Publish mine': '自分の版を公開',
    'Use the repository version': 'リポジトリの版を使う',
    'Discarded changes to {item}': '{item} の変更を破棄しました',
    'Diff layout': '差分の表示形式',
    'Side by side': '横並び',
    Inline: 'インライン',
    'Loading the file...': 'ファイルを読み込み中...',
    'You do not have permission to read the base config.':
      'ベース設定を見る権限がありません。',
    'A new file can be read before it is published only by those who may edit DAGs.':
      '新しいファイルは、公開されるまで DAG を編集できる人だけが読めます。',
    'Changed here {time}': '{time}にここで変更',
    'Changed here {time}, from {commit} in the repository':
      '{time}にここで変更（リポジトリの {commit} から）',
    'Not in the repository yet. Publish it to add it.':
      'まだリポジトリにありません。公開すると追加されます。',
    'Changed here and in the repository by {author} at {commit}':
      'ここで変更され、リポジトリでも {author} が {commit} で変更しました',
    'Deleted here and changed in the repository by {author} at {commit}':
      'ここで削除され、リポジトリでは {author} が {commit} で変更しました',
    someone: '誰か',
    earlier: '以前',
    'Deleted here {time}. The repository still has it.':
      '{time}にここで削除されました。リポジトリにはまだあります。',
    'Same as the repository at {commit}, synced {time}':
      'リポジトリの {commit} と同じ、{time}に同期',
    'Repository at {commit}': 'リポジトリ ({commit})',
    'This server': 'このサーバー',
    'Deleted in the repository.': 'リポジトリで削除されました。',
    'Show {count} unchanged line': '変更のない {count} 行を表示',
    'Show {count} unchanged lines': '変更のない {count} 行を表示',
    'Commit message': 'コミットメッセージ',
    'Select files to publish': '公開するファイルを選択',
    'Publish {count} file to {branch}':
      '{count} 件のファイルを {branch} に公開',
    'Publish {count} files to {branch}':
      '{count} 件のファイルを {branch} に公開',
    'Deletes {file} from {branch}': '{branch} から {file} を削除します',
    'Deletes {count} files from {branch}: {files}':
      '{branch} から {count} 件のファイルを削除します: {files}',
    'Selection actions': '選択項目の操作',
    'Delete {count} file from the repository…':
      '{count} 件のファイルをリポジトリから削除…',
    'Delete {count} files from the repository…':
      '{count} 件のファイルをリポジトリから削除…',
    'Update {items}': '{items} を更新',
    'Update {items} and {count} more': '{items} ほか {count} 件を更新',
    'Commits the file to {branch} and pushes it.':
      'ファイルを {branch} にコミットしてプッシュします。',
    'The repository changed this file too. Publishing replaces its version with the one here.':
      'リポジトリでもこのファイルが変更されています。公開すると、リポジトリの版がここの版に置き換わります。',
    'Replace and publish': '置き換えて公開',
    '{count} file selected': '{count} 件のファイルを選択中',
    '{count} files selected': '{count} 件のファイルを選択中',
    'Some files were not published': '一部のファイルを公開できませんでした',
    Changes: '変更',
    Diff: '差分',
    'Add file': 'ファイルを追加',
    'A path in the DAG directory, such as scripts/load.sh. The file starts empty, and missing folders are made.':
      'DAG ディレクトリ内のパスです（例: scripts/load.sh）。ファイルは空の状態で作られ、ないフォルダーも作られます。',
    '{path} already exists.': '{path} はすでに存在します。',
    'Select a file to open it.': 'ファイルを選択すると開きます。',
    'Empty folder': '空のフォルダー',
    'The DAG directory is empty.': 'DAG ディレクトリは空です。',
    'Open the Wiki page': 'Wiki ページを開く',
    'Open the skill': 'スキルを開く',
    'Open the calendar': '営業日カレンダーを開く',
    'Open the base config': 'ベース設定を開く',
  },
  de: {
    'Loading the settings...': 'Einstellungen werden geladen …',
    'Git sync settings': 'Git-Sync-Einstellungen',
    'Syncs DAGs and Wiki pages with a Git repository. A save takes effect at once, and credentials are stored encrypted.':
      'Synchronisiert DAGs und Wiki-Seiten mit einem Git-Repository. Eine Speicherung wirkt sofort, und Zugangsdaten werden verschlüsselt gespeichert.',
    'Syncs the DAGs and Wiki pages of {namespace} with a Git repository. A save takes effect at once, and credentials are stored encrypted.':
      'Synchronisiert die DAGs und Wiki-Seiten von {namespace} mit einem Git-Repository. Eine Speicherung wirkt sofort, und Zugangsdaten werden verschlüsselt gespeichert.',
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
    'Git sync is off for {namespace}': 'Git-Sync ist für {namespace} aus',
    '{setting} in the server’s {file} or the {variables} environment variables set these settings. Change them there, or remove them to set them here.':
      '{setting} in der {file} des Servers oder die Umgebungsvariablen {variables} legen diese Einstellungen fest. Ändern Sie sie dort, oder entfernen Sie sie, um sie hier festzulegen.',
    '{setting} in the server’s {file} or the {variables} environment variables turn Git sync off. Turn it on there, or remove them to set it up here.':
      '{setting} in der {file} des Servers oder die Umgebungsvariablen {variables} schalten Git-Sync aus. Schalten Sie es dort ein, oder entfernen Sie sie, um es hier einzurichten.',
    'Sync DAGs and Wiki pages with a Git repository, to pull changes from it and publish edits made here.':
      'Synchronisieren Sie DAGs und Wiki-Seiten mit einem Git-Repository, um Änderungen daraus zu pullen und hier vorgenommene Änderungen zu veröffentlichen.',
    'An admin can sync DAGs and Wiki pages with a Git repository in the Git sync settings.':
      'Ein Administrator kann DAGs und Wiki-Seiten in den Git-Sync-Einstellungen mit einem Git-Repository synchronisieren.',
    'Set up Git sync': 'Git-Sync einrichten',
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
    'All types': 'Alle Typen',
    Calendar: 'Kalender',
    Attachment: 'Anhang',
    'Skill file': 'Skill-Datei',
    'Supporting file': 'Zusatzdatei',
    Conflicts: 'Konflikte',
    'Changed here and in the repository': 'Hier und im Repository geändert',
    'Changed here since the last sync':
      'Seit dem letzten Abgleich hier geändert',
    'Not in the repository yet': 'Noch nicht im Repository',
    'Deleted here, still in the repository':
      'Hier gelöscht, im Repository noch vorhanden',
    'Same as the repository': 'Wie im Repository',
    'Filter files': 'Dateien filtern',
    'File type': 'Dateityp',
    'Select {item}': '{item} auswählen',
    'Select all {section}': '{section}: alle auswählen',
    'No files to sync yet': 'Noch keine Dateien zum Abgleichen',
    'DAGs and Wiki pages made here, and files pulled from the repository, show here.':
      'Hier erstellte DAGs und Wiki-Seiten sowie aus dem Repository gepullte Dateien erscheinen hier.',
    'No files match “{query}”': 'Keine Datei passt zu „{query}“',
    'No files of this type': 'Keine Dateien dieses Typs',
    'Everything is in sync with {branch}': 'Alles ist mit {branch} abgeglichen',
    'Select a file to see how it differs from the repository.':
      'Wählen Sie eine Datei, um ihre Unterschiede zum Repository zu sehen.',
    'How the file differs from the repository':
      'Unterschiede der Datei zum Repository',
    Pull: 'Pullen',
    'Pull from {branch}': 'Aus {branch} pullen',
    'Pulls every {interval}': 'Pullt alle {interval}',
    'The last sync failed': 'Der letzte Abgleich ist fehlgeschlagen',
    'Switching to the folder {path}. Publishing, deleting and moving wait until a pull of it finishes.':
      'Wechsel zum Ordner {path}. Veröffentlichen, Löschen und Verschieben warten, bis ein Pull davon abgeschlossen ist.',
    'Some new files are not listed: Git sync stopped looking after too many folders. Add the folders that do not belong in Git to {gitignore}.':
      'Einige neue Dateien fehlen in der Liste: Git-Sync hat nach zu vielen Ordnern aufgehört zu suchen. Fügen Sie die Ordner, die nicht in Git gehören, zu {gitignore} hinzu.',
    'Some new files are not listed: Git sync stopped looking after too many files. Add the folders that do not belong in Git to {gitignore}.':
      'Einige neue Dateien fehlen in der Liste: Git-Sync hat nach zu vielen Dateien aufgehört zu suchen. Fügen Sie die Ordner, die nicht in Git gehören, zu {gitignore} hinzu.',
    '{files} have one name in Git sync, and a pull fails while the branch has more than one of them, so the new ones are not listed. Rename one of them.':
      '{files} haben in Git-Sync einen Namen, und ein Pull scheitert, solange der Branch mehr als eine davon hat. Daher fehlen die neuen in der Liste. Benennen Sie eine davon um.',
    'Not listed, since Git sync cannot read them: {paths}':
      'Nicht in der Liste, da Git-Sync sie nicht lesen kann: {paths}',
    'Publishing is off: this server pulls from the repository and changes nothing in it.':
      'Veröffentlichen ist aus: Dieser Server pullt aus dem Repository und ändert darin nichts.',
    'Turn on publishing': 'Veröffentlichen einschalten',
    'Stop tracking': 'Nicht mehr verfolgen',
    Ignore: 'Ignorieren',
    'Ignore the folder {folder}': 'Ordner {folder} ignorieren',
    'Added {line} to .gitignore': '{line} zu .gitignore hinzugefügt',
    '{path} is ignored already': '{path} wird bereits ignoriert',
    'Could not add {line} to .gitignore':
      '{line} konnte nicht zu .gitignore hinzugefügt werden',
    'The .gitignore is over 1 MiB or is not UTF-8 text. Add the line to it in the repository.':
      'Die .gitignore ist größer als 1 MiB oder kein UTF-8-Text. Fügen Sie die Zeile im Repository hinzu.',
    'Someone else kept changing the .gitignore. Try again.':
      'Jemand anderes hat die .gitignore immer wieder geändert. Versuchen Sie es erneut.',
    'Stop tracking all missing files':
      'Alle fehlenden Dateien nicht mehr verfolgen',
    'Stop tracking missing files': 'Fehlende Dateien nicht mehr verfolgen',
    'Stopping...': 'Wird beendet …',
    'Delete all missing files from the repository':
      'Alle fehlenden Dateien aus dem Repository löschen',
    'Delete from the repository': 'Aus dem Repository löschen',
    'Move or rename': 'Verschieben oder umbenennen',
    'Publish mine': 'Meine Version veröffentlichen',
    'Use the repository version': 'Version aus dem Repository verwenden',
    'Discarded changes to {item}': 'Änderungen an {item} verworfen',
    'Diff layout': 'Diff-Ansicht',
    'Side by side': 'Nebeneinander',
    Inline: 'Untereinander',
    'Loading the file...': 'Datei wird geladen …',
    'You do not have permission to read the base config.':
      'Sie haben keine Berechtigung, die Grundkonfiguration zu lesen.',
    'A new file can be read before it is published only by those who may edit DAGs.':
      'Eine neue Datei können vor ihrer Veröffentlichung nur diejenigen lesen, die DAGs bearbeiten dürfen.',
    'Changed here {time}': 'Hier {time} geändert',
    'Changed here {time}, from {commit} in the repository':
      'Hier {time} geändert, ausgehend von {commit} im Repository',
    'Not in the repository yet. Publish it to add it.':
      'Noch nicht im Repository. Veröffentlichen fügt die Datei hinzu.',
    'Changed here and in the repository by {author} at {commit}':
      'Hier geändert und im Repository von {author} in {commit}',
    'Deleted here and changed in the repository by {author} at {commit}':
      'Hier gelöscht und im Repository von {author} in {commit} geändert',
    someone: 'jemandem',
    earlier: 'früher',
    'Deleted here {time}. The repository still has it.':
      'Hier {time} gelöscht. Das Repository hat die Datei noch.',
    'Same as the repository at {commit}, synced {time}':
      'Wie im Repository bei {commit}, {time} abgeglichen',
    'Repository at {commit}': 'Repository bei {commit}',
    'This server': 'Dieser Server',
    'Deleted in the repository.': 'Im Repository gelöscht.',
    'Show {count} unchanged line': '{count} unveränderte Zeile anzeigen',
    'Show {count} unchanged lines': '{count} unveränderte Zeilen anzeigen',
    'Commit message': 'Commit-Nachricht',
    'Select files to publish': 'Dateien zum Veröffentlichen auswählen',
    'Publish {count} file to {branch}':
      '{count} Datei in {branch} veröffentlichen',
    'Publish {count} files to {branch}':
      '{count} Dateien in {branch} veröffentlichen',
    'Deletes {file} from {branch}': 'Löscht {file} aus {branch}',
    'Deletes {count} files from {branch}: {files}':
      'Löscht {count} Dateien aus {branch}: {files}',
    'Selection actions': 'Aktionen für die Auswahl',
    'Delete {count} file from the repository…':
      '{count} Datei aus dem Repository löschen …',
    'Delete {count} files from the repository…':
      '{count} Dateien aus dem Repository löschen …',
    'Update {items}': '{items} aktualisieren',
    'Update {items} and {count} more':
      '{items} und {count} weitere aktualisieren',
    'Commits the file to {branch} and pushes it.':
      'Committet die Datei in {branch} und pusht sie.',
    'The repository changed this file too. Publishing replaces its version with the one here.':
      'Das Repository hat diese Datei ebenfalls geändert. Veröffentlichen ersetzt dessen Version durch die von hier.',
    'Replace and publish': 'Ersetzen und veröffentlichen',
    '{count} file selected': '{count} Datei ausgewählt',
    '{count} files selected': '{count} Dateien ausgewählt',
    'Some files were not published':
      'Einige Dateien wurden nicht veröffentlicht',
    Changes: 'Änderungen',
    Diff: 'Unterschiede',
    'Add file': 'Datei hinzufügen',
    'A path in the DAG directory, such as scripts/load.sh. The file starts empty, and missing folders are made.':
      'Ein Pfad im DAG-Verzeichnis, etwa scripts/load.sh. Die Datei ist zuerst leer, und fehlende Ordner werden angelegt.',
    '{path} already exists.': '{path} existiert bereits.',
    'Select a file to open it.': 'Wähle eine Datei, um sie zu öffnen.',
    'Empty folder': 'Leerer Ordner',
    'The DAG directory is empty.': 'Das DAG-Verzeichnis ist leer.',
    'Open the Wiki page': 'Wiki-Seite öffnen',
    'Open the skill': 'Skill öffnen',
    'Open the calendar': 'Kalender öffnen',
    'Open the base config': 'Grundkonfiguration öffnen',
  },
  fr: {
    'Loading the settings...': 'Chargement des réglages…',
    'Git sync settings': 'Réglages de synchronisation Git',
    'Syncs DAGs and Wiki pages with a Git repository. A save takes effect at once, and credentials are stored encrypted.':
      'Synchronise les DAG et les pages Wiki avec un dépôt Git. Un enregistrement prend effet immédiatement, et les identifiants sont stockés chiffrés.',
    'Syncs the DAGs and Wiki pages of {namespace} with a Git repository. A save takes effect at once, and credentials are stored encrypted.':
      'Synchronise les DAG et les pages Wiki de {namespace} avec un dépôt Git. Un enregistrement prend effet immédiatement, et les identifiants sont stockés chiffrés.',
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
    'Git sync is off for {namespace}':
      'La synchronisation Git est désactivée pour {namespace}',
    '{setting} in the server’s {file} or the {variables} environment variables set these settings. Change them there, or remove them to set them here.':
      '{setting} dans le fichier {file} du serveur ou les variables d’environnement {variables} définissent ces paramètres. Modifiez-les là-bas, ou retirez-les pour les définir ici.',
    '{setting} in the server’s {file} or the {variables} environment variables turn Git sync off. Turn it on there, or remove them to set it up here.':
      '{setting} dans le fichier {file} du serveur ou les variables d’environnement {variables} désactivent la synchronisation Git. Activez-la là-bas, ou retirez-les pour la configurer ici.',
    'Sync DAGs and Wiki pages with a Git repository, to pull changes from it and publish edits made here.':
      'Synchronisez les DAG et les pages Wiki avec un dépôt Git, pour en récupérer les changements et y publier les modifications faites ici.',
    'An admin can sync DAGs and Wiki pages with a Git repository in the Git sync settings.':
      'Un administrateur peut synchroniser les DAG et les pages Wiki avec un dépôt Git dans les réglages de synchronisation Git.',
    'Set up Git sync': 'Configurer la synchronisation Git',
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
    'All types': 'Tous les types',
    Calendar: 'Calendrier',
    Attachment: 'Pièce jointe',
    'Skill file': 'Fichier de compétence',
    'Supporting file': 'Fichier annexe',
    Conflicts: 'Conflits',
    'Changed here and in the repository': 'Modifié ici et dans le dépôt',
    'Changed here since the last sync':
      'Modifié ici depuis la dernière synchronisation',
    'Not in the repository yet': 'Pas encore dans le dépôt',
    'Deleted here, still in the repository':
      'Supprimé ici, toujours dans le dépôt',
    'Same as the repository': 'Identique au dépôt',
    'Filter files': 'Filtrer les fichiers',
    'File type': 'Type de fichier',
    'Select {item}': 'Sélectionner {item}',
    'Select all {section}': 'Tout sélectionner\u00a0: {section}',
    'No files to sync yet': 'Aucun fichier à synchroniser pour l’instant',
    'DAGs and Wiki pages made here, and files pulled from the repository, show here.':
      'Les DAG et les pages Wiki créés ici, ainsi que les fichiers récupérés du dépôt, s’affichent ici.',
    'No files match “{query}”':
      'Aucun fichier ne correspond à «\u00a0{query}\u00a0»',
    'No files of this type': 'Aucun fichier de ce type',
    'Everything is in sync with {branch}': 'Tout est synchronisé avec {branch}',
    'Select a file to see how it differs from the repository.':
      'Sélectionnez un fichier pour voir ses différences avec le dépôt.',
    'How the file differs from the repository':
      'Différences du fichier avec le dépôt',
    Pull: 'Récupérer',
    'Pull from {branch}': 'Récupérer depuis {branch}',
    'Pulls every {interval}': 'Intervalle de récupération\u00a0: {interval}',
    'The last sync failed': 'La dernière synchronisation a échoué',
    'Switching to the folder {path}. Publishing, deleting and moving wait until a pull of it finishes.':
      'Passage au dossier {path}. Les publications, suppressions et déplacements attendent la fin de sa récupération.',
    'Some new files are not listed: Git sync stopped looking after too many folders. Add the folders that do not belong in Git to {gitignore}.':
      'Certains nouveaux fichiers ne sont pas listés\u00a0: la synchronisation Git a cessé de chercher après trop de dossiers. Ajoutez à {gitignore} les dossiers qui n’ont pas leur place dans Git.',
    'Some new files are not listed: Git sync stopped looking after too many files. Add the folders that do not belong in Git to {gitignore}.':
      'Certains nouveaux fichiers ne sont pas listés\u00a0: la synchronisation Git a cessé de chercher après trop de fichiers. Ajoutez à {gitignore} les dossiers qui n’ont pas leur place dans Git.',
    '{files} have one name in Git sync, and a pull fails while the branch has more than one of them, so the new ones are not listed. Rename one of them.':
      '{files} portent un même nom dans la synchronisation Git, et une récupération échoue tant que la branche en a plusieurs\u00a0: les nouveaux ne sont donc pas listés. Renommez l’un d’eux.',
    'Not listed, since Git sync cannot read them: {paths}':
      'Non listés, car la synchronisation Git ne peut pas les lire\u00a0: {paths}',
    'Publishing is off: this server pulls from the repository and changes nothing in it.':
      'Publication désactivée\u00a0: ce serveur récupère depuis le dépôt et n’y modifie rien.',
    'Turn on publishing': 'Activer la publication',
    'Stop tracking': 'Ne plus suivre',
    Ignore: 'Ignorer',
    'Ignore the folder {folder}': 'Ignorer le dossier {folder}',
    'Added {line} to .gitignore': '{line} ajouté à .gitignore',
    '{path} is ignored already': '{path} est déjà ignoré',
    'Could not add {line} to .gitignore':
      'Impossible d’ajouter {line} à .gitignore',
    'The .gitignore is over 1 MiB or is not UTF-8 text. Add the line to it in the repository.':
      'Le .gitignore dépasse 1 Mio ou n’est pas du texte UTF-8. Ajoutez la ligne dans le dépôt.',
    'Someone else kept changing the .gitignore. Try again.':
      'Quelqu’un d’autre a modifié le .gitignore à plusieurs reprises. Réessayez.',
    'Stop tracking all missing files':
      'Ne plus suivre tous les fichiers manquants',
    'Stop tracking missing files': 'Ne plus suivre les fichiers manquants',
    'Stopping...': 'Arrêt…',
    'Delete all missing files from the repository':
      'Supprimer du dépôt tous les fichiers manquants',
    'Delete from the repository': 'Supprimer du dépôt',
    'Move or rename': 'Déplacer ou renommer',
    'Publish mine': 'Publier ma version',
    'Use the repository version': 'Utiliser la version du dépôt',
    'Discarded changes to {item}': 'Modifications de {item} abandonnées',
    'Diff layout': 'Disposition du diff',
    'Side by side': 'Côte à côte',
    Inline: 'Unifié',
    'Loading the file...': 'Chargement du fichier…',
    'You do not have permission to read the base config.':
      'Vous n’avez pas l’autorisation de lire la configuration de base.',
    'A new file can be read before it is published only by those who may edit DAGs.':
      'Avant sa publication, un nouveau fichier ne peut être lu que par les personnes autorisées à modifier les DAG.',
    'Changed here {time}': 'Modifié ici {time}',
    'Changed here {time}, from {commit} in the repository':
      'Modifié ici {time}, à partir de {commit} du dépôt',
    'Not in the repository yet. Publish it to add it.':
      'Pas encore dans le dépôt. Publiez-le pour l’ajouter.',
    'Changed here and in the repository by {author} at {commit}':
      'Modifié ici, et dans le dépôt par {author} dans {commit}',
    'Deleted here and changed in the repository by {author} at {commit}':
      'Supprimé ici, et modifié dans le dépôt par {author} dans {commit}',
    someone: 'quelqu’un',
    earlier: 'plus tôt',
    'Deleted here {time}. The repository still has it.':
      'Supprimé ici {time}. Le dépôt l’a toujours.',
    'Same as the repository at {commit}, synced {time}':
      'Identique au dépôt à {commit}, synchronisé {time}',
    'Repository at {commit}': 'Dépôt à {commit}',
    'This server': 'Ce serveur',
    'Deleted in the repository.': 'Supprimé dans le dépôt.',
    'Show {count} unchanged line': 'Afficher {count} ligne inchangée',
    'Show {count} unchanged lines': 'Afficher {count} lignes inchangées',
    'Commit message': 'Message de commit',
    'Select files to publish': 'Sélectionnez les fichiers à publier',
    'Publish {count} file to {branch}': 'Publier {count} fichier sur {branch}',
    'Publish {count} files to {branch}':
      'Publier {count} fichiers sur {branch}',
    'Deletes {file} from {branch}': 'Supprime {file} de {branch}',
    'Deletes {count} files from {branch}: {files}':
      'Supprime {count} fichiers de {branch} : {files}',
    'Selection actions': 'Actions sur la sélection',
    'Delete {count} file from the repository…':
      'Supprimer {count} fichier du dépôt…',
    'Delete {count} files from the repository…':
      'Supprimer {count} fichiers du dépôt…',
    'Update {items}': 'Mise à jour de {items}',
    'Update {items} and {count} more':
      'Mise à jour de {items} et de {count} autres',
    'Commits the file to {branch} and pushes it.':
      'Crée un commit du fichier sur {branch} et le pousse.',
    'The repository changed this file too. Publishing replaces its version with the one here.':
      'Le dépôt a aussi modifié ce fichier. Publier remplace sa version par celle d’ici.',
    'Replace and publish': 'Remplacer et publier',
    '{count} file selected': '{count} fichier sélectionné',
    '{count} files selected': '{count} fichiers sélectionnés',
    'Some files were not published': 'Certains fichiers n’ont pas été publiés',
    Changes: 'Modifications',
    Diff: 'Différences',
    'Add file': 'Ajouter un fichier',
    'A path in the DAG directory, such as scripts/load.sh. The file starts empty, and missing folders are made.':
      'Un chemin dans le répertoire de DAG, comme scripts/load.sh. Le fichier est créé vide, avec les dossiers qui manquent.',
    '{path} already exists.': '{path} existe déjà.',
    'Select a file to open it.': 'Sélectionnez un fichier pour l’ouvrir.',
    'Empty folder': 'Dossier vide',
    'The DAG directory is empty.': 'Le répertoire de DAG est vide.',
    'Open the Wiki page': 'Ouvrir la page du wiki',
    'Open the skill': 'Ouvrir la compétence',
    'Open the calendar': 'Ouvrir le calendrier',
    'Open the base config': 'Ouvrir la configuration de base',
  },
});
