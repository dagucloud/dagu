// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { defineMessages } from '@/features/workflow-workspace/messages/define';

/** The static messages of the Sandboxes page and of the sandbox of a step. */
export const sandboxMessages = defineMessages({
  en: {
    Beta: 'Beta',
    "Couldn't load the sandboxes": "Couldn't load the sandboxes",
    Image: 'Image',
    'Named sandboxes on the host of this server. The DAGs that use them describe their settings.':
      'Named sandboxes on the host of this server. The DAGs that use them describe their settings.',
    'Open terminal': 'Open terminal',
    'Read the sandboxes and check the host again':
      'Read the sandboxes and check the host again',
    Deleted: 'Deleted',
    'This namespace no longer exists. A namespace created again under its name has none of its sandboxes.':
      'This namespace no longer exists. A namespace created again under its name has none of its sandboxes.',
    'This host cannot run a sandbox': 'This host cannot run a sandbox',
    'Each sandboxed step fails here until the host has what is missing.':
      'Each sandboxed step fails here until the host has what is missing.',
    'Each sandboxed step fails here.': 'Each sandboxed step fails here.',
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
    '1 to 63 lowercase letters, digits, and -, starting with a letter or a digit.':
      '1 to 63 lowercase letters, digits, and -, starting with a letter or a digit.',
    Sandbox: 'Sandbox',
    'A sandbox of the run': 'A sandbox of the run',
    'Reached its memory limit': 'Reached its memory limit',
    'Reached its disk limit': 'Reached its disk limit',
    'Refused destinations ({count})': 'Refused destinations ({count})',
    'New sandbox': 'New sandbox',
    'Dagu makes the sandbox and opens a terminal in it, where you can install tools or sign a CLI in.':
      'Dagu makes the sandbox and opens a terminal in it, where you can install tools or sign a CLI in.',
    'A sandbox of this name exists.': 'A sandbox of this name exists.',
    'Open its page': 'Open its page',
    'The web terminal opens shells on this server, not on {node}. On the host of {node}, run:':
      'The web terminal opens shells on this server, not on {node}. On the host of {node}, run:',
    'The sandbox is on the host of the worker {worker}. On that host, run:':
      'The sandbox is on the host of the worker {worker}. On that host, run:',
    'The web terminal opens only with built-in authentication, which tells people apart. On the host of this server, run:':
      'The web terminal opens only with built-in authentication, which tells people apart. On the host of this server, run:',
    'The web terminal opens no sandbox while this server does not let people write and run DAGs. On the host of this server, run:':
      'The web terminal opens no sandbox while this server does not let people write and run DAGs. On the host of this server, run:',
    'Back to sandboxes': 'Back to sandboxes',
    'Not created yet': 'Not created yet',
    'Close the terminal to stop or delete the sandbox.':
      'Close the terminal to stop or delete the sandbox.',
    Digest: 'Digest',
    'A step of a DAG in the namespace {namespace} with this field runs in this sandbox. On the DAG, the field is for every step.':
      'A step of a DAG in the namespace {namespace} with this field runs in this sandbox. On the DAG, the field is for every step.',
    'A step with this field runs in this sandbox. On the DAG, the field is for every step.':
      'A step with this field runs in this sandbox. On the DAG, the field is for every step.',
    'No sandbox named {name}': 'No sandbox named {name}',
    'This host has no sandbox of this name.':
      'This host has no sandbox of this name.',
    'The namespace {namespace} has no sandbox of this name.':
      'The namespace {namespace} has no sandbox of this name.',
    'The deleted namespace has no sandbox of this name.':
      'The deleted namespace has no sandbox of this name.',
    'Names of sandboxes have 1 to 63 lowercase letters, digits, and -, starting with a letter or a digit.':
      'Names of sandboxes have 1 to 63 lowercase letters, digits, and -, starting with a letter or a digit.',
    'Create sandbox {name}': 'Create sandbox {name}',
    'Open the sandbox to sign in': 'Open the sandbox to sign in',
    'Named sandboxes on the host of this server and on the hosts of its workers. The DAGs that use them describe their settings.':
      'Named sandboxes on the host of this server and on the hosts of its workers. The DAGs that use them describe their settings.',
    'This server': 'This server',
    'Cannot run sandboxes': 'Cannot run sandboxes',
    'No worker of this host is connected.':
      'No worker of this host is connected.',
    'No sandboxes on this host': 'No sandboxes on this host',
    '{host} did not answer in time.': '{host} did not answer in time.',
    'The host {host} cannot run a sandbox':
      'The host {host} cannot run a sandbox',
    'Its workers take no sandboxed step until it has what is missing.':
      'Its workers take no sandboxed step until it has what is missing.',
    'The host {host} has no sandbox of this name.':
      'The host {host} has no sandbox of this name.',
    'It is on the host {host}.': 'It is on the host {host}.',
    'It belongs to the namespace {namespace} of its host, which this server does not have.':
      'It belongs to the namespace {namespace} of its host, which this server does not have.',
    'Host only': 'Host only',
    'Only the host of the worker has this namespace, not this server. A run that the host started itself made the sandbox.':
      'Only the host of the worker has this namespace, not this server. A run that the host started itself made the sandbox.',
    'The answer of the worker was lost, so whether it happened is unknown. The list now shows what the host has.':
      'The answer of the worker was lost, so whether it happened is unknown. The list now shows what the host has.',
    'Nothing changed on the host: {reason}':
      'Nothing changed on the host: {reason}',
    'The hosts of some workers are missing: {reason}':
      'The hosts of some workers are missing: {reason}',
    'The web terminal opens shells on this server, not on {node}. On the host {host}, run:':
      'The web terminal opens shells on this server, not on {node}. On the host {host}, run:',
    'The web terminal opens only with built-in authentication, which tells people apart. On the host {host}, run:':
      'The web terminal opens only with built-in authentication, which tells people apart. On the host {host}, run:',
    'The web terminal opens no sandbox while this server does not let people write and run DAGs. On the host {host}, run:':
      'The web terminal opens no sandbox while this server does not let people write and run DAGs. On the host {host}, run:',
    'Agent sign-ins': 'Agent sign-ins',
    CLI: 'CLI',
    'Signed in': 'Signed in',
    'Not signed in': 'Not signed in',
    'Sign in {cli}': 'Sign in {cli}',
    'Sign in again': 'Sign in again',
    'Sign out': 'Sign out',
    'Sign out {cli}': 'Sign out {cli}',
    'An agent step of the namespace {namespace} that runs a CLI without a model connection or a credential of its own uses the sign-in of the CLI on the host where it runs.':
      'An agent step of the namespace {namespace} that runs a CLI without a model connection or a credential of its own uses the sign-in of the CLI on the host where it runs.',
    'An agent step that runs a CLI without a model connection or a credential of its own uses the sign-in of the CLI on the host where it runs.':
      'An agent step that runs a CLI without a model connection or a credential of its own uses the sign-in of the CLI on the host where it runs.',
    'Every agent that uses a sign-in can read it and use it. For a team, or for steps on several workers, use a model connection instead.':
      'Every agent that uses a sign-in can read it and use it. For a team, or for steps on several workers, use a model connection instead.',
    'The agent steps of the namespace {namespace} that run {cli} on this host without a model connection or a credential of their own use this sign-in.':
      'The agent steps of the namespace {namespace} that run {cli} on this host without a model connection or a credential of their own use this sign-in.',
    'The agent steps that run {cli} on this host without a model connection or a credential of their own use this sign-in.':
      'The agent steps that run {cli} on this host without a model connection or a credential of their own use this sign-in.',
    'Dagu runs the sign-in in a sandbox of its own, which it deletes when {cli} ends. Open the link that {cli} shows in any browser.':
      'Dagu runs the sign-in in a sandbox of its own, which it deletes when {cli} ends. Open the link that {cli} shows in any browser.',
    '{cli} is signed in.': '{cli} is signed in.',
    '{cli} is signed in. A retry of the step uses the sign-in when it runs on this host.':
      '{cli} is signed in. A retry of the step uses the sign-in when it runs on this host.',
    '{cli} is signed in. Closing this dialog opens the retry of the step, which uses the sign-in when it runs on this host.':
      '{cli} is signed in. Closing this dialog opens the retry of the step, which uses the sign-in when it runs on this host.',
    '{cli} has no sign-in yet.': '{cli} has no sign-in yet.',
    'This deletes the credential of {cli}. Agent steps that used it run without it until a person signs {cli} in again.':
      'This deletes the credential of {cli}. Agent steps that used it run without it until a person signs {cli} in again.',
    'The step ran on the host of the worker {worker}, which this server cannot reach now. On that host, run the command that the error of the step names.':
      'The step ran on the host of the worker {worker}, which this server cannot reach now. On that host, run the command that the error of the step names.',
    Stopping: 'Stopping',
    'It saves its files and stops, which can take minutes.':
      'It saves its files and stops, which can take minutes.',
    'May lack changes': 'May lack changes',
    'Its kept files may lack changes that steps made: {reason}':
      'Its kept files may lack changes that steps made: {reason}',
    'Its kept files may lack changes that steps made':
      'Its kept files may lack changes that steps made',
    'Empty for {image}, the default of this host.':
      'Empty for {image}, the default of this host.',
    'Empty for the default image of the host.':
      'Empty for the default image of the host.',
    'Its sizes are the defaults of this host: CPUs {cpus}, memory {memory} GiB, disk {disk} GiB.':
      'Its sizes are the defaults of this host: CPUs {cpus}, memory {memory} GiB, disk {disk} GiB.',
    "Couldn't read the settings of the host: {reason}":
      "Couldn't read the settings of the host: {reason}",
    '{name} {used} of {limit}': '{name} {used} of {limit}',
    '{name} {used}, no limit': '{name} {used}, no limit',
    'Unused sandboxes kept until deleted':
      'Unused sandboxes kept until deleted',
    'Unused sandboxes deleted after 1 day':
      'Unused sandboxes deleted after 1 day',
    'Unused sandboxes deleted after {count} days':
      'Unused sandboxes deleted after {count} days',
    'Sandbox settings': 'Sandbox settings',
    'Sandbox settings of {host}': 'Sandbox settings of {host}',
    'For the sandboxes of this host. Saving applies them at once. An empty field takes its default.':
      'For the sandboxes of this host. Saving applies them at once. An empty field takes its default.',
    'For the sandboxes of the host {host}. Saving applies them at once. An empty field takes its default.':
      'For the sandboxes of the host {host}. Saving applies them at once. An empty field takes its default.',
    'All sandboxes together': 'All sandboxes together',
    'Memory and CPUs count the sandboxes that run at once; disk counts every image and sandbox. A lower limit stops nothing that runs.':
      'Memory and CPUs count the sandboxes that run at once; disk counts every image and sandbox. A lower limit stops nothing that runs.',
    'New sandboxes': 'New sandboxes',
    'What a new sandbox gets when its DAG leaves a setting out. A sandbox that exists keeps its own.':
      'What a new sandbox gets when its DAG leaves a setting out. A sandbox that exists keeps its own.',
    Deletion: 'Deletion',
    'Delete an unused sandbox after': 'Delete an unused sandbox after',
    days: 'days',
    'Default: {value}': 'Default: {value}',
    'Default: never': 'Default: never',
    'Default: no limit': 'Default: no limit',
    'Set by {variable}': 'Set by {variable}',
    'Set in {file}': 'Set in {file}',
    'Enter a size in GiB, such as 16 or 0.5.':
      'Enter a size in GiB, such as 16 or 0.5.',
    'Enter a whole number, such as 8, or 0 for no limit.':
      'Enter a whole number, such as 8, or 0 for no limit.',
    'Enter a whole number, such as 2.': 'Enter a whole number, such as 2.',
    'Enter a whole number of days, such as 14, or 0 for never.':
      'Enter a whole number of days, such as 14, or 0 for never.',
    'The answer of the worker was lost, so whether the settings changed is unknown. The page now shows what the host has.':
      'The answer of the worker was lost, so whether the settings changed is unknown. The page now shows what the host has.',
    'Disk space': 'Disk space',
    'Images and agent CLIs that Dagu keeps for the sandboxes of this host.':
      'Images and agent CLIs that Dagu keeps for the sandboxes of this host.',
    'Images and agent CLIs that Dagu keeps for the sandboxes of the host {host}.':
      'Images and agent CLIs that Dagu keeps for the sandboxes of the host {host}.',
    'Images and agent CLIs': 'Images and agent CLIs',
    Sandboxes: 'Sandboxes',
    Unused: 'Unused',
    'Delete unused': 'Delete unused',
    'This host keeps no images or agent CLIs.':
      'This host keeps no images or agent CLIs.',
    'Used {time}': 'Used {time}',
    'Needed by {sandboxes}': 'Needed by {sandboxes}',
    'a run or a sign-in': 'a run or a sign-in',
    '{count} runs or sign-ins': '{count} runs or sign-ins',
    'Delete {name}': 'Delete {name}',
    'Delete {name}? Dagu downloads it again when a sandbox needs it.':
      'Delete {name}? Dagu downloads it again when a sandbox needs it.',
    'Delete {name}? Dagu downloads it again when a sandbox needs it, and its tag may then give a newer image.':
      'Delete {name}? Dagu downloads it again when a sandbox needs it, and its tag may then give a newer image.',
    'Delete {count} unused items, {size} in all? Dagu downloads one again when a sandbox needs it.':
      'Delete {count} unused items, {size} in all? Dagu downloads one again when a sandbox needs it.',
    'Delete {count} unused items, {size} in all? Dagu downloads one again when a sandbox needs it, and a tag may then give a newer image.':
      'Delete {count} unused items, {size} in all? Dagu downloads one again when a sandbox needs it, and a tag may then give a newer image.',
    'Deleted {name} and freed {size}.': 'Deleted {name} and freed {size}.',
    'Deleted {count} items and freed {size}.':
      'Deleted {count} items and freed {size}.',
    'Nothing was deleted: each item is in use.':
      'Nothing was deleted: each item is in use.',
    'The host no longer has {name}.': 'The host no longer has {name}.',
    '{usage}: show what uses it': '{usage}: show what uses it',
    '{usage} on the host {host}: show what uses it':
      '{usage} on the host {host}: show what uses it',
  },
  'zh-CN': {
    Beta: 'Beta',
    "Couldn't load the sandboxes": '无法加载沙箱',
    Image: '镜像',
    'Named sandboxes on the host of this server. The DAGs that use them describe their settings.':
      '此服务器所在主机上的命名沙箱。它们的设置由使用它们的 DAG 描述。',
    'Open terminal': '打开终端',
    'Read the sandboxes and check the host again': '重新读取沙箱并再次检查主机',
    Deleted: '已删除',
    'This namespace no longer exists. A namespace created again under its name has none of its sandboxes.':
      '此命名空间已不存在。以其名称重新创建的命名空间不含它的任何沙箱。',
    'This host cannot run a sandbox': '此主机无法运行沙箱',
    'Each sandboxed step fails here until the host has what is missing.':
      '在主机补齐缺少的内容之前，这里的每个沙箱步骤都会失败。',
    'Each sandboxed step fails here.': '这里的每个沙箱步骤都会失败。',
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
    '1 to 63 lowercase letters, digits, and -, starting with a letter or a digit.':
      '1 到 63 个小写字母、数字和 -，以字母或数字开头。',
    Sandbox: '沙箱',
    'A sandbox of the run': '本次运行的沙箱',
    'Reached its memory limit': '达到内存上限',
    'Reached its disk limit': '达到磁盘上限',
    'Refused destinations ({count})': '被拒绝的目标（{count}）',
    'New sandbox': '新建沙箱',
    'Dagu makes the sandbox and opens a terminal in it, where you can install tools or sign a CLI in.':
      'Dagu 会创建沙箱并在其中打开终端，你可以在其中安装工具或登录 CLI。',
    'A sandbox of this name exists.': '已存在同名沙箱。',
    'Open its page': '打开其页面',
    'The web terminal opens shells on this server, not on {node}. On the host of {node}, run:':
      'Web 终端只在此服务器上打开 shell，而不是在 {node} 上。请在 {node} 的主机上运行：',
    'The sandbox is on the host of the worker {worker}. On that host, run:':
      '沙箱位于 Worker {worker} 的主机上。请在该主机上运行：',
    'The web terminal opens only with built-in authentication, which tells people apart. On the host of this server, run:':
      'Web 终端仅在使用内置认证时打开，内置认证可以区分每个人。请在此服务器的主机上运行：',
    'The web terminal opens no sandbox while this server does not let people write and run DAGs. On the host of this server, run:':
      '此服务器不允许编写和运行 DAG，因此 Web 终端不会打开沙箱。请在此服务器的主机上运行：',
    'Back to sandboxes': '返回沙箱',
    'Not created yet': '尚未创建',
    'Close the terminal to stop or delete the sandbox.':
      '关闭终端后才能停止或删除沙箱。',
    Digest: '摘要',
    'A step of a DAG in the namespace {namespace} with this field runs in this sandbox. On the DAG, the field is for every step.':
      '命名空间 {namespace} 中 DAG 的步骤若带有此字段，就会在此沙箱中运行。写在 DAG 上时，该字段作用于每个步骤。',
    'A step with this field runs in this sandbox. On the DAG, the field is for every step.':
      '带有此字段的步骤会在此沙箱中运行。写在 DAG 上时，该字段作用于每个步骤。',
    'No sandbox named {name}': '没有名为 {name} 的沙箱',
    'This host has no sandbox of this name.': '此主机上没有该名称的沙箱。',
    'The namespace {namespace} has no sandbox of this name.':
      '命名空间 {namespace} 中没有该名称的沙箱。',
    'The deleted namespace has no sandbox of this name.':
      '已删除的命名空间中没有该名称的沙箱。',
    'Names of sandboxes have 1 to 63 lowercase letters, digits, and -, starting with a letter or a digit.':
      '沙箱名称由 1 到 63 个小写字母、数字和 - 组成，以字母或数字开头。',
    'Create sandbox {name}': '创建沙箱 {name}',
    'Open the sandbox to sign in': '打开沙箱以登录',
    'Named sandboxes on the host of this server and on the hosts of its workers. The DAGs that use them describe their settings.':
      '此服务器所在主机及其 Worker 所在主机上的命名沙箱。它们的设置由使用它们的 DAG 描述。',
    'This server': '此服务器',
    'Cannot run sandboxes': '无法运行沙箱',
    'No worker of this host is connected.': '此主机没有已连接的 Worker。',
    'No sandboxes on this host': '此主机上没有沙箱',
    '{host} did not answer in time.': '{host} 未能及时响应。',
    'The host {host} cannot run a sandbox': '主机 {host} 无法运行沙箱',
    'Its workers take no sandboxed step until it has what is missing.':
      '在主机补齐缺少的内容之前，它的 Worker 不会接受沙箱步骤。',
    'The host {host} has no sandbox of this name.':
      '主机 {host} 上没有该名称的沙箱。',
    'It is on the host {host}.': '它位于主机 {host} 上。',
    'It belongs to the namespace {namespace} of its host, which this server does not have.':
      '它属于其主机上的命名空间 {namespace}，此服务器没有该命名空间。',
    'Host only': '仅限主机',
    'Only the host of the worker has this namespace, not this server. A run that the host started itself made the sandbox.':
      '只有该 Worker 的主机有此命名空间，此服务器没有。该沙箱由主机自行启动的运行创建。',
    'The answer of the worker was lost, so whether it happened is unknown. The list now shows what the host has.':
      'Worker 的响应丢失，因此无法确定操作是否已执行。列表现在显示主机上的实际情况。',
    'Nothing changed on the host: {reason}': '主机上没有任何更改：{reason}',
    'The hosts of some workers are missing: {reason}':
      '部分 Worker 的主机未列出：{reason}',
    'The web terminal opens shells on this server, not on {node}. On the host {host}, run:':
      'Web 终端在此服务器上打开 shell，而不是在 {node} 上。请在主机 {host} 上运行：',
    'The web terminal opens only with built-in authentication, which tells people apart. On the host {host}, run:':
      'Web 终端仅在使用内置认证时打开，内置认证可以区分每个人。请在主机 {host} 上运行：',
    'The web terminal opens no sandbox while this server does not let people write and run DAGs. On the host {host}, run:':
      '此服务器不允许编写和运行 DAG，因此 Web 终端不会打开沙箱。请在主机 {host} 上运行：',
    'Agent sign-ins': 'Agent 登录',
    CLI: 'CLI',
    'Signed in': '已登录',
    'Not signed in': '未登录',
    'Sign in {cli}': '登录 {cli}',
    'Sign in again': '重新登录',
    'Sign out': '退出登录',
    'Sign out {cli}': '退出 {cli} 的登录',
    'An agent step of the namespace {namespace} that runs a CLI without a model connection or a credential of its own uses the sign-in of the CLI on the host where it runs.':
      '命名空间 {namespace} 中的 Agent 步骤在没有模型连接或自有凭据的情况下运行 CLI 时，会使用该 CLI 在其运行主机上的登录。',
    'An agent step that runs a CLI without a model connection or a credential of its own uses the sign-in of the CLI on the host where it runs.':
      'Agent 步骤在没有模型连接或自有凭据的情况下运行 CLI 时，会使用该 CLI 在其运行主机上的登录。',
    'Every agent that uses a sign-in can read it and use it. For a team, or for steps on several workers, use a model connection instead.':
      '使用登录的每个 Agent 都可以读取并使用它。团队使用，或步骤在多个 Worker 上运行时，请改用模型连接。',
    'The agent steps of the namespace {namespace} that run {cli} on this host without a model connection or a credential of their own use this sign-in.':
      '命名空间 {namespace} 中在此主机上运行 {cli} 且没有模型连接或自有凭据的 Agent 步骤会使用此登录。',
    'The agent steps that run {cli} on this host without a model connection or a credential of their own use this sign-in.':
      '在此主机上运行 {cli} 且没有模型连接或自有凭据的 Agent 步骤会使用此登录。',
    'Dagu runs the sign-in in a sandbox of its own, which it deletes when {cli} ends. Open the link that {cli} shows in any browser.':
      'Dagu 在专用沙箱中运行登录，并在 {cli} 结束时删除该沙箱。请在任意浏览器中打开 {cli} 显示的链接。',
    '{cli} is signed in.': '{cli} 已登录。',
    '{cli} is signed in. A retry of the step uses the sign-in when it runs on this host.':
      '{cli} 已登录。重试该步骤时，若它在此主机上运行，就会使用此登录。',
    '{cli} is signed in. Closing this dialog opens the retry of the step, which uses the sign-in when it runs on this host.':
      '{cli} 已登录。关闭此对话框后将打开该步骤的重试；重试在此主机上运行时会使用此登录。',
    '{cli} has no sign-in yet.': '{cli} 尚未登录。',
    'This deletes the credential of {cli}. Agent steps that used it run without it until a person signs {cli} in again.':
      '这会删除 {cli} 的凭据。使用过它的 Agent 步骤在有人重新登录 {cli} 之前将在没有它的情况下运行。',
    'The step ran on the host of the worker {worker}, which this server cannot reach now. On that host, run the command that the error of the step names.':
      '该步骤在 Worker {worker} 的主机上运行，此服务器目前无法连接到它。请在该主机上运行步骤错误中给出的命令。',
    Stopping: '正在停止',
    'It saves its files and stops, which can take minutes.':
      '它正在保存文件并停止，这可能需要几分钟。',
    'May lack changes': '可能缺少更改',
    'Its kept files may lack changes that steps made: {reason}':
      '它保留的文件可能缺少步骤所做的更改：{reason}',
    'Its kept files may lack changes that steps made':
      '它保留的文件可能缺少步骤所做的更改',
    'Empty for {image}, the default of this host.':
      '留空则使用 {image}，即此主机的默认值。',
    'Empty for the default image of the host.': '留空则使用主机的默认镜像。',
    'Its sizes are the defaults of this host: CPUs {cpus}, memory {memory} GiB, disk {disk} GiB.':
      '其规格为此主机的默认值：CPU {cpus}，内存 {memory} GiB，磁盘 {disk} GiB。',
    "Couldn't read the settings of the host: {reason}":
      '无法读取主机的设置：{reason}',
    '{name} {used} of {limit}': '{name} {used} / {limit}',
    '{name} {used}, no limit': '{name} {used}，无限制',
    'Unused sandboxes kept until deleted': '未使用的沙箱一直保留，直到被删除',
    'Unused sandboxes deleted after 1 day': '未使用的沙箱在 1 天后删除',
    'Unused sandboxes deleted after {count} days':
      '未使用的沙箱在 {count} 天后删除',
    'Sandbox settings': '沙箱设置',
    'Sandbox settings of {host}': '{host} 的沙箱设置',
    'For the sandboxes of this host. Saving applies them at once. An empty field takes its default.':
      '适用于此主机的沙箱。保存后立即生效。留空的字段使用其默认值。',
    'For the sandboxes of the host {host}. Saving applies them at once. An empty field takes its default.':
      '适用于主机 {host} 的沙箱。保存后立即生效。留空的字段使用其默认值。',
    'All sandboxes together': '所有沙箱合计',
    'Memory and CPUs count the sandboxes that run at once; disk counts every image and sandbox. A lower limit stops nothing that runs.':
      '内存和 CPU 计入同时运行的沙箱；磁盘计入所有镜像和沙箱。调低限制不会停止任何正在运行的沙箱。',
    'New sandboxes': '新沙箱',
    'What a new sandbox gets when its DAG leaves a setting out. A sandbox that exists keeps its own.':
      'DAG 未指定某项设置时，新沙箱获得的值。已有的沙箱保留自己的设置。',
    Deletion: '删除',
    'Delete an unused sandbox after': '未使用的沙箱删除期限',
    days: '天',
    'Default: {value}': '默认：{value}',
    'Default: never': '默认：永不删除',
    'Default: no limit': '默认：无限制',
    'Set by {variable}': '由 {variable} 设置',
    'Set in {file}': '在 {file} 中设置',
    'Enter a size in GiB, such as 16 or 0.5.':
      '请输入以 GiB 为单位的大小，例如 16 或 0.5。',
    'Enter a whole number, such as 8, or 0 for no limit.':
      '请输入整数，例如 8；0 表示无限制。',
    'Enter a whole number, such as 2.': '请输入整数，例如 2。',
    'Enter a whole number of days, such as 14, or 0 for never.':
      '请输入整数天数，例如 14；0 表示永不删除。',
    'The answer of the worker was lost, so whether the settings changed is unknown. The page now shows what the host has.':
      'Worker 的响应丢失，因此无法确定设置是否已更改。页面现在显示主机上的实际情况。',
    'Disk space': '磁盘空间',
    'Images and agent CLIs that Dagu keeps for the sandboxes of this host.':
      'Dagu 为此主机上的沙箱保留的镜像和智能体 CLI。',
    'Images and agent CLIs that Dagu keeps for the sandboxes of the host {host}.':
      'Dagu 为主机 {host} 上的沙箱保留的镜像和智能体 CLI。',
    'Images and agent CLIs': '镜像和智能体 CLI',
    Sandboxes: '沙箱',
    Unused: '未使用',
    'Delete unused': '删除未使用项',
    'This host keeps no images or agent CLIs.':
      '此主机没有保留任何镜像或智能体 CLI。',
    'Used {time}': '上次使用：{time}',
    'Needed by {sandboxes}': '需要它的沙箱：{sandboxes}',
    'a run or a sign-in': '一次运行或登录',
    '{count} runs or sign-ins': '{count} 次运行或登录',
    'Delete {name}': '删除 {name}',
    'Delete {name}? Dagu downloads it again when a sandbox needs it.':
      '删除 {name}？沙箱需要时，Dagu 会重新下载它。',
    'Delete {name}? Dagu downloads it again when a sandbox needs it, and its tag may then give a newer image.':
      '删除 {name}？沙箱需要时，Dagu 会重新下载它，届时其标签可能指向更新的镜像。',
    'Delete {count} unused items, {size} in all? Dagu downloads one again when a sandbox needs it.':
      '删除 {count} 个未使用项，共 {size}？沙箱需要其中某项时，Dagu 会重新下载它。',
    'Delete {count} unused items, {size} in all? Dagu downloads one again when a sandbox needs it, and a tag may then give a newer image.':
      '删除 {count} 个未使用项，共 {size}？沙箱需要其中某项时，Dagu 会重新下载它，届时标签可能指向更新的镜像。',
    'Deleted {name} and freed {size}.': '已删除 {name}，释放了 {size}。',
    'Deleted {count} items and freed {size}.':
      '已删除 {count} 项，释放了 {size}。',
    'Nothing was deleted: each item is in use.':
      '未删除任何内容：每一项都在使用中。',
    'The host no longer has {name}.': '主机上已没有 {name}。',
    '{usage}: show what uses it': '{usage}：查看占用情况',
    '{usage} on the host {host}: show what uses it':
      '{usage}（主机 {host}）：查看占用情况',
  },
  ja: {
    Beta: 'ベータ',
    "Couldn't load the sandboxes": 'サンドボックスを読み込めませんでした',
    Image: 'イメージ',
    'Named sandboxes on the host of this server. The DAGs that use them describe their settings.':
      'このサーバーのホストにある名前付きサンドボックスです。設定は、それを使う DAG に記述します。',
    'Open terminal': 'ターミナルを開く',
    'Read the sandboxes and check the host again':
      'サンドボックスを読み直し、ホストを再確認する',
    Deleted: '削除済み',
    'This namespace no longer exists. A namespace created again under its name has none of its sandboxes.':
      'この名前空間はもう存在しません。同じ名前で作り直した名前空間には、そのサンドボックスはありません。',
    'This host cannot run a sandbox':
      'このホストではサンドボックスを実行できません',
    'Each sandboxed step fails here until the host has what is missing.':
      '不足しているものをホストに追加するまで、サンドボックスを使うステップはここですべて失敗します。',
    'Each sandboxed step fails here.':
      'サンドボックスを使うステップはここですべて失敗します。',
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
    '1 to 63 lowercase letters, digits, and -, starting with a letter or a digit.':
      '小文字、数字、- を 1〜63 文字。先頭は文字か数字です。',
    Sandbox: 'サンドボックス',
    'A sandbox of the run': '実行のサンドボックス',
    'Reached its memory limit': 'メモリ上限に達しました',
    'Reached its disk limit': 'ディスク上限に達しました',
    'Refused destinations ({count})': '拒否した宛先（{count}）',
    'New sandbox': '新しいサンドボックス',
    'Dagu makes the sandbox and opens a terminal in it, where you can install tools or sign a CLI in.':
      'Dagu がサンドボックスを作成し、その中でターミナルを開きます。ツールのインストールや CLI へのサインインができます。',
    'A sandbox of this name exists.':
      'この名前のサンドボックスは既にあります。',
    'Open its page': 'そのページを開く',
    'The web terminal opens shells on this server, not on {node}. On the host of {node}, run:':
      'Web ターミナルは {node} ではなく、このサーバーでシェルを開きます。{node} のホストで次を実行してください：',
    'The sandbox is on the host of the worker {worker}. On that host, run:':
      'サンドボックスはワーカー {worker} のホストにあります。そのホストで次を実行してください：',
    'The web terminal opens only with built-in authentication, which tells people apart. On the host of this server, run:':
      'Web ターミナルは、利用者を区別できる組み込み認証でのみ開きます。このサーバーのホストで次を実行してください：',
    'The web terminal opens no sandbox while this server does not let people write and run DAGs. On the host of this server, run:':
      'このサーバーでは DAG の編集と実行が許可されていないため、Web ターミナルはサンドボックスを開きません。このサーバーのホストで次を実行してください：',
    'Back to sandboxes': 'サンドボックス一覧に戻る',
    'Not created yet': '未作成',
    'Close the terminal to stop or delete the sandbox.':
      'サンドボックスを停止または削除するには、ターミナルを閉じてください。',
    Digest: 'ダイジェスト',
    'A step of a DAG in the namespace {namespace} with this field runs in this sandbox. On the DAG, the field is for every step.':
      '名前空間 {namespace} の DAG で、このフィールドを持つステップはこのサンドボックスで動きます。DAG に書くと、すべてのステップに適用されます。',
    'A step with this field runs in this sandbox. On the DAG, the field is for every step.':
      'このフィールドを持つステップはこのサンドボックスで動きます。DAG に書くと、すべてのステップに適用されます。',
    'No sandbox named {name}': '{name} という名前のサンドボックスはありません',
    'This host has no sandbox of this name.':
      'このホストに、この名前のサンドボックスはありません。',
    'The namespace {namespace} has no sandbox of this name.':
      '名前空間 {namespace} に、この名前のサンドボックスはありません。',
    'The deleted namespace has no sandbox of this name.':
      '削除された名前空間に、この名前のサンドボックスはありません。',
    'Names of sandboxes have 1 to 63 lowercase letters, digits, and -, starting with a letter or a digit.':
      'サンドボックスの名前は、小文字、数字、- の 1〜63 文字で、先頭は文字か数字です。',
    'Create sandbox {name}': 'サンドボックス {name} を作成',
    'Open the sandbox to sign in': 'サンドボックスを開いてサインイン',
    'Named sandboxes on the host of this server and on the hosts of its workers. The DAGs that use them describe their settings.':
      'このサーバーのホストと、そのワーカーのホストにある名前付きサンドボックスです。設定は、それを使う DAG に記述します。',
    'This server': 'このサーバー',
    'Cannot run sandboxes': 'サンドボックスを実行できません',
    'No worker of this host is connected.':
      'このホストのワーカーは接続されていません。',
    'No sandboxes on this host': 'このホストにサンドボックスはありません',
    '{host} did not answer in time.':
      '{host} から時間内に応答がありませんでした。',
    'The host {host} cannot run a sandbox':
      'ホスト {host} ではサンドボックスを実行できません',
    'Its workers take no sandboxed step until it has what is missing.':
      '不足しているものをホストに追加するまで、そのワーカーはサンドボックスを使うステップを受け付けません。',
    'The host {host} has no sandbox of this name.':
      'ホスト {host} に、この名前のサンドボックスはありません。',
    'It is on the host {host}.': 'ホスト {host} にあります。',
    'It belongs to the namespace {namespace} of its host, which this server does not have.':
      'このサンドボックスは、そのホストの名前空間 {namespace} のものです。このサーバーにその名前空間はありません。',
    'Host only': 'ホストのみ',
    'Only the host of the worker has this namespace, not this server. A run that the host started itself made the sandbox.':
      'この名前空間はワーカーのホストにだけあり、このサーバーにはありません。ホスト自身が開始した実行がこのサンドボックスを作りました。',
    'The answer of the worker was lost, so whether it happened is unknown. The list now shows what the host has.':
      'ワーカーからの応答が失われたため、操作が行われたかどうかは不明です。一覧には現在のホストの状態が表示されます。',
    'Nothing changed on the host: {reason}':
      'ホストでは何も変更されていません：{reason}',
    'The hosts of some workers are missing: {reason}':
      '一部のワーカーのホストが表示されていません：{reason}',
    'The web terminal opens shells on this server, not on {node}. On the host {host}, run:':
      'Web ターミナルは {node} ではなく、このサーバーでシェルを開きます。ホスト {host} で次を実行してください：',
    'The web terminal opens only with built-in authentication, which tells people apart. On the host {host}, run:':
      'Web ターミナルは、利用者を区別できる組み込み認証でのみ開きます。ホスト {host} で次を実行してください：',
    'The web terminal opens no sandbox while this server does not let people write and run DAGs. On the host {host}, run:':
      'このサーバーでは DAG の編集と実行が許可されていないため、Web ターミナルはサンドボックスを開きません。ホスト {host} で次を実行してください：',
    'Agent sign-ins': 'エージェントのサインイン',
    CLI: 'CLI',
    'Signed in': 'サインイン済み',
    'Not signed in': '未サインイン',
    'Sign in {cli}': '{cli} にサインイン',
    'Sign in again': '再度サインイン',
    'Sign out': 'サインアウト',
    'Sign out {cli}': '{cli} からサインアウト',
    'An agent step of the namespace {namespace} that runs a CLI without a model connection or a credential of its own uses the sign-in of the CLI on the host where it runs.':
      '名前空間 {namespace} のエージェントステップが、モデル接続も独自の認証情報もなしに CLI を実行すると、実行するホストにあるその CLI のサインインを使います。',
    'An agent step that runs a CLI without a model connection or a credential of its own uses the sign-in of the CLI on the host where it runs.':
      'エージェントステップが、モデル接続も独自の認証情報もなしに CLI を実行すると、実行するホストにあるその CLI のサインインを使います。',
    'Every agent that uses a sign-in can read it and use it. For a team, or for steps on several workers, use a model connection instead.':
      'サインインを使うエージェントはすべて、それを読み取って使えます。チームで使う場合や、複数のワーカーでステップを実行する場合は、代わりにモデル接続を使ってください。',
    'The agent steps of the namespace {namespace} that run {cli} on this host without a model connection or a credential of their own use this sign-in.':
      '名前空間 {namespace} で、このホスト上でモデル接続も独自の認証情報もなしに {cli} を実行するエージェントステップは、このサインインを使います。',
    'The agent steps that run {cli} on this host without a model connection or a credential of their own use this sign-in.':
      'このホスト上でモデル接続も独自の認証情報もなしに {cli} を実行するエージェントステップは、このサインインを使います。',
    'Dagu runs the sign-in in a sandbox of its own, which it deletes when {cli} ends. Open the link that {cli} shows in any browser.':
      'Dagu はサインイン専用のサンドボックスでサインインを実行し、{cli} の終了時に削除します。{cli} が表示するリンクを任意のブラウザで開いてください。',
    '{cli} is signed in.': '{cli} はサインイン済みです。',
    '{cli} is signed in. A retry of the step uses the sign-in when it runs on this host.':
      '{cli} はサインイン済みです。ステップを再試行すると、このホストで実行される場合にこのサインインを使います。',
    '{cli} is signed in. Closing this dialog opens the retry of the step, which uses the sign-in when it runs on this host.':
      '{cli} はサインイン済みです。このダイアログを閉じるとステップの再試行が開きます。再試行はこのホストで実行される場合にこのサインインを使います。',
    '{cli} has no sign-in yet.': '{cli} はまだサインインしていません。',
    'This deletes the credential of {cli}. Agent steps that used it run without it until a person signs {cli} in again.':
      '{cli} の認証情報を削除します。それを使っていたエージェントステップは、再度 {cli} にサインインするまで、それなしで実行されます。',
    'The step ran on the host of the worker {worker}, which this server cannot reach now. On that host, run the command that the error of the step names.':
      'ステップはワーカー {worker} のホストで実行されましたが、このサーバーは現在そのワーカーに接続できません。そのホストで、ステップのエラーに示されたコマンドを実行してください。',
    Stopping: '停止中',
    'It saves its files and stops, which can take minutes.':
      'ファイルを保存してから停止します。数分かかることがあります。',
    'May lack changes': '変更が欠けている可能性',
    'Its kept files may lack changes that steps made: {reason}':
      '保持されたファイルには、ステップによる変更が欠けている可能性があります：{reason}',
    'Its kept files may lack changes that steps made':
      '保持されたファイルには、ステップによる変更が欠けている可能性があります',
    'Empty for {image}, the default of this host.':
      '空欄なら、このホストの既定値 {image} を使います。',
    'Empty for the default image of the host.':
      '空欄なら、ホストの既定のイメージを使います。',
    'Its sizes are the defaults of this host: CPUs {cpus}, memory {memory} GiB, disk {disk} GiB.':
      'サイズはこのホストの既定値です：CPU {cpus}、メモリ {memory} GiB、ディスク {disk} GiB。',
    "Couldn't read the settings of the host: {reason}":
      'ホストの設定を読み込めませんでした：{reason}',
    '{name} {used} of {limit}': '{name} {used} / {limit}',
    '{name} {used}, no limit': '{name} {used}、上限なし',
    'Unused sandboxes kept until deleted':
      '未使用のサンドボックスは削除するまで残ります',
    'Unused sandboxes deleted after 1 day':
      '未使用のサンドボックスは 1 日後に削除',
    'Unused sandboxes deleted after {count} days':
      '未使用のサンドボックスは {count} 日後に削除',
    'Sandbox settings': 'サンドボックス設定',
    'Sandbox settings of {host}': '{host} のサンドボックス設定',
    'For the sandboxes of this host. Saving applies them at once. An empty field takes its default.':
      'このホストのサンドボックスに適用されます。保存するとすぐに反映されます。空欄の項目には既定値が使われます。',
    'For the sandboxes of the host {host}. Saving applies them at once. An empty field takes its default.':
      'ホスト {host} のサンドボックスに適用されます。保存するとすぐに反映されます。空欄の項目には既定値が使われます。',
    'All sandboxes together': 'すべてのサンドボックスの合計',
    'Memory and CPUs count the sandboxes that run at once; disk counts every image and sandbox. A lower limit stops nothing that runs.':
      'メモリと CPU は同時に動くサンドボックスの合計、ディスクはすべてのイメージとサンドボックスの合計です。上限を下げても、動いているものは止まりません。',
    'New sandboxes': '新しいサンドボックス',
    'What a new sandbox gets when its DAG leaves a setting out. A sandbox that exists keeps its own.':
      'DAG が設定を省いたときに、新しいサンドボックスに与える値です。既存のサンドボックスは自分の設定を保ちます。',
    Deletion: '削除',
    'Delete an unused sandbox after': '未使用のサンドボックスを削除するまで',
    days: '日',
    'Default: {value}': '既定値：{value}',
    'Default: never': '既定値：削除しない',
    'Default: no limit': '既定値：上限なし',
    'Set by {variable}': '{variable} で設定',
    'Set in {file}': '{file} で設定',
    'Enter a size in GiB, such as 16 or 0.5.':
      'GiB 単位でサイズを入力してください（例：16、0.5）。',
    'Enter a whole number, such as 8, or 0 for no limit.':
      '整数を入力してください（例：8）。0 は上限なしです。',
    'Enter a whole number, such as 2.': '整数を入力してください（例：2）。',
    'Enter a whole number of days, such as 14, or 0 for never.':
      '日数を整数で入力してください（例：14）。0 は削除しないことを表します。',
    'The answer of the worker was lost, so whether the settings changed is unknown. The page now shows what the host has.':
      'ワーカーからの応答が失われたため、設定が変わったかどうかは不明です。ページには現在のホストの状態が表示されます。',
    'Disk space': 'ディスク容量',
    'Images and agent CLIs that Dagu keeps for the sandboxes of this host.':
      'このホストのサンドボックス用に Dagu が保持しているイメージとエージェント CLI です。',
    'Images and agent CLIs that Dagu keeps for the sandboxes of the host {host}.':
      'ホスト {host} のサンドボックス用に Dagu が保持しているイメージとエージェント CLI です。',
    'Images and agent CLIs': 'イメージとエージェント CLI',
    Sandboxes: 'サンドボックス',
    Unused: '未使用',
    'Delete unused': '未使用分を削除',
    'This host keeps no images or agent CLIs.':
      'このホストが保持しているイメージやエージェント CLI はありません。',
    'Used {time}': '最終使用：{time}',
    'Needed by {sandboxes}': '必要としているサンドボックス：{sandboxes}',
    'a run or a sign-in': '実行またはサインイン',
    '{count} runs or sign-ins': '実行またはサインイン {count} 件',
    'Delete {name}': '{name} を削除',
    'Delete {name}? Dagu downloads it again when a sandbox needs it.':
      '{name} を削除しますか？サンドボックスで必要になると、Dagu がもう一度ダウンロードします。',
    'Delete {name}? Dagu downloads it again when a sandbox needs it, and its tag may then give a newer image.':
      '{name} を削除しますか？サンドボックスで必要になると、Dagu がもう一度ダウンロードします。そのとき、タグがより新しいイメージを指していることがあります。',
    'Delete {count} unused items, {size} in all? Dagu downloads one again when a sandbox needs it.':
      '未使用の {count} 件、合計 {size} を削除しますか？サンドボックスで必要になると、Dagu がもう一度ダウンロードします。',
    'Delete {count} unused items, {size} in all? Dagu downloads one again when a sandbox needs it, and a tag may then give a newer image.':
      '未使用の {count} 件、合計 {size} を削除しますか？サンドボックスで必要になると、Dagu がもう一度ダウンロードします。そのとき、タグがより新しいイメージを指していることがあります。',
    'Deleted {name} and freed {size}.':
      '{name} を削除し、{size} を解放しました。',
    'Deleted {count} items and freed {size}.':
      '{count} 件を削除し、{size} を解放しました。',
    'Nothing was deleted: each item is in use.':
      '何も削除されませんでした。どれも使用中です。',
    'The host no longer has {name}.': 'ホストにはもう {name} がありません。',
    '{usage}: show what uses it': '{usage}：使用内容を表示',
    '{usage} on the host {host}: show what uses it':
      '{usage}（ホスト {host}）：使用内容を表示',
  },
  de: {
    Beta: 'Beta',
    "Couldn't load the sandboxes": 'Die Sandboxes konnten nicht geladen werden',
    Image: 'Image',
    'Named sandboxes on the host of this server. The DAGs that use them describe their settings.':
      'Benannte Sandboxes auf dem Host dieses Servers. Ihre Einstellungen beschreiben die DAGs, die sie verwenden.',
    'Open terminal': 'Terminal öffnen',
    'Read the sandboxes and check the host again':
      'Sandboxes neu lesen und den Host erneut prüfen',
    Deleted: 'Gelöscht',
    'This namespace no longer exists. A namespace created again under its name has none of its sandboxes.':
      'Dieser Namespace existiert nicht mehr. Ein unter seinem Namen neu erstellter Namespace hat keine seiner Sandboxes.',
    'This host cannot run a sandbox':
      'Dieser Host kann keine Sandbox ausführen',
    'Each sandboxed step fails here until the host has what is missing.':
      'Jeder Schritt mit Sandbox schlägt hier fehl, bis der Host hat, was fehlt.',
    'Each sandboxed step fails here.':
      'Jeder Schritt mit Sandbox schlägt hier fehl.',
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
    '1 to 63 lowercase letters, digits, and -, starting with a letter or a digit.':
      '1 bis 63 Kleinbuchstaben, Ziffern und -, beginnend mit einem Buchstaben oder einer Ziffer.',
    Sandbox: 'Sandbox',
    'A sandbox of the run': 'Eine Sandbox des Laufs',
    'Reached its memory limit': 'Speicherlimit erreicht',
    'Reached its disk limit': 'Datenträgerlimit erreicht',
    'Refused destinations ({count})': 'Abgelehnte Ziele ({count})',
    'New sandbox': 'Neue Sandbox',
    'Dagu makes the sandbox and opens a terminal in it, where you can install tools or sign a CLI in.':
      'Dagu erstellt die Sandbox und öffnet darin ein Terminal, in dem Sie Werkzeuge installieren oder eine CLI anmelden können.',
    'A sandbox of this name exists.':
      'Eine Sandbox dieses Namens existiert bereits.',
    'Open its page': 'Ihre Seite öffnen',
    'The web terminal opens shells on this server, not on {node}. On the host of {node}, run:':
      'Das Web-Terminal öffnet Shells auf diesem Server, nicht auf {node}. Führen Sie auf dem Host von {node} aus:',
    'The sandbox is on the host of the worker {worker}. On that host, run:':
      'Die Sandbox liegt auf dem Host des Workers {worker}. Führen Sie auf diesem Host aus:',
    'The web terminal opens only with built-in authentication, which tells people apart. On the host of this server, run:':
      'Das Web-Terminal öffnet sich nur mit der integrierten Authentifizierung, die Personen unterscheidet. Führen Sie auf dem Host dieses Servers aus:',
    'The web terminal opens no sandbox while this server does not let people write and run DAGs. On the host of this server, run:':
      'Das Web-Terminal öffnet keine Sandbox, solange dieser Server das Schreiben und Ausführen von DAGs nicht zulässt. Führen Sie auf dem Host dieses Servers aus:',
    'Back to sandboxes': 'Zurück zu den Sandboxes',
    'Not created yet': 'Noch nicht erstellt',
    'Close the terminal to stop or delete the sandbox.':
      'Schließen Sie das Terminal, um die Sandbox zu stoppen oder zu löschen.',
    Digest: 'Digest',
    'A step of a DAG in the namespace {namespace} with this field runs in this sandbox. On the DAG, the field is for every step.':
      'Ein Schritt eines DAG im Namespace {namespace} mit diesem Feld läuft in dieser Sandbox. Auf dem DAG gilt das Feld für jeden Schritt.',
    'A step with this field runs in this sandbox. On the DAG, the field is for every step.':
      'Ein Schritt mit diesem Feld läuft in dieser Sandbox. Auf dem DAG gilt das Feld für jeden Schritt.',
    'No sandbox named {name}': 'Keine Sandbox namens {name}',
    'This host has no sandbox of this name.':
      'Dieser Host hat keine Sandbox dieses Namens.',
    'The namespace {namespace} has no sandbox of this name.':
      'Der Namespace {namespace} hat keine Sandbox dieses Namens.',
    'The deleted namespace has no sandbox of this name.':
      'Der gelöschte Namespace hat keine Sandbox dieses Namens.',
    'Names of sandboxes have 1 to 63 lowercase letters, digits, and -, starting with a letter or a digit.':
      'Namen von Sandboxes haben 1 bis 63 Kleinbuchstaben, Ziffern und -, beginnend mit einem Buchstaben oder einer Ziffer.',
    'Create sandbox {name}': 'Sandbox {name} erstellen',
    'Open the sandbox to sign in': 'Sandbox zum Anmelden öffnen',
    'Named sandboxes on the host of this server and on the hosts of its workers. The DAGs that use them describe their settings.':
      'Benannte Sandboxes auf dem Host dieses Servers und auf den Hosts seiner Worker. Ihre Einstellungen beschreiben die DAGs, die sie verwenden.',
    'This server': 'Dieser Server',
    'Cannot run sandboxes': 'Kann keine Sandboxes ausführen',
    'No worker of this host is connected.':
      'Kein Worker dieses Hosts ist verbunden.',
    'No sandboxes on this host': 'Keine Sandboxes auf diesem Host',
    '{host} did not answer in time.':
      '{host} hat nicht rechtzeitig geantwortet.',
    'The host {host} cannot run a sandbox':
      'Der Host {host} kann keine Sandbox ausführen',
    'Its workers take no sandboxed step until it has what is missing.':
      'Seine Worker nehmen keinen Schritt mit Sandbox an, bis er hat, was fehlt.',
    'The host {host} has no sandbox of this name.':
      'Der Host {host} hat keine Sandbox dieses Namens.',
    'It is on the host {host}.': 'Sie liegt auf dem Host {host}.',
    'It belongs to the namespace {namespace} of its host, which this server does not have.':
      'Sie gehört zum Namespace {namespace} ihres Hosts, den dieser Server nicht hat.',
    'Host only': 'Nur auf dem Host',
    'Only the host of the worker has this namespace, not this server. A run that the host started itself made the sandbox.':
      'Nur der Host des Workers hat diesen Namespace, nicht dieser Server. Ein Lauf, den der Host selbst gestartet hat, hat die Sandbox angelegt.',
    'The answer of the worker was lost, so whether it happened is unknown. The list now shows what the host has.':
      'Die Antwort des Workers ging verloren, daher ist unbekannt, ob es geschehen ist. Die Liste zeigt jetzt, was der Host hat.',
    'Nothing changed on the host: {reason}':
      'Auf dem Host hat sich nichts geändert: {reason}',
    'The hosts of some workers are missing: {reason}':
      'Die Hosts einiger Worker fehlen: {reason}',
    'The web terminal opens shells on this server, not on {node}. On the host {host}, run:':
      'Das Web-Terminal öffnet Shells auf diesem Server, nicht auf {node}. Führen Sie auf dem Host {host} aus:',
    'The web terminal opens only with built-in authentication, which tells people apart. On the host {host}, run:':
      'Das Web-Terminal öffnet sich nur mit der integrierten Authentifizierung, die Personen unterscheidet. Führen Sie auf dem Host {host} aus:',
    'The web terminal opens no sandbox while this server does not let people write and run DAGs. On the host {host}, run:':
      'Das Web-Terminal öffnet keine Sandbox, solange dieser Server das Schreiben und Ausführen von DAGs nicht zulässt. Führen Sie auf dem Host {host} aus:',
    'Agent sign-ins': 'Agent-Anmeldungen',
    CLI: 'CLI',
    'Signed in': 'Angemeldet',
    'Not signed in': 'Nicht angemeldet',
    'Sign in {cli}': '{cli} anmelden',
    'Sign in again': 'Erneut anmelden',
    'Sign out': 'Abmelden',
    'Sign out {cli}': '{cli} abmelden',
    'An agent step of the namespace {namespace} that runs a CLI without a model connection or a credential of its own uses the sign-in of the CLI on the host where it runs.':
      'Ein Agent-Schritt des Namespace {namespace}, der eine CLI ohne Modellverbindung und ohne eigene Zugangsdaten ausführt, nutzt die Anmeldung der CLI auf dem Host, auf dem er läuft.',
    'An agent step that runs a CLI without a model connection or a credential of its own uses the sign-in of the CLI on the host where it runs.':
      'Ein Agent-Schritt, der eine CLI ohne Modellverbindung und ohne eigene Zugangsdaten ausführt, nutzt die Anmeldung der CLI auf dem Host, auf dem er läuft.',
    'Every agent that uses a sign-in can read it and use it. For a team, or for steps on several workers, use a model connection instead.':
      'Jeder Agent, der eine Anmeldung nutzt, kann sie lesen und verwenden. Für ein Team oder für Schritte auf mehreren Workern verwenden Sie stattdessen eine Modellverbindung.',
    'The agent steps of the namespace {namespace} that run {cli} on this host without a model connection or a credential of their own use this sign-in.':
      'Die Agent-Schritte des Namespace {namespace}, die {cli} auf diesem Host ohne Modellverbindung und ohne eigene Zugangsdaten ausführen, nutzen diese Anmeldung.',
    'The agent steps that run {cli} on this host without a model connection or a credential of their own use this sign-in.':
      'Die Agent-Schritte, die {cli} auf diesem Host ohne Modellverbindung und ohne eigene Zugangsdaten ausführen, nutzen diese Anmeldung.',
    'Dagu runs the sign-in in a sandbox of its own, which it deletes when {cli} ends. Open the link that {cli} shows in any browser.':
      'Dagu führt die Anmeldung in einer eigenen Sandbox aus, die es löscht, wenn {cli} endet. Öffnen Sie den Link, den {cli} anzeigt, in einem beliebigen Browser.',
    '{cli} is signed in.': '{cli} ist angemeldet.',
    '{cli} is signed in. A retry of the step uses the sign-in when it runs on this host.':
      '{cli} ist angemeldet. Eine Wiederholung des Schritts nutzt die Anmeldung, wenn sie auf diesem Host läuft.',
    '{cli} is signed in. Closing this dialog opens the retry of the step, which uses the sign-in when it runs on this host.':
      '{cli} ist angemeldet. Wenn Sie diesen Dialog schließen, öffnet sich die Wiederholung des Schritts, die die Anmeldung nutzt, wenn sie auf diesem Host läuft.',
    '{cli} has no sign-in yet.': '{cli} ist noch nicht angemeldet.',
    'This deletes the credential of {cli}. Agent steps that used it run without it until a person signs {cli} in again.':
      'Dies löscht die Zugangsdaten von {cli}. Agent-Schritte, die sie nutzten, laufen ohne sie, bis eine Person {cli} wieder anmeldet.',
    'The step ran on the host of the worker {worker}, which this server cannot reach now. On that host, run the command that the error of the step names.':
      'Der Schritt lief auf dem Host des Workers {worker}, den dieser Server gerade nicht erreicht. Führen Sie auf diesem Host den Befehl aus, den der Fehler des Schritts nennt.',
    Stopping: 'Wird gestoppt',
    'It saves its files and stops, which can take minutes.':
      'Sie speichert ihre Dateien und stoppt, was Minuten dauern kann.',
    'May lack changes': 'Änderungen fehlen evtl.',
    'Its kept files may lack changes that steps made: {reason}':
      'Ihren behaltenen Dateien fehlen möglicherweise Änderungen von Schritten: {reason}',
    'Its kept files may lack changes that steps made':
      'Ihren behaltenen Dateien fehlen möglicherweise Änderungen von Schritten',
    'Empty for {image}, the default of this host.':
      'Leer für {image}, den Standard dieses Hosts.',
    'Empty for the default image of the host.':
      'Leer für das Standard-Image des Hosts.',
    'Its sizes are the defaults of this host: CPUs {cpus}, memory {memory} GiB, disk {disk} GiB.':
      'Ihre Größen sind die Standards dieses Hosts: CPUs {cpus}, Arbeitsspeicher {memory} GiB, Datenträger {disk} GiB.',
    "Couldn't read the settings of the host: {reason}":
      'Die Einstellungen des Hosts konnten nicht gelesen werden: {reason}',
    '{name} {used} of {limit}': '{name} {used} von {limit}',
    '{name} {used}, no limit': '{name} {used}, ohne Grenze',
    'Unused sandboxes kept until deleted':
      'Ungenutzte Sandboxes bleiben, bis jemand sie löscht',
    'Unused sandboxes deleted after 1 day':
      'Ungenutzte Sandboxes werden nach 1 Tag gelöscht',
    'Unused sandboxes deleted after {count} days':
      'Ungenutzte Sandboxes werden nach {count} Tagen gelöscht',
    'Sandbox settings': 'Sandbox-Einstellungen',
    'Sandbox settings of {host}': 'Sandbox-Einstellungen von {host}',
    'For the sandboxes of this host. Saving applies them at once. An empty field takes its default.':
      'Für die Sandboxes dieses Hosts. Speichern wendet sie sofort an. Ein leeres Feld nimmt seinen Standardwert.',
    'For the sandboxes of the host {host}. Saving applies them at once. An empty field takes its default.':
      'Für die Sandboxes des Hosts {host}. Speichern wendet sie sofort an. Ein leeres Feld nimmt seinen Standardwert.',
    'All sandboxes together': 'Alle Sandboxes zusammen',
    'Memory and CPUs count the sandboxes that run at once; disk counts every image and sandbox. A lower limit stops nothing that runs.':
      'Arbeitsspeicher und CPUs zählen die Sandboxes, die gleichzeitig laufen; der Datenträger zählt jedes Image und jede Sandbox. Eine niedrigere Grenze hält nichts an, was läuft.',
    'New sandboxes': 'Neue Sandboxes',
    'What a new sandbox gets when its DAG leaves a setting out. A sandbox that exists keeps its own.':
      'Was eine neue Sandbox bekommt, wenn ihre DAG eine Einstellung weglässt. Eine bestehende Sandbox behält ihre eigenen.',
    Deletion: 'Löschen',
    'Delete an unused sandbox after': 'Ungenutzte Sandbox löschen nach',
    days: 'Tagen',
    'Default: {value}': 'Standard: {value}',
    'Default: never': 'Standard: nie',
    'Default: no limit': 'Standard: ohne Grenze',
    'Set by {variable}': 'Gesetzt durch {variable}',
    'Set in {file}': 'Gesetzt in {file}',
    'Enter a size in GiB, such as 16 or 0.5.':
      'Geben Sie eine Größe in GiB ein, etwa 16 oder 0,5.',
    'Enter a whole number, such as 8, or 0 for no limit.':
      'Geben Sie eine ganze Zahl ein, etwa 8, oder 0 für keine Grenze.',
    'Enter a whole number, such as 2.':
      'Geben Sie eine ganze Zahl ein, etwa 2.',
    'Enter a whole number of days, such as 14, or 0 for never.':
      'Geben Sie eine ganze Zahl von Tagen ein, etwa 14, oder 0 für nie.',
    'The answer of the worker was lost, so whether the settings changed is unknown. The page now shows what the host has.':
      'Die Antwort des Workers ging verloren, daher ist unbekannt, ob sich die Einstellungen geändert haben. Die Seite zeigt jetzt, was der Host hat.',
    'Disk space': 'Speicherplatz',
    'Images and agent CLIs that Dagu keeps for the sandboxes of this host.':
      'Images und Agent-CLIs, die Dagu für die Sandboxes dieses Hosts behält.',
    'Images and agent CLIs that Dagu keeps for the sandboxes of the host {host}.':
      'Images und Agent-CLIs, die Dagu für die Sandboxes des Hosts {host} behält.',
    'Images and agent CLIs': 'Images und Agent-CLIs',
    Sandboxes: 'Sandboxes',
    Unused: 'Ungenutzt',
    'Delete unused': 'Ungenutzte löschen',
    'This host keeps no images or agent CLIs.':
      'Dieser Host behält keine Images oder Agent-CLIs.',
    'Used {time}': 'Zuletzt verwendet {time}',
    'Needed by {sandboxes}': 'Benötigt von {sandboxes}',
    'a run or a sign-in': 'einem Lauf oder einer Anmeldung',
    '{count} runs or sign-ins': '{count} Läufen oder Anmeldungen',
    'Delete {name}': '{name} löschen',
    'Delete {name}? Dagu downloads it again when a sandbox needs it.':
      '{name} löschen? Dagu lädt es erneut herunter, wenn eine Sandbox es braucht.',
    'Delete {name}? Dagu downloads it again when a sandbox needs it, and its tag may then give a newer image.':
      '{name} löschen? Dagu lädt es erneut herunter, wenn eine Sandbox es braucht, und sein Tag kann dann auf ein neueres Image zeigen.',
    'Delete {count} unused items, {size} in all? Dagu downloads one again when a sandbox needs it.':
      '{count} ungenutzte Einträge mit zusammen {size} löschen? Dagu lädt einen Eintrag erneut herunter, wenn eine Sandbox ihn braucht.',
    'Delete {count} unused items, {size} in all? Dagu downloads one again when a sandbox needs it, and a tag may then give a newer image.':
      '{count} ungenutzte Einträge mit zusammen {size} löschen? Dagu lädt einen Eintrag erneut herunter, wenn eine Sandbox ihn braucht, und ein Tag kann dann auf ein neueres Image zeigen.',
    'Deleted {name} and freed {size}.':
      '{name} gelöscht und {size} freigegeben.',
    'Deleted {count} items and freed {size}.':
      '{count} Einträge gelöscht und {size} freigegeben.',
    'Nothing was deleted: each item is in use.':
      'Nichts wurde gelöscht: Jeder Eintrag wird verwendet.',
    'The host no longer has {name}.': 'Der Host hat {name} nicht mehr.',
    '{usage}: show what uses it': '{usage}: anzeigen, was ihn belegt',
    '{usage} on the host {host}: show what uses it':
      '{usage} auf dem Host {host}: anzeigen, was ihn belegt',
  },
  fr: {
    Beta: 'Bêta',
    "Couldn't load the sandboxes": 'Impossible de charger les bacs à sable',
    Image: 'Image',
    'Named sandboxes on the host of this server. The DAGs that use them describe their settings.':
      'Bacs à sable nommés sur l’hôte de ce serveur. Les DAG qui les utilisent décrivent leurs réglages.',
    'Open terminal': 'Ouvrir un terminal',
    'Read the sandboxes and check the host again':
      'Relire les bacs à sable et vérifier de nouveau l’hôte',
    Deleted: 'Supprimé',
    'This namespace no longer exists. A namespace created again under its name has none of its sandboxes.':
      'Cet espace de noms n’existe plus. Un espace de noms recréé sous son nom n’a aucun de ses bacs à sable.',
    'This host cannot run a sandbox':
      'Cet hôte ne peut pas exécuter de bac à sable',
    'Each sandboxed step fails here until the host has what is missing.':
      'Chaque étape en bac à sable échoue ici tant que l’hôte n’a pas ce qui manque.',
    'Each sandboxed step fails here.':
      'Chaque étape en bac à sable échoue ici.',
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
    '1 to 63 lowercase letters, digits, and -, starting with a letter or a digit.':
      '1 à 63 lettres minuscules, chiffres et -, en commençant par une lettre ou un chiffre.',
    Sandbox: 'Bac à sable',
    'A sandbox of the run': 'Un bac à sable de l’exécution',
    'Reached its memory limit': 'Limite de mémoire atteinte',
    'Reached its disk limit': 'Limite de disque atteinte',
    'Refused destinations ({count})': 'Destinations refusées ({count})',
    'New sandbox': 'Nouveau bac à sable',
    'Dagu makes the sandbox and opens a terminal in it, where you can install tools or sign a CLI in.':
      'Dagu crée le bac à sable et y ouvre un terminal, où vous pouvez installer des outils ou connecter une CLI.',
    'A sandbox of this name exists.': 'Un bac à sable de ce nom existe déjà.',
    'Open its page': 'Ouvrir sa page',
    'The web terminal opens shells on this server, not on {node}. On the host of {node}, run:':
      'Le terminal web ouvre des shells sur ce serveur, pas sur {node}. Sur l’hôte de {node}, exécutez\u00a0:',
    'The sandbox is on the host of the worker {worker}. On that host, run:':
      'Le bac à sable se trouve sur l’hôte du Worker {worker}. Sur cet hôte, exécutez\u00a0:',
    'The web terminal opens only with built-in authentication, which tells people apart. On the host of this server, run:':
      'Le terminal web ne s’ouvre qu’avec l’authentification intégrée, qui distingue les personnes. Sur l’hôte de ce serveur, exécutez\u00a0:',
    'The web terminal opens no sandbox while this server does not let people write and run DAGs. On the host of this server, run:':
      'Le terminal web n’ouvre aucun bac à sable tant que ce serveur ne permet pas d’écrire et d’exécuter des DAG. Sur l’hôte de ce serveur, exécutez\u00a0:',
    'Back to sandboxes': 'Retour aux bacs à sable',
    'Not created yet': 'Pas encore créé',
    'Close the terminal to stop or delete the sandbox.':
      'Fermez le terminal pour arrêter ou supprimer le bac à sable.',
    Digest: 'Empreinte',
    'A step of a DAG in the namespace {namespace} with this field runs in this sandbox. On the DAG, the field is for every step.':
      'Une étape d’un DAG de l’espace de noms {namespace} avec ce champ s’exécute dans ce bac à sable. Sur le DAG, le champ vaut pour chaque étape.',
    'A step with this field runs in this sandbox. On the DAG, the field is for every step.':
      'Une étape avec ce champ s’exécute dans ce bac à sable. Sur le DAG, le champ vaut pour chaque étape.',
    'No sandbox named {name}': 'Aucun bac à sable nommé {name}',
    'This host has no sandbox of this name.':
      'Cet hôte n’a aucun bac à sable de ce nom.',
    'The namespace {namespace} has no sandbox of this name.':
      'L’espace de noms {namespace} n’a aucun bac à sable de ce nom.',
    'The deleted namespace has no sandbox of this name.':
      'L’espace de noms supprimé n’a aucun bac à sable de ce nom.',
    'Names of sandboxes have 1 to 63 lowercase letters, digits, and -, starting with a letter or a digit.':
      'Les noms des bacs à sable ont 1 à 63 lettres minuscules, chiffres et -, en commençant par une lettre ou un chiffre.',
    'Create sandbox {name}': 'Créer le bac à sable {name}',
    'Open the sandbox to sign in': 'Ouvrir le bac à sable pour se connecter',
    'Named sandboxes on the host of this server and on the hosts of its workers. The DAGs that use them describe their settings.':
      'Bacs à sable nommés sur l’hôte de ce serveur et sur les hôtes de ses Workers. Les DAG qui les utilisent décrivent leurs réglages.',
    'This server': 'Ce serveur',
    'Cannot run sandboxes': 'Ne peut pas exécuter de bacs à sable',
    'No worker of this host is connected.':
      'Aucun Worker de cet hôte n’est connecté.',
    'No sandboxes on this host': 'Aucun bac à sable sur cet hôte',
    '{host} did not answer in time.': '{host} n’a pas répondu à temps.',
    'The host {host} cannot run a sandbox':
      'L’hôte {host} ne peut pas exécuter de bac à sable',
    'Its workers take no sandboxed step until it has what is missing.':
      'Ses Workers ne prennent aucune étape en bac à sable tant qu’il n’a pas ce qui manque.',
    'The host {host} has no sandbox of this name.':
      'L’hôte {host} n’a aucun bac à sable de ce nom.',
    'It is on the host {host}.': 'Il se trouve sur l’hôte {host}.',
    'It belongs to the namespace {namespace} of its host, which this server does not have.':
      'Il appartient à l’espace de noms {namespace} de son hôte, que ce serveur n’a pas.',
    'Host only': 'Hôte seul',
    'Only the host of the worker has this namespace, not this server. A run that the host started itself made the sandbox.':
      'Seul l’hôte du Worker a cet espace de noms, pas ce serveur. Une exécution que l’hôte a lancée lui-même a créé le bac à sable.',
    'The answer of the worker was lost, so whether it happened is unknown. The list now shows what the host has.':
      'La réponse du Worker a été perdue, on ne sait donc pas si l’action a eu lieu. La liste montre maintenant ce que l’hôte contient.',
    'Nothing changed on the host: {reason}':
      'Rien n’a changé sur l’hôte\u00a0: {reason}',
    'The hosts of some workers are missing: {reason}':
      'Les hôtes de certains Workers manquent\u00a0: {reason}',
    'The web terminal opens shells on this server, not on {node}. On the host {host}, run:':
      'Le terminal web ouvre des shells sur ce serveur, pas sur {node}. Sur l’hôte {host}, exécutez\u00a0:',
    'The web terminal opens only with built-in authentication, which tells people apart. On the host {host}, run:':
      'Le terminal web ne s’ouvre qu’avec l’authentification intégrée, qui distingue les personnes. Sur l’hôte {host}, exécutez\u00a0:',
    'The web terminal opens no sandbox while this server does not let people write and run DAGs. On the host {host}, run:':
      'Le terminal web n’ouvre aucun bac à sable tant que ce serveur ne permet pas d’écrire et d’exécuter des DAG. Sur l’hôte {host}, exécutez\u00a0:',
    'Agent sign-ins': 'Connexions des agents',
    CLI: 'CLI',
    'Signed in': 'Connectée',
    'Not signed in': 'Non connectée',
    'Sign in {cli}': 'Connecter {cli}',
    'Sign in again': 'Connecter de nouveau',
    'Sign out': 'Déconnecter',
    'Sign out {cli}': 'Déconnecter {cli}',
    'An agent step of the namespace {namespace} that runs a CLI without a model connection or a credential of its own uses the sign-in of the CLI on the host where it runs.':
      'Une étape d’agent du namespace {namespace} qui exécute une CLI sans connexion de modèle ni identifiants propres utilise la connexion de la CLI sur l’hôte où elle s’exécute.',
    'An agent step that runs a CLI without a model connection or a credential of its own uses the sign-in of the CLI on the host where it runs.':
      'Une étape d’agent qui exécute une CLI sans connexion de modèle ni identifiants propres utilise la connexion de la CLI sur l’hôte où elle s’exécute.',
    'Every agent that uses a sign-in can read it and use it. For a team, or for steps on several workers, use a model connection instead.':
      'Tout agent qui utilise une connexion peut la lire et s’en servir. Pour une équipe, ou pour des étapes sur plusieurs Workers, utilisez plutôt une connexion de modèle.',
    'The agent steps of the namespace {namespace} that run {cli} on this host without a model connection or a credential of their own use this sign-in.':
      'Les étapes d’agent du namespace {namespace} qui exécutent {cli} sur cet hôte sans connexion de modèle ni identifiants propres utilisent cette connexion.',
    'The agent steps that run {cli} on this host without a model connection or a credential of their own use this sign-in.':
      'Les étapes d’agent qui exécutent {cli} sur cet hôte sans connexion de modèle ni identifiants propres utilisent cette connexion.',
    'Dagu runs the sign-in in a sandbox of its own, which it deletes when {cli} ends. Open the link that {cli} shows in any browser.':
      'Dagu exécute la connexion dans un bac à sable dédié, qu’il supprime quand {cli} se termine. Ouvrez le lien que {cli} affiche dans n’importe quel navigateur.',
    '{cli} is signed in.': '{cli} est connectée.',
    '{cli} is signed in. A retry of the step uses the sign-in when it runs on this host.':
      '{cli} est connectée. Une relance de l’étape utilise cette connexion quand elle s’exécute sur cet hôte.',
    '{cli} is signed in. Closing this dialog opens the retry of the step, which uses the sign-in when it runs on this host.':
      '{cli} est connectée. Fermer cette boîte de dialogue ouvre la relance de l’étape, qui utilise cette connexion quand elle s’exécute sur cet hôte.',
    '{cli} has no sign-in yet.': '{cli} n’est pas encore connectée.',
    'This deletes the credential of {cli}. Agent steps that used it run without it until a person signs {cli} in again.':
      'Cela supprime les identifiants de {cli}. Les étapes d’agent qui s’en servaient s’exécutent sans eux jusqu’à ce qu’une personne connecte {cli} de nouveau.',
    'The step ran on the host of the worker {worker}, which this server cannot reach now. On that host, run the command that the error of the step names.':
      'L’étape s’est exécutée sur l’hôte du Worker {worker}, que ce serveur ne peut pas joindre pour l’instant. Sur cet hôte, exécutez la commande que donne l’erreur de l’étape.',
    Stopping: 'Arrêt en cours',
    'It saves its files and stops, which can take minutes.':
      'Il enregistre ses fichiers et s’arrête, ce qui peut prendre des minutes.',
    'May lack changes': 'Modifications peut-être manquantes',
    'Its kept files may lack changes that steps made: {reason}':
      'Il peut manquer à ses fichiers conservés des modifications faites par des étapes\u00a0: {reason}',
    'Its kept files may lack changes that steps made':
      'Il peut manquer à ses fichiers conservés des modifications faites par des étapes',
    'Empty for {image}, the default of this host.':
      'Vide pour {image}, la valeur par défaut de cet hôte.',
    'Empty for the default image of the host.':
      'Vide pour l’image par défaut de l’hôte.',
    'Its sizes are the defaults of this host: CPUs {cpus}, memory {memory} GiB, disk {disk} GiB.':
      'Ses tailles sont celles par défaut de cet hôte : processeurs {cpus}, mémoire {memory} GiB, disque {disk} GiB.',
    "Couldn't read the settings of the host: {reason}":
      'Impossible de lire les réglages de l’hôte : {reason}',
    '{name} {used} of {limit}': '{name} {used} sur {limit}',
    '{name} {used}, no limit': '{name} {used}, sans limite',
    'Unused sandboxes kept until deleted':
      'Bacs à sable inutilisés conservés jusqu’à leur suppression',
    'Unused sandboxes deleted after 1 day':
      'Bacs à sable inutilisés supprimés après 1 jour',
    'Unused sandboxes deleted after {count} days':
      'Bacs à sable inutilisés supprimés après {count} jours',
    'Sandbox settings': 'Réglages des bacs à sable',
    'Sandbox settings of {host}': 'Réglages des bacs à sable de {host}',
    'For the sandboxes of this host. Saving applies them at once. An empty field takes its default.':
      'Pour les bacs à sable de cet hôte. L’enregistrement les applique aussitôt. Un champ vide prend sa valeur par défaut.',
    'For the sandboxes of the host {host}. Saving applies them at once. An empty field takes its default.':
      'Pour les bacs à sable de l’hôte {host}. L’enregistrement les applique aussitôt. Un champ vide prend sa valeur par défaut.',
    'All sandboxes together': 'Tous les bacs à sable ensemble',
    'Memory and CPUs count the sandboxes that run at once; disk counts every image and sandbox. A lower limit stops nothing that runs.':
      'La mémoire et les processeurs comptent les bacs à sable qui tournent en même temps ; le disque compte chaque image et chaque bac à sable. Une limite plus basse n’arrête rien de ce qui tourne.',
    'New sandboxes': 'Nouveaux bacs à sable',
    'What a new sandbox gets when its DAG leaves a setting out. A sandbox that exists keeps its own.':
      'Ce que reçoit un nouveau bac à sable quand son DAG omet un réglage. Un bac à sable existant garde les siens.',
    Deletion: 'Suppression',
    'Delete an unused sandbox after':
      'Supprimer un bac à sable inutilisé après',
    days: 'jours',
    'Default: {value}': 'Par défaut : {value}',
    'Default: never': 'Par défaut : jamais',
    'Default: no limit': 'Par défaut : sans limite',
    'Set by {variable}': 'Défini par {variable}',
    'Set in {file}': 'Défini dans {file}',
    'Enter a size in GiB, such as 16 or 0.5.':
      'Saisissez une taille en GiB, par exemple 16 ou 0,5.',
    'Enter a whole number, such as 8, or 0 for no limit.':
      'Saisissez un nombre entier, par exemple 8, ou 0 pour aucune limite.',
    'Enter a whole number, such as 2.':
      'Saisissez un nombre entier, par exemple 2.',
    'Enter a whole number of days, such as 14, or 0 for never.':
      'Saisissez un nombre entier de jours, par exemple 14, ou 0 pour jamais.',
    'The answer of the worker was lost, so whether the settings changed is unknown. The page now shows what the host has.':
      'La réponse du Worker a été perdue, on ne sait donc pas si les réglages ont changé. La page montre maintenant ce que l’hôte a.',
    'Disk space': 'Espace disque',
    'Images and agent CLIs that Dagu keeps for the sandboxes of this host.':
      'Images et CLI d’agent que Dagu garde pour les bacs à sable de cet hôte.',
    'Images and agent CLIs that Dagu keeps for the sandboxes of the host {host}.':
      'Images et CLI d’agent que Dagu garde pour les bacs à sable de l’hôte {host}.',
    'Images and agent CLIs': 'Images et CLI d’agent',
    Sandboxes: 'Bacs à sable',
    Unused: 'Inutilisés',
    'Delete unused': 'Supprimer les inutilisés',
    'This host keeps no images or agent CLIs.':
      'Cet hôte ne garde aucune image ni CLI d’agent.',
    'Used {time}': 'Dernière utilisation {time}',
    'Needed by {sandboxes}': 'Nécessaire à {sandboxes}',
    'a run or a sign-in': 'une exécution ou une connexion',
    '{count} runs or sign-ins': '{count} exécutions ou connexions',
    'Delete {name}': 'Supprimer {name}',
    'Delete {name}? Dagu downloads it again when a sandbox needs it.':
      'Supprimer {name}\u00a0? Dagu télécharge de nouveau cet élément quand un bac à sable en a besoin.',
    'Delete {name}? Dagu downloads it again when a sandbox needs it, and its tag may then give a newer image.':
      'Supprimer {name}\u00a0? Dagu télécharge de nouveau cet élément quand un bac à sable en a besoin, et son tag peut alors donner une image plus récente.',
    'Delete {count} unused items, {size} in all? Dagu downloads one again when a sandbox needs it.':
      'Supprimer {count} éléments inutilisés, {size} en tout\u00a0? Dagu télécharge de nouveau un élément quand un bac à sable en a besoin.',
    'Delete {count} unused items, {size} in all? Dagu downloads one again when a sandbox needs it, and a tag may then give a newer image.':
      'Supprimer {count} éléments inutilisés, {size} en tout\u00a0? Dagu télécharge de nouveau un élément quand un bac à sable en a besoin, et un tag peut alors donner une image plus récente.',
    'Deleted {name} and freed {size}.':
      'Suppression de {name}\u00a0: {size} libérés.',
    'Deleted {count} items and freed {size}.':
      '{count} éléments supprimés, {size} libérés.',
    'Nothing was deleted: each item is in use.':
      'Rien n’a été supprimé\u00a0: chaque élément est utilisé.',
    'The host no longer has {name}.': 'L’hôte n’a plus {name}.',
    '{usage}: show what uses it': '{usage}\u00a0: voir ce qui l’occupe',
    '{usage} on the host {host}: show what uses it':
      '{usage} sur l’hôte {host}\u00a0: voir ce qui l’occupe',
  },
});
