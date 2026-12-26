// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { defineMessages } from './define';

// The entries of network that the details of a step add for the
// destinations that its sandbox refused.
export default defineMessages({
  en: {
    Allow: 'Allow',
    'Allow {entry}': 'Allow {entry}',
    'In the YAML': 'In the YAML',
    'Edit the network of this sandbox in YAML.':
      'Edit the network of this sandbox in YAML.',
    'The action of this step decides its sandbox.':
      'The action of this step decides its sandbox.',
    'A custom action of this workflow can describe this sandbox too. Edit its network in YAML.':
      'A custom action of this workflow can describe this sandbox too. Edit its network in YAML.',
    'This workflow does not describe the sandbox of this step.':
      'This workflow does not describe the sandbox of this step.',
  },
  'zh-CN': {
    Allow: '允许',
    'Allow {entry}': '允许 {entry}',
    'In the YAML': '已在 YAML 中',
    'Edit the network of this sandbox in YAML.':
      '请在 YAML 中编辑此沙箱的 network。',
    'The action of this step decides its sandbox.':
      '此步骤的沙箱由其动作决定。',
    'A custom action of this workflow can describe this sandbox too. Edit its network in YAML.':
      '此工作流的自定义动作也可能描述此沙箱。请在 YAML 中编辑其 network。',
    'This workflow does not describe the sandbox of this step.':
      '此工作流没有描述此步骤的沙箱。',
  },
  ja: {
    Allow: '許可',
    'Allow {entry}': '{entry} を許可',
    'In the YAML': 'YAML に記載済み',
    'Edit the network of this sandbox in YAML.':
      'このサンドボックスの network は YAML で編集してください。',
    'The action of this step decides its sandbox.':
      'このステップのサンドボックスはアクションの定義に従います。',
    'A custom action of this workflow can describe this sandbox too. Edit its network in YAML.':
      'このワークフローのカスタムアクションも、このサンドボックスを記述できます。network は YAML で編集してください。',
    'This workflow does not describe the sandbox of this step.':
      'このワークフローには、このステップのサンドボックスの記述がありません。',
  },
  de: {
    Allow: 'Erlauben',
    'Allow {entry}': '{entry} erlauben',
    'In the YAML': 'Im YAML',
    'Edit the network of this sandbox in YAML.':
      'Bearbeiten Sie network dieser Sandbox in YAML.',
    'The action of this step decides its sandbox.':
      'Die Aktion dieses Schritts legt seine Sandbox fest.',
    'A custom action of this workflow can describe this sandbox too. Edit its network in YAML.':
      'Eine eigene Aktion dieses Workflows kann diese Sandbox ebenfalls beschreiben. Bearbeiten Sie ihr network in YAML.',
    'This workflow does not describe the sandbox of this step.':
      'Dieser Workflow beschreibt die Sandbox dieses Schritts nicht.',
  },
  fr: {
    Allow: 'Autoriser',
    'Allow {entry}': 'Autoriser {entry}',
    'In the YAML': 'Dans le YAML',
    'Edit the network of this sandbox in YAML.':
      'Modifiez network de ce bac à sable dans le YAML.',
    'The action of this step decides its sandbox.':
      'L’action de cette étape décide de son bac à sable.',
    'A custom action of this workflow can describe this sandbox too. Edit its network in YAML.':
      'Une action personnalisée de ce workflow peut aussi décrire ce bac à sable. Modifiez son network dans le YAML.',
    'This workflow does not describe the sandbox of this step.':
      'Ce workflow ne décrit pas le bac à sable de cette étape.',
  },
});
