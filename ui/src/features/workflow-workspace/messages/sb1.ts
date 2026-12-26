// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { defineMessages } from './define';

// Where a step runs, in the form of the step: on the host or in a sandbox,
// and the settings of its sandbox.
export default defineMessages({
  en: {
    'Where it runs': 'Where it runs',
    'On the host': 'On the host',
    'In a sandbox': 'In a sandbox',
    'In a sandbox that the step describes':
      'In a sandbox that the step describes',
    "In the workflow's sandbox": "In the workflow's sandbox",
    "In the workflow's sandbox ({name})": "In the workflow's sandbox ({name})",
    'Another value': 'Another value',
    'A sandbox is a Linux environment that sees only the working directory of the step.':
      'A sandbox is a Linux environment that sees only the working directory of the step.',
    'This server cannot run a sandbox, so a worker that can must run this workflow.':
      'This server cannot run a sandbox, so a worker that can must run this workflow.',
    'Only run, harness.run, and agent.run steps can run in a sandbox.':
      'Only run, harness.run, and agent.run steps can run in a sandbox.',
    'Run on the host': 'Run on the host',
    'Remove the sandbox': 'Remove the sandbox',
    'No name': 'No name',
    'Without a name, the sandbox lasts for this run only.':
      'Without a name, the sandbox lasts for this run only.',
    'Search sandboxes': 'Search sandboxes',
    'Named sandboxes': 'Named sandboxes',
    'No matching sandboxes': 'No matching sandboxes',
    'In this workflow': 'In this workflow',
    'Clear the name': 'Clear the name',
    'The step {step} describes {name} and its settings.':
      'The step {step} describes {name} and its settings.',
    'The workflow describes {name} and its settings.':
      'The workflow describes {name} and its settings.',
    'A named sandbox keeps the image that it was made from.':
      'A named sandbox keeps the image that it was made from.',
    'Setup script': 'Setup script',
    'Installs tools as root before the first step that needs them: once in a named sandbox, and in each run in a sandbox without a name. It sees no file of the host, so install the packages of a project in a step.':
      'Installs tools as root before the first step that needs them: once in a named sandbox, and in each run in a sandbox without a name. It sees no file of the host, so install the packages of a project in a step.',
    Network: 'Network',
    'The Internet': 'The Internet',
    'Only these destinations': 'Only these destinations',
    'No network': 'No network',
    Destinations: 'Destinations',
    'One per line, such as github.com, *.npmjs.org, or host.internal:5432.':
      'One per line, such as github.com, *.npmjs.org, or host.internal:5432.',
    'More settings': 'More settings',
    'Excluded folders': 'Excluded folders',
    'Folders that the sandbox keeps apart from the host, one per line: a name, such as node_modules, for each folder of that name in the working directory, or a path, such as ./build, for that folder only.':
      'Folders that the sandbox keeps apart from the host, one per line: a name, such as node_modules, for each folder of that name in the working directory, or a path, such as ./build, for that folder only.',
    CPUs: 'CPUs',
    Memory: 'Memory',
    Disk: 'Disk',
    'This sandbox shares YAML through an anchor, alias or merge key. Edit it in YAML.':
      'This sandbox shares YAML through an anchor, alias or merge key. Edit it in YAML.',
    'As its action decides': 'As its action decides',
    'As the workflow decides': 'As the workflow decides',
    'Without a sandbox': 'Without a sandbox',
    'A step with a container cannot run in a sandbox.':
      'A step with a container cannot run in a sandbox.',
    'The steps of a workflow with a container cannot run in a sandbox.':
      'The steps of a workflow with a container cannot run in a sandbox.',
    'A step with nodes runs on other hosts, so it cannot run in a sandbox.':
      'A step with nodes runs on other hosts, so it cannot run in a sandbox.',
    "The workflow's ssh runs this command on another host, so it cannot run in a sandbox.":
      "The workflow's ssh runs this command on another host, so it cannot run in a sandbox.",
    "The workflow's redis makes this command a Redis command, so it cannot run in a sandbox.":
      "The workflow's redis makes this command a Redis command, so it cannot run in a sandbox.",
    'This command runs on the node that the run is bound to, so it cannot run in a sandbox.':
      'This command runs on the node that the run is bound to, so it cannot run in a sandbox.',
    'Its provider or a fallback entry is a remote agent, which runs on another host, so it cannot run in a sandbox.':
      'Its provider or a fallback entry is a remote agent, which runs on another host, so it cannot run in a sandbox.',
    'A base config of the workflow runs this step on another host, so it cannot run in a sandbox.':
      'A base config of the workflow runs this step on another host, so it cannot run in a sandbox.',
    'Settings of the workflow': 'Settings of the workflow',
    'Settings of the step {step}': 'Settings of the step {step}',
    'The default of the host (macOS: {folders}; Linux: none)':
      'The default of the host (macOS: {folders}; Linux: none)',
    'These folders': 'These folders',
    Folders: 'Folders',
    'The sandbox shares every folder of the working directory with the host.':
      'The sandbox shares every folder of the working directory with the host.',
    'The default of the host that runs the step':
      'The default of the host that runs the step',
    Unchanged: 'Unchanged',
    'Host default': 'Host default',
    'An empty size keeps the one that the sandbox has. A new sandbox gets the default of the host that runs the step.':
      'An empty size keeps the one that the sandbox has. A new sandbox gets the default of the host that runs the step.',
    'An empty size is the default of the host that runs the step.':
      'An empty size is the default of the host that runs the step.',
  },
  'zh-CN': {
    'Where it runs': '运行位置',
    'On the host': '在主机上',
    'In a sandbox': '在沙箱中',
    'In a sandbox that the step describes': '在步骤描述的沙箱中',
    "In the workflow's sandbox": '在工作流的沙箱中',
    "In the workflow's sandbox ({name})": '在工作流的沙箱中（{name}）',
    'Another value': '其他值',
    'A sandbox is a Linux environment that sees only the working directory of the step.':
      '沙箱是一个只能看到该步骤工作目录的 Linux 环境。',
    'This server cannot run a sandbox, so a worker that can must run this workflow.':
      '此服务器无法运行沙箱，因此必须由能运行沙箱的 Worker 运行此工作流。',
    'Only run, harness.run, and agent.run steps can run in a sandbox.':
      '只有 run、harness.run 和 agent.run 步骤可以在沙箱中运行。',
    'Run on the host': '在主机上运行',
    'Remove the sandbox': '移除沙箱',
    'No name': '无名称',
    'Without a name, the sandbox lasts for this run only.':
      '没有名称时，沙箱仅用于本次运行。',
    'Search sandboxes': '搜索沙箱',
    'Named sandboxes': '命名沙箱',
    'No matching sandboxes': '没有匹配的沙箱',
    'In this workflow': '在此工作流中',
    'Clear the name': '清除名称',
    'The step {step} describes {name} and its settings.':
      '步骤 {step} 描述了 {name} 及其设置。',
    'The workflow describes {name} and its settings.':
      '工作流描述了 {name} 及其设置。',
    'A named sandbox keeps the image that it was made from.':
      '命名沙箱会保留创建它时所用的镜像。',
    'Setup script': '安装脚本',
    'Installs tools as root before the first step that needs them: once in a named sandbox, and in each run in a sandbox without a name. It sees no file of the host, so install the packages of a project in a step.':
      '以 root 身份在第一个需要这些工具的步骤之前安装它们：命名沙箱只安装一次，未命名的沙箱每次运行都会安装。它看不到主机的任何文件，因此请在步骤中安装项目的依赖包。',
    Network: '网络',
    'The Internet': '互联网',
    'Only these destinations': '仅限这些目标',
    'No network': '无网络',
    Destinations: '目标',
    'One per line, such as github.com, *.npmjs.org, or host.internal:5432.':
      '每行一个，例如 github.com、*.npmjs.org 或 host.internal:5432。',
    'More settings': '更多设置',
    'Excluded folders': '排除的文件夹',
    'Folders that the sandbox keeps apart from the host, one per line: a name, such as node_modules, for each folder of that name in the working directory, or a path, such as ./build, for that folder only.':
      '沙箱与主机分开保存的文件夹，每行一个：名称（如 node_modules）表示工作目录中所有同名文件夹，路径（如 ./build）仅表示该文件夹。',
    CPUs: 'CPU',
    Memory: '内存',
    Disk: '磁盘',
    'This sandbox shares YAML through an anchor, alias or merge key. Edit it in YAML.':
      '此沙箱通过锚点、别名或合并键共享 YAML。请在 YAML 中编辑。',
    'As its action decides': '由其动作决定',
    'As the workflow decides': '由工作流决定',
    'Without a sandbox': '不使用沙箱',
    'A step with a container cannot run in a sandbox.':
      '带有 container 的步骤不能在沙箱中运行。',
    'The steps of a workflow with a container cannot run in a sandbox.':
      '带有 container 的工作流中的步骤不能在沙箱中运行。',
    'A step with nodes runs on other hosts, so it cannot run in a sandbox.':
      '带有 nodes 的步骤在其他主机上运行，因此不能在沙箱中运行。',
    "The workflow's ssh runs this command on another host, so it cannot run in a sandbox.":
      '工作流的 ssh 会在另一台主机上运行此命令，因此它不能在沙箱中运行。',
    "The workflow's redis makes this command a Redis command, so it cannot run in a sandbox.":
      '工作流的 redis 会使此命令成为 Redis 命令，因此它不能在沙箱中运行。',
    'This command runs on the node that the run is bound to, so it cannot run in a sandbox.':
      '此命令在运行所绑定的节点上运行，因此不能在沙箱中运行。',
    'Its provider or a fallback entry is a remote agent, which runs on another host, so it cannot run in a sandbox.':
      '它的提供方或某个 fallback 条目是远程代理，在另一台主机上运行，因此不能在沙箱中运行。',
    'A base config of the workflow runs this step on another host, so it cannot run in a sandbox.':
      '工作流的某个基础配置会在另一台主机上运行此步骤，因此它不能在沙箱中运行。',
    'Settings of the workflow': '工作流的设置',
    'Settings of the step {step}': '步骤 {step} 的设置',
    'The default of the host (macOS: {folders}; Linux: none)':
      '主机的默认值（macOS：{folders}；Linux：无）',
    'These folders': '这些文件夹',
    Folders: '文件夹',
    'The sandbox shares every folder of the working directory with the host.':
      '沙箱与主机共享工作目录中的所有文件夹。',
    'The default of the host that runs the step': '运行此步骤的主机的默认值',
    Unchanged: '不变',
    'Host default': '主机默认值',
    'An empty size keeps the one that the sandbox has. A new sandbox gets the default of the host that runs the step.':
      '留空的规格保持沙箱现有的值。新沙箱使用运行此步骤的主机的默认值。',
    'An empty size is the default of the host that runs the step.':
      '留空的规格为运行此步骤的主机的默认值。',
  },
  ja: {
    'Where it runs': '実行場所',
    'On the host': 'ホスト上',
    'In a sandbox': 'サンドボックス内',
    'In a sandbox that the step describes':
      'ステップが記述するサンドボックス内',
    "In the workflow's sandbox": 'ワークフローのサンドボックス内',
    "In the workflow's sandbox ({name})":
      'ワークフローのサンドボックス内（{name}）',
    'Another value': 'その他の値',
    'A sandbox is a Linux environment that sees only the working directory of the step.':
      'サンドボックスは、ステップの作業ディレクトリだけが見える Linux 環境です。',
    'This server cannot run a sandbox, so a worker that can must run this workflow.':
      'このサーバーはサンドボックスを実行できないため、実行できるワーカーがこのワークフローを実行する必要があります。',
    'Only run, harness.run, and agent.run steps can run in a sandbox.':
      'サンドボックスで実行できるのは run、harness.run、agent.run のステップだけです。',
    'Run on the host': 'ホストで実行',
    'Remove the sandbox': 'サンドボックスを外す',
    'No name': '名前なし',
    'Without a name, the sandbox lasts for this run only.':
      '名前がない場合、サンドボックスはこの実行の間だけ使われます。',
    'Search sandboxes': 'サンドボックスを検索',
    'Named sandboxes': '名前付きサンドボックス',
    'No matching sandboxes': '一致するサンドボックスはありません',
    'In this workflow': 'このワークフロー内',
    'Clear the name': '名前をクリア',
    'The step {step} describes {name} and its settings.':
      'ステップ {step} が {name} とその設定を記述しています。',
    'The workflow describes {name} and its settings.':
      'ワークフローが {name} とその設定を記述しています。',
    'A named sandbox keeps the image that it was made from.':
      '名前付きサンドボックスは、作成時のイメージを使い続けます。',
    'Setup script': 'セットアップスクリプト',
    'Installs tools as root before the first step that needs them: once in a named sandbox, and in each run in a sandbox without a name. It sees no file of the host, so install the packages of a project in a step.':
      'ツールを必要とする最初のステップの前に、root としてインストールします。名前付きサンドボックスでは一度だけ、名前のないサンドボックスでは実行のたびにインストールします。ホストのファイルは見えないため、プロジェクトのパッケージはステップでインストールしてください。',
    Network: 'ネットワーク',
    'The Internet': 'インターネット',
    'Only these destinations': 'これらの宛先のみ',
    'No network': 'ネットワークなし',
    Destinations: '宛先',
    'One per line, such as github.com, *.npmjs.org, or host.internal:5432.':
      '1 行に 1 つ。例：github.com、*.npmjs.org、host.internal:5432',
    'More settings': 'その他の設定',
    'Excluded folders': '除外するフォルダー',
    'Folders that the sandbox keeps apart from the host, one per line: a name, such as node_modules, for each folder of that name in the working directory, or a path, such as ./build, for that folder only.':
      'サンドボックスがホストと分けて持つフォルダーです。1 行に 1 つ。node_modules のような名前は作業ディレクトリ内のその名前のフォルダーすべて、./build のようなパスはそのフォルダーだけを指します。',
    CPUs: 'CPU',
    Memory: 'メモリ',
    Disk: 'ディスク',
    'This sandbox shares YAML through an anchor, alias or merge key. Edit it in YAML.':
      'このサンドボックスはアンカー、エイリアス、マージキーで YAML を共有しています。YAML で編集してください。',
    'As its action decides': 'アクションの定義に従う',
    'As the workflow decides': 'ワークフローの設定に従う',
    'Without a sandbox': 'サンドボックスなし',
    'A step with a container cannot run in a sandbox.':
      'container を持つステップはサンドボックスで実行できません。',
    'The steps of a workflow with a container cannot run in a sandbox.':
      'container を持つワークフローのステップはサンドボックスで実行できません。',
    'A step with nodes runs on other hosts, so it cannot run in a sandbox.':
      'nodes を持つステップは他のホストで実行されるため、サンドボックスで実行できません。',
    "The workflow's ssh runs this command on another host, so it cannot run in a sandbox.":
      'ワークフローの ssh がこのコマンドを別のホストで実行するため、サンドボックスで実行できません。',
    "The workflow's redis makes this command a Redis command, so it cannot run in a sandbox.":
      'ワークフローの redis によりこのコマンドは Redis コマンドになるため、サンドボックスで実行できません。',
    'This command runs on the node that the run is bound to, so it cannot run in a sandbox.':
      'このコマンドは実行が紐づくノードで実行されるため、サンドボックスで実行できません。',
    'Its provider or a fallback entry is a remote agent, which runs on another host, so it cannot run in a sandbox.':
      'プロバイダーまたは fallback のエントリがリモートエージェントで、別のホストで実行されるため、サンドボックスで実行できません。',
    'A base config of the workflow runs this step on another host, so it cannot run in a sandbox.':
      'ワークフローのベース設定がこのステップを別のホストで実行するため、サンドボックスで実行できません。',
    'Settings of the workflow': 'ワークフローの設定',
    'Settings of the step {step}': 'ステップ {step} の設定',
    'The default of the host (macOS: {folders}; Linux: none)':
      'ホストの既定値（macOS: {folders}、Linux: なし）',
    'These folders': 'これらのフォルダー',
    Folders: 'フォルダー',
    'The sandbox shares every folder of the working directory with the host.':
      'サンドボックスは作業ディレクトリのすべてのフォルダーをホストと共有します。',
    'The default of the host that runs the step':
      'ステップを実行するホストの既定値',
    Unchanged: '変更なし',
    'Host default': 'ホストの既定値',
    'An empty size keeps the one that the sandbox has. A new sandbox gets the default of the host that runs the step.':
      '空欄のサイズは、サンドボックスの今の値のままです。新しいサンドボックスには、ステップを実行するホストの既定値が使われます。',
    'An empty size is the default of the host that runs the step.':
      '空欄のサイズには、ステップを実行するホストの既定値が使われます。',
  },
  de: {
    'Where it runs': 'Ausführungsort',
    'On the host': 'Auf dem Host',
    'In a sandbox': 'In einer Sandbox',
    'In a sandbox that the step describes':
      'In einer Sandbox, die der Schritt beschreibt',
    "In the workflow's sandbox": 'In der Sandbox des Workflows',
    "In the workflow's sandbox ({name})":
      'In der Sandbox des Workflows ({name})',
    'Another value': 'Anderer Wert',
    'A sandbox is a Linux environment that sees only the working directory of the step.':
      'Eine Sandbox ist eine Linux-Umgebung, die nur das Arbeitsverzeichnis des Schritts sieht.',
    'This server cannot run a sandbox, so a worker that can must run this workflow.':
      'Dieser Server kann keine Sandbox ausführen, daher muss ein Worker, der das kann, diesen Workflow ausführen.',
    'Only run, harness.run, and agent.run steps can run in a sandbox.':
      'Nur run-, harness.run- und agent.run-Schritte können in einer Sandbox laufen.',
    'Run on the host': 'Auf dem Host ausführen',
    'Remove the sandbox': 'Sandbox entfernen',
    'No name': 'Kein Name',
    'Without a name, the sandbox lasts for this run only.':
      'Ohne Namen besteht die Sandbox nur für diesen Lauf.',
    'Search sandboxes': 'Sandboxes suchen',
    'Named sandboxes': 'Benannte Sandboxes',
    'No matching sandboxes': 'Keine passenden Sandboxes',
    'In this workflow': 'In diesem Workflow',
    'Clear the name': 'Namen löschen',
    'The step {step} describes {name} and its settings.':
      'Der Schritt {step} beschreibt {name} und seine Einstellungen.',
    'The workflow describes {name} and its settings.':
      'Der Workflow beschreibt {name} und seine Einstellungen.',
    'A named sandbox keeps the image that it was made from.':
      'Eine benannte Sandbox behält das Image, aus dem sie erstellt wurde.',
    'Setup script': 'Einrichtungsskript',
    'Installs tools as root before the first step that needs them: once in a named sandbox, and in each run in a sandbox without a name. It sees no file of the host, so install the packages of a project in a step.':
      'Installiert Werkzeuge als root vor dem ersten Schritt, der sie braucht: in einer benannten Sandbox einmal, in einer Sandbox ohne Namen bei jedem Lauf. Es sieht keine Datei des Hosts, also installieren Sie die Pakete eines Projekts in einem Schritt.',
    Network: 'Netzwerk',
    'The Internet': 'Das Internet',
    'Only these destinations': 'Nur diese Ziele',
    'No network': 'Kein Netzwerk',
    Destinations: 'Ziele',
    'One per line, such as github.com, *.npmjs.org, or host.internal:5432.':
      'Eines pro Zeile, etwa github.com, *.npmjs.org oder host.internal:5432.',
    'More settings': 'Weitere Einstellungen',
    'Excluded folders': 'Ausgeschlossene Ordner',
    'Folders that the sandbox keeps apart from the host, one per line: a name, such as node_modules, for each folder of that name in the working directory, or a path, such as ./build, for that folder only.':
      'Ordner, die die Sandbox getrennt vom Host hält, einer pro Zeile: ein Name wie node_modules für jeden Ordner dieses Namens im Arbeitsverzeichnis, ein Pfad wie ./build nur für diesen Ordner.',
    CPUs: 'CPU-Anzahl',
    Memory: 'Arbeitsspeicher',
    Disk: 'Datenträger',
    'This sandbox shares YAML through an anchor, alias or merge key. Edit it in YAML.':
      'Diese Sandbox teilt YAML über einen Anker, einen Alias oder einen Merge-Schlüssel. Bearbeiten Sie sie in YAML.',
    'As its action decides': 'Wie seine Aktion es festlegt',
    'As the workflow decides': 'Wie der Workflow es festlegt',
    'Without a sandbox': 'Ohne Sandbox',
    'A step with a container cannot run in a sandbox.':
      'Ein Schritt mit einem Container kann nicht in einer Sandbox laufen.',
    'The steps of a workflow with a container cannot run in a sandbox.':
      'Die Schritte eines Workflows mit einem Container können nicht in einer Sandbox laufen.',
    'A step with nodes runs on other hosts, so it cannot run in a sandbox.':
      'Ein Schritt mit nodes läuft auf anderen Hosts und kann daher nicht in einer Sandbox laufen.',
    "The workflow's ssh runs this command on another host, so it cannot run in a sandbox.":
      'Das ssh des Workflows führt diesen Befehl auf einem anderen Host aus, daher kann er nicht in einer Sandbox laufen.',
    "The workflow's redis makes this command a Redis command, so it cannot run in a sandbox.":
      'Durch das redis des Workflows wird dieser Befehl ein Redis-Befehl, daher kann er nicht in einer Sandbox laufen.',
    'This command runs on the node that the run is bound to, so it cannot run in a sandbox.':
      'Dieser Befehl läuft auf dem Knoten, an den der Lauf gebunden ist, daher kann er nicht in einer Sandbox laufen.',
    'Its provider or a fallback entry is a remote agent, which runs on another host, so it cannot run in a sandbox.':
      'Sein Anbieter oder ein Fallback-Eintrag ist ein entfernter Agent, der auf einem anderen Host läuft, daher kann er nicht in einer Sandbox laufen.',
    'A base config of the workflow runs this step on another host, so it cannot run in a sandbox.':
      'Eine Basiskonfiguration des Workflows führt diesen Schritt auf einem anderen Host aus, daher kann er nicht in einer Sandbox laufen.',
    'Settings of the workflow': 'Einstellungen des Workflows',
    'Settings of the step {step}': 'Einstellungen des Schritts {step}',
    'The default of the host (macOS: {folders}; Linux: none)':
      'Der Standardwert des Hosts (macOS: {folders}; Linux: keine)',
    'These folders': 'Diese Ordner',
    Folders: 'Ordner',
    'The sandbox shares every folder of the working directory with the host.':
      'Die Sandbox teilt jeden Ordner des Arbeitsverzeichnisses mit dem Host.',
    'The default of the host that runs the step':
      'Standard des Hosts, der den Schritt ausführt',
    Unchanged: 'Unverändert',
    'Host default': 'Host-Standard',
    'An empty size keeps the one that the sandbox has. A new sandbox gets the default of the host that runs the step.':
      'Eine leere Größe behält die, die die Sandbox hat. Eine neue Sandbox bekommt den Standard des Hosts, der den Schritt ausführt.',
    'An empty size is the default of the host that runs the step.':
      'Eine leere Größe ist der Standard des Hosts, der den Schritt ausführt.',
  },
  fr: {
    'Where it runs': 'Lieu d’exécution',
    'On the host': 'Sur l’hôte',
    'In a sandbox': 'Dans un bac à sable',
    'In a sandbox that the step describes':
      'Dans un bac à sable que l’étape décrit',
    "In the workflow's sandbox": 'Dans le bac à sable du workflow',
    "In the workflow's sandbox ({name})":
      'Dans le bac à sable du workflow ({name})',
    'Another value': 'Autre valeur',
    'A sandbox is a Linux environment that sees only the working directory of the step.':
      'Un bac à sable est un environnement Linux qui ne voit que le répertoire de travail de l’étape.',
    'This server cannot run a sandbox, so a worker that can must run this workflow.':
      'Ce serveur ne peut pas exécuter de bac à sable, donc un Worker qui le peut doit exécuter ce workflow.',
    'Only run, harness.run, and agent.run steps can run in a sandbox.':
      'Seules les étapes run, harness.run et agent.run peuvent s’exécuter dans un bac à sable.',
    'Run on the host': 'Exécuter sur l’hôte',
    'Remove the sandbox': 'Retirer le bac à sable',
    'No name': 'Sans nom',
    'Without a name, the sandbox lasts for this run only.':
      'Sans nom, le bac à sable ne dure que le temps de cette exécution.',
    'Search sandboxes': 'Rechercher des bacs à sable',
    'Named sandboxes': 'Bacs à sable nommés',
    'No matching sandboxes': 'Aucun bac à sable correspondant',
    'In this workflow': 'Dans ce workflow',
    'Clear the name': 'Effacer le nom',
    'The step {step} describes {name} and its settings.':
      'L’étape {step} décrit {name} et ses réglages.',
    'The workflow describes {name} and its settings.':
      'Le workflow décrit {name} et ses réglages.',
    'A named sandbox keeps the image that it was made from.':
      'Un bac à sable nommé garde l’image à partir de laquelle il a été créé.',
    'Setup script': 'Script d’installation',
    'Installs tools as root before the first step that needs them: once in a named sandbox, and in each run in a sandbox without a name. It sees no file of the host, so install the packages of a project in a step.':
      'Installe des outils en tant que root avant la première étape qui en a besoin, une seule fois dans un bac à sable nommé et à chaque exécution dans un bac à sable sans nom. Il ne voit aucun fichier de l’hôte, donc installez les paquets d’un projet dans une étape.',
    Network: 'Réseau',
    'The Internet': 'Internet',
    'Only these destinations': 'Seulement ces destinations',
    'No network': 'Aucun réseau',
    Destinations: 'Destinations autorisées',
    'One per line, such as github.com, *.npmjs.org, or host.internal:5432.':
      'Une par ligne, par exemple github.com, *.npmjs.org ou host.internal:5432.',
    'More settings': 'Autres réglages',
    'Excluded folders': 'Dossiers exclus',
    'Folders that the sandbox keeps apart from the host, one per line: a name, such as node_modules, for each folder of that name in the working directory, or a path, such as ./build, for that folder only.':
      'Dossiers que le bac à sable garde à part de l’hôte, un par ligne : un nom, comme node_modules, pour chaque dossier de ce nom dans le répertoire de travail, ou un chemin, comme ./build, pour ce seul dossier.',
    CPUs: 'Processeurs',
    Memory: 'Mémoire',
    Disk: 'Disque',
    'This sandbox shares YAML through an anchor, alias or merge key. Edit it in YAML.':
      'Ce bac à sable partage du YAML par une ancre, un alias ou une clé de fusion. Modifiez-le dans le YAML.',
    'As its action decides': 'Selon son action',
    'As the workflow decides': 'Selon le workflow',
    'Without a sandbox': 'Sans bac à sable',
    'A step with a container cannot run in a sandbox.':
      'Une étape avec un conteneur ne peut pas s’exécuter dans un bac à sable.',
    'The steps of a workflow with a container cannot run in a sandbox.':
      'Les étapes d’un workflow avec un conteneur ne peuvent pas s’exécuter dans un bac à sable.',
    'A step with nodes runs on other hosts, so it cannot run in a sandbox.':
      'Une étape avec nodes s’exécute sur d’autres hôtes, elle ne peut donc pas s’exécuter dans un bac à sable.',
    "The workflow's ssh runs this command on another host, so it cannot run in a sandbox.":
      'Le ssh du workflow exécute cette commande sur un autre hôte, elle ne peut donc pas s’exécuter dans un bac à sable.',
    "The workflow's redis makes this command a Redis command, so it cannot run in a sandbox.":
      'Le redis du workflow fait de cette commande une commande Redis, elle ne peut donc pas s’exécuter dans un bac à sable.',
    'This command runs on the node that the run is bound to, so it cannot run in a sandbox.':
      'Cette commande s’exécute sur le nœud auquel l’exécution est liée, elle ne peut donc pas s’exécuter dans un bac à sable.',
    'Its provider or a fallback entry is a remote agent, which runs on another host, so it cannot run in a sandbox.':
      'Son fournisseur ou une entrée de fallback est un agent distant, qui s’exécute sur un autre hôte, l’étape ne peut donc pas s’exécuter dans un bac à sable.',
    'A base config of the workflow runs this step on another host, so it cannot run in a sandbox.':
      'Une configuration de base du workflow exécute cette étape sur un autre hôte, elle ne peut donc pas s’exécuter dans un bac à sable.',
    'Settings of the workflow': 'Réglages du workflow',
    'Settings of the step {step}': 'Réglages de l’étape {step}',
    'The default of the host (macOS: {folders}; Linux: none)':
      'La valeur par défaut de l’hôte (macOS : {folders} ; Linux : aucun)',
    'These folders': 'Ces dossiers',
    Folders: 'Dossiers',
    'The sandbox shares every folder of the working directory with the host.':
      'Le bac à sable partage chaque dossier du répertoire de travail avec l’hôte.',
    'The default of the host that runs the step':
      'Valeur par défaut de l’hôte qui exécute l’étape',
    Unchanged: 'Inchangée',
    'Host default': 'Défaut de l’hôte',
    'An empty size keeps the one that the sandbox has. A new sandbox gets the default of the host that runs the step.':
      'Une taille vide garde celle du bac à sable. Un nouveau bac à sable reçoit la valeur par défaut de l’hôte qui exécute l’étape.',
    'An empty size is the default of the host that runs the step.':
      'Une taille vide prend la valeur par défaut de l’hôte qui exécute l’étape.',
  },
});
