// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { defineMessages } from '@/features/workflow-workspace/messages/define';

/** The static messages of workload identities and their setup. */
export const identityMessages = defineMessages({
  en: {
    Identities: 'Identities',
    'Secrets: {secrets}': 'Secrets: {secrets}',
    'Steps: {steps}': 'Steps: {steps}',
    'No step uses it.': 'No step uses it.',
    'Open the connection': 'Open the connection',
    'Could not get the setup.': 'Could not get the setup.',
    'Issuer (iss)': 'Issuer (iss)',
    'Subject (sub)': 'Subject (sub)',
    'Audience (aud)': 'Audience (aud)',
    'Token ID (jti)': 'Token ID (jti)',
    'The last attempt used {count} tokens. This is the ID of the first.':
      'The last attempt used {count} tokens. This is the ID of the first.',
    'Trust this server': 'Trust this server',
    'DAG to trust': 'DAG to trust',
    'Anyone who can write DAGs on this server can use this identity. To separate teams, use separate servers.':
      'Anyone who can write DAGs on this server can use this identity. To separate teams, use separate servers.',
    'This server is not connected to Dagu Cloud. An admin can connect it with a free license.':
      'This server is not connected to Dagu Cloud. An admin can connect it with a free license.',
    'This server has no signing key yet. Ask a manager or an admin to open this page.':
      'This server has no signing key yet. Ask a manager or an admin to open this page.',
    'Only admins can see this for a remote server. Open this page on that server instead.':
      'Only admins can see this for a remote server. Open this page on that server instead.',
    'Set your service to accept only these values.':
      'Set your service to accept only these values.',
    'Pick a DAG, or type its file name and press Enter.':
      'Pick a DAG, or type its file name and press Enter.',
    'Apply it with your own credentials.':
      'Apply it with your own credentials.',
    'It adds trust, not permissions.': 'It adds trust, not permissions.',
    'Name the project role to grant in DAGU_ROLE (CLI) or the _role variable (Terraform).':
      'Name the project role to grant in DAGU_ROLE (CLI) or the _role variable (Terraform).',
    'Name the project and the role to grant in DAGU_PROJECT and DAGU_ROLE (CLI) or the _project and _role variables (Terraform).':
      'Name the project and the role to grant in DAGU_PROJECT and DAGU_ROLE (CLI) or the _project and _role variables (Terraform).',
    'After a key rotation, run “Keys only”. Until then, the old keys stay trusted.':
      'After a key rotation, run “Keys only”. Until then, the old keys stay trusted.',
    'Set up trust': 'Set up trust',
    'Keys only': 'Keys only',
    'Run this after a key rotation. Until then, the old keys stay trusted. If a key leaked, an admin first replaces all keys under Plan & features.':
      'Run this after a key rotation. Until then, the old keys stay trusted. If a key leaked, an admin first replaces all keys under Plan & features.',
    'Forms of the setup': 'Forms of the setup',
    'Copy the setup': 'Copy the setup',
    'Signing keys': 'Signing keys',
    'They sign the tokens of the identities on this server.':
      'They sign the tokens of the identities on this server.',
    'Key ID': 'Key ID',
    'Next (does not sign yet)': 'Next (does not sign yet)',
    'Current (signs)': 'Current (signs)',
    'Retired (no longer signs)': 'Retired (no longer signs)',
    'Add next key': 'Add next key',
    'Replace all keys': 'Replace all keys',
    'From {time}': 'From {time}',
    'One hour after Dagu Cloud has it': 'One hour after Dagu Cloud has it',
    'Dagu Cloud has had the keys since {time}.':
      'Dagu Cloud has had the keys since {time}.',
    'Dagu Cloud does not have the keys: {reason}':
      'Dagu Cloud does not have the keys: {reason}',
    'Dagu Cloud does not have the keys yet. The server is sending them.':
      'Dagu Cloud does not have the keys yet. The server is sending them.',
    'Dagu Cloud gets no new keys until the error above is fixed.':
      'Dagu Cloud gets no new keys until the error above is fixed.',
    'Every provider needs the next key before you activate it:':
      'Every provider needs the next key before you activate it:',
    'Each provider trusts the old keys, also a leaked one, until it has the new key:':
      'Each provider trusts the old keys, also a leaked one, until it has the new key:',
    'Google Cloud and Vault get it only from you. Run the script under “Keys only” in the setup of an identity, on the page of a DAG or a connection. Do this once for each pool provider and auth mount. If Terraform manages it, apply the configuration under “Terraform” again.':
      'Google Cloud and Vault get it only from you. Run the script under “Keys only” in the setup of an identity, on the page of a DAG or a connection. Do this once for each pool provider and auth mount. If Terraform manages it, apply the configuration under “Terraform” again.',
    'AWS, Azure, and other services fetch it once Dagu Cloud has it and their copy of the keys expires.':
      'AWS, Azure, and other services fetch it once Dagu Cloud has it and their copy of the keys expires.',
    'Do this if a key leaked. One new key replaces all keys at once.':
      'Do this if a key leaked. One new key replaces all keys at once.',
    'Google Cloud and Vault trust the old keys, also a leaked one, until you send them the new key.':
      'Google Cloud and Vault trust the old keys, also a leaked one, until you send them the new key.',
    'AWS, Azure, and other services trust the old keys until Dagu Cloud has the new key and their copy of the keys expires.':
      'AWS, Azure, and other services trust the old keys until Dagu Cloud has the new key and their copy of the keys expires.',
    'Each provider refuses new tokens until it has the new key. A running step can fail until it gets a new token.':
      'Each provider refuses new tokens until it has the new key. A running step can fail until it gets a new token.',
    'Accepted as {principal}': 'Accepted as {principal}',
    'Access could not be confirmed.': 'Access could not be confirmed.',
    'Use it in a DAG': 'Use it in a DAG',
    'Add this to a trusted DAG or one of its steps.':
      'Add this to a trusted DAG or one of its steps.',
    'Required trust': 'Required trust',
    'No secret is stored. Set up trust on the next page.':
      'No secret is stored. Set up trust on the next page.',
    'Set up trust for the new settings.': 'Set up trust for the new settings.',
    '{setting} (optional)': '{setting} (optional)',
    'An IAM role, without access keys.': 'An IAM role, without access keys.',
    'A workload identity pool, without a service account key.':
      'A workload identity pool, without a service account key.',
    'An app registration or a managed identity, without a client secret.':
      'An app registration or a managed identity, without a client secret.',
    'A role of the JWT auth method, without a stored token.':
      'A role of the JWT auth method, without a stored token.',
    'Any service that accepts OIDC tokens.':
      'Any service that accepts OIDC tokens.',
    'Remove {name}? DAGs that use it will fail to start. The provider keeps trusting this server until you remove the trust there.':
      'Remove {name}? DAGs that use it will fail to start. The provider keeps trusting this server until you remove the trust there.',
    'A provider that trusts this DAG by its file name will refuse it after the rename. Set up trust again under Identities in the Workflow panel, and remove the old trust from the provider.':
      'A provider that trusts this DAG by its file name will refuse it after the rename. Set up trust again under Identities in the Workflow panel, and remove the old trust from the provider.',
    'Role ARN': 'Role ARN',
    'The setup creates it if it does not exist.':
      'The setup creates it if it does not exist.',
    Region: 'Region',
    'The default region for steps.': 'The default region for steps.',
    'Pool provider': 'Pool provider',
    'Use the project number, not the ID. The setup creates it if it does not exist.':
      'Use the project number, not the ID. The setup creates it if it does not exist.',
    'Leave empty to give the pool’s principal access directly.':
      'Leave empty to give the pool’s principal access directly.',
    'Project ID': 'Project ID',
    'The default project for steps.': 'The default project for steps.',
    Tenant: 'Tenant',
    'Tenant ID or domain name.': 'Tenant ID or domain name.',
    'Of an app registration or a managed identity.':
      'Of an app registration or a managed identity.',
    'Authority host': 'Authority host',
    'Only for national clouds.': 'Only for national clouds.',
    'Vault address': 'Vault address',
    'Vault role': 'Vault role',
    'Auth mount': 'Auth mount',
    'Path of the JWT auth method.': 'Path of the JWT auth method.',
    'Vault namespace': 'Vault namespace',
    'CA certificate file': 'CA certificate file',
    'Path on the host that runs the step.':
      'Path on the host that runs the step.',
    Audience: 'Audience',
    'Must match what the provider expects.':
      'Must match what the provider expects.',
    'One DAG': 'One DAG',
    'Each DAG needs its own setup.': 'Each DAG needs its own setup.',
    'One namespace': 'One namespace',
    'Trusts every DAG in the namespace.': 'Trusts every DAG in the namespace.',
    'The whole server': 'The whole server',
    'Trusts every DAG on this server.': 'Trusts every DAG on this server.',
  },
  'zh-CN': {
    Identities: '身份',
    'Secrets: {secrets}': '密钥：{secrets}',
    'Steps: {steps}': '步骤：{steps}',
    'No step uses it.': '没有步骤使用它。',
    'Open the connection': '打开连接',
    'Could not get the setup.': '无法获取设置内容。',
    'Issuer (iss)': '签发者 (iss)',
    'Subject (sub)': '主体 (sub)',
    'Audience (aud)': '受众 (aud)',
    'Token ID (jti)': '令牌 ID (jti)',
    'The last attempt used {count} tokens. This is the ID of the first.':
      '最后一次尝试使用了 {count} 个令牌。这是第一个令牌的 ID。',
    'Trust this server': '信任此服务器',
    'DAG to trust': '要信任的 DAG',
    'Anyone who can write DAGs on this server can use this identity. To separate teams, use separate servers.':
      '能在此服务器上编写 DAG 的人都能使用此身份。要隔离团队，请使用不同的服务器。',
    'This server is not connected to Dagu Cloud. An admin can connect it with a free license.':
      '此服务器未连接到 Dagu Cloud。管理员可使用免费许可证连接。',
    'This server has no signing key yet. Ask a manager or an admin to open this page.':
      '此服务器还没有签名密钥。请让管理者或管理员打开此页面。',
    'Only admins can see this for a remote server. Open this page on that server instead.':
      '远程服务器的此内容仅管理员可见。请改为在那台服务器上打开此页面。',
    'Set your service to accept only these values.':
      '请将你的服务设置为只接受这些值。',
    'Pick a DAG, or type its file name and press Enter.':
      '选择 DAG，或输入其文件名并按 Enter。',
    'Apply it with your own credentials.': '请用你自己的凭据应用。',
    'It adds trust, not permissions.': '它只添加信任，不授予权限。',
    'Name the project role to grant in DAGU_ROLE (CLI) or the _role variable (Terraform).':
      '请在 DAGU_ROLE（CLI）或 _role 变量（Terraform）中指定要授予的项目角色。',
    'Name the project and the role to grant in DAGU_PROJECT and DAGU_ROLE (CLI) or the _project and _role variables (Terraform).':
      '请在 DAGU_PROJECT 和 DAGU_ROLE（CLI）或 _project 和 _role 变量（Terraform）中指定项目和要授予的角色。',
    'After a key rotation, run “Keys only”. Until then, the old keys stay trusted.':
      '密钥轮换后，请运行“仅密钥”。在此之前，旧密钥仍受信任。',
    'Set up trust': '设置信任',
    'Keys only': '仅密钥',
    'Run this after a key rotation. Until then, the old keys stay trusted. If a key leaked, an admin first replaces all keys under Plan & features.':
      '密钥轮换后请运行此脚本。在此之前，旧密钥仍受信任。如果密钥已泄露，请先由管理员在“套餐与功能”中替换所有密钥。',
    'Forms of the setup': '设置的形式',
    'Copy the setup': '复制设置内容',
    'Signing keys': '签名密钥',
    'They sign the tokens of the identities on this server.':
      '用于为此服务器上各身份的令牌签名。',
    'Key ID': '密钥 ID',
    'Next (does not sign yet)': '下一个（尚未用于签名）',
    'Current (signs)': '当前（用于签名）',
    'Retired (no longer signs)': '已停用（不再用于签名）',
    'Add next key': '添加下一个密钥',
    'Replace all keys': '替换所有密钥',
    'From {time}': '{time} 起可用',
    'One hour after Dagu Cloud has it': 'Dagu Cloud 收到该密钥一小时后可用',
    'Dagu Cloud has had the keys since {time}.':
      'Dagu Cloud 自 {time} 起已拥有这些密钥。',
    'Dagu Cloud does not have the keys: {reason}':
      'Dagu Cloud 没有这些密钥：{reason}',
    'Dagu Cloud does not have the keys yet. The server is sending them.':
      'Dagu Cloud 还没有这些密钥。服务器正在发送。',
    'Dagu Cloud gets no new keys until the error above is fixed.':
      '在上述错误解决之前，Dagu Cloud 收不到新密钥。',
    'Every provider needs the next key before you activate it:':
      '激活下一个密钥之前，所有提供方都需要先获得它：',
    'Each provider trusts the old keys, also a leaked one, until it has the new key:':
      '在获得新密钥之前，各提供方仍信任旧密钥，包括已泄露的密钥：',
    'Google Cloud and Vault get it only from you. Run the script under “Keys only” in the setup of an identity, on the page of a DAG or a connection. Do this once for each pool provider and auth mount. If Terraform manages it, apply the configuration under “Terraform” again.':
      'Google Cloud 和 Vault 只能由你提供密钥。请在 DAG 或连接的页面上打开身份的设置，运行“仅密钥”下的脚本。每个池提供方和认证挂载路径各运行一次。如果由 Terraform 管理，请重新应用“Terraform”下的配置。',
    'AWS, Azure, and other services fetch it once Dagu Cloud has it and their copy of the keys expires.':
      'AWS、Azure 和其他服务会在 Dagu Cloud 收到密钥，且它们自身的密钥副本过期后，获取该密钥。',
    'Do this if a key leaked. One new key replaces all keys at once.':
      '请在密钥泄露时执行此操作。一个新密钥会立即替换所有密钥。',
    'Google Cloud and Vault trust the old keys, also a leaked one, until you send them the new key.':
      '在你发送新密钥之前，Google Cloud 和 Vault 仍信任旧密钥，包括已泄露的密钥。',
    'AWS, Azure, and other services trust the old keys until Dagu Cloud has the new key and their copy of the keys expires.':
      'AWS、Azure 和其他服务会一直信任旧密钥，直到 Dagu Cloud 收到新密钥，且它们自身的密钥副本过期。',
    'Each provider refuses new tokens until it has the new key. A running step can fail until it gets a new token.':
      '各提供方在获得新密钥之前会拒绝新令牌。正在运行的步骤在获得新令牌之前可能会失败。',
    'Accepted as {principal}': '被接受为 {principal}',
    'Access could not be confirmed.': '无法确认访问权限。',
    'Use it in a DAG': '在 DAG 中使用',
    'Add this to a trusted DAG or one of its steps.':
      '将其添加到受信任的 DAG 或其某个步骤。',
    'Required trust': '所需的信任',
    'No secret is stored. Set up trust on the next page.':
      '不存储任何机密。请在下一页设置信任。',
    'Set up trust for the new settings.': '请为修改后的配置重新设置信任。',
    '{setting} (optional)': '{setting}（可选）',
    'An IAM role, without access keys.': 'IAM 角色，无需访问密钥。',
    'A workload identity pool, without a service account key.':
      '工作负载身份池，无需服务账号密钥。',
    'An app registration or a managed identity, without a client secret.':
      '应用注册或托管标识，无需客户端密码。',
    'A role of the JWT auth method, without a stored token.':
      'JWT 认证方法的角色，无需存储令牌。',
    'Any service that accepts OIDC tokens.': '任何接受 OIDC 令牌的服务。',
    'Remove {name}? DAGs that use it will fail to start. The provider keeps trusting this server until you remove the trust there.':
      '移除 {name}？使用它的 DAG 将无法启动。在你到提供方处移除信任之前，提供方会继续信任此服务器。',
    'A provider that trusts this DAG by its file name will refuse it after the rename. Set up trust again under Identities in the Workflow panel, and remove the old trust from the provider.':
      '按文件名信任此 DAG 的提供方，会在重命名后拒绝它。请在工作流面板的“身份”下重新设置信任，并到提供方处移除旧的信任。',
    'Role ARN': '角色 ARN',
    'The setup creates it if it does not exist.': '如果不存在，设置会创建它。',
    Region: '区域',
    'The default region for steps.': '步骤的默认区域。',
    'Pool provider': '池提供方',
    'Use the project number, not the ID. The setup creates it if it does not exist.':
      '请使用项目编号，而非项目 ID。如果不存在，设置会创建它。',
    'Leave empty to give the pool’s principal access directly.':
      '留空则直接向池的主体授予访问权限。',
    'Project ID': '项目 ID',
    'The default project for steps.': '步骤的默认项目。',
    Tenant: '租户',
    'Tenant ID or domain name.': '租户 ID 或域名。',
    'Of an app registration or a managed identity.':
      '应用注册或托管标识的 ID。',
    'Authority host': '授权主机',
    'Only for national clouds.': '仅用于国家云。',
    'Vault address': 'Vault 地址',
    'Vault role': 'Vault 角色',
    'Auth mount': '认证挂载路径',
    'Path of the JWT auth method.': 'JWT 认证方法的路径。',
    'Vault namespace': 'Vault 命名空间',
    'CA certificate file': 'CA 证书文件',
    'Path on the host that runs the step.': '运行步骤的主机上的路径。',
    Audience: '受众',
    'Must match what the provider expects.': '必须与提供方预期的值一致。',
    'One DAG': '单个 DAG',
    'Each DAG needs its own setup.': '每个 DAG 都需要单独设置。',
    'One namespace': '单个命名空间',
    'Trusts every DAG in the namespace.': '信任该命名空间中的所有 DAG。',
    'The whole server': '整个服务器',
    'Trusts every DAG on this server.': '信任此服务器上的所有 DAG。',
  },
  ja: {
    Identities: 'アイデンティティ',
    'Secrets: {secrets}': 'シークレット: {secrets}',
    'Steps: {steps}': 'ステップ: {steps}',
    'No step uses it.': '使用するステップはありません。',
    'Open the connection': '接続を開く',
    'Could not get the setup.': 'セットアップを取得できませんでした。',
    'Issuer (iss)': '発行者 (iss)',
    'Subject (sub)': 'サブジェクト (sub)',
    'Audience (aud)': 'オーディエンス (aud)',
    'Token ID (jti)': 'トークン ID (jti)',
    'The last attempt used {count} tokens. This is the ID of the first.':
      '最後の試行では {count} 個のトークンを使いました。これは最初のトークンの ID です。',
    'Trust this server': 'このサーバーを信頼させる',
    'DAG to trust': '信頼する DAG',
    'Anyone who can write DAGs on this server can use this identity. To separate teams, use separate servers.':
      'このサーバーで DAG を書ける人は、誰でもこのアイデンティティを使えます。チームを分けるには、サーバーを分けてください。',
    'This server is not connected to Dagu Cloud. An admin can connect it with a free license.':
      'このサーバーは Dagu Cloud に接続されていません。管理者が無料ライセンスで接続できます。',
    'This server has no signing key yet. Ask a manager or an admin to open this page.':
      'このサーバーにはまだ署名鍵がありません。マネージャーか管理者にこのページを開いてもらってください。',
    'Only admins can see this for a remote server. Open this page on that server instead.':
      'リモートサーバーの場合は管理者にのみ表示されます。そのサーバーでこのページを開いてください。',
    'Set your service to accept only these values.':
      'サービス側で、次の値だけを受け入れるように設定してください。',
    'Pick a DAG, or type its file name and press Enter.':
      'DAG を選ぶか、ファイル名を入力して Enter を押してください。',
    'Apply it with your own credentials.': '自分の認証情報で適用してください。',
    'It adds trust, not permissions.':
      '追加されるのは信頼だけで、権限は付与されません。',
    'Name the project role to grant in DAGU_ROLE (CLI) or the _role variable (Terraform).':
      '付与するプロジェクトのロールを、DAGU_ROLE（CLI）または _role 変数（Terraform）で指定してください。',
    'Name the project and the role to grant in DAGU_PROJECT and DAGU_ROLE (CLI) or the _project and _role variables (Terraform).':
      'プロジェクトと付与するロールを、DAGU_PROJECT と DAGU_ROLE（CLI）または _project と _role 変数（Terraform）で指定してください。',
    'After a key rotation, run “Keys only”. Until then, the old keys stay trusted.':
      '鍵のローテーション後は「鍵のみ」を実行してください。それまでは古い鍵が信頼されます。',
    'Set up trust': '信頼を設定',
    'Keys only': '鍵のみ',
    'Run this after a key rotation. Until then, the old keys stay trusted. If a key leaked, an admin first replaces all keys under Plan & features.':
      '鍵のローテーション後に実行してください。それまでは古い鍵が信頼されます。鍵が漏えいした場合は、先に管理者が「プランと機能」ですべての鍵を置き換えてください。',
    'Forms of the setup': 'セットアップの形式',
    'Copy the setup': 'セットアップをコピー',
    'Signing keys': '署名鍵',
    'They sign the tokens of the identities on this server.':
      'このサーバーのアイデンティティのトークンに署名する鍵です。',
    'Key ID': '鍵 ID',
    'Next (does not sign yet)': '次の鍵（まだ署名しません）',
    'Current (signs)': '現在の鍵（署名に使用中）',
    'Retired (no longer signs)': '使用を終えた鍵（もう署名しません）',
    'Add next key': '次の鍵を追加',
    'Replace all keys': 'すべての鍵を置き換え',
    'From {time}': '{time} から可能',
    'One hour after Dagu Cloud has it': 'Dagu Cloud に届いて 1 時間後から可能',
    'Dagu Cloud has had the keys since {time}.':
      '{time} から Dagu Cloud に鍵があります。',
    'Dagu Cloud does not have the keys: {reason}':
      'Dagu Cloud に鍵がありません: {reason}',
    'Dagu Cloud does not have the keys yet. The server is sending them.':
      'Dagu Cloud にはまだ鍵がありません。サーバーが送信しています。',
    'Dagu Cloud gets no new keys until the error above is fixed.':
      '上のエラーが解消するまで、Dagu Cloud に新しい鍵は届きません。',
    'Every provider needs the next key before you activate it:':
      '次の鍵は、有効化する前にすべてのプロバイダーに行き渡っている必要があります。',
    'Each provider trusts the old keys, also a leaked one, until it has the new key:':
      '新しい鍵が届くまで、各プロバイダーは漏えいした鍵も含めて古い鍵を信頼し続けます。',
    'Google Cloud and Vault get it only from you. Run the script under “Keys only” in the setup of an identity, on the page of a DAG or a connection. Do this once for each pool provider and auth mount. If Terraform manages it, apply the configuration under “Terraform” again.':
      'Google Cloud と Vault には、自分で鍵を送る必要があります。DAG または接続のページでアイデンティティのセットアップを開き、「鍵のみ」のスクリプトを実行してください。プールのプロバイダーと認証のマウントごとに 1 回ずつ必要です。Terraform で管理している場合は、「Terraform」の設定をもう一度適用してください。',
    'AWS, Azure, and other services fetch it once Dagu Cloud has it and their copy of the keys expires.':
      'AWS、Azure、その他のサービスは、Dagu Cloud に鍵が届き、手元にある鍵のコピーの期限が切れると、その鍵を取得します。',
    'Do this if a key leaked. One new key replaces all keys at once.':
      '鍵が漏えいした場合に実行してください。すべての鍵が、すぐに一つの新しい鍵に置き換わります。',
    'Google Cloud and Vault trust the old keys, also a leaked one, until you send them the new key.':
      'Google Cloud と Vault は、新しい鍵を送るまで、漏えいした鍵も含めて古い鍵を信頼し続けます。',
    'AWS, Azure, and other services trust the old keys until Dagu Cloud has the new key and their copy of the keys expires.':
      'AWS、Azure、その他のサービスは、Dagu Cloud に新しい鍵が届き、手元にある鍵のコピーの期限が切れるまで、古い鍵を信頼し続けます。',
    'Each provider refuses new tokens until it has the new key. A running step can fail until it gets a new token.':
      '各プロバイダーは、新しい鍵が届くまで新しいトークンを拒否します。実行中のステップは、新しいトークンを受け取るまで失敗することがあります。',
    'Accepted as {principal}': '{principal} として受け入れられました',
    'Access could not be confirmed.':
      'アクセスできるかは確認できませんでした。',
    'Use it in a DAG': 'DAG で使う',
    'Add this to a trusted DAG or one of its steps.':
      '信頼された DAG、またはそのステップに追加してください。',
    'Required trust': '必要な信頼',
    'No secret is stored. Set up trust on the next page.':
      'シークレットは保存されません。次のページで信頼を設定します。',
    'Set up trust for the new settings.':
      '変更後の内容に合わせて、信頼を設定し直してください。',
    '{setting} (optional)': '{setting}（任意）',
    'An IAM role, without access keys.': 'アクセスキーなしで使う IAM ロール。',
    'A workload identity pool, without a service account key.':
      'サービスアカウントキーなしで使う Workload Identity プール。',
    'An app registration or a managed identity, without a client secret.':
      'クライアントシークレットなしで使うアプリの登録またはマネージド ID。',
    'A role of the JWT auth method, without a stored token.':
      '保存したトークンなしで使う JWT 認証方式のロール。',
    'Any service that accepts OIDC tokens.':
      'OIDC トークンを受け入れる任意のサービス。',
    'Remove {name}? DAGs that use it will fail to start. The provider keeps trusting this server until you remove the trust there.':
      '{name} を削除しますか？使用している DAG は開始できなくなります。信頼はプロバイダー側で取り除くまで残ります。',
    'A provider that trusts this DAG by its file name will refuse it after the rename. Set up trust again under Identities in the Workflow panel, and remove the old trust from the provider.':
      'この DAG をファイル名で信頼しているプロバイダーは、名前の変更後にこの DAG を拒否します。ワークフローパネルの「アイデンティティ」で信頼を設定し直し、プロバイダー側の古い信頼を取り除いてください。',
    'Role ARN': 'ロールの ARN',
    'The setup creates it if it does not exist.':
      '存在しない場合は、セットアップが作成します。',
    Region: 'リージョン',
    'The default region for steps.': 'ステップの既定のリージョン。',
    'Pool provider': 'プールのプロバイダー',
    'Use the project number, not the ID. The setup creates it if it does not exist.':
      'プロジェクト ID ではなく番号を使います。存在しない場合は、セットアップが作成します。',
    'Leave empty to give the pool’s principal access directly.':
      '空の場合は、プールのプリンシパルに直接アクセス権を付与します。',
    'Project ID': 'プロジェクト ID',
    'The default project for steps.': 'ステップの既定のプロジェクト。',
    Tenant: 'テナント',
    'Tenant ID or domain name.': 'テナント ID またはドメイン名。',
    'Of an app registration or a managed identity.':
      'アプリの登録またはマネージド ID のもの。',
    'Authority host': 'オーソリティホスト',
    'Only for national clouds.': '国別クラウドの場合のみ。',
    'Vault address': 'Vault のアドレス',
    'Vault role': 'Vault のロール',
    'Auth mount': '認証のマウント',
    'Path of the JWT auth method.': 'JWT 認証方式のパス。',
    'Vault namespace': 'Vault の名前空間',
    'CA certificate file': 'CA 証明書ファイル',
    'Path on the host that runs the step.':
      'ステップを実行するホスト上のパス。',
    Audience: 'オーディエンス',
    'Must match what the provider expects.':
      'プロバイダーが期待する値と一致させてください。',
    'One DAG': '一つの DAG',
    'Each DAG needs its own setup.': 'DAG ごとにセットアップが必要です。',
    'One namespace': '一つの名前空間',
    'Trusts every DAG in the namespace.':
      '名前空間のすべての DAG を信頼します。',
    'The whole server': 'サーバー全体',
    'Trusts every DAG on this server.':
      'このサーバーのすべての DAG を信頼します。',
  },
  de: {
    Identities: 'Identitäten',
    'Secrets: {secrets}': 'Geheimnisse: {secrets}',
    'Steps: {steps}': 'Schritte: {steps}',
    'No step uses it.': 'Kein Schritt verwendet sie.',
    'Open the connection': 'Verbindung öffnen',
    'Could not get the setup.': 'Die Einrichtung konnte nicht geladen werden.',
    'Issuer (iss)': 'Aussteller (iss)',
    'Subject (sub)': 'Subjekt (sub)',
    'Audience (aud)': 'Zielgruppe (aud)',
    'Token ID (jti)': 'Token-ID (jti)',
    'The last attempt used {count} tokens. This is the ID of the first.':
      'Der letzte Versuch hat {count} Tokens verwendet. Das ist die ID des ersten.',
    'Trust this server': 'Diesem Server vertrauen',
    'DAG to trust': 'DAG, dem vertraut wird',
    'Anyone who can write DAGs on this server can use this identity. To separate teams, use separate servers.':
      'Wer auf diesem Server DAGs schreiben kann, kann diese Identität nutzen. Um Teams zu trennen, verwenden Sie getrennte Server.',
    'This server is not connected to Dagu Cloud. An admin can connect it with a free license.':
      'Dieser Server ist nicht mit Dagu Cloud verbunden. Ein Administrator kann ihn mit einer kostenlosen Lizenz verbinden.',
    'This server has no signing key yet. Ask a manager or an admin to open this page.':
      'Dieser Server hat noch keinen Signaturschlüssel. Bitten Sie einen Manager oder Admin, diese Seite zu öffnen.',
    'Only admins can see this for a remote server. Open this page on that server instead.':
      'Für einen entfernten Server sehen dies nur Admins. Öffnen Sie diese Seite stattdessen auf jenem Server.',
    'Set your service to accept only these values.':
      'Stellen Sie Ihren Dienst so ein, dass er nur diese Werte akzeptiert.',
    'Pick a DAG, or type its file name and press Enter.':
      'Wählen Sie einen DAG, oder geben Sie seinen Dateinamen ein und drücken Sie die Eingabetaste.',
    'Apply it with your own credentials.':
      'Wenden Sie es mit Ihren eigenen Zugangsdaten an.',
    'It adds trust, not permissions.':
      'Es fügt Vertrauen hinzu, keine Berechtigungen.',
    'Name the project role to grant in DAGU_ROLE (CLI) or the _role variable (Terraform).':
      'Nennen Sie die zu vergebende Projektrolle in DAGU_ROLE (CLI) oder der Variablen _role (Terraform).',
    'Name the project and the role to grant in DAGU_PROJECT and DAGU_ROLE (CLI) or the _project and _role variables (Terraform).':
      'Nennen Sie das Projekt und die zu vergebende Rolle in DAGU_PROJECT und DAGU_ROLE (CLI) oder den Variablen _project und _role (Terraform).',
    'After a key rotation, run “Keys only”. Until then, the old keys stay trusted.':
      'Führen Sie nach einem Schlüsselwechsel „Nur Schlüssel“ aus. Bis dahin wird den alten Schlüsseln vertraut.',
    'Set up trust': 'Vertrauen einrichten',
    'Keys only': 'Nur Schlüssel',
    'Run this after a key rotation. Until then, the old keys stay trusted. If a key leaked, an admin first replaces all keys under Plan & features.':
      'Führen Sie dies nach einem Schlüsselwechsel aus. Bis dahin wird den alten Schlüsseln vertraut. Wurde ein Schlüssel kompromittiert, ersetzt ein Admin zuerst alle Schlüssel unter „Tarif & Funktionen“.',
    'Forms of the setup': 'Formen der Einrichtung',
    'Copy the setup': 'Einrichtung kopieren',
    'Signing keys': 'Signaturschlüssel',
    'They sign the tokens of the identities on this server.':
      'Sie signieren die Tokens der Identitäten auf diesem Server.',
    'Key ID': 'Schlüssel-ID',
    'Next (does not sign yet)': 'Nächster (signiert noch nicht)',
    'Current (signs)': 'Aktueller (signiert)',
    'Retired (no longer signs)': 'Ausgemustert (signiert nicht mehr)',
    'Add next key': 'Nächsten Schlüssel hinzufügen',
    'Replace all keys': 'Alle Schlüssel ersetzen',
    'From {time}': 'Ab {time}',
    'One hour after Dagu Cloud has it':
      'Eine Stunde, nachdem Dagu Cloud ihn hat',
    'Dagu Cloud has had the keys since {time}.':
      'Dagu Cloud hat die Schlüssel seit {time}.',
    'Dagu Cloud does not have the keys: {reason}':
      'Dagu Cloud hat die Schlüssel nicht: {reason}',
    'Dagu Cloud does not have the keys yet. The server is sending them.':
      'Dagu Cloud hat die Schlüssel noch nicht. Der Server sendet sie gerade.',
    'Dagu Cloud gets no new keys until the error above is fixed.':
      'Dagu Cloud bekommt keine neuen Schlüssel, bis der Fehler oben behoben ist.',
    'Every provider needs the next key before you activate it:':
      'Jeder Anbieter braucht den nächsten Schlüssel, bevor Sie ihn aktivieren:',
    'Each provider trusts the old keys, also a leaked one, until it has the new key:':
      'Jeder Anbieter vertraut den alten Schlüsseln, auch einem kompromittierten, bis er den neuen hat:',
    'Google Cloud and Vault get it only from you. Run the script under “Keys only” in the setup of an identity, on the page of a DAG or a connection. Do this once for each pool provider and auth mount. If Terraform manages it, apply the configuration under “Terraform” again.':
      'Google Cloud und Vault bekommen ihn nur von Ihnen. Führen Sie das Skript unter „Nur Schlüssel“ in der Einrichtung einer Identität aus, auf der Seite eines DAG oder einer Verbindung. Tun Sie das einmal für jeden Pool-Anbieter und jeden Auth-Mount. Wenn Terraform ihn verwaltet, wenden Sie die Konfiguration unter „Terraform“ erneut an.',
    'AWS, Azure, and other services fetch it once Dagu Cloud has it and their copy of the keys expires.':
      'AWS, Azure und andere Dienste holen ihn, sobald Dagu Cloud ihn hat und ihre Kopie der Schlüssel abläuft.',
    'Do this if a key leaked. One new key replaces all keys at once.':
      'Tun Sie dies, wenn ein Schlüssel kompromittiert wurde. Ein neuer Schlüssel ersetzt sofort alle Schlüssel.',
    'Google Cloud and Vault trust the old keys, also a leaked one, until you send them the new key.':
      'Google Cloud und Vault vertrauen den alten Schlüsseln, auch einem kompromittierten, bis Sie ihnen den neuen senden.',
    'AWS, Azure, and other services trust the old keys until Dagu Cloud has the new key and their copy of the keys expires.':
      'AWS, Azure und andere Dienste vertrauen den alten Schlüsseln, bis Dagu Cloud den neuen hat und ihre Kopie der Schlüssel abläuft.',
    'Each provider refuses new tokens until it has the new key. A running step can fail until it gets a new token.':
      'Jeder Anbieter lehnt neue Tokens ab, bis er den neuen Schlüssel hat. Ein laufender Schritt kann fehlschlagen, bis er ein neues Token bekommt.',
    'Accepted as {principal}': 'Akzeptiert als {principal}',
    'Access could not be confirmed.':
      'Der Zugriff konnte nicht bestätigt werden.',
    'Use it in a DAG': 'In einem DAG verwenden',
    'Add this to a trusted DAG or one of its steps.':
      'Fügen Sie dies einem vertrauten DAG oder einem seiner Schritte hinzu.',
    'Required trust': 'Erforderliches Vertrauen',
    'No secret is stored. Set up trust on the next page.':
      'Es wird kein Geheimnis gespeichert. Das Vertrauen richten Sie auf der nächsten Seite ein.',
    'Set up trust for the new settings.':
      'Richten Sie das Vertrauen für die neuen Einstellungen ein.',
    '{setting} (optional)': '{setting} (optional)',
    'An IAM role, without access keys.':
      'Eine IAM-Rolle, ohne Zugriffsschlüssel.',
    'A workload identity pool, without a service account key.':
      'Ein Workload-Identity-Pool, ohne Dienstkontoschlüssel.',
    'An app registration or a managed identity, without a client secret.':
      'Eine App-Registrierung oder verwaltete Identität, ohne Client-Geheimnis.',
    'A role of the JWT auth method, without a stored token.':
      'Eine Rolle der JWT-Authentifizierungsmethode, ohne gespeichertes Token.',
    'Any service that accepts OIDC tokens.':
      'Jeder Dienst, der OIDC-Tokens akzeptiert.',
    'Remove {name}? DAGs that use it will fail to start. The provider keeps trusting this server until you remove the trust there.':
      '{name} entfernen? DAGs, die es verwenden, starten nicht mehr. Der Anbieter vertraut diesem Server, bis Sie das Vertrauen dort entfernen.',
    'A provider that trusts this DAG by its file name will refuse it after the rename. Set up trust again under Identities in the Workflow panel, and remove the old trust from the provider.':
      'Ein Anbieter, der diesem DAG anhand des Dateinamens vertraut, lehnt ihn nach dem Umbenennen ab. Richten Sie das Vertrauen im Ablauf-Bereich unter „Identitäten“ neu ein, und entfernen Sie das alte beim Anbieter.',
    'Role ARN': 'ARN der Rolle',
    'The setup creates it if it does not exist.':
      'Die Einrichtung erstellt sie, falls sie fehlt.',
    Region: 'Region',
    'The default region for steps.': 'Die Standardregion für Schritte.',
    'Pool provider': 'Pool-Anbieter',
    'Use the project number, not the ID. The setup creates it if it does not exist.':
      'Verwenden Sie die Projektnummer, nicht die ID. Die Einrichtung erstellt ihn, falls er fehlt.',
    'Leave empty to give the pool’s principal access directly.':
      'Leer lassen, um dem Prinzipal des Pools direkt Zugriff zu geben.',
    'Project ID': 'Projekt-ID',
    'The default project for steps.': 'Das Standardprojekt für Schritte.',
    Tenant: 'Mandant',
    'Tenant ID or domain name.': 'Mandanten-ID oder Domänenname.',
    'Of an app registration or a managed identity.':
      'Einer App-Registrierung oder verwalteten Identität.',
    'Authority host': 'Autoritätshost',
    'Only for national clouds.': 'Nur für nationale Clouds.',
    'Vault address': 'Vault-Adresse',
    'Vault role': 'Vault-Rolle',
    'Auth mount': 'Auth-Mount',
    'Path of the JWT auth method.': 'Pfad der JWT-Authentifizierungsmethode.',
    'Vault namespace': 'Vault-Namespace',
    'CA certificate file': 'CA-Zertifikatsdatei',
    'Path on the host that runs the step.':
      'Pfad auf dem Host, der den Schritt ausführt.',
    Audience: 'Zielgruppe',
    'Must match what the provider expects.':
      'Muss dem entsprechen, was der Anbieter erwartet.',
    'One DAG': 'Ein DAG',
    'Each DAG needs its own setup.':
      'Jeder DAG braucht eine eigene Einrichtung.',
    'One namespace': 'Ein Namespace',
    'Trusts every DAG in the namespace.': 'Vertraut jedem DAG im Namespace.',
    'The whole server': 'Der ganze Server',
    'Trusts every DAG on this server.': 'Vertraut jedem DAG auf diesem Server.',
  },
  fr: {
    Identities: 'Identités',
    'Secrets: {secrets}': 'Secrets\u00a0: {secrets}',
    'Steps: {steps}': 'Étapes\u00a0: {steps}',
    'No step uses it.': 'Aucune étape ne l’utilise.',
    'Open the connection': 'Ouvrir la connexion',
    'Could not get the setup.': 'Impossible d’obtenir la configuration.',
    'Issuer (iss)': 'Émetteur (iss)',
    'Subject (sub)': 'Sujet (sub)',
    'Audience (aud)': 'Audience (aud)',
    'Token ID (jti)': 'ID du jeton (jti)',
    'The last attempt used {count} tokens. This is the ID of the first.':
      'La dernière tentative a utilisé {count} jetons. Voici l’ID du premier.',
    'Trust this server': 'Faire confiance à ce serveur',
    'DAG to trust': 'DAG de confiance',
    'Anyone who can write DAGs on this server can use this identity. To separate teams, use separate servers.':
      'Quiconque peut écrire des DAG sur ce serveur peut utiliser cette identité. Pour séparer des équipes, utilisez des serveurs distincts.',
    'This server is not connected to Dagu Cloud. An admin can connect it with a free license.':
      'Ce serveur n’est pas connecté à Dagu Cloud. Un administrateur peut le connecter avec une licence gratuite.',
    'This server has no signing key yet. Ask a manager or an admin to open this page.':
      'Ce serveur n’a pas encore de clé de signature. Demandez à un gestionnaire ou à un administrateur d’ouvrir cette page.',
    'Only admins can see this for a remote server. Open this page on that server instead.':
      'Pour un serveur distant, seuls les administrateurs voient ceci. Ouvrez plutôt cette page sur ce serveur.',
    'Set your service to accept only these values.':
      'Configurez votre service pour n’accepter que ces valeurs.',
    'Pick a DAG, or type its file name and press Enter.':
      'Choisissez un DAG, ou saisissez son nom de fichier et appuyez sur Entrée.',
    'Apply it with your own credentials.':
      'Appliquez-le avec vos propres identifiants.',
    'It adds trust, not permissions.':
      'Il ajoute la confiance, pas d’autorisations.',
    'Name the project role to grant in DAGU_ROLE (CLI) or the _role variable (Terraform).':
      'Indiquez le rôle à accorder sur le projet dans DAGU_ROLE (CLI) ou la variable _role (Terraform).',
    'Name the project and the role to grant in DAGU_PROJECT and DAGU_ROLE (CLI) or the _project and _role variables (Terraform).':
      'Indiquez le projet et le rôle à accorder dans DAGU_PROJECT et DAGU_ROLE (CLI) ou les variables _project et _role (Terraform).',
    'After a key rotation, run “Keys only”. Until then, the old keys stay trusted.':
      'Après une rotation des clés, exécutez «\u00a0Clés seules\u00a0». D’ici là, les anciennes clés restent acceptées.',
    'Set up trust': 'Configurer la confiance',
    'Keys only': 'Clés seules',
    'Run this after a key rotation. Until then, the old keys stay trusted. If a key leaked, an admin first replaces all keys under Plan & features.':
      'Exécutez ceci après une rotation des clés. D’ici là, les anciennes clés restent acceptées. Si une clé est compromise, un administrateur remplace d’abord toutes les clés sous «\u00a0Offre et fonctionnalités\u00a0».',
    'Forms of the setup': 'Formes de la configuration',
    'Copy the setup': 'Copier la configuration',
    'Signing keys': 'Clés de signature',
    'They sign the tokens of the identities on this server.':
      'Elles signent les jetons des identités de ce serveur.',
    'Key ID': 'ID de la clé',
    'Next (does not sign yet)': 'Suivante (ne signe pas encore)',
    'Current (signs)': 'Actuelle (signe)',
    'Retired (no longer signs)': 'Retirée (ne signe plus)',
    'Add next key': 'Ajouter la clé suivante',
    'Replace all keys': 'Remplacer toutes les clés',
    'From {time}': 'À partir du {time}',
    'One hour after Dagu Cloud has it':
      'Une heure après sa réception par Dagu Cloud',
    'Dagu Cloud has had the keys since {time}.':
      'Dagu Cloud a les clés depuis le {time}.',
    'Dagu Cloud does not have the keys: {reason}':
      'Dagu Cloud n’a pas les clés\u00a0: {reason}',
    'Dagu Cloud does not have the keys yet. The server is sending them.':
      'Dagu Cloud n’a pas encore les clés. Le serveur est en train de les envoyer.',
    'Dagu Cloud gets no new keys until the error above is fixed.':
      'Dagu Cloud ne reçoit aucune nouvelle clé tant que l’erreur ci-dessus n’est pas corrigée.',
    'Every provider needs the next key before you activate it:':
      'Chaque fournisseur a besoin de la clé suivante avant que vous ne l’activiez\u00a0:',
    'Each provider trusts the old keys, also a leaked one, until it has the new key:':
      'Chaque fournisseur accepte les anciennes clés, même une clé compromise, tant qu’il n’a pas la nouvelle\u00a0:',
    'Google Cloud and Vault get it only from you. Run the script under “Keys only” in the setup of an identity, on the page of a DAG or a connection. Do this once for each pool provider and auth mount. If Terraform manages it, apply the configuration under “Terraform” again.':
      'Google Cloud et Vault ne la reçoivent que de vous. Exécutez le script sous «\u00a0Clés seules\u00a0» dans la configuration d’une identité, sur la page d’un DAG ou d’une connexion. Faites-le une fois pour chaque fournisseur de pool et chaque point de montage. Si Terraform les gère, appliquez de nouveau la configuration sous «\u00a0Terraform\u00a0».',
    'AWS, Azure, and other services fetch it once Dagu Cloud has it and their copy of the keys expires.':
      'AWS, Azure et les autres services la récupèrent une fois que Dagu Cloud l’a reçue et que leur copie des clés a expiré.',
    'Do this if a key leaked. One new key replaces all keys at once.':
      'Faites-le si une clé est compromise. Une nouvelle clé remplace aussitôt toutes les clés.',
    'Google Cloud and Vault trust the old keys, also a leaked one, until you send them the new key.':
      'Google Cloud et Vault acceptent les anciennes clés, même une clé compromise, tant que vous ne leur envoyez pas la nouvelle.',
    'AWS, Azure, and other services trust the old keys until Dagu Cloud has the new key and their copy of the keys expires.':
      'AWS, Azure et les autres services acceptent les anciennes clés jusqu’à ce que Dagu Cloud ait reçu la nouvelle et que leur copie des clés ait expiré.',
    'Each provider refuses new tokens until it has the new key. A running step can fail until it gets a new token.':
      'Chaque fournisseur refuse les nouveaux jetons tant qu’il n’a pas la nouvelle clé. Une étape en cours peut échouer tant qu’elle n’a pas reçu de nouveau jeton.',
    'Accepted as {principal}': 'Accepté en tant que {principal}',
    'Access could not be confirmed.': 'L’accès n’a pas pu être confirmé.',
    'Use it in a DAG': 'L’utiliser dans un DAG',
    'Add this to a trusted DAG or one of its steps.':
      'Ajoutez ceci à un DAG de confiance ou à l’une de ses étapes.',
    'Required trust': 'Confiance requise',
    'No secret is stored. Set up trust on the next page.':
      'Aucun secret n’est conservé. Configurez la confiance sur la page suivante.',
    'Set up trust for the new settings.':
      'Configurez la confiance pour les nouveaux paramètres.',
    '{setting} (optional)': '{setting} (facultatif)',
    'An IAM role, without access keys.': 'Un rôle IAM, sans clé d’accès.',
    'A workload identity pool, without a service account key.':
      'Un pool d’identités de charge de travail, sans clé de compte de service.',
    'An app registration or a managed identity, without a client secret.':
      'Une inscription d’application ou une identité managée, sans secret client.',
    'A role of the JWT auth method, without a stored token.':
      'Un rôle de la méthode d’authentification JWT, sans jeton conservé.',
    'Any service that accepts OIDC tokens.':
      'Tout service qui accepte des jetons OIDC.',
    'Remove {name}? DAGs that use it will fail to start. The provider keeps trusting this server until you remove the trust there.':
      'Supprimer {name}\u00a0? Les DAG qui l’utilisent ne démarreront plus. Le fournisseur fait confiance à ce serveur tant que vous ne retirez pas la confiance chez lui.',
    'A provider that trusts this DAG by its file name will refuse it after the rename. Set up trust again under Identities in the Workflow panel, and remove the old trust from the provider.':
      'Un fournisseur qui fait confiance à ce DAG d’après son nom de fichier le refusera après le renommage. Configurez de nouveau la confiance sous «\u00a0Identités\u00a0» dans le panneau du workflow, et retirez l’ancienne chez le fournisseur.',
    'Role ARN': 'ARN du rôle',
    'The setup creates it if it does not exist.':
      'La configuration le crée s’il n’existe pas.',
    Region: 'Région',
    'The default region for steps.': 'La région par défaut des étapes.',
    'Pool provider': 'Fournisseur du pool',
    'Use the project number, not the ID. The setup creates it if it does not exist.':
      'Utilisez le numéro du projet, pas son ID. La configuration le crée s’il n’existe pas.',
    'Leave empty to give the pool’s principal access directly.':
      'Laissez vide pour donner l’accès directement au compte principal du pool.',
    'Project ID': 'ID du projet',
    'The default project for steps.': 'Le projet par défaut des étapes.',
    Tenant: 'Locataire',
    'Tenant ID or domain name.': 'ID ou nom de domaine du locataire.',
    'Of an app registration or a managed identity.':
      'D’une inscription d’application ou d’une identité managée.',
    'Authority host': 'Hôte d’autorité',
    'Only for national clouds.': 'Uniquement pour les clouds nationaux.',
    'Vault address': 'Adresse de Vault',
    'Vault role': 'Rôle Vault',
    'Auth mount': 'Point de montage de l’authentification',
    'Path of the JWT auth method.':
      'Chemin de la méthode d’authentification JWT.',
    'Vault namespace': 'Espace de noms Vault',
    'CA certificate file': 'Fichier de certificat de l’AC',
    'Path on the host that runs the step.':
      'Chemin sur l’hôte qui exécute l’étape.',
    Audience: 'Audience',
    'Must match what the provider expects.':
      'Doit correspondre à ce qu’attend le fournisseur.',
    'One DAG': 'Un DAG',
    'Each DAG needs its own setup.':
      'Chaque DAG demande sa propre configuration.',
    'One namespace': 'Un espace de noms',
    'Trusts every DAG in the namespace.':
      'Fait confiance à tous les DAG de l’espace de noms.',
    'The whole server': 'Tout le serveur',
    'Trusts every DAG on this server.':
      'Fait confiance à tous les DAG de ce serveur.',
  },
});
