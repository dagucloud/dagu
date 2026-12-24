// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { defineMessages } from '@/features/workflow-workspace/messages/define';

/** The static messages of workload identities and their setup. */
export const identityMessages = defineMessages({
  en: {
    Identities: 'Identities',
    'Secrets: {secrets}': 'Secrets: {secrets}',
    'Steps: {steps}': 'Steps: {steps}',
    'No step gets it.': 'No step gets it.',
    'Open the connection': 'Open the connection',
    'Could not get the setup.': 'Could not get the setup.',
    'Issuer (iss)': 'Issuer (iss)',
    'Subject (sub)': 'Subject (sub)',
    'Audience (aud)': 'Audience (aud)',
    'Trust this server': 'Trust this server',
    'DAG to trust': 'DAG to trust',
    'The Dagu server and its workers are one trust domain: whoever can write DAGs on this server can get a token for any of its DAGs, also when every run goes to workers. To separate teams, use separate Dagu servers.':
      'The Dagu server and its workers are one trust domain: whoever can write DAGs on this server can get a token for any of its DAGs, also when every run goes to workers. To separate teams, use separate Dagu servers.',
    'This server is not connected to Dagu Cloud, which publishes its keys to the clouds that check the tokens. An admin connects it on the page “Plan & features”. A free license is enough; an offline license does not connect a server.':
      'This server is not connected to Dagu Cloud, which publishes its keys to the clouds that check the tokens. An admin connects it on the page “Plan & features”. A free license is enough; an offline license does not connect a server.',
    'This server has no signing key yet, and the setup for this provider must hold it. Someone who may create connections here, such as a manager or an admin, creates the key by opening this setup.':
      'This server has no signing key yet, and the setup for this provider must hold it. Someone who may create connections here, such as a manager or an admin, creates the key by opening this setup.',
    'Dagu shows the setup of an identity on a remote node only to admins. Open this page on that server instead.':
      'Dagu shows the setup of an identity on a remote node only to admins. Open this page on that server instead.',
    'Configure the service that takes the tokens to accept only this issuer, subject, and audience.':
      'Configure the service that takes the tokens to accept only this issuer, subject, and audience.',
    'Pick a DAG from the list, or type its file name and press Enter.':
      'Pick a DAG from the list, or type its file name and press Enter.',
    'Apply one of these with your own credentials. Dagu applies none of them.':
      'Apply one of these with your own credentials. Dagu applies none of them.',
    'They grant no permission beyond the trust.':
      'They grant no permission beyond the trust.',
    'They also give the trusted DAGs a role on the project. You name the role: in DAGU_ROLE for the CLI, or in the variable that ends in _role for Terraform.':
      'They also give the trusted DAGs a role on the project. You name the role: in DAGU_ROLE for the CLI, or in the variable that ends in _role for Terraform.',
    'They also give the trusted DAGs a role on a project. You name both: in DAGU_PROJECT and DAGU_ROLE for the CLI, or in the variables that end in _project and _role for Terraform.':
      'They also give the trusted DAGs a role on a project. You name both: in DAGU_PROJECT and DAGU_ROLE for the CLI, or in the variables that end in _project and _role for Terraform.',
    'This form holds this server’s public keys. After they change, apply a new one from this page. Until then, the old keys stay trusted, also a leaked one.':
      'This form holds this server’s public keys. After they change, apply a new one from this page. Until then, the old keys stay trusted, also a leaked one.',
    'Apply the trust': 'Apply the trust',
    'Keys only': 'Keys only',
    'This script replaces this server’s public keys at the provider and changes nothing else. Run it after a key rotation. If a key leaked, an admin first runs “dagu identity rotate replace”. The provider trusts the leaked key until this script has run.':
      'This script replaces this server’s public keys at the provider and changes nothing else. Run it after a key rotation. If a key leaked, an admin first runs “dagu identity rotate replace”. The provider trusts the leaked key until this script has run.',
    'Forms of the setup': 'Forms of the setup',
    'Copy the setup': 'Copy the setup',
    'Once the trust is in place, test it with the token that a run gets.':
      'Once the trust is in place, test it with the token that a run gets.',
    'Accepted as {principal}': 'Accepted as {principal}',
    'The token was minted, and no provider checked it.':
      'The token was minted, and no provider checked it.',
    'Use it in a DAG': 'Use it in a DAG',
    'Add this to a DAG that the provider trusts, or to one of its steps. The steps then get short-lived credentials.':
      'Add this to a DAG that the provider trusts, or to one of its steps. The steps then get short-lived credentials.',
    'Needed trust': 'Needed trust',
    'Steps get short-lived credentials for this target, and no secret is stored. Once added, the connection’s page shows how to make the provider trust this server.':
      'Steps get short-lived credentials for this target, and no secret is stored. Once added, the connection’s page shows how to make the provider trust this server.',
    '{setting} (optional)': '{setting} (optional)',
    'An IAM role, without access keys.': 'An IAM role, without access keys.',
    'A workload identity pool, without a service account key.':
      'A workload identity pool, without a service account key.',
    'An app registration or a managed identity, without a client secret.':
      'An app registration or a managed identity, without a client secret.',
    'A role of the JWT auth method, without a stored token.':
      'A role of the JWT auth method, without a stored token.',
    'Any service that accepts OIDC tokens, by the audience it checks.':
      'Any service that accepts OIDC tokens, by the audience it checks.',
    'Remove {name}? DAGs that name it fail when they start. The provider keeps trusting this server until you remove the trust there.':
      'Remove {name}? DAGs that name it fail when they start. The provider keeps trusting this server until you remove the trust there.',
    'Role ARN': 'Role ARN',
    'The IAM role to assume. The setup creates it, so it need not exist yet.':
      'The IAM role to assume. The setup creates it, so it need not exist yet.',
    Region: 'Region',
    'The region that tools work in.': 'The region that tools work in.',
    'Pool provider': 'Pool provider',
    'The resource name of a workload identity pool’s provider, with the number of its project. The setup creates it, so it need not exist yet.':
      'The resource name of a workload identity pool’s provider, with the number of its project. The setup creates it, so it need not exist yet.',
    'The service account to impersonate. Leave it empty to grant access to the pool’s principal.':
      'The service account to impersonate. Leave it empty to grant access to the pool’s principal.',
    'Project ID': 'Project ID',
    'The project that tools work in.': 'The project that tools work in.',
    Tenant: 'Tenant',
    'The ID or a domain name of the Microsoft Entra ID tenant.':
      'The ID or a domain name of the Microsoft Entra ID tenant.',
    'The client ID of an app registration or a managed identity.':
      'The client ID of an app registration or a managed identity.',
    'Authority host': 'Authority host',
    'Only for a national cloud: the URL of its sign-in endpoint.':
      'Only for a national cloud: the URL of its sign-in endpoint.',
    'Vault address': 'Vault address',
    'Vault role': 'Vault role',
    'The role of the JWT auth method. The setup creates it, so it need not exist yet.':
      'The role of the JWT auth method. The setup creates it, so it need not exist yet.',
    'Auth mount': 'Auth mount',
    'The path of the JWT auth method.': 'The path of the JWT auth method.',
    'Vault namespace': 'Vault namespace',
    'The Vault namespace of the auth method.':
      'The Vault namespace of the auth method.',
    'CA certificate file': 'CA certificate file',
    'The path of the certificate that signed Vault’s, on the host that runs the step.':
      'The path of the certificate that signed Vault’s, on the host that runs the step.',
    Audience: 'Audience',
    'Whom the tokens are for, which the provider checks.':
      'Whom the tokens are for, which the provider checks.',
    'One DAG': 'One DAG',
    'The provider trusts each DAG by its file name, so each one needs a setup.':
      'The provider trusts each DAG by its file name, so each one needs a setup.',
    'One namespace': 'One namespace',
    'The provider trusts every DAG of the namespace, or of the workspace while namespaces are off.':
      'The provider trusts every DAG of the namespace, or of the workspace while namespaces are off.',
    'The whole server': 'The whole server',
    'The provider trusts every DAG of this server.':
      'The provider trusts every DAG of this server.',
  },
  'zh-CN': {
    Identities: '身份',
    'Secrets: {secrets}': '密钥：{secrets}',
    'Steps: {steps}': '步骤：{steps}',
    'No step gets it.': '没有步骤获得它。',
    'Open the connection': '打开连接',
    'Could not get the setup.': '无法获取设置内容。',
    'Issuer (iss)': '签发者 (iss)',
    'Subject (sub)': '主体 (sub)',
    'Audience (aud)': '受众 (aud)',
    'Trust this server': '信任此服务器',
    'DAG to trust': '要信任的 DAG',
    'The Dagu server and its workers are one trust domain: whoever can write DAGs on this server can get a token for any of its DAGs, also when every run goes to workers. To separate teams, use separate Dagu servers.':
      'Dagu 服务器与其 worker 同属一个信任域：能在此服务器上编写 DAG 的人，都能获取该服务器上任意 DAG 的令牌，即使所有运行都交给 worker 也是如此。要隔离不同团队，请使用各自独立的 Dagu 服务器。',
    'This server is not connected to Dagu Cloud, which publishes its keys to the clouds that check the tokens. An admin connects it on the page “Plan & features”. A free license is enough; an offline license does not connect a server.':
      '此服务器未连接到 Dagu Cloud，而 Dagu Cloud 负责向校验令牌的云发布它的密钥。请由管理员在“套餐与功能”页面连接。免费许可证即可；离线许可证不会让服务器连接。',
    'This server has no signing key yet, and the setup for this provider must hold it. Someone who may create connections here, such as a manager or an admin, creates the key by opening this setup.':
      '此服务器还没有签名密钥，而此提供方的设置内容必须包含它。可以在此创建连接的人（例如管理者或管理员）打开此设置内容即可创建密钥。',
    'Dagu shows the setup of an identity on a remote node only to admins. Open this page on that server instead.':
      'Dagu 只向管理员显示远程节点上身份的设置内容。请改为在那台服务器上打开此页面。',
    'Configure the service that takes the tokens to accept only this issuer, subject, and audience.':
      '请将接收令牌的服务配置为只接受此签发者、主体和受众。',
    'Pick a DAG from the list, or type its file name and press Enter.':
      '请从列表中选择 DAG，或输入其文件名并按 Enter。',
    'Apply one of these with your own credentials. Dagu applies none of them.':
      '请用你自己的凭据应用其中一个。Dagu 不会应用任何一个。',
    'They grant no permission beyond the trust.':
      '它们除信任关系外不授予任何权限。',
    'They also give the trusted DAGs a role on the project. You name the role: in DAGU_ROLE for the CLI, or in the variable that ends in _role for Terraform.':
      '它们还会授予受信任的 DAG 该项目上的一个角色。角色由你指定：CLI 使用 DAGU_ROLE，Terraform 使用以 _role 结尾的变量。',
    'They also give the trusted DAGs a role on a project. You name both: in DAGU_PROJECT and DAGU_ROLE for the CLI, or in the variables that end in _project and _role for Terraform.':
      '它们还会授予受信任的 DAG 某个项目上的一个角色。两者都由你指定：CLI 使用 DAGU_PROJECT 和 DAGU_ROLE，Terraform 使用以 _project 和 _role 结尾的变量。',
    'This form holds this server’s public keys. After they change, apply a new one from this page. Until then, the old keys stay trusted, also a leaked one.':
      '此形式包含此服务器的公钥。密钥更换后，请应用此页面上的新内容。在此之前，旧密钥（包括已泄露的密钥）仍受信任。',
    'Apply the trust': '应用信任设置',
    'Keys only': '仅密钥',
    'This script replaces this server’s public keys at the provider and changes nothing else. Run it after a key rotation. If a key leaked, an admin first runs “dagu identity rotate replace”. The provider trusts the leaked key until this script has run.':
      '此脚本只替换提供方保存的此服务器公钥，不做其他更改。请在密钥轮换后运行它。如果密钥泄露，请先由管理员运行“dagu identity rotate replace”。在此脚本运行之前，提供方仍信任已泄露的密钥。',
    'Forms of the setup': '设置的形式',
    'Copy the setup': '复制设置内容',
    'Once the trust is in place, test it with the token that a run gets.':
      '信任就绪后，用运行所获得的令牌进行测试。',
    'Accepted as {principal}': '被接受为 {principal}',
    'The token was minted, and no provider checked it.':
      '令牌已签发，但没有提供方检查过它。',
    'Use it in a DAG': '在 DAG 中使用',
    'Add this to a DAG that the provider trusts, or to one of its steps. The steps then get short-lived credentials.':
      '将其添加到提供方信任的 DAG，或该 DAG 的某个步骤中。步骤随后会获得短期凭据。',
    'Needed trust': '所需的信任',
    'Steps get short-lived credentials for this target, and no secret is stored. Once added, the connection’s page shows how to make the provider trust this server.':
      '步骤会获得此目标的短期凭据，不存储任何机密。添加后，连接的页面会说明如何让提供方信任此服务器。',
    '{setting} (optional)': '{setting}（可选）',
    'An IAM role, without access keys.': 'IAM 角色，无需访问密钥。',
    'A workload identity pool, without a service account key.':
      '工作负载身份池，无需服务账号密钥。',
    'An app registration or a managed identity, without a client secret.':
      '应用注册或托管标识，无需客户端密码。',
    'A role of the JWT auth method, without a stored token.':
      'JWT 认证方法的角色，无需存储令牌。',
    'Any service that accepts OIDC tokens, by the audience it checks.':
      '任何接受 OIDC 令牌的服务，按其检查的受众指定。',
    'Remove {name}? DAGs that name it fail when they start. The provider keeps trusting this server until you remove the trust there.':
      '移除 {name}？引用它的 DAG 将在启动时失败。在你到提供方处移除信任之前，提供方会继续信任此服务器。',
    'Role ARN': '角色 ARN',
    'The IAM role to assume. The setup creates it, so it need not exist yet.':
      '要代入的 IAM 角色。设置会创建它，因此它可以尚不存在。',
    Region: '区域',
    'The region that tools work in.': '工具所使用的区域。',
    'Pool provider': '池提供方',
    'The resource name of a workload identity pool’s provider, with the number of its project. The setup creates it, so it need not exist yet.':
      '工作负载身份池提供方的资源名称，其中包含项目编号。设置会创建它，因此它可以尚不存在。',
    'The service account to impersonate. Leave it empty to grant access to the pool’s principal.':
      '要模拟的服务账号。留空则向池的主体授予访问权限。',
    'Project ID': '项目 ID',
    'The project that tools work in.': '工具所使用的项目。',
    Tenant: '租户',
    'The ID or a domain name of the Microsoft Entra ID tenant.':
      'Microsoft Entra ID 租户的 ID 或域名。',
    'The client ID of an app registration or a managed identity.':
      '应用注册或托管标识的客户端 ID。',
    'Authority host': '授权主机',
    'Only for a national cloud: the URL of its sign-in endpoint.':
      '仅用于国家云：其登录端点的 URL。',
    'Vault address': 'Vault 地址',
    'Vault role': 'Vault 角色',
    'The role of the JWT auth method. The setup creates it, so it need not exist yet.':
      'JWT 认证方法的角色。设置会创建它，因此它可以尚不存在。',
    'Auth mount': '认证挂载路径',
    'The path of the JWT auth method.': 'JWT 认证方法的路径。',
    'Vault namespace': 'Vault 命名空间',
    'The Vault namespace of the auth method.':
      '认证方法所在的 Vault 命名空间。',
    'CA certificate file': 'CA 证书文件',
    'The path of the certificate that signed Vault’s, on the host that runs the step.':
      '签发 Vault 证书的 CA 证书在运行步骤的主机上的路径。',
    Audience: '受众',
    'Whom the tokens are for, which the provider checks.':
      '令牌的接收方，由提供方检查。',
    'One DAG': '单个 DAG',
    'The provider trusts each DAG by its file name, so each one needs a setup.':
      '提供方按文件名信任每个 DAG，因此每个 DAG 都需要设置。',
    'One namespace': '单个命名空间',
    'The provider trusts every DAG of the namespace, or of the workspace while namespaces are off.':
      '提供方信任该命名空间中的所有 DAG；未启用命名空间时，信任该工作区中的所有 DAG。',
    'The whole server': '整个服务器',
    'The provider trusts every DAG of this server.':
      '提供方信任此服务器上的所有 DAG。',
  },
  ja: {
    Identities: 'アイデンティティ',
    'Secrets: {secrets}': 'シークレット: {secrets}',
    'Steps: {steps}': 'ステップ: {steps}',
    'No step gets it.': 'これを受け取るステップはありません。',
    'Open the connection': '接続を開く',
    'Could not get the setup.': 'セットアップを取得できませんでした。',
    'Issuer (iss)': '発行者 (iss)',
    'Subject (sub)': 'サブジェクト (sub)',
    'Audience (aud)': 'オーディエンス (aud)',
    'Trust this server': 'このサーバーを信頼させる',
    'DAG to trust': '信頼する DAG',
    'The Dagu server and its workers are one trust domain: whoever can write DAGs on this server can get a token for any of its DAGs, also when every run goes to workers. To separate teams, use separate Dagu servers.':
      'Dagu サーバーとそのワーカーは一つの信頼ドメインです。このサーバーで DAG を書ける人は、すべての実行をワーカーに送っている場合でも、そのサーバーのどの DAG のトークンでも取得できます。チームを分けるには、別々の Dagu サーバーを使ってください。',
    'This server is not connected to Dagu Cloud, which publishes its keys to the clouds that check the tokens. An admin connects it on the page “Plan & features”. A free license is enough; an offline license does not connect a server.':
      'このサーバーは Dagu Cloud に接続されていません。トークンを検証するクラウドには、Dagu Cloud がこのサーバーの公開鍵を公開します。管理者が「プランと機能」ページで接続します。無料のライセンスで十分です。オフラインライセンスでは接続されません。',
    'This server has no signing key yet, and the setup for this provider must hold it. Someone who may create connections here, such as a manager or an admin, creates the key by opening this setup.':
      'このサーバーにはまだ署名鍵がなく、このプロバイダーのセットアップには署名鍵が必要です。ここで接続を作成できる人（マネージャーや管理者など）がこのセットアップを開くと、鍵が作成されます。',
    'Dagu shows the setup of an identity on a remote node only to admins. Open this page on that server instead.':
      'リモートノードにあるアイデンティティのセットアップは管理者にのみ表示されます。代わりに、そのサーバーでこのページを開いてください。',
    'Configure the service that takes the tokens to accept only this issuer, subject, and audience.':
      'トークンを受け取るサービスを、この発行者、サブジェクト、オーディエンスだけを受け入れるように設定してください。',
    'Pick a DAG from the list, or type its file name and press Enter.':
      'リストから DAG を選ぶか、ファイル名を入力して Enter を押してください。',
    'Apply one of these with your own credentials. Dagu applies none of them.':
      'いずれか一つを自分の認証情報で適用してください。Dagu はどれも適用しません。',
    'They grant no permission beyond the trust.':
      '信頼以外の権限は付与されません。',
    'They also give the trusted DAGs a role on the project. You name the role: in DAGU_ROLE for the CLI, or in the variable that ends in _role for Terraform.':
      '信頼された DAG には、プロジェクトのロールも一つ付与されます。ロールは自分で指定します。CLI では DAGU_ROLE、Terraform では _role で終わる変数を使います。',
    'They also give the trusted DAGs a role on a project. You name both: in DAGU_PROJECT and DAGU_ROLE for the CLI, or in the variables that end in _project and _role for Terraform.':
      '信頼された DAG には、プロジェクトのロールも一つ付与されます。どちらも自分で指定します。CLI では DAGU_PROJECT と DAGU_ROLE、Terraform では _project と _role で終わる変数を使います。',
    'This form holds this server’s public keys. After they change, apply a new one from this page. Until then, the old keys stay trusted, also a leaked one.':
      'この形式には、このサーバーの公開鍵が含まれます。鍵が変わったら、このページの新しいものを適用してください。それまでは、漏えいした鍵も含めて古い鍵が信頼され続けます。',
    'Apply the trust': '信頼を設定',
    'Keys only': '鍵のみ',
    'This script replaces this server’s public keys at the provider and changes nothing else. Run it after a key rotation. If a key leaked, an admin first runs “dagu identity rotate replace”. The provider trusts the leaked key until this script has run.':
      'このスクリプトは、プロバイダーにあるこのサーバーの公開鍵だけを置き換えます。鍵のローテーション後に実行してください。鍵が漏えいした場合は、先に管理者が「dagu identity rotate replace」を実行します。このスクリプトを実行するまで、プロバイダーは漏えいした鍵を信頼し続けます。',
    'Forms of the setup': 'セットアップの形式',
    'Copy the setup': 'セットアップをコピー',
    'Once the trust is in place, test it with the token that a run gets.':
      '信頼を設定したら、実行が受け取るトークンでテストしてください。',
    'Accepted as {principal}': '{principal} として受け入れられました',
    'The token was minted, and no provider checked it.':
      'トークンは発行されましたが、プロバイダーによる確認は行われていません。',
    'Use it in a DAG': 'DAG で使う',
    'Add this to a DAG that the provider trusts, or to one of its steps. The steps then get short-lived credentials.':
      'プロバイダーが信頼する DAG、またはそのステップの一つに追加してください。ステップは短期間の認証情報を受け取ります。',
    'Needed trust': '必要な信頼',
    'Steps get short-lived credentials for this target, and no secret is stored. Once added, the connection’s page shows how to make the provider trust this server.':
      'ステップはこの対象の短期間の認証情報を受け取り、シークレットは保存されません。追加すると、このサーバーをプロバイダーに信頼させる方法が接続のページに表示されます。',
    '{setting} (optional)': '{setting}（任意）',
    'An IAM role, without access keys.': 'アクセスキーなしで使う IAM ロール。',
    'A workload identity pool, without a service account key.':
      'サービスアカウントキーなしで使う Workload Identity プール。',
    'An app registration or a managed identity, without a client secret.':
      'クライアントシークレットなしで使うアプリの登録またはマネージド ID。',
    'A role of the JWT auth method, without a stored token.':
      '保存したトークンなしで使う JWT 認証方式のロール。',
    'Any service that accepts OIDC tokens, by the audience it checks.':
      'OIDC トークンを受け入れる任意のサービス。確認されるオーディエンスで指定します。',
    'Remove {name}? DAGs that name it fail when they start. The provider keeps trusting this server until you remove the trust there.':
      '{name} を削除しますか？この接続を指定する DAG は開始時に失敗します。プロバイダー側で信頼を取り除くまで、プロバイダーはこのサーバーを信頼し続けます。',
    'Role ARN': 'ロールの ARN',
    'The IAM role to assume. The setup creates it, so it need not exist yet.':
      '引き受ける IAM ロール。セットアップが作成するため、まだ存在しなくてもかまいません。',
    Region: 'リージョン',
    'The region that tools work in.': 'ツールが使うリージョン。',
    'Pool provider': 'プールのプロバイダー',
    'The resource name of a workload identity pool’s provider, with the number of its project. The setup creates it, so it need not exist yet.':
      'Workload Identity プールのプロバイダーのリソース名。プロジェクト番号を含みます。セットアップが作成するため、まだ存在しなくてもかまいません。',
    'The service account to impersonate. Leave it empty to grant access to the pool’s principal.':
      '権限を借用するサービスアカウント。空のままにすると、プールのプリンシパルにアクセス権を付与します。',
    'Project ID': 'プロジェクト ID',
    'The project that tools work in.': 'ツールが使うプロジェクト。',
    Tenant: 'テナント',
    'The ID or a domain name of the Microsoft Entra ID tenant.':
      'Microsoft Entra ID テナントの ID またはドメイン名。',
    'The client ID of an app registration or a managed identity.':
      'アプリの登録またはマネージド ID のクライアント ID。',
    'Authority host': 'オーソリティホスト',
    'Only for a national cloud: the URL of its sign-in endpoint.':
      '国別クラウドの場合のみ: サインインエンドポイントの URL。',
    'Vault address': 'Vault のアドレス',
    'Vault role': 'Vault のロール',
    'The role of the JWT auth method. The setup creates it, so it need not exist yet.':
      'JWT 認証方式のロール。セットアップが作成するため、まだ存在しなくてもかまいません。',
    'Auth mount': '認証のマウント',
    'The path of the JWT auth method.': 'JWT 認証方式のパス。',
    'Vault namespace': 'Vault の名前空間',
    'The Vault namespace of the auth method.':
      '認証方式がある Vault の名前空間。',
    'CA certificate file': 'CA 証明書ファイル',
    'The path of the certificate that signed Vault’s, on the host that runs the step.':
      'Vault の証明書に署名した証明書のパス。ステップを実行するホスト上のパスです。',
    Audience: 'オーディエンス',
    'Whom the tokens are for, which the provider checks.':
      'トークンの宛先。プロバイダーが確認します。',
    'One DAG': '一つの DAG',
    'The provider trusts each DAG by its file name, so each one needs a setup.':
      'プロバイダーは各 DAG をファイル名で信頼するため、DAG ごとにセットアップが必要です。',
    'One namespace': '一つの名前空間',
    'The provider trusts every DAG of the namespace, or of the workspace while namespaces are off.':
      'プロバイダーは名前空間のすべての DAG を信頼します。名前空間が無効の間は、ワークスペースのすべての DAG を信頼します。',
    'The whole server': 'サーバー全体',
    'The provider trusts every DAG of this server.':
      'プロバイダーはこのサーバーのすべての DAG を信頼します。',
  },
  de: {
    Identities: 'Identitäten',
    'Secrets: {secrets}': 'Geheimnisse: {secrets}',
    'Steps: {steps}': 'Schritte: {steps}',
    'No step gets it.': 'Kein Schritt erhält sie.',
    'Open the connection': 'Verbindung öffnen',
    'Could not get the setup.': 'Die Einrichtung konnte nicht geladen werden.',
    'Issuer (iss)': 'Aussteller (iss)',
    'Subject (sub)': 'Subjekt (sub)',
    'Audience (aud)': 'Zielgruppe (aud)',
    'Trust this server': 'Diesem Server vertrauen',
    'DAG to trust': 'DAG, dem vertraut wird',
    'The Dagu server and its workers are one trust domain: whoever can write DAGs on this server can get a token for any of its DAGs, also when every run goes to workers. To separate teams, use separate Dagu servers.':
      'Der Dagu-Server und seine Worker bilden eine Vertrauensdomäne: Wer auf diesem Server DAGs schreiben kann, kann ein Token für jeden DAG dieses Servers erhalten, auch wenn jeder Lauf an Worker geht. Um Teams zu trennen, verwenden Sie getrennte Dagu-Server.',
    'This server is not connected to Dagu Cloud, which publishes its keys to the clouds that check the tokens. An admin connects it on the page “Plan & features”. A free license is enough; an offline license does not connect a server.':
      'Dieser Server ist nicht mit Dagu Cloud verbunden. Dagu Cloud veröffentlicht seine Schlüssel für die Clouds, die die Tokens prüfen. Ein Administrator verbindet ihn auf der Seite „Tarif & Funktionen“. Eine kostenlose Lizenz reicht aus; eine Offline-Lizenz verbindet einen Server nicht.',
    'This server has no signing key yet, and the setup for this provider must hold it. Someone who may create connections here, such as a manager or an admin, creates the key by opening this setup.':
      'Dieser Server hat noch keinen Signaturschlüssel, und die Einrichtung für diesen Anbieter muss ihn enthalten. Wer hier Verbindungen erstellen darf, etwa ein Manager oder Admin, erstellt den Schlüssel, indem er diese Einrichtung öffnet.',
    'Dagu shows the setup of an identity on a remote node only to admins. Open this page on that server instead.':
      'Dagu zeigt die Einrichtung einer Identität auf einem entfernten Knoten nur Admins. Öffnen Sie diese Seite stattdessen auf jenem Server.',
    'Configure the service that takes the tokens to accept only this issuer, subject, and audience.':
      'Konfigurieren Sie den Dienst, der die Tokens annimmt, so, dass er nur diesen Aussteller, dieses Subjekt und diese Zielgruppe akzeptiert.',
    'Pick a DAG from the list, or type its file name and press Enter.':
      'Wählen Sie einen DAG aus der Liste, oder geben Sie seinen Dateinamen ein und drücken Sie die Eingabetaste.',
    'Apply one of these with your own credentials. Dagu applies none of them.':
      'Wenden Sie eines davon mit Ihren eigenen Zugangsdaten an. Dagu wendet keines davon an.',
    'They grant no permission beyond the trust.':
      'Sie gewähren über das Vertrauen hinaus keine Berechtigung.',
    'They also give the trusted DAGs a role on the project. You name the role: in DAGU_ROLE for the CLI, or in the variable that ends in _role for Terraform.':
      'Sie geben den vertrauten DAGs auch eine Rolle im Projekt. Die Rolle nennen Sie: für die CLI in DAGU_ROLE, für Terraform in der Variablen, die auf _role endet.',
    'They also give the trusted DAGs a role on a project. You name both: in DAGU_PROJECT and DAGU_ROLE for the CLI, or in the variables that end in _project and _role for Terraform.':
      'Sie geben den vertrauten DAGs auch eine Rolle in einem Projekt. Beides nennen Sie: für die CLI in DAGU_PROJECT und DAGU_ROLE, für Terraform in den Variablen, die auf _project und _role enden.',
    'This form holds this server’s public keys. After they change, apply a new one from this page. Until then, the old keys stay trusted, also a leaked one.':
      'Diese Form enthält die öffentlichen Schlüssel dieses Servers. Wenden Sie nach einem Schlüsselwechsel eine neue von dieser Seite an. Bis dahin wird den alten Schlüsseln weiter vertraut, auch einem kompromittierten.',
    'Apply the trust': 'Vertrauen einrichten',
    'Keys only': 'Nur Schlüssel',
    'This script replaces this server’s public keys at the provider and changes nothing else. Run it after a key rotation. If a key leaked, an admin first runs “dagu identity rotate replace”. The provider trusts the leaked key until this script has run.':
      'Dieses Skript ersetzt beim Anbieter nur die öffentlichen Schlüssel dieses Servers. Führen Sie es nach einem Schlüsselwechsel aus. Wurde ein Schlüssel kompromittiert, führt zuerst ein Administrator „dagu identity rotate replace“ aus. Bis dieses Skript gelaufen ist, vertraut der Anbieter dem kompromittierten Schlüssel.',
    'Forms of the setup': 'Formen der Einrichtung',
    'Copy the setup': 'Einrichtung kopieren',
    'Once the trust is in place, test it with the token that a run gets.':
      'Sobald das Vertrauen eingerichtet ist, testen Sie es mit dem Token, das ein Lauf erhält.',
    'Accepted as {principal}': 'Akzeptiert als {principal}',
    'The token was minted, and no provider checked it.':
      'Das Token wurde ausgestellt, und kein Anbieter hat es geprüft.',
    'Use it in a DAG': 'In einem DAG verwenden',
    'Add this to a DAG that the provider trusts, or to one of its steps. The steps then get short-lived credentials.':
      'Fügen Sie dies einem DAG hinzu, dem der Anbieter vertraut, oder einem seiner Schritte. Die Schritte erhalten dann kurzlebige Zugangsdaten.',
    'Needed trust': 'Nötiges Vertrauen',
    'Steps get short-lived credentials for this target, and no secret is stored. Once added, the connection’s page shows how to make the provider trust this server.':
      'Schritte erhalten kurzlebige Zugangsdaten für dieses Ziel, und kein Geheimnis wird gespeichert. Nach dem Hinzufügen zeigt die Seite der Verbindung, wie der Anbieter diesem Server vertraut.',
    '{setting} (optional)': '{setting} (optional)',
    'An IAM role, without access keys.':
      'Eine IAM-Rolle, ohne Zugriffsschlüssel.',
    'A workload identity pool, without a service account key.':
      'Ein Workload-Identity-Pool, ohne Dienstkontoschlüssel.',
    'An app registration or a managed identity, without a client secret.':
      'Eine App-Registrierung oder verwaltete Identität, ohne Client-Geheimnis.',
    'A role of the JWT auth method, without a stored token.':
      'Eine Rolle der JWT-Authentifizierungsmethode, ohne gespeichertes Token.',
    'Any service that accepts OIDC tokens, by the audience it checks.':
      'Jeder Dienst, der OIDC-Tokens akzeptiert, anhand der geprüften Zielgruppe.',
    'Remove {name}? DAGs that name it fail when they start. The provider keeps trusting this server until you remove the trust there.':
      '{name} entfernen? DAGs, die es nennen, schlagen beim Start fehl. Der Anbieter vertraut diesem Server weiter, bis Sie das Vertrauen dort entfernen.',
    'Role ARN': 'ARN der Rolle',
    'The IAM role to assume. The setup creates it, so it need not exist yet.':
      'Die IAM-Rolle, die angenommen wird. Die Einrichtung erstellt sie, sie muss also noch nicht existieren.',
    Region: 'Region',
    'The region that tools work in.': 'Die Region, in der Tools arbeiten.',
    'Pool provider': 'Pool-Anbieter',
    'The resource name of a workload identity pool’s provider, with the number of its project. The setup creates it, so it need not exist yet.':
      'Der Ressourcenname des Anbieters eines Workload-Identity-Pools, mit der Nummer seines Projekts. Die Einrichtung erstellt ihn, er muss also noch nicht existieren.',
    'The service account to impersonate. Leave it empty to grant access to the pool’s principal.':
      'Das Dienstkonto, dessen Identität übernommen wird. Leer lassen, um dem Prinzipal des Pools Zugriff zu gewähren.',
    'Project ID': 'Projekt-ID',
    'The project that tools work in.': 'Das Projekt, in dem Tools arbeiten.',
    Tenant: 'Mandant',
    'The ID or a domain name of the Microsoft Entra ID tenant.':
      'Die ID oder ein Domänenname des Microsoft-Entra-ID-Mandanten.',
    'The client ID of an app registration or a managed identity.':
      'Die Client-ID einer App-Registrierung oder verwalteten Identität.',
    'Authority host': 'Autoritätshost',
    'Only for a national cloud: the URL of its sign-in endpoint.':
      'Nur für eine nationale Cloud: die URL ihres Anmeldeendpunkts.',
    'Vault address': 'Vault-Adresse',
    'Vault role': 'Vault-Rolle',
    'The role of the JWT auth method. The setup creates it, so it need not exist yet.':
      'Die Rolle der JWT-Authentifizierungsmethode. Die Einrichtung erstellt sie, sie muss also noch nicht existieren.',
    'Auth mount': 'Auth-Mount',
    'The path of the JWT auth method.':
      'Der Pfad der JWT-Authentifizierungsmethode.',
    'Vault namespace': 'Vault-Namespace',
    'The Vault namespace of the auth method.':
      'Der Vault-Namespace der Authentifizierungsmethode.',
    'CA certificate file': 'CA-Zertifikatsdatei',
    'The path of the certificate that signed Vault’s, on the host that runs the step.':
      'Der Pfad des Zertifikats, das Vaults Zertifikat signiert hat, auf dem Host, der den Schritt ausführt.',
    Audience: 'Zielgruppe',
    'Whom the tokens are for, which the provider checks.':
      'Für wen die Tokens bestimmt sind, was der Anbieter prüft.',
    'One DAG': 'Ein DAG',
    'The provider trusts each DAG by its file name, so each one needs a setup.':
      'Der Anbieter vertraut jedem DAG anhand seines Dateinamens, daher braucht jeder eine Einrichtung.',
    'One namespace': 'Ein Namespace',
    'The provider trusts every DAG of the namespace, or of the workspace while namespaces are off.':
      'Der Anbieter vertraut jedem DAG des Namespaces oder, solange Namespaces aus sind, des Workspaces.',
    'The whole server': 'Der ganze Server',
    'The provider trusts every DAG of this server.':
      'Der Anbieter vertraut jedem DAG dieses Servers.',
  },
  fr: {
    Identities: 'Identités',
    'Secrets: {secrets}': 'Secrets\u00a0: {secrets}',
    'Steps: {steps}': 'Étapes\u00a0: {steps}',
    'No step gets it.': 'Aucune étape ne la reçoit.',
    'Open the connection': 'Ouvrir la connexion',
    'Could not get the setup.': 'Impossible d’obtenir la configuration.',
    'Issuer (iss)': 'Émetteur (iss)',
    'Subject (sub)': 'Sujet (sub)',
    'Audience (aud)': 'Audience (aud)',
    'Trust this server': 'Faire confiance à ce serveur',
    'DAG to trust': 'DAG de confiance',
    'The Dagu server and its workers are one trust domain: whoever can write DAGs on this server can get a token for any of its DAGs, also when every run goes to workers. To separate teams, use separate Dagu servers.':
      'Le serveur Dagu et ses workers forment un même domaine de confiance\u00a0: quiconque peut écrire des DAG sur ce serveur peut obtenir un jeton pour n’importe quel DAG de ce serveur, même lorsque toutes les exécutions vont à des workers. Pour séparer des équipes, utilisez des serveurs Dagu distincts.',
    'This server is not connected to Dagu Cloud, which publishes its keys to the clouds that check the tokens. An admin connects it on the page “Plan & features”. A free license is enough; an offline license does not connect a server.':
      'Ce serveur n’est pas connecté à Dagu Cloud, qui publie ses clés pour les clouds qui vérifient les jetons. Un administrateur le connecte sur la page «\u00a0Offre et fonctionnalités\u00a0». Une licence gratuite suffit\u00a0; une licence hors ligne ne connecte pas un serveur.',
    'This server has no signing key yet, and the setup for this provider must hold it. Someone who may create connections here, such as a manager or an admin, creates the key by opening this setup.':
      'Ce serveur n’a pas encore de clé de signature, et la configuration de ce fournisseur doit la contenir. Une personne qui peut créer des connexions ici, comme un gestionnaire ou un administrateur, crée la clé en ouvrant cette configuration.',
    'Dagu shows the setup of an identity on a remote node only to admins. Open this page on that server instead.':
      'Dagu ne montre la configuration d’une identité sur un nœud distant qu’aux administrateurs. Ouvrez plutôt cette page sur ce serveur.',
    'Configure the service that takes the tokens to accept only this issuer, subject, and audience.':
      'Configurez le service qui reçoit les jetons pour n’accepter que cet émetteur, ce sujet et cette audience.',
    'Pick a DAG from the list, or type its file name and press Enter.':
      'Choisissez un DAG dans la liste, ou saisissez le nom de son fichier et appuyez sur Entrée.',
    'Apply one of these with your own credentials. Dagu applies none of them.':
      'Appliquez l’un d’eux avec vos propres identifiants. Dagu n’en applique aucun.',
    'They grant no permission beyond the trust.':
      'Ils n’accordent aucune autorisation au-delà de la confiance.',
    'They also give the trusted DAGs a role on the project. You name the role: in DAGU_ROLE for the CLI, or in the variable that ends in _role for Terraform.':
      'Ils donnent aussi aux DAG de confiance un rôle sur le projet. Vous indiquez ce rôle\u00a0: dans DAGU_ROLE pour la CLI, ou dans la variable qui se termine par _role pour Terraform.',
    'They also give the trusted DAGs a role on a project. You name both: in DAGU_PROJECT and DAGU_ROLE for the CLI, or in the variables that end in _project and _role for Terraform.':
      'Ils donnent aussi aux DAG de confiance un rôle sur un projet. Vous indiquez les deux\u00a0: dans DAGU_PROJECT et DAGU_ROLE pour la CLI, ou dans les variables qui se terminent par _project et _role pour Terraform.',
    'This form holds this server’s public keys. After they change, apply a new one from this page. Until then, the old keys stay trusted, also a leaked one.':
      'Cette forme contient les clés publiques de ce serveur. Quand elles changent, appliquez-en une nouvelle depuis cette page. D’ici là, les anciennes clés restent acceptées, même une clé compromise.',
    'Apply the trust': 'Appliquer la confiance',
    'Keys only': 'Clés seules',
    'This script replaces this server’s public keys at the provider and changes nothing else. Run it after a key rotation. If a key leaked, an admin first runs “dagu identity rotate replace”. The provider trusts the leaked key until this script has run.':
      'Ce script remplace chez le fournisseur uniquement les clés publiques de ce serveur. Exécutez-le après une rotation des clés. Si une clé est compromise, un administrateur exécute d’abord «\u00a0dagu identity rotate replace\u00a0». Le fournisseur accepte la clé compromise tant que ce script n’a pas été exécuté.',
    'Forms of the setup': 'Formes de la configuration',
    'Copy the setup': 'Copier la configuration',
    'Once the trust is in place, test it with the token that a run gets.':
      'Une fois la confiance en place, testez-la avec le jeton que reçoit une exécution.',
    'Accepted as {principal}': 'Accepté en tant que {principal}',
    'The token was minted, and no provider checked it.':
      'Le jeton a été émis, et aucun fournisseur ne l’a vérifié.',
    'Use it in a DAG': 'L’utiliser dans un DAG',
    'Add this to a DAG that the provider trusts, or to one of its steps. The steps then get short-lived credentials.':
      'Ajoutez ceci à un DAG auquel le fournisseur fait confiance, ou à l’une de ses étapes. Les étapes reçoivent alors des identifiants de courte durée.',
    'Needed trust': 'Confiance requise',
    'Steps get short-lived credentials for this target, and no secret is stored. Once added, the connection’s page shows how to make the provider trust this server.':
      'Les étapes reçoivent des identifiants de courte durée pour cette cible, et aucun secret n’est conservé. Une fois la connexion ajoutée, sa page montre comment amener le fournisseur à faire confiance à ce serveur.',
    '{setting} (optional)': '{setting} (facultatif)',
    'An IAM role, without access keys.': 'Un rôle IAM, sans clé d’accès.',
    'A workload identity pool, without a service account key.':
      'Un pool d’identités de charge de travail, sans clé de compte de service.',
    'An app registration or a managed identity, without a client secret.':
      'Une inscription d’application ou une identité managée, sans secret client.',
    'A role of the JWT auth method, without a stored token.':
      'Un rôle de la méthode d’authentification JWT, sans jeton conservé.',
    'Any service that accepts OIDC tokens, by the audience it checks.':
      'Tout service qui accepte des jetons OIDC, d’après l’audience qu’il vérifie.',
    'Remove {name}? DAGs that name it fail when they start. The provider keeps trusting this server until you remove the trust there.':
      'Supprimer {name}\u00a0? Les DAG qui la nomment échouent au démarrage. Le fournisseur continue de faire confiance à ce serveur jusqu’à ce que vous retiriez la confiance chez lui.',
    'Role ARN': 'ARN du rôle',
    'The IAM role to assume. The setup creates it, so it need not exist yet.':
      'Le rôle IAM à endosser. La configuration le crée\u00a0: il peut ne pas encore exister.',
    Region: 'Région',
    'The region that tools work in.':
      'La région dans laquelle les outils travaillent.',
    'Pool provider': 'Fournisseur du pool',
    'The resource name of a workload identity pool’s provider, with the number of its project. The setup creates it, so it need not exist yet.':
      'Le nom de ressource du fournisseur d’un pool d’identités de charge de travail, avec le numéro de son projet. La configuration le crée\u00a0: il peut ne pas encore exister.',
    'The service account to impersonate. Leave it empty to grant access to the pool’s principal.':
      'Le compte de service à emprunter. Laissez vide pour accorder l’accès au compte principal du pool.',
    'Project ID': 'ID du projet',
    'The project that tools work in.':
      'Le projet dans lequel les outils travaillent.',
    Tenant: 'Locataire',
    'The ID or a domain name of the Microsoft Entra ID tenant.':
      'L’ID ou un nom de domaine du locataire Microsoft Entra ID.',
    'The client ID of an app registration or a managed identity.':
      'L’ID client d’une inscription d’application ou d’une identité managée.',
    'Authority host': 'Hôte d’autorité',
    'Only for a national cloud: the URL of its sign-in endpoint.':
      'Uniquement pour un cloud national\u00a0: l’URL de son point de terminaison de connexion.',
    'Vault address': 'Adresse de Vault',
    'Vault role': 'Rôle Vault',
    'The role of the JWT auth method. The setup creates it, so it need not exist yet.':
      'Le rôle de la méthode d’authentification JWT. La configuration le crée\u00a0: il peut ne pas encore exister.',
    'Auth mount': 'Point de montage de l’authentification',
    'The path of the JWT auth method.':
      'Le chemin de la méthode d’authentification JWT.',
    'Vault namespace': 'Espace de noms Vault',
    'The Vault namespace of the auth method.':
      'L’espace de noms Vault de la méthode d’authentification.',
    'CA certificate file': 'Fichier de certificat de l’AC',
    'The path of the certificate that signed Vault’s, on the host that runs the step.':
      'Le chemin du certificat qui a signé celui de Vault, sur l’hôte qui exécute l’étape.',
    Audience: 'Audience',
    'Whom the tokens are for, which the provider checks.':
      'À qui les jetons sont destinés, ce que le fournisseur vérifie.',
    'One DAG': 'Un DAG',
    'The provider trusts each DAG by its file name, so each one needs a setup.':
      'Le fournisseur fait confiance à chaque DAG d’après son nom de fichier\u00a0: chacun demande une configuration.',
    'One namespace': 'Un espace de noms',
    'The provider trusts every DAG of the namespace, or of the workspace while namespaces are off.':
      'Le fournisseur fait confiance à tous les DAG de l’espace de noms, ou de l’espace de travail tant que les espaces de noms sont désactivés.',
    'The whole server': 'Tout le serveur',
    'The provider trusts every DAG of this server.':
      'Le fournisseur fait confiance à tous les DAG de ce serveur.',
  },
});
