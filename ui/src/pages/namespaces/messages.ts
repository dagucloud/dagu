// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { defineMessages } from '@/features/workflow-workspace/messages/define';

/** The static messages of the Namespaces pages. */
export const namespaceMessages = defineMessages({
  en: {
    'Namespace not found': 'Namespace not found',
    'Open {namespace}': 'Open {namespace}',
    '{namespace} has no workflow named {name}.':
      '{namespace} has no workflow named {name}.',
    'Open it in {namespace}': 'Open it in {namespace}',
    "Couldn't load the namespaces": "Couldn't load the namespaces",
    'Each namespace has its own DAGs, runs, settings, and access. Pages show its display name; links and the CLI use its name.':
      'Each namespace has its own DAGs, runs, settings, and access. Pages show its display name; links and the CLI use its name.',
    'New namespace': 'New namespace',
    Namespace: 'Namespace',
    'Change display name': 'Change display name',
    'The default namespace cannot be deleted':
      'The default namespace cannot be deleted',
    'Finish delete': 'Finish delete',
    Deleting: 'Deleting',
    'Its DAG directory is gone, so it is not scheduled. Its runs, settings, and access stay until the directory returns or you delete the namespace.':
      'Its DAG directory is gone, so it is not scheduled. Its runs, settings, and access stay until the directory returns or you delete the namespace.',
    'A delete is running, or stopped after it began removing files. Delete the namespace again to finish it.':
      'A delete is running, or stopped after it began removing files. Delete the namespace again to finish it.',
    'Workspaces made into namespaces: {namespaces}. Groups that need your attention: {groups}.':
      'Workspaces made into namespaces: {namespaces}. Groups that need your attention: {groups}.',
    'Workspaces made into namespaces: {namespaces}. Nothing needs your attention.':
      'Workspaces made into namespaces: {namespaces}. Nothing needs your attention.',
    'Open report': 'Open report',
    'The server did not answer in time. Reload the page to see whether the change was made.':
      'The server did not answer in time. Reload the page to see whether the change was made.',
    'Enter a name.': 'Enter a name.',
    'Use 1 to 64 ASCII letters, digits, "-", and "_", starting with a letter or digit.':
      'Use 1 to 64 ASCII letters, digits, "-", and "_", starting with a letter or digit.',
    '"{name}" is a Windows device name, which no directory can have.':
      '"{name}" is a Windows device name, which no directory can have.',
    '"default" is the name of the default namespace.':
      '"default" is the name of the default namespace.',
    'A namespace named "{name}" exists.': 'A namespace named "{name}" exists.',
    'A namespace has its own DAGs, runs, settings, and access. Pages show its display name.':
      'A namespace has its own DAGs, runs, settings, and access. Pages show its display name.',
    'Display name': 'Display name',
    'Payments Team': 'Payments Team',
    'Use at most {count} characters.': 'Use at most {count} characters.',
    'Pages show it. You can change it later.':
      'Pages show it. You can change it later.',
    'The display name has no ASCII letters or digits to make a name from. Type a name.':
      'The display name has no ASCII letters or digits to make a name from. Type a name.',
    'Links, API calls, the CLI, and the namespace’s directory use the name. It cannot change later.':
      'Links, API calls, the CLI, and the namespace’s directory use the name. It cannot change later.',
    'When the namespaces directory already has a directory of this name, such as one a git checkout brought, its DAG files, base config, and wiki become the namespace’s.':
      'When the namespaces directory already has a directory of this name, such as one a git checkout brought, its DAG files, base config, and wiki become the namespace’s.',
    'Create namespace': 'Create namespace',
    'Pages show the display name. The name {name}, which links and the CLI use, stays.':
      'Pages show the display name. The name {name}, which links and the CLI use, stays.',
    'Leave it empty to show the name instead.':
      'Leave it empty to show the name instead.',
    'Delete namespace': 'Delete namespace',
    'Deleting {namespace} removes its DAG directory, its runs, logs, and settings, its role grants, and each API key left with no role. It cannot be undone.':
      'Deleting {namespace} removes its DAG directory, its runs, logs, and settings, its role grants, and each API key left with no role. It cannot be undone.',
    'Type {name} to confirm.': 'Type {name} to confirm.',
    'Waiting for every server, scheduler, and coordinator to let go of the namespace. This can take up to a minute.':
      'Waiting for every server, scheduler, and coordinator to let go of the namespace. This can take up to a minute.',
    'No migration report': 'No migration report',
    'This install has no report of an upgrade to namespaces. An install that started with namespaces has none, and neither has one that a release without the report upgraded.':
      'This install has no report of an upgrade to namespaces. An install that started with namespaces has none, and neither has one that a release without the report upgraded.',
    'Back to namespaces': 'Back to namespaces',
    "Couldn't load the migration report": "Couldn't load the migration report",
    'The first start with namespaces recorded this report before it moved anything. It lists what moved and what needs your attention.':
      'The first start with namespaces recorded this report before it moved anything. It lists what moved and what needs your attention.',
    'What moved': 'What moved',
    'Nothing needs your attention.': 'Nothing needs your attention.',
    'Groups that need attention': 'Groups that need attention',
    'Groups that need your attention: {count}':
      'Groups that need your attention: {count}',
    'Namespaces made from workspaces: {count}':
      'Namespaces made from workspaces: {count}',
    'The install had no workspaces. Its DAGs stay in the default namespace.':
      'The install had no workspaces. Its DAGs stay in the default namespace.',
    'Files that run in place': 'Files that run in place',
    'Settings from the workspace': 'Settings from the workspace',
    'Secrets: {count}': 'Secrets: {count}',
    'Profile defaults: {count}': 'Profile defaults: {count}',
    'Notification routes: {count}': 'Notification routes: {count}',
    'Incident policies: {count}': 'Incident policies: {count}',
    'Saved views: {count}': 'Saved views: {count}',
    'Base config, in the order read': 'Base config, in the order read',
    'State directory': 'State directory',
    'From workspace {workspace}': 'From workspace {workspace}',
    'Read in v2’s order until the namespace has a base.yaml of its own.':
      'Read in v2’s order until the namespace has a base.yaml of its own.',
    'Run work directories': 'Run work directories',
    'State that moved into namespaces: {count}':
      'State that moved into namespaces: {count}',
    'No state needed to move.': 'No state needed to move.',
    'moved to': 'moved to',
    'Stayed where they were:': 'Stayed where they were:',
    'Copy the items of {title}': 'Copy the items of {title}',
    'Show the first {count}': 'Show the first {count}',
    'Show all {count}': 'Show all {count}',
    'Restore namespace': 'Restore namespace',
    'Restoring {name} registers it again with the ID that its state directories record, so its runs, settings, and role grants come back. Its display name is its name until you change it.':
      'Restoring {name} registers it again with the ID that its state directories record, so its runs, settings, and role grants come back. Its display name is its name until you change it.',
    'Restoring...': 'Restoring...',
    'Delete state directories': 'Delete state directories',
    'Deleting the state of {name} removes these directories with the runs, logs, and settings in them. It cannot be undone.':
      'Deleting the state of {name} removes these directories with the runs, logs, and settings in them. It cannot be undone.',
    'Delete state': 'Delete state',
    'Files that run in place: {count}': 'Files that run in place: {count}',
    'These DAG files lie outside the namespace’s DAG directory and run where they are. A DAG that sets no working_dir runs in the folder of its file, so moving one into the DAG directory changes where it runs.':
      'These DAG files lie outside the namespace’s DAG directory and run where they are. A DAG that sets no working_dir runs in the folder of its file, so moving one into the DAG directory changes where it runs.',
    'Path settings to check': 'Path settings to check',
    'State of namespaces that are not registered':
      'State of namespaces that are not registered',
    'These state directories hold the runs, logs, and settings of a namespace that the registry no longer has, as after it was restored from an older backup. A namespace of the same name cannot be created until you restore or delete them.':
      'These state directories hold the runs, logs, and settings of a namespace that the registry no longer has, as after it was restored from an older backup. A namespace of the same name cannot be created until you restore or delete them.',
    'Restore {name}': 'Restore {name}',
    'Delete the state of {name}': 'Delete the state of {name}',
    'The DAG directory of {namespace} is missing, so it shows no DAGs or wiki pages and is not scheduled.':
      'The DAG directory of {namespace} is missing, so it shows no DAGs or wiki pages and is not scheduled.',
    'Open Namespaces': 'Open Namespaces',
    'Ask an admin to restore its directory.':
      'Ask an admin to restore its directory.',
  },
  'zh-CN': {
    'Namespace not found': '找不到命名空间',
    'Open {namespace}': '打开 {namespace}',
    '{namespace} has no workflow named {name}.':
      '{namespace} 中没有名为 {name} 的工作流。',
    'Open it in {namespace}': '在 {namespace} 中打开',
    "Couldn't load the namespaces": '无法加载命名空间',
    'Each namespace has its own DAGs, runs, settings, and access. Pages show its display name; links and the CLI use its name.':
      '每个命名空间都有自己的 DAG、运行、设置和访问权限。页面显示其显示名称；链接和 CLI 使用其名称。',
    'New namespace': '新建命名空间',
    Namespace: '命名空间',
    'Change display name': '更改显示名称',
    'The default namespace cannot be deleted': '默认命名空间无法删除',
    'Finish delete': '完成删除',
    Deleting: '正在删除',
    'Its DAG directory is gone, so it is not scheduled. Its runs, settings, and access stay until the directory returns or you delete the namespace.':
      '其 DAG 目录已不存在，因此不会被调度。其运行、设置和访问权限会保留，直到目录恢复或您删除该命名空间。',
    'A delete is running, or stopped after it began removing files. Delete the namespace again to finish it.':
      '删除正在进行，或在开始移除文件后中断。再次删除该命名空间以完成删除。',
    'Workspaces made into namespaces: {namespaces}. Groups that need your attention: {groups}.':
      '转为命名空间的工作区：{namespaces}。需要您处理的分组：{groups}。',
    'Workspaces made into namespaces: {namespaces}. Nothing needs your attention.':
      '转为命名空间的工作区：{namespaces}。没有需要您处理的事项。',
    'Open report': '打开报告',
    'The server did not answer in time. Reload the page to see whether the change was made.':
      '服务器未及时响应。请重新加载页面，查看更改是否已完成。',
    'Enter a name.': '请输入名称。',
    'Use 1 to 64 ASCII letters, digits, "-", and "_", starting with a letter or digit.':
      '使用 1 到 64 个 ASCII 字母、数字、“-”和“_”，并以字母或数字开头。',
    '"{name}" is a Windows device name, which no directory can have.':
      '“{name}”是 Windows 设备名，任何目录都不能使用。',
    '"default" is the name of the default namespace.':
      '“default”是默认命名空间的名称。',
    'A namespace named "{name}" exists.': '名为“{name}”的命名空间已存在。',
    'A namespace has its own DAGs, runs, settings, and access. Pages show its display name.':
      '命名空间拥有自己的 DAG、运行、设置和访问权限。页面显示其显示名称。',
    'Display name': '显示名称',
    'Payments Team': '支付团队',
    'Use at most {count} characters.': '最多使用 {count} 个字符。',
    'Pages show it. You can change it later.': '页面会显示它。之后可以更改。',
    'The display name has no ASCII letters or digits to make a name from. Type a name.':
      '显示名称中没有可用于生成名称的 ASCII 字母或数字。请输入名称。',
    'Links, API calls, the CLI, and the namespace’s directory use the name. It cannot change later.':
      '链接、API 调用、CLI 和命名空间目录都使用该名称。之后无法更改。',
    'When the namespaces directory already has a directory of this name, such as one a git checkout brought, its DAG files, base config, and wiki become the namespace’s.':
      '如果命名空间目录中已有同名目录（例如 git 检出带来的目录），其中的 DAG 文件、基础配置和 Wiki 将归属该命名空间。',
    'Create namespace': '创建命名空间',
    'Pages show the display name. The name {name}, which links and the CLI use, stays.':
      '页面显示显示名称。链接和 CLI 使用的名称 {name} 保持不变。',
    'Leave it empty to show the name instead.': '留空则显示名称。',
    'Delete namespace': '删除命名空间',
    'Deleting {namespace} removes its DAG directory, its runs, logs, and settings, its role grants, and each API key left with no role. It cannot be undone.':
      '删除 {namespace} 会移除其 DAG 目录、运行、日志和设置、角色授权，以及因此不再有任何角色的 API 密钥。此操作无法撤销。',
    'Type {name} to confirm.': '输入 {name} 以确认。',
    'Waiting for every server, scheduler, and coordinator to let go of the namespace. This can take up to a minute.':
      '正在等待所有服务器、调度器和协调器释放该命名空间。最多可能需要一分钟。',
    'No migration report': '没有迁移报告',
    'This install has no report of an upgrade to namespaces. An install that started with namespaces has none, and neither has one that a release without the report upgraded.':
      '此安装没有升级到命名空间的报告。一开始就使用命名空间的安装没有报告，由不含报告功能的版本升级的安装也没有。',
    'Back to namespaces': '返回命名空间',
    "Couldn't load the migration report": '无法加载迁移报告',
    'The first start with namespaces recorded this report before it moved anything. It lists what moved and what needs your attention.':
      '首次以命名空间模式启动时，在移动任何内容之前记录了此报告。它列出了已移动的内容和需要您处理的事项。',
    'What moved': '已移动的内容',
    'Nothing needs your attention.': '没有需要您处理的事项。',
    'Groups that need attention': '需要处理的分组',
    'Groups that need your attention: {count}': '需要您处理的分组：{count}',
    'Namespaces made from workspaces: {count}':
      '由工作区转成的命名空间：{count}',
    'The install had no workspaces. Its DAGs stay in the default namespace.':
      '此安装没有工作区。其 DAG 保留在默认命名空间中。',
    'Files that run in place': '原地运行的文件',
    'Settings from the workspace': '来自工作区的设置',
    'Secrets: {count}': '密钥：{count}',
    'Profile defaults: {count}': '配置文件默认值：{count}',
    'Notification routes: {count}': '通知路由：{count}',
    'Incident policies: {count}': '事件策略：{count}',
    'Saved views: {count}': '已保存的视图：{count}',
    'Base config, in the order read': '基础配置（按读取顺序）',
    'State directory': '状态目录',
    'From workspace {workspace}': '来自工作区 {workspace}',
    'Read in v2’s order until the namespace has a base.yaml of its own.':
      '在命名空间拥有自己的 base.yaml 之前，按 v2 的顺序读取。',
    'Run work directories': '运行工作目录',
    'State that moved into namespaces: {count}':
      '已移入命名空间的状态：{count}',
    'No state needed to move.': '没有需要移动的状态。',
    'moved to': '移至',
    'Stayed where they were:': '保留在原处：',
    'Copy the items of {title}': '复制“{title}”的条目',
    'Show the first {count}': '只显示前 {count} 项',
    'Show all {count}': '显示全部 {count} 项',
    'Restore namespace': '恢复命名空间',
    'Restoring {name} registers it again with the ID that its state directories record, so its runs, settings, and role grants come back. Its display name is its name until you change it.':
      '恢复 {name} 会以其状态目录记录的 ID 重新注册该命名空间，使其运行、设置和角色授权恢复。在您更改之前，其显示名称即为其名称。',
    'Restoring...': '恢复中...',
    'Delete state directories': '删除状态目录',
    'Deleting the state of {name} removes these directories with the runs, logs, and settings in them. It cannot be undone.':
      '删除 {name} 的状态会移除以下目录及其中的运行、日志和设置。此操作无法撤销。',
    'Delete state': '删除状态',
    'Files that run in place: {count}': '原地运行的文件：{count}',
    'These DAG files lie outside the namespace’s DAG directory and run where they are. A DAG that sets no working_dir runs in the folder of its file, so moving one into the DAG directory changes where it runs.':
      '这些 DAG 文件位于命名空间的 DAG 目录之外，并在原处运行。未设置 working_dir 的 DAG 在其文件所在的文件夹中运行，因此将其移入 DAG 目录会改变其运行位置。',
    'Path settings to check': '需要检查的路径设置',
    'State of namespaces that are not registered': '未注册命名空间的状态',
    'These state directories hold the runs, logs, and settings of a namespace that the registry no longer has, as after it was restored from an older backup. A namespace of the same name cannot be created until you restore or delete them.':
      '这些状态目录保存着注册表中已不存在的命名空间的运行、日志和设置，例如注册表从较旧的备份恢复之后。在您恢复或删除它们之前，无法创建同名命名空间。',
    'Restore {name}': '恢复 {name}',
    'Delete the state of {name}': '删除 {name} 的状态',
    'The DAG directory of {namespace} is missing, so it shows no DAGs or wiki pages and is not scheduled.':
      '{namespace} 的 DAG 目录不存在，因此不显示 DAG 或 Wiki 页面，也不会被调度。',
    'Open Namespaces': '打开命名空间页面',
    'Ask an admin to restore its directory.': '请让管理员恢复其目录。',
  },
  ja: {
    'Namespace not found': '名前空間が見つかりません',
    'Open {namespace}': '{namespace} を開く',
    '{namespace} has no workflow named {name}.':
      '{namespace} には {name} という名前のワークフローはありません。',
    'Open it in {namespace}': '{namespace} で開く',
    "Couldn't load the namespaces": '名前空間を読み込めませんでした',
    'Each namespace has its own DAGs, runs, settings, and access. Pages show its display name; links and the CLI use its name.':
      '各名前空間は独自の DAG、実行、設定、アクセス権を持ちます。ページには表示名が、リンクと CLI には名前が使われます。',
    'New namespace': '新しい名前空間',
    Namespace: '名前空間',
    'Change display name': '表示名を変更',
    'The default namespace cannot be deleted':
      'デフォルト名前空間は削除できません',
    'Finish delete': '削除を完了',
    Deleting: '削除中',
    'Its DAG directory is gone, so it is not scheduled. Its runs, settings, and access stay until the directory returns or you delete the namespace.':
      'DAG ディレクトリがないため、スケジュールされません。実行、設定、アクセス権は、ディレクトリが戻るか名前空間を削除するまで残ります。',
    'A delete is running, or stopped after it began removing files. Delete the namespace again to finish it.':
      '削除が実行中か、ファイルの削除を始めた後で止まりました。もう一度名前空間を削除すると完了します。',
    'Workspaces made into namespaces: {namespaces}. Groups that need your attention: {groups}.':
      '名前空間になったワークスペース: {namespaces}。対応が必要なグループ: {groups}。',
    'Workspaces made into namespaces: {namespaces}. Nothing needs your attention.':
      '名前空間になったワークスペース: {namespaces}。対応が必要なものはありません。',
    'Open report': 'レポートを開く',
    'The server did not answer in time. Reload the page to see whether the change was made.':
      'サーバーが時間内に応答しませんでした。ページを再読み込みして、変更が行われたか確認してください。',
    'Enter a name.': '名前を入力してください。',
    'Use 1 to 64 ASCII letters, digits, "-", and "_", starting with a letter or digit.':
      'ASCII の英字、数字、「-」、「_」を 1～64 文字で、英字か数字から始めてください。',
    '"{name}" is a Windows device name, which no directory can have.':
      '「{name}」は Windows のデバイス名で、ディレクトリ名に使えません。',
    '"default" is the name of the default namespace.':
      '「default」はデフォルト名前空間の名前です。',
    'A namespace named "{name}" exists.':
      '「{name}」という名前の名前空間がすでにあります。',
    'A namespace has its own DAGs, runs, settings, and access. Pages show its display name.':
      '名前空間は独自の DAG、実行、設定、アクセス権を持ちます。ページには表示名が表示されます。',
    'Display name': '表示名',
    'Payments Team': '決済チーム',
    'Use at most {count} characters.': '{count} 文字以内にしてください。',
    'Pages show it. You can change it later.':
      'ページに表示されます。後で変更できます。',
    'The display name has no ASCII letters or digits to make a name from. Type a name.':
      '表示名に名前の元になる ASCII の英字や数字がありません。名前を入力してください。',
    'Links, API calls, the CLI, and the namespace’s directory use the name. It cannot change later.':
      'リンク、API 呼び出し、CLI、名前空間のディレクトリがこの名前を使います。後から変更できません。',
    'When the namespaces directory already has a directory of this name, such as one a git checkout brought, its DAG files, base config, and wiki become the namespace’s.':
      '名前空間ディレクトリに同じ名前のディレクトリ（git のチェックアウトで入ったものなど）がすでにある場合、その DAG ファイル、ベース設定、Wiki はこの名前空間のものになります。',
    'Create namespace': '名前空間を作成',
    'Pages show the display name. The name {name}, which links and the CLI use, stays.':
      'ページには表示名が表示されます。リンクと CLI が使う名前 {name} は変わりません。',
    'Leave it empty to show the name instead.':
      '空にすると名前が表示されます。',
    'Delete namespace': '名前空間を削除',
    'Deleting {namespace} removes its DAG directory, its runs, logs, and settings, its role grants, and each API key left with no role. It cannot be undone.':
      '{namespace} を削除すると、DAG ディレクトリ、実行、ログ、設定、ロールの付与、そしてロールがなくなる API キーが削除されます。元に戻せません。',
    'Type {name} to confirm.': '確認のため {name} と入力してください。',
    'Waiting for every server, scheduler, and coordinator to let go of the namespace. This can take up to a minute.':
      'すべてのサーバー、スケジューラー、コーディネーターが名前空間を解放するのを待っています。最大 1 分かかることがあります。',
    'No migration report': '移行レポートはありません',
    'This install has no report of an upgrade to namespaces. An install that started with namespaces has none, and neither has one that a release without the report upgraded.':
      'このインストールには名前空間へのアップグレードのレポートがありません。最初から名前空間で始めたインストールや、レポート機能のないリリースでアップグレードしたインストールにはありません。',
    'Back to namespaces': '名前空間に戻る',
    "Couldn't load the migration report": '移行レポートを読み込めませんでした',
    'The first start with namespaces recorded this report before it moved anything. It lists what moved and what needs your attention.':
      'このレポートは、名前空間で初めて起動したときに、何かを移動する前に記録されました。移動したものと、対応が必要なものを示します。',
    'What moved': '移動したもの',
    'Nothing needs your attention.': '対応が必要なものはありません。',
    'Groups that need attention': '対応が必要なグループ',
    'Groups that need your attention: {count}': '対応が必要なグループ: {count}',
    'Namespaces made from workspaces: {count}':
      'ワークスペースから作られた名前空間: {count}',
    'The install had no workspaces. Its DAGs stay in the default namespace.':
      'このインストールにはワークスペースがありませんでした。DAG はデフォルト名前空間に残ります。',
    'Files that run in place': 'その場で実行されるファイル',
    'Settings from the workspace': 'ワークスペースから移った設定',
    'Secrets: {count}': 'シークレット: {count}',
    'Profile defaults: {count}': 'プロファイルの既定値: {count}',
    'Notification routes: {count}': '通知ルート: {count}',
    'Incident policies: {count}': 'インシデントポリシー: {count}',
    'Saved views: {count}': '保存済みビュー: {count}',
    'Base config, in the order read': 'ベース設定（読み込み順）',
    'State directory': '状態ディレクトリ',
    'From workspace {workspace}': 'ワークスペース {workspace} から',
    'Read in v2’s order until the namespace has a base.yaml of its own.':
      '名前空間自身の base.yaml ができるまで、v2 の順序で読み込みます。',
    'Run work directories': '実行の作業ディレクトリ',
    'State that moved into namespaces: {count}':
      '名前空間へ移動した状態: {count}',
    'No state needed to move.': '移動する必要のある状態はありませんでした。',
    'moved to': '移動先',
    'Stayed where they were:': '元の場所に残ったもの:',
    'Copy the items of {title}': '「{title}」の項目をコピー',
    'Show the first {count}': '最初の {count} 件だけ表示',
    'Show all {count}': '{count} 件すべて表示',
    'Restore namespace': '名前空間を復元',
    'Restoring {name} registers it again with the ID that its state directories record, so its runs, settings, and role grants come back. Its display name is its name until you change it.':
      '{name} を復元すると、状態ディレクトリに記録された ID で再登録され、実行、設定、ロールの付与が戻ります。表示名は、変更するまで名前と同じです。',
    'Restoring...': '復元中...',
    'Delete state directories': '状態ディレクトリを削除',
    'Deleting the state of {name} removes these directories with the runs, logs, and settings in them. It cannot be undone.':
      '{name} の状態を削除すると、これらのディレクトリと、その中の実行、ログ、設定が削除されます。元に戻せません。',
    'Delete state': '状態を削除',
    'Files that run in place: {count}': 'その場で実行されるファイル: {count}',
    'These DAG files lie outside the namespace’s DAG directory and run where they are. A DAG that sets no working_dir runs in the folder of its file, so moving one into the DAG directory changes where it runs.':
      'これらの DAG ファイルは名前空間の DAG ディレクトリの外にあり、その場所で実行されます。working_dir を設定していない DAG はファイルのあるフォルダーで実行されるため、DAG ディレクトリに移すと実行場所が変わります。',
    'Path settings to check': '確認が必要なパス設定',
    'State of namespaces that are not registered':
      '登録されていない名前空間の状態',
    'These state directories hold the runs, logs, and settings of a namespace that the registry no longer has, as after it was restored from an older backup. A namespace of the same name cannot be created until you restore or delete them.':
      'これらの状態ディレクトリには、レジストリにもう存在しない名前空間の実行、ログ、設定があります。レジストリを古いバックアップから戻した後などに起こります。復元または削除するまで、同じ名前の名前空間は作成できません。',
    'Restore {name}': '{name} を復元',
    'Delete the state of {name}': '{name} の状態を削除',
    'The DAG directory of {namespace} is missing, so it shows no DAGs or wiki pages and is not scheduled.':
      '{namespace} の DAG ディレクトリがないため、DAG と Wiki ページは表示されず、スケジュールもされません。',
    'Open Namespaces': '名前空間を開く',
    'Ask an admin to restore its directory.':
      '管理者にディレクトリの復元を依頼してください。',
  },
  de: {
    'Namespace not found': 'Namespace nicht gefunden',
    'Open {namespace}': '{namespace} öffnen',
    '{namespace} has no workflow named {name}.':
      '{namespace} hat keinen Workflow namens {name}.',
    'Open it in {namespace}': 'In {namespace} öffnen',
    "Couldn't load the namespaces":
      'Die Namespaces konnten nicht geladen werden',
    'Each namespace has its own DAGs, runs, settings, and access. Pages show its display name; links and the CLI use its name.':
      'Jeder Namespace hat eigene DAGs, Läufe, Einstellungen und Zugriffe. Seiten zeigen seinen Anzeigenamen; Links und die CLI verwenden seinen Namen.',
    'New namespace': 'Neuer Namespace',
    Namespace: 'Namespace',
    'Change display name': 'Anzeigenamen ändern',
    'The default namespace cannot be deleted':
      'Der Standard-Namespace kann nicht gelöscht werden',
    'Finish delete': 'Löschen abschließen',
    Deleting: 'Wird gelöscht',
    'Its DAG directory is gone, so it is not scheduled. Its runs, settings, and access stay until the directory returns or you delete the namespace.':
      'Sein DAG-Verzeichnis fehlt, daher wird er nicht geplant. Läufe, Einstellungen und Zugriffe bleiben, bis das Verzeichnis zurückkehrt oder Sie den Namespace löschen.',
    'A delete is running, or stopped after it began removing files. Delete the namespace again to finish it.':
      'Ein Löschvorgang läuft oder wurde abgebrochen, nachdem er begonnen hatte, Dateien zu entfernen. Löschen Sie den Namespace erneut, um ihn abzuschließen.',
    'Workspaces made into namespaces: {namespaces}. Groups that need your attention: {groups}.':
      'Zu Namespaces gewordene Arbeitsbereiche: {namespaces}. Gruppen, die Ihre Aufmerksamkeit brauchen: {groups}.',
    'Workspaces made into namespaces: {namespaces}. Nothing needs your attention.':
      'Zu Namespaces gewordene Arbeitsbereiche: {namespaces}. Nichts braucht Ihre Aufmerksamkeit.',
    'Open report': 'Bericht öffnen',
    'The server did not answer in time. Reload the page to see whether the change was made.':
      'Der Server hat nicht rechtzeitig geantwortet. Laden Sie die Seite neu, um zu sehen, ob die Änderung vorgenommen wurde.',
    'Enter a name.': 'Geben Sie einen Namen ein.',
    'Use 1 to 64 ASCII letters, digits, "-", and "_", starting with a letter or digit.':
      'Verwenden Sie 1 bis 64 ASCII-Buchstaben, Ziffern, „-“ und „_“, beginnend mit einem Buchstaben oder einer Ziffer.',
    '"{name}" is a Windows device name, which no directory can have.':
      '„{name}“ ist ein Windows-Gerätename, den kein Verzeichnis haben kann.',
    '"default" is the name of the default namespace.':
      '„default“ ist der Name des Standard-Namespaces.',
    'A namespace named "{name}" exists.':
      'Ein Namespace namens „{name}“ existiert bereits.',
    'A namespace has its own DAGs, runs, settings, and access. Pages show its display name.':
      'Ein Namespace hat eigene DAGs, Läufe, Einstellungen und Zugriffe. Seiten zeigen seinen Anzeigenamen.',
    'Display name': 'Anzeigename',
    'Payments Team': 'Zahlungsteam',
    'Use at most {count} characters.':
      'Verwenden Sie höchstens {count} Zeichen.',
    'Pages show it. You can change it later.':
      'Seiten zeigen ihn an. Sie können ihn später ändern.',
    'The display name has no ASCII letters or digits to make a name from. Type a name.':
      'Der Anzeigename enthält keine ASCII-Buchstaben oder -Ziffern, aus denen sich ein Name bilden ließe. Geben Sie einen Namen ein.',
    'Links, API calls, the CLI, and the namespace’s directory use the name. It cannot change later.':
      'Links, API-Aufrufe, die CLI und das Verzeichnis des Namespaces verwenden den Namen. Er kann später nicht geändert werden.',
    'When the namespaces directory already has a directory of this name, such as one a git checkout brought, its DAG files, base config, and wiki become the namespace’s.':
      'Hat das Namespace-Verzeichnis bereits ein Verzeichnis dieses Namens, etwa aus einem Git-Checkout, gehören dessen DAG-Dateien, Grundkonfiguration und Wiki dem Namespace.',
    'Create namespace': 'Namespace anlegen',
    'Pages show the display name. The name {name}, which links and the CLI use, stays.':
      'Seiten zeigen den Anzeigenamen. Der Name {name}, den Links und die CLI verwenden, bleibt.',
    'Leave it empty to show the name instead.':
      'Leer lassen, um stattdessen den Namen anzuzeigen.',
    'Delete namespace': 'Namespace löschen',
    'Deleting {namespace} removes its DAG directory, its runs, logs, and settings, its role grants, and each API key left with no role. It cannot be undone.':
      'Das Löschen von {namespace} entfernt sein DAG-Verzeichnis, seine Läufe, Logs und Einstellungen, seine Rollenzuweisungen und jeden API-Schlüssel, der danach keine Rolle mehr hat. Dies kann nicht rückgängig gemacht werden.',
    'Type {name} to confirm.': 'Geben Sie zur Bestätigung {name} ein.',
    'Waiting for every server, scheduler, and coordinator to let go of the namespace. This can take up to a minute.':
      'Warten, bis jeder Server, Scheduler und Koordinator den Namespace freigibt. Das kann bis zu einer Minute dauern.',
    'No migration report': 'Kein Migrationsbericht',
    'This install has no report of an upgrade to namespaces. An install that started with namespaces has none, and neither has one that a release without the report upgraded.':
      'Diese Installation hat keinen Bericht über ein Upgrade auf Namespaces. Eine Installation, die mit Namespaces begonnen hat, hat keinen, ebenso wenig eine, die ein Release ohne den Bericht aktualisiert hat.',
    'Back to namespaces': 'Zurück zu den Namespaces',
    "Couldn't load the migration report":
      'Der Migrationsbericht konnte nicht geladen werden',
    'The first start with namespaces recorded this report before it moved anything. It lists what moved and what needs your attention.':
      'Der erste Start mit Namespaces hat diesen Bericht aufgezeichnet, bevor er etwas verschoben hat. Er zeigt, was verschoben wurde und was Ihre Aufmerksamkeit braucht.',
    'What moved': 'Was verschoben wurde',
    'Nothing needs your attention.': 'Nichts braucht Ihre Aufmerksamkeit.',
    'Groups that need attention': 'Gruppen, die Aufmerksamkeit brauchen',
    'Groups that need your attention: {count}':
      'Gruppen, die Ihre Aufmerksamkeit brauchen: {count}',
    'Namespaces made from workspaces: {count}':
      'Aus Arbeitsbereichen angelegte Namespaces: {count}',
    'The install had no workspaces. Its DAGs stay in the default namespace.':
      'Die Installation hatte keine Arbeitsbereiche. Ihre DAGs bleiben im Standard-Namespace.',
    'Files that run in place': 'Dateien, die an Ort und Stelle laufen',
    'Settings from the workspace': 'Einstellungen aus dem Arbeitsbereich',
    'Secrets: {count}': 'Geheimnisse: {count}',
    'Profile defaults: {count}': 'Profilvorgaben: {count}',
    'Notification routes: {count}': 'Benachrichtigungswege: {count}',
    'Incident policies: {count}': 'Störungsrichtlinien: {count}',
    'Saved views: {count}': 'Gespeicherte Ansichten: {count}',
    'Base config, in the order read': 'Grundkonfiguration, in Lesereihenfolge',
    'State directory': 'Statusverzeichnis',
    'From workspace {workspace}': 'Aus Arbeitsbereich {workspace}',
    'Read in v2’s order until the namespace has a base.yaml of its own.':
      'Wird in der Reihenfolge von v2 gelesen, bis der Namespace eine eigene base.yaml hat.',
    'Run work directories': 'Arbeitsverzeichnisse der Läufe',
    'State that moved into namespaces: {count}':
      'In Namespaces verschobener Status: {count}',
    'No state needed to move.': 'Es musste kein Status verschoben werden.',
    'moved to': 'verschoben nach',
    'Stayed where they were:': 'Blieben, wo sie waren:',
    'Copy the items of {title}': 'Einträge von „{title}“ kopieren',
    'Show the first {count}': 'Nur die ersten {count} anzeigen',
    'Show all {count}': 'Alle {count} anzeigen',
    'Restore namespace': 'Namespace wiederherstellen',
    'Restoring {name} registers it again with the ID that its state directories record, so its runs, settings, and role grants come back. Its display name is its name until you change it.':
      'Beim Wiederherstellen wird {name} mit der ID, die seine Statusverzeichnisse speichern, erneut registriert, sodass seine Läufe, Einstellungen und Rollenzuweisungen zurückkehren. Sein Anzeigename ist sein Name, bis Sie ihn ändern.',
    'Restoring...': 'Wird wiederhergestellt …',
    'Delete state directories': 'Statusverzeichnisse löschen',
    'Deleting the state of {name} removes these directories with the runs, logs, and settings in them. It cannot be undone.':
      'Das Löschen des Status von {name} entfernt diese Verzeichnisse mit den Läufen, Logs und Einstellungen darin. Dies kann nicht rückgängig gemacht werden.',
    'Delete state': 'Status löschen',
    'Files that run in place: {count}':
      'Dateien, die an Ort und Stelle laufen: {count}',
    'These DAG files lie outside the namespace’s DAG directory and run where they are. A DAG that sets no working_dir runs in the folder of its file, so moving one into the DAG directory changes where it runs.':
      'Diese DAG-Dateien liegen außerhalb des DAG-Verzeichnisses des Namespaces und laufen dort, wo sie sind. Ein DAG ohne working_dir läuft im Ordner seiner Datei; wird er in das DAG-Verzeichnis verschoben, ändert sich, wo er läuft.',
    'Path settings to check': 'Zu prüfende Pfadeinstellungen',
    'State of namespaces that are not registered':
      'Status nicht registrierter Namespaces',
    'These state directories hold the runs, logs, and settings of a namespace that the registry no longer has, as after it was restored from an older backup. A namespace of the same name cannot be created until you restore or delete them.':
      'Diese Statusverzeichnisse enthalten die Läufe, Logs und Einstellungen eines Namespaces, den die Registry nicht mehr kennt, etwa nachdem sie aus einer älteren Sicherung wiederhergestellt wurde. Ein Namespace gleichen Namens kann erst erstellt werden, wenn Sie sie wiederherstellen oder löschen.',
    'Restore {name}': '{name} wiederherstellen',
    'Delete the state of {name}': 'Status von {name} löschen',
    'The DAG directory of {namespace} is missing, so it shows no DAGs or wiki pages and is not scheduled.':
      'Das DAG-Verzeichnis von {namespace} fehlt, daher zeigt er keine DAGs oder Wiki-Seiten und wird nicht geplant.',
    'Open Namespaces': 'Namespaces öffnen',
    'Ask an admin to restore its directory.':
      'Bitten Sie einen Administrator, sein Verzeichnis wiederherzustellen.',
  },
  fr: {
    'Namespace not found': 'Espace de noms introuvable',
    'Open {namespace}': 'Ouvrir {namespace}',
    '{namespace} has no workflow named {name}.':
      '{namespace} n’a pas de workflow nommé {name}.',
    'Open it in {namespace}': 'Ouvrir dans {namespace}',
    "Couldn't load the namespaces": 'Impossible de charger les espaces de noms',
    'Each namespace has its own DAGs, runs, settings, and access. Pages show its display name; links and the CLI use its name.':
      'Chaque espace de noms a ses propres DAG, exécutions, réglages et accès. Les pages affichent son nom d’affichage\u00a0; les liens et la CLI utilisent son nom.',
    'New namespace': 'Nouvel espace de noms',
    Namespace: 'Espace de noms',
    'Change display name': 'Modifier le nom d’affichage',
    'The default namespace cannot be deleted':
      'L’espace de noms par défaut ne peut pas être supprimé',
    'Finish delete': 'Terminer la suppression',
    Deleting: 'Suppression en cours',
    'Its DAG directory is gone, so it is not scheduled. Its runs, settings, and access stay until the directory returns or you delete the namespace.':
      'Son répertoire de DAG a disparu, il n’est donc pas planifié. Ses exécutions, réglages et accès restent jusqu’au retour du répertoire ou à la suppression de l’espace de noms.',
    'A delete is running, or stopped after it began removing files. Delete the namespace again to finish it.':
      'Une suppression est en cours, ou s’est arrêtée après avoir commencé à retirer des fichiers. Supprimez à nouveau l’espace de noms pour la terminer.',
    'Workspaces made into namespaces: {namespaces}. Groups that need your attention: {groups}.':
      'Espaces de travail devenus des espaces de noms\u00a0: {namespaces}. Groupes qui demandent votre attention\u00a0: {groups}.',
    'Workspaces made into namespaces: {namespaces}. Nothing needs your attention.':
      'Espaces de travail devenus des espaces de noms\u00a0: {namespaces}. Rien ne demande votre attention.',
    'Open report': 'Ouvrir le rapport',
    'The server did not answer in time. Reload the page to see whether the change was made.':
      'Le serveur n’a pas répondu à temps. Rechargez la page pour voir si la modification a été faite.',
    'Enter a name.': 'Saisissez un nom.',
    'Use 1 to 64 ASCII letters, digits, "-", and "_", starting with a letter or digit.':
      'Utilisez de 1 à 64 lettres ASCII, chiffres, «\u00a0-\u00a0» et «\u00a0_\u00a0», en commençant par une lettre ou un chiffre.',
    '"{name}" is a Windows device name, which no directory can have.':
      '«\u00a0{name}\u00a0» est un nom de périphérique Windows, qu’aucun répertoire ne peut porter.',
    '"default" is the name of the default namespace.':
      '«\u00a0default\u00a0» est le nom de l’espace de noms par défaut.',
    'A namespace named "{name}" exists.':
      'Un espace de noms nommé «\u00a0{name}\u00a0» existe déjà.',
    'A namespace has its own DAGs, runs, settings, and access. Pages show its display name.':
      'Un espace de noms a ses propres DAG, exécutions, réglages et accès. Les pages affichent son nom d’affichage.',
    'Display name': 'Nom d’affichage',
    'Payments Team': 'Équipe Paiements',
    'Use at most {count} characters.': 'Utilisez au plus {count} caractères.',
    'Pages show it. You can change it later.':
      'Les pages l’affichent. Vous pourrez le modifier plus tard.',
    'The display name has no ASCII letters or digits to make a name from. Type a name.':
      'Le nom d’affichage n’a ni lettre ni chiffre ASCII dont tirer un nom. Saisissez un nom.',
    'Links, API calls, the CLI, and the namespace’s directory use the name. It cannot change later.':
      'Les liens, les appels d’API, la CLI et le répertoire de l’espace de noms utilisent le nom. Il ne pourra pas être modifié.',
    'When the namespaces directory already has a directory of this name, such as one a git checkout brought, its DAG files, base config, and wiki become the namespace’s.':
      'Si le répertoire des espaces de noms contient déjà un répertoire de ce nom, par exemple issu d’un checkout git, ses fichiers DAG, sa configuration de base et son wiki deviennent ceux de l’espace de noms.',
    'Create namespace': 'Créer l’espace de noms',
    'Pages show the display name. The name {name}, which links and the CLI use, stays.':
      'Les pages affichent le nom d’affichage. Le nom {name}, qu’utilisent les liens et la CLI, reste le même.',
    'Leave it empty to show the name instead.':
      'Laissez-le vide pour afficher le nom à la place.',
    'Delete namespace': 'Supprimer l’espace de noms',
    'Deleting {namespace} removes its DAG directory, its runs, logs, and settings, its role grants, and each API key left with no role. It cannot be undone.':
      'Supprimer {namespace} retire son répertoire de DAG, ses exécutions, journaux et réglages, ses attributions de rôles et chaque clé d’API qui n’a plus de rôle. Cette action est irréversible.',
    'Type {name} to confirm.': 'Saisissez {name} pour confirmer.',
    'Waiting for every server, scheduler, and coordinator to let go of the namespace. This can take up to a minute.':
      'Attente que chaque serveur, planificateur et coordinateur libère l’espace de noms. Cela peut prendre jusqu’à une minute.',
    'No migration report': 'Aucun rapport de migration',
    'This install has no report of an upgrade to namespaces. An install that started with namespaces has none, and neither has one that a release without the report upgraded.':
      'Cette installation n’a pas de rapport de mise à niveau vers les espaces de noms. Une installation qui a démarré avec les espaces de noms n’en a pas, pas plus qu’une installation mise à niveau par une version sans ce rapport.',
    'Back to namespaces': 'Retour aux espaces de noms',
    "Couldn't load the migration report":
      'Impossible de charger le rapport de migration',
    'The first start with namespaces recorded this report before it moved anything. It lists what moved and what needs your attention.':
      'Le premier démarrage avec les espaces de noms a enregistré ce rapport avant de déplacer quoi que ce soit. Il indique ce qui a été déplacé et ce qui demande votre attention.',
    'What moved': 'Ce qui a été déplacé',
    'Nothing needs your attention.': 'Rien ne demande votre attention.',
    'Groups that need attention': 'Groupes qui demandent de l’attention',
    'Groups that need your attention: {count}':
      'Groupes qui demandent votre attention\u00a0: {count}',
    'Namespaces made from workspaces: {count}':
      'Espaces de noms créés à partir d’espaces de travail\u00a0: {count}',
    'The install had no workspaces. Its DAGs stay in the default namespace.':
      'L’installation n’avait pas d’espaces de travail. Ses DAG restent dans l’espace de noms par défaut.',
    'Files that run in place': 'Fichiers exécutés sur place',
    'Settings from the workspace': 'Paramètres de l’espace de travail',
    'Secrets: {count}': 'Secrets\u00a0: {count}',
    'Profile defaults: {count}': 'Valeurs par défaut du profil\u00a0: {count}',
    'Notification routes: {count}': 'Routes de notification\u00a0: {count}',
    'Incident policies: {count}': 'Politiques d’incident\u00a0: {count}',
    'Saved views: {count}': 'Vues enregistrées\u00a0: {count}',
    'Base config, in the order read':
      'Configuration de base, dans l’ordre de lecture',
    'State directory': 'Répertoire d’état',
    'From workspace {workspace}': 'Issu de l’espace de travail {workspace}',
    'Read in v2’s order until the namespace has a base.yaml of its own.':
      'Lue dans l’ordre de la v2 jusqu’à ce que l’espace de noms ait son propre base.yaml.',
    'Run work directories': 'Répertoires de travail des exécutions',
    'State that moved into namespaces: {count}':
      'État déplacé dans les espaces de noms\u00a0: {count}',
    'No state needed to move.': 'Aucun état n’a eu besoin d’être déplacé.',
    'moved to': 'déplacé vers',
    'Stayed where they were:': 'Restés à leur place\u00a0:',
    'Copy the items of {title}': 'Copier les éléments de «\u00a0{title}\u00a0»',
    'Show the first {count}': 'Afficher les {count} premiers',
    'Show all {count}': 'Tout afficher ({count})',
    'Restore namespace': 'Restaurer l’espace de noms',
    'Restoring {name} registers it again with the ID that its state directories record, so its runs, settings, and role grants come back. Its display name is its name until you change it.':
      'Restaurer {name} l’enregistre à nouveau avec l’ID que ses répertoires d’état conservent, ce qui rétablit ses exécutions, ses réglages et ses attributions de rôle. Son nom d’affichage est son nom tant que vous ne le modifiez pas.',
    'Restoring...': 'Restauration…',
    'Delete state directories': 'Supprimer les répertoires d’état',
    'Deleting the state of {name} removes these directories with the runs, logs, and settings in them. It cannot be undone.':
      'Supprimer l’état de {name} retire ces répertoires, avec les exécutions, journaux et réglages qu’ils contiennent. Cette action est irréversible.',
    'Delete state': 'Supprimer l’état',
    'Files that run in place: {count}':
      'Fichiers exécutés sur place\u00a0: {count}',
    'These DAG files lie outside the namespace’s DAG directory and run where they are. A DAG that sets no working_dir runs in the folder of its file, so moving one into the DAG directory changes where it runs.':
      'Ces fichiers DAG se trouvent hors du répertoire de DAG de l’espace de noms et s’exécutent là où ils sont. Un DAG sans working_dir s’exécute dans le dossier de son fichier, donc le déplacer dans le répertoire de DAG change l’endroit où il s’exécute.',
    'Path settings to check': 'Réglages de chemin à vérifier',
    'State of namespaces that are not registered':
      'État d’espaces de noms non enregistrés',
    'These state directories hold the runs, logs, and settings of a namespace that the registry no longer has, as after it was restored from an older backup. A namespace of the same name cannot be created until you restore or delete them.':
      'Ces répertoires d’état contiennent les exécutions, journaux et réglages d’un espace de noms que le registre n’a plus, par exemple après sa restauration depuis une sauvegarde plus ancienne. Un espace de noms du même nom ne peut être créé qu’après les avoir restaurés ou supprimés.',
    'Restore {name}': 'Restaurer {name}',
    'Delete the state of {name}': 'Supprimer l’état de {name}',
    'The DAG directory of {namespace} is missing, so it shows no DAGs or wiki pages and is not scheduled.':
      'Le répertoire de DAG de {namespace} est absent\u00a0: il n’affiche donc aucun DAG ni page wiki et n’est pas planifié.',
    'Open Namespaces': 'Ouvrir les espaces de noms',
    'Ask an admin to restore its directory.':
      'Demandez à un administrateur de restaurer son répertoire.',
  },
});
