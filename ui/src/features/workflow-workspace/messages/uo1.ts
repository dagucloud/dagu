// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { defineMessages } from './define';

// The runtime profile section of the Overview tab in the Workflow panel.
export default defineMessages({
  en: {
    'Manage profiles': 'Manage profiles',
    'A profile sets environment variables for every run of this workflow. A run can pick another profile in the Start dialog.':
      'A profile sets environment variables for every run of this workflow. A run can pick another profile in the Start dialog.',
    Applies: 'Applies',
    'This profile is disabled. A run cannot use it.':
      'This profile is disabled. A run cannot use it.',
    'The details of this profile are not available.':
      'The details of this profile are not available.',
    Variables: 'Variables',
    '{variables} variables, {secrets} secrets':
      '{variables} variables, {secrets} secrets',
    'Secret value hidden': 'Secret value hidden',
    'overrides {layers}': 'overrides {layers}',
    'Namespace defaults are hidden from your role.':
      'Namespace defaults are hidden from your role.',
    'Yes: the default profile of this workflow':
      'Yes: the default profile of this workflow',
    'Yes: the default profile of the namespace':
      'Yes: the default profile of the namespace',
    'No profile applies to this workflow':
      'No profile applies to this workflow',
  },
  'zh-CN': {
    'Manage profiles': '管理配置档案',
    'A profile sets environment variables for every run of this workflow. A run can pick another profile in the Start dialog.':
      '配置档案会为此工作流的每次运行设置环境变量。运行时可在启动对话框中选择其他配置档案。',
    Applies: '是否生效',
    'This profile is disabled. A run cannot use it.':
      '此配置档案已停用，运行无法使用它。',
    'The details of this profile are not available.':
      '无法获取此配置档案的详细信息。',
    Variables: '变量',
    '{variables} variables, {secrets} secrets':
      '{variables} 个变量，{secrets} 个密钥',
    'Secret value hidden': '密钥值已隐藏',
    'overrides {layers}': '覆盖 {layers}',
    'Namespace defaults are hidden from your role.':
      '命名空间默认值对您的角色不可见。',
    'Yes: the default profile of this workflow': '是：此工作流的默认配置档案',
    'Yes: the default profile of the namespace': '是：命名空间的默认配置档案',
    'No profile applies to this workflow': '此工作流没有生效的配置档案',
  },
  ja: {
    'Manage profiles': 'プロファイルを管理',
    'A profile sets environment variables for every run of this workflow. A run can pick another profile in the Start dialog.':
      'プロファイルは、このワークフローの実行ごとに環境変数を設定します。実行時に開始ダイアログで別のプロファイルを選べます。',
    Applies: '適用',
    'This profile is disabled. A run cannot use it.':
      'このプロファイルは無効です。実行では使えません。',
    'The details of this profile are not available.':
      'このプロファイルの詳細を取得できません。',
    Variables: '変数',
    '{variables} variables, {secrets} secrets':
      '変数 {variables} 件、シークレット {secrets} 件',
    'Secret value hidden': 'シークレットの値は非表示です',
    'overrides {layers}': '{layers} を上書き',
    'Namespace defaults are hidden from your role.':
      '名前空間の既定値はあなたのロールでは表示されません。',
    'Yes: the default profile of this workflow':
      'はい：このワークフローの既定プロファイル',
    'Yes: the default profile of the namespace':
      'はい：名前空間の既定プロファイル',
    'No profile applies to this workflow':
      'このワークフローに適用されるプロファイルはありません',
  },
  de: {
    'Manage profiles': 'Profile verwalten',
    'A profile sets environment variables for every run of this workflow. A run can pick another profile in the Start dialog.':
      'Ein Profil setzt Umgebungsvariablen für jeden Lauf dieses Ablaufs. Ein Lauf kann im Start-Dialog ein anderes Profil wählen.',
    Applies: 'Gilt',
    'This profile is disabled. A run cannot use it.':
      'Dieses Profil ist abgeschaltet. Ein Lauf kann es nicht verwenden.',
    'The details of this profile are not available.':
      'Die Details dieses Profils sind nicht verfügbar.',
    Variables: 'Variablen',
    '{variables} variables, {secrets} secrets':
      '{variables} Variablen, {secrets} Geheimnisse',
    'Secret value hidden': 'Geheimer Wert verborgen',
    'overrides {layers}': 'überschreibt {layers}',
    'Namespace defaults are hidden from your role.':
      'Die Namespace-Vorgaben sind für Ihre Rolle nicht sichtbar.',
    'Yes: the default profile of this workflow':
      'Ja: das Standardprofil dieses Ablaufs',
    'Yes: the default profile of the namespace':
      'Ja: das Standardprofil des Namespaces',
    'No profile applies to this workflow': 'Für diesen Ablauf gilt kein Profil',
  },
  fr: {
    'Manage profiles': 'Gérer les profils',
    'A profile sets environment variables for every run of this workflow. A run can pick another profile in the Start dialog.':
      'Un profil définit des variables d’environnement pour chaque exécution de ce workflow. Une exécution peut choisir un autre profil dans la boîte de dialogue de démarrage.',
    Applies: 'S’applique',
    'This profile is disabled. A run cannot use it.':
      'Ce profil est désactivé. Aucune exécution ne peut l’utiliser.',
    'The details of this profile are not available.':
      'Les détails de ce profil ne sont pas disponibles.',
    Variables: 'Variables',
    '{variables} variables, {secrets} secrets':
      'Variables\u00a0: {variables}, secrets\u00a0: {secrets}',
    'Secret value hidden': 'Valeur secrète masquée',
    'overrides {layers}': 'remplace {layers}',
    'Namespace defaults are hidden from your role.':
      'Les valeurs par défaut de l’espace de noms ne sont pas visibles pour votre rôle.',
    'Yes: the default profile of this workflow':
      'Oui\u00a0: le profil par défaut de ce workflow',
    'Yes: the default profile of the namespace':
      'Oui\u00a0: le profil par défaut de l’espace de noms',
    'No profile applies to this workflow':
      'Aucun profil ne s’applique à ce workflow',
  },
});
