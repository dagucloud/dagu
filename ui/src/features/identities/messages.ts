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
    'The AWS account already has an IAM OIDC provider for this issuer, as from an earlier setup':
      'The AWS account already has an IAM OIDC provider for this issuer, as from an earlier setup',
    'The workload identity pool exists': 'The workload identity pool exists',
    'The pool’s provider exists, as from an earlier setup':
      'The pool’s provider exists, as from an earlier setup',
    'The JWT auth method exists at this mount, as from an earlier setup':
      'The JWT auth method exists at this mount, as from an earlier setup',
    'The client ID belongs to a managed identity, not to an app registration':
      'The client ID belongs to a managed identity, not to an app registration',
    'Resource group': 'Resource group',
    'Name of the managed identity': 'Name of the managed identity',
    'Dagu Cloud publishes the keys of this server.':
      'Dagu Cloud publishes the keys of this server.',
    'This server publishes its keys at its public URL, which AWS and Azure must reach.':
      'This server publishes its keys at its public URL, which AWS and Azure must reach.',
    'An admin publishes the keys: dagu identity export writes the files to put there.':
      'An admin publishes the keys: dagu identity export writes the files to put there.',
    'The issuer is not pinned yet. Until the first token, a license or public_url can still change it, and a setup made now would then trust the wrong issuer.':
      'The issuer is not pinned yet. Until the first token, a license or public_url can still change it, and a setup made now would then trust the wrong issuer.',
    'While steps run on the host of the Dagu server, DAG authors can mint a token with any sub. A condition on one DAG or one namespace binds them only when every run goes to workers.':
      'While steps run on the host of the Dagu server, DAG authors can mint a token with any sub. A condition on one DAG or one namespace binds them only when every run goes to workers.',
    'This server has no signing key yet, and the setup for this provider must hold it. Someone who may create connections here, such as a manager or an admin, creates the key by opening this setup.':
      'This server has no signing key yet, and the setup for this provider must hold it. Someone who may create connections here, such as a manager or an admin, creates the key by opening this setup.',
    'The sub holds only the name of this DAG, since its file is outside the DAG directory. Anyone who may run an inline spec in this namespace can give it the same name, and its run gets the same sub. For a sub that names the file, keep the file itself in the DAG directory, not a link to it.':
      'The sub holds only the name of this DAG, since its file is outside the DAG directory. Anyone who may run an inline spec in this namespace can give it the same name, and its run gets the same sub. For a sub that names the file, keep the file itself in the DAG directory, not a link to it.',
    'Dagu shows the setup of an identity on a remote node only to admins. Open this page on that server instead.':
      'Dagu shows the setup of an identity on a remote node only to admins. Open this page on that server instead.',
    'Configure the service that takes the tokens to accept only this issuer, subject, and audience.':
      'Configure the service that takes the tokens to accept only this issuer, subject, and audience.',
    'Pick a DAG from the list, or type its file name and press Enter.':
      'Pick a DAG from the list, or type its file name and press Enter.',
    'The role trusts one DAG, by the path of its file. For several DAGs, use the scope “One namespace”, or a connection with a role of its own for each DAG.':
      'The role trusts one DAG, by the path of its file. For several DAGs, use the scope “One namespace”, or a connection with a role of its own for each DAG.',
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
    'This form holds this server’s public keys. After they change, check above that the provider or the auth mount exists, then run the new script. Until then, the old keys stay trusted, also a leaked one.':
      'This form holds this server’s public keys. After they change, check above that the provider or the auth mount exists, then run the new script. Until then, the old keys stay trusted, also a leaked one.',
    'This form holds no keys, since the provider or the auth mount exists. After this server’s keys change, update them there with a new CLI form, or with a new one of the document that made it. Until then, the old keys stay trusted, also a leaked one.':
      'This form holds no keys, since the provider or the auth mount exists. After this server’s keys change, update them there with a new CLI form, or with a new one of the document that made it. Until then, the old keys stay trusted, also a leaked one.',
    'Forms of the setup': 'Forms of the setup',
    'Create the stack in the AWS console':
      'Create the stack in the AWS console',
    'Sign in to AWS account {account}, the account of the role, first. The link cannot check which account the browser is signed in to.':
      'Sign in to AWS account {account}, the account of the role, first. The link cannot check which account the browser is signed in to.',
    'An IAM OIDC provider that exists must already list the audience {audience}.':
      'An IAM OIDC provider that exists must already list the audience {audience}.',
    'The script saves the template as {file} in the working directory and creates the stack from it. Run it signed in to AWS account {account}.':
      'The script saves the template as {file} in the working directory and creates the stack from it. Run it signed in to AWS account {account}.',
    'Copy the setup': 'Copy the setup',
    'Copy the script': 'Copy the script',
    'Copy the template': 'Copy the template',
    'Accepted as {principal}': 'Accepted as {principal}',
    'The token was minted, and no provider checked it.':
      'The token was minted, and no provider checked it.',
    'Use it in a DAG': 'Use it in a DAG',
    'Add this to a DAG that the provider trusts, or to one of its steps. The steps then get short-lived credentials.':
      'Add this to a DAG that the provider trusts, or to one of its steps. The steps then get short-lived credentials.',
    'If the provider refused the token, the trust can still be right. The token names this test, not a DAG, and a provider that trusts one DAG refuses it. Run the DAG to check its trust.':
      'If the provider refused the token, the trust can still be right. The token names this test, not a DAG, and a provider that trusts one DAG refuses it. Run the DAG to check its trust.',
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
    'The provider trusts each DAG by the path of its file, so each one needs a setup.':
      'The provider trusts each DAG by the path of its file, so each one needs a setup.',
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
    'The AWS account already has an IAM OIDC provider for this issuer, as from an earlier setup':
      'AWS 账户中已有此签发者的 IAM OIDC 提供方，例如来自之前的设置',
    'The workload identity pool exists': '工作负载身份池已存在',
    'The pool’s provider exists, as from an earlier setup':
      '池的提供方已存在，例如来自之前的设置',
    'The JWT auth method exists at this mount, as from an earlier setup':
      '此挂载路径上已有 JWT 认证方法，例如来自之前的设置',
    'The client ID belongs to a managed identity, not to an app registration':
      '客户端 ID 属于托管标识，而不是应用注册',
    'Resource group': '资源组',
    'Name of the managed identity': '托管标识的名称',
    'Dagu Cloud publishes the keys of this server.':
      '由 Dagu Cloud 发布此服务器的密钥。',
    'This server publishes its keys at its public URL, which AWS and Azure must reach.':
      '此服务器在其公开 URL 上发布密钥，AWS 和 Azure 必须能访问该 URL。',
    'An admin publishes the keys: dagu identity export writes the files to put there.':
      '由管理员发布密钥：dagu identity export 会写出要放在那里的文件。',
    'The issuer is not pinned yet. Until the first token, a license or public_url can still change it, and a setup made now would then trust the wrong issuer.':
      '签发者尚未固定。在签发第一个令牌之前，许可证或 public_url 仍可能改变它，现在所做的设置届时会信任错误的签发者。',
    'While steps run on the host of the Dagu server, DAG authors can mint a token with any sub. A condition on one DAG or one namespace binds them only when every run goes to workers.':
      '只要步骤在 Dagu 服务器的主机上运行，DAG 作者就能签发带任意 sub 的令牌。只有当所有运行都交给 worker 时，针对单个 DAG 或单个命名空间的条件才能约束他们。',
    'This server has no signing key yet, and the setup for this provider must hold it. Someone who may create connections here, such as a manager or an admin, creates the key by opening this setup.':
      '此服务器还没有签名密钥，而此提供方的设置内容必须包含它。可以在此创建连接的人（例如管理者或管理员）打开此设置内容即可创建密钥。',
    'The sub holds only the name of this DAG, since its file is outside the DAG directory. Anyone who may run an inline spec in this namespace can give it the same name, and its run gets the same sub. For a sub that names the file, keep the file itself in the DAG directory, not a link to it.':
      'sub 只包含此 DAG 的名称，因为它的文件在 DAG 目录之外。任何可以在此命名空间中运行内联规范的人都可以给它取相同的名称，其运行会获得相同的 sub。要让 sub 指明文件，请把文件本身而不是指向它的链接放在 DAG 目录中。',
    'Dagu shows the setup of an identity on a remote node only to admins. Open this page on that server instead.':
      'Dagu 只向管理员显示远程节点上身份的设置内容。请改为在那台服务器上打开此页面。',
    'Configure the service that takes the tokens to accept only this issuer, subject, and audience.':
      '请将接收令牌的服务配置为只接受此签发者、主体和受众。',
    'Pick a DAG from the list, or type its file name and press Enter.':
      '请从列表中选择 DAG，或输入其文件名并按 Enter。',
    'The role trusts one DAG, by the path of its file. For several DAGs, use the scope “One namespace”, or a connection with a role of its own for each DAG.':
      '该角色按文件路径只信任一个 DAG。如需信任多个 DAG，请使用作用域“单个命名空间”，或为每个 DAG 使用带有自己角色的连接。',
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
    'This form holds this server’s public keys. After they change, check above that the provider or the auth mount exists, then run the new script. Until then, the old keys stay trusted, also a leaked one.':
      '此形式包含此服务器的公钥。密钥更换后，请在上方勾选提供方或认证挂载已存在，然后运行新的脚本。在此之前，旧密钥（包括已泄露的密钥）仍受信任。',
    'This form holds no keys, since the provider or the auth mount exists. After this server’s keys change, update them there with a new CLI form, or with a new one of the document that made it. Until then, the old keys stay trusted, also a leaked one.':
      '此形式不包含密钥，因为提供方或认证挂载已存在。此服务器的密钥更换后，请用新的 CLI 形式，或用创建它的那份文档的新版本，在那里更新密钥。在此之前，旧密钥（包括已泄露的密钥）仍受信任。',
    'Forms of the setup': '设置的形式',
    'Create the stack in the AWS console': '在 AWS 控制台中创建堆栈',
    'Sign in to AWS account {account}, the account of the role, first. The link cannot check which account the browser is signed in to.':
      '请先登录角色所属的 AWS 账户 {account}。该链接无法检查浏览器登录的是哪个账户。',
    'An IAM OIDC provider that exists must already list the audience {audience}.':
      '已存在的 IAM OIDC 提供方必须已列出受众 {audience}。',
    'The script saves the template as {file} in the working directory and creates the stack from it. Run it signed in to AWS account {account}.':
      '脚本会将模板以 {file} 为名保存到工作目录，并用它创建堆栈。请以 AWS 账户 {account} 的身份运行脚本。',
    'Copy the setup': '复制设置内容',
    'Copy the script': '复制脚本',
    'Copy the template': '复制模板',
    'Accepted as {principal}': '被接受为 {principal}',
    'The token was minted, and no provider checked it.':
      '令牌已签发，但没有提供方检查过它。',
    'Use it in a DAG': '在 DAG 中使用',
    'Add this to a DAG that the provider trusts, or to one of its steps. The steps then get short-lived credentials.':
      '将其添加到提供方信任的 DAG，或该 DAG 的某个步骤中。步骤随后会获得短期凭据。',
    'If the provider refused the token, the trust can still be right. The token names this test, not a DAG, and a provider that trusts one DAG refuses it. Run the DAG to check its trust.':
      '如果提供方拒绝了该令牌，信任配置仍可能是正确的。该令牌指明的是此测试，而不是 DAG，只信任单个 DAG 的提供方会拒绝它。请运行该 DAG 来检查其信任关系。',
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
    'The provider trusts each DAG by the path of its file, so each one needs a setup.':
      '提供方按文件路径信任每个 DAG，因此每个 DAG 都需要设置。',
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
    'The AWS account already has an IAM OIDC provider for this issuer, as from an earlier setup':
      '以前のセットアップなどで、この発行者の IAM OIDC プロバイダーが AWS アカウントに既にある',
    'The workload identity pool exists': 'Workload Identity プールが既にある',
    'The pool’s provider exists, as from an earlier setup':
      '以前のセットアップなどで、プールのプロバイダーが既にある',
    'The JWT auth method exists at this mount, as from an earlier setup':
      '以前のセットアップなどで、このマウントに JWT 認証方式が既にある',
    'The client ID belongs to a managed identity, not to an app registration':
      'クライアント ID はアプリの登録ではなくマネージド ID のもの',
    'Resource group': 'リソースグループ',
    'Name of the managed identity': 'マネージド ID の名前',
    'Dagu Cloud publishes the keys of this server.':
      'Dagu Cloud がこのサーバーの鍵を公開します。',
    'This server publishes its keys at its public URL, which AWS and Azure must reach.':
      'このサーバーは公開 URL で鍵を公開します。AWS と Azure からその URL に届く必要があります。',
    'An admin publishes the keys: dagu identity export writes the files to put there.':
      '鍵は管理者が公開します。dagu identity export が、そこに置くファイルを書き出します。',
    'The issuer is not pinned yet. Until the first token, a license or public_url can still change it, and a setup made now would then trust the wrong issuer.':
      '発行者はまだ固定されていません。最初のトークンまでは、ライセンスや public_url によって変わることがあり、その場合、今のセットアップは誤った発行者を信頼することになります。',
    'While steps run on the host of the Dagu server, DAG authors can mint a token with any sub. A condition on one DAG or one namespace binds them only when every run goes to workers.':
      'ステップが Dagu サーバーのホストで動く間は、DAG の作成者は任意の sub のトークンを発行できます。一つの DAG や名前空間に対する条件が作成者を制限するのは、すべての実行がワーカーに送られる場合だけです。',
    'This server has no signing key yet, and the setup for this provider must hold it. Someone who may create connections here, such as a manager or an admin, creates the key by opening this setup.':
      'このサーバーにはまだ署名鍵がなく、このプロバイダーのセットアップには署名鍵が必要です。ここで接続を作成できる人（マネージャーや管理者など）がこのセットアップを開くと、鍵が作成されます。',
    'The sub holds only the name of this DAG, since its file is outside the DAG directory. Anyone who may run an inline spec in this namespace can give it the same name, and its run gets the same sub. For a sub that names the file, keep the file itself in the DAG directory, not a link to it.':
      'この DAG のファイルは DAG ディレクトリの外にあるため、sub には DAG の名前しか入りません。この名前空間でインライン仕様を実行できる人は誰でも同じ名前を付けられ、その実行は同じ sub を受け取ります。sub でファイルを特定するには、リンクではなくファイルそのものを DAG ディレクトリに置いてください。',
    'Dagu shows the setup of an identity on a remote node only to admins. Open this page on that server instead.':
      'リモートノードにあるアイデンティティのセットアップは管理者にのみ表示されます。代わりに、そのサーバーでこのページを開いてください。',
    'Configure the service that takes the tokens to accept only this issuer, subject, and audience.':
      'トークンを受け取るサービスを、この発行者、サブジェクト、オーディエンスだけを受け入れるように設定してください。',
    'Pick a DAG from the list, or type its file name and press Enter.':
      'リストから DAG を選ぶか、ファイル名を入力して Enter を押してください。',
    'The role trusts one DAG, by the path of its file. For several DAGs, use the scope “One namespace”, or a connection with a role of its own for each DAG.':
      'このロールは、ファイルのパスで一つの DAG だけを信頼します。複数の DAG には、スコープ「一つの名前空間」を使うか、DAG ごとに専用のロールを持つ接続を使ってください。',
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
    'This form holds this server’s public keys. After they change, check above that the provider or the auth mount exists, then run the new script. Until then, the old keys stay trusted, also a leaked one.':
      'この形式には、このサーバーの公開鍵が含まれます。鍵が変わったら、プロバイダーまたは認証のマウントが既にあることを上でチェックしてから、新しいスクリプトを実行してください。それまでは、漏えいした鍵も含めて古い鍵が信頼され続けます。',
    'This form holds no keys, since the provider or the auth mount exists. After this server’s keys change, update them there with a new CLI form, or with a new one of the document that made it. Until then, the old keys stay trusted, also a leaked one.':
      'プロバイダーまたは認証のマウントが既にあるため、この形式には鍵が含まれません。このサーバーの鍵が変わったら、新しい CLI の形式、またはそれを作成したドキュメントの新しいもので、そこにある鍵を更新してください。それまでは、漏えいした鍵も含めて古い鍵が信頼され続けます。',
    'Forms of the setup': 'セットアップの形式',
    'Create the stack in the AWS console': 'AWS コンソールでスタックを作成',
    'Sign in to AWS account {account}, the account of the role, first. The link cannot check which account the browser is signed in to.':
      '先に、ロールのアカウントである AWS アカウント {account} にサインインしてください。ブラウザーがどのアカウントにサインインしているかをリンクは確認できません。',
    'An IAM OIDC provider that exists must already list the audience {audience}.':
      '既存の IAM OIDC プロバイダーには、オーディエンス {audience} が既に登録されている必要があります。',
    'The script saves the template as {file} in the working directory and creates the stack from it. Run it signed in to AWS account {account}.':
      'スクリプトは、テンプレートを {file} として作業ディレクトリに保存し、それを使ってスタックを作成します。AWS アカウント {account} にサインインした状態で実行してください。',
    'Copy the setup': 'セットアップをコピー',
    'Copy the script': 'スクリプトをコピー',
    'Copy the template': 'テンプレートをコピー',
    'Accepted as {principal}': '{principal} として受け入れられました',
    'The token was minted, and no provider checked it.':
      'トークンは発行されましたが、プロバイダーによる確認は行われていません。',
    'Use it in a DAG': 'DAG で使う',
    'Add this to a DAG that the provider trusts, or to one of its steps. The steps then get short-lived credentials.':
      'プロバイダーが信頼する DAG、またはそのステップの一つに追加してください。ステップは短期間の認証情報を受け取ります。',
    'If the provider refused the token, the trust can still be right. The token names this test, not a DAG, and a provider that trusts one DAG refuses it. Run the DAG to check its trust.':
      'プロバイダーがトークンを拒否した場合でも、信頼の設定は正しい可能性があります。このトークンが示すのはテストであり、DAG ではないため、一つの DAG だけを信頼するプロバイダーはこれを拒否します。信頼を確認するには DAG を実行してください。',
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
    'The provider trusts each DAG by the path of its file, so each one needs a setup.':
      'プロバイダーは各 DAG をファイルのパスで信頼するため、DAG ごとにセットアップが必要です。',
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
    'The AWS account already has an IAM OIDC provider for this issuer, as from an earlier setup':
      'Das AWS-Konto hat bereits einen IAM-OIDC-Anbieter für diesen Aussteller, etwa aus einer früheren Einrichtung',
    'The workload identity pool exists': 'Der Workload-Identity-Pool existiert',
    'The pool’s provider exists, as from an earlier setup':
      'Der Anbieter des Pools existiert, etwa aus einer früheren Einrichtung',
    'The JWT auth method exists at this mount, as from an earlier setup':
      'Die JWT-Authentifizierungsmethode existiert unter diesem Mount, etwa aus einer früheren Einrichtung',
    'The client ID belongs to a managed identity, not to an app registration':
      'Die Client-ID gehört zu einer verwalteten Identität, nicht zu einer App-Registrierung',
    'Resource group': 'Ressourcengruppe',
    'Name of the managed identity': 'Name der verwalteten Identität',
    'Dagu Cloud publishes the keys of this server.':
      'Dagu Cloud veröffentlicht die Schlüssel dieses Servers.',
    'This server publishes its keys at its public URL, which AWS and Azure must reach.':
      'Dieser Server veröffentlicht seine Schlüssel unter seiner öffentlichen URL, die AWS und Azure erreichen müssen.',
    'An admin publishes the keys: dagu identity export writes the files to put there.':
      'Ein Admin veröffentlicht die Schlüssel: dagu identity export schreibt die Dateien, die dort liegen müssen.',
    'The issuer is not pinned yet. Until the first token, a license or public_url can still change it, and a setup made now would then trust the wrong issuer.':
      'Der Aussteller ist noch nicht festgelegt. Bis zum ersten Token können eine Lizenz oder public_url ihn noch ändern, und eine jetzige Einrichtung würde dann dem falschen Aussteller vertrauen.',
    'While steps run on the host of the Dagu server, DAG authors can mint a token with any sub. A condition on one DAG or one namespace binds them only when every run goes to workers.':
      'Solange Schritte auf dem Host des Dagu-Servers laufen, können DAG-Autoren ein Token mit beliebigem sub ausstellen. Eine Bedingung auf einen DAG oder einen Namespace bindet sie nur, wenn jeder Lauf an Worker geht.',
    'This server has no signing key yet, and the setup for this provider must hold it. Someone who may create connections here, such as a manager or an admin, creates the key by opening this setup.':
      'Dieser Server hat noch keinen Signaturschlüssel, und die Einrichtung für diesen Anbieter muss ihn enthalten. Wer hier Verbindungen erstellen darf, etwa ein Manager oder Admin, erstellt den Schlüssel, indem er diese Einrichtung öffnet.',
    'The sub holds only the name of this DAG, since its file is outside the DAG directory. Anyone who may run an inline spec in this namespace can give it the same name, and its run gets the same sub. For a sub that names the file, keep the file itself in the DAG directory, not a link to it.':
      'Der sub enthält nur den Namen dieses DAGs, da seine Datei außerhalb des DAG-Verzeichnisses liegt. Wer in diesem Namespace eine Inline-Spezifikation ausführen darf, kann ihr denselben Namen geben, und ihre Ausführung erhält denselben sub. Damit der sub die Datei nennt, legen Sie die Datei selbst im DAG-Verzeichnis ab, nicht einen Link darauf.',
    'Dagu shows the setup of an identity on a remote node only to admins. Open this page on that server instead.':
      'Dagu zeigt die Einrichtung einer Identität auf einem entfernten Knoten nur Admins. Öffnen Sie diese Seite stattdessen auf jenem Server.',
    'Configure the service that takes the tokens to accept only this issuer, subject, and audience.':
      'Konfigurieren Sie den Dienst, der die Tokens annimmt, so, dass er nur diesen Aussteller, dieses Subjekt und diese Zielgruppe akzeptiert.',
    'Pick a DAG from the list, or type its file name and press Enter.':
      'Wählen Sie einen DAG aus der Liste, oder geben Sie seinen Dateinamen ein und drücken Sie die Eingabetaste.',
    'The role trusts one DAG, by the path of its file. For several DAGs, use the scope “One namespace”, or a connection with a role of its own for each DAG.':
      'Die Rolle vertraut einem einzigen DAG anhand des Pfads seiner Datei. Für mehrere DAGs verwenden Sie den Bereich „Ein Namespace“ oder für jeden DAG eine Verbindung mit eigener Rolle.',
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
    'This form holds this server’s public keys. After they change, check above that the provider or the auth mount exists, then run the new script. Until then, the old keys stay trusted, also a leaked one.':
      'Diese Form enthält die öffentlichen Schlüssel dieses Servers. Haken Sie nach einem Schlüsselwechsel oben an, dass der Anbieter oder der Auth-Mount existiert, und führen Sie dann das neue Skript aus. Bis dahin wird den alten Schlüsseln weiter vertraut, auch einem kompromittierten.',
    'This form holds no keys, since the provider or the auth mount exists. After this server’s keys change, update them there with a new CLI form, or with a new one of the document that made it. Until then, the old keys stay trusted, also a leaked one.':
      'Diese Form enthält keine Schlüssel, da der Anbieter oder der Auth-Mount bereits existiert. Aktualisieren Sie sie dort nach einem Schlüsselwechsel dieses Servers mit einer neuen CLI-Form oder mit einer neuen Fassung des Dokuments, das ihn erstellt hat. Bis dahin wird den alten Schlüsseln weiter vertraut, auch einem kompromittierten.',
    'Forms of the setup': 'Formen der Einrichtung',
    'Create the stack in the AWS console': 'Stack in der AWS-Konsole erstellen',
    'Sign in to AWS account {account}, the account of the role, first. The link cannot check which account the browser is signed in to.':
      'Melden Sie sich zuerst beim AWS-Konto {account} an, dem Konto der Rolle. Der Link kann nicht prüfen, bei welchem Konto der Browser angemeldet ist.',
    'An IAM OIDC provider that exists must already list the audience {audience}.':
      'Ein vorhandener IAM-OIDC-Anbieter muss die Zielgruppe {audience} bereits aufführen.',
    'The script saves the template as {file} in the working directory and creates the stack from it. Run it signed in to AWS account {account}.':
      'Das Skript speichert die Vorlage als {file} im Arbeitsverzeichnis und erstellt daraus den Stack. Führen Sie es aus, während Sie beim AWS-Konto {account} angemeldet sind.',
    'Copy the setup': 'Einrichtung kopieren',
    'Copy the script': 'Skript kopieren',
    'Copy the template': 'Vorlage kopieren',
    'Accepted as {principal}': 'Akzeptiert als {principal}',
    'The token was minted, and no provider checked it.':
      'Das Token wurde ausgestellt, und kein Anbieter hat es geprüft.',
    'Use it in a DAG': 'In einem DAG verwenden',
    'Add this to a DAG that the provider trusts, or to one of its steps. The steps then get short-lived credentials.':
      'Fügen Sie dies einem DAG hinzu, dem der Anbieter vertraut, oder einem seiner Schritte. Die Schritte erhalten dann kurzlebige Zugangsdaten.',
    'If the provider refused the token, the trust can still be right. The token names this test, not a DAG, and a provider that trusts one DAG refuses it. Run the DAG to check its trust.':
      'Falls der Anbieter das Token abgelehnt hat, kann das Vertrauen trotzdem stimmen. Das Token nennt diesen Test, keinen DAG, und ein Anbieter, der nur einem DAG vertraut, lehnt es ab. Führen Sie den DAG aus, um das Vertrauen in ihn zu prüfen.',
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
    'The provider trusts each DAG by the path of its file, so each one needs a setup.':
      'Der Anbieter vertraut jedem DAG anhand des Pfads seiner Datei, daher braucht jeder eine Einrichtung.',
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
    'The AWS account already has an IAM OIDC provider for this issuer, as from an earlier setup':
      'Le compte AWS a déjà un fournisseur OIDC IAM pour cet émetteur, par exemple depuis une configuration précédente',
    'The workload identity pool exists':
      'Le pool d’identités de charge de travail existe',
    'The pool’s provider exists, as from an earlier setup':
      'Le fournisseur du pool existe, par exemple depuis une configuration précédente',
    'The JWT auth method exists at this mount, as from an earlier setup':
      'La méthode d’authentification JWT existe à ce point de montage, par exemple depuis une configuration précédente',
    'The client ID belongs to a managed identity, not to an app registration':
      'L’ID client appartient à une identité managée, et non à une inscription d’application',
    'Resource group': 'Groupe de ressources',
    'Name of the managed identity': 'Nom de l’identité managée',
    'Dagu Cloud publishes the keys of this server.':
      'Dagu Cloud publie les clés de ce serveur.',
    'This server publishes its keys at its public URL, which AWS and Azure must reach.':
      'Ce serveur publie ses clés à son URL publique, qu’AWS et Azure doivent pouvoir joindre.',
    'An admin publishes the keys: dagu identity export writes the files to put there.':
      'Un administrateur publie les clés\u00a0: dagu identity export écrit les fichiers à y placer.',
    'The issuer is not pinned yet. Until the first token, a license or public_url can still change it, and a setup made now would then trust the wrong issuer.':
      'L’émetteur n’est pas encore fixé. Jusqu’au premier jeton, une licence ou public_url peut encore le changer, et une configuration faite maintenant ferait alors confiance au mauvais émetteur.',
    'While steps run on the host of the Dagu server, DAG authors can mint a token with any sub. A condition on one DAG or one namespace binds them only when every run goes to workers.':
      'Tant que des étapes s’exécutent sur l’hôte du serveur Dagu, les auteurs de DAG peuvent émettre un jeton avec n’importe quel sub. Une condition sur un DAG ou un espace de noms ne les contraint que si toutes les exécutions vont à des workers.',
    'This server has no signing key yet, and the setup for this provider must hold it. Someone who may create connections here, such as a manager or an admin, creates the key by opening this setup.':
      'Ce serveur n’a pas encore de clé de signature, et la configuration de ce fournisseur doit la contenir. Une personne qui peut créer des connexions ici, comme un gestionnaire ou un administrateur, crée la clé en ouvrant cette configuration.',
    'The sub holds only the name of this DAG, since its file is outside the DAG directory. Anyone who may run an inline spec in this namespace can give it the same name, and its run gets the same sub. For a sub that names the file, keep the file itself in the DAG directory, not a link to it.':
      'Le sub ne contient que le nom de ce DAG, car son fichier est hors du répertoire des DAG. Toute personne qui peut exécuter une spécification en ligne dans cet espace de noms peut lui donner le même nom, et son exécution reçoit le même sub. Pour un sub qui désigne le fichier, gardez le fichier lui-même dans le répertoire des DAG, et non un lien vers lui.',
    'Dagu shows the setup of an identity on a remote node only to admins. Open this page on that server instead.':
      'Dagu ne montre la configuration d’une identité sur un nœud distant qu’aux administrateurs. Ouvrez plutôt cette page sur ce serveur.',
    'Configure the service that takes the tokens to accept only this issuer, subject, and audience.':
      'Configurez le service qui reçoit les jetons pour n’accepter que cet émetteur, ce sujet et cette audience.',
    'Pick a DAG from the list, or type its file name and press Enter.':
      'Choisissez un DAG dans la liste, ou saisissez le nom de son fichier et appuyez sur Entrée.',
    'The role trusts one DAG, by the path of its file. For several DAGs, use the scope “One namespace”, or a connection with a role of its own for each DAG.':
      'Le rôle fait confiance à un seul DAG, d’après le chemin de son fichier. Pour plusieurs DAG, utilisez la portée «\u00a0Un espace de noms\u00a0», ou une connexion avec son propre rôle pour chaque DAG.',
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
    'This form holds this server’s public keys. After they change, check above that the provider or the auth mount exists, then run the new script. Until then, the old keys stay trusted, also a leaked one.':
      'Cette forme contient les clés publiques de ce serveur. Quand elles changent, cochez ci-dessus que le fournisseur ou le point de montage existe, puis exécutez le nouveau script. D’ici là, les anciennes clés restent acceptées, même une clé compromise.',
    'This form holds no keys, since the provider or the auth mount exists. After this server’s keys change, update them there with a new CLI form, or with a new one of the document that made it. Until then, the old keys stay trusted, also a leaked one.':
      'Cette forme ne contient aucune clé, car le fournisseur ou le point de montage existe déjà. Quand les clés de ce serveur changent, mettez-les à jour là-bas avec une nouvelle forme CLI, ou avec une nouvelle version du document qui l’a créé. D’ici là, les anciennes clés restent acceptées, même une clé compromise.',
    'Forms of the setup': 'Formes de la configuration',
    'Create the stack in the AWS console': 'Créer la pile dans la console AWS',
    'Sign in to AWS account {account}, the account of the role, first. The link cannot check which account the browser is signed in to.':
      'Connectez-vous d’abord au compte AWS {account}, celui du rôle. Le lien ne peut pas vérifier à quel compte le navigateur est connecté.',
    'An IAM OIDC provider that exists must already list the audience {audience}.':
      'Un fournisseur OIDC IAM existant doit déjà lister l’audience {audience}.',
    'The script saves the template as {file} in the working directory and creates the stack from it. Run it signed in to AWS account {account}.':
      'Le script enregistre le modèle sous le nom {file} dans le répertoire de travail et crée la pile à partir de ce fichier. Exécutez-le en étant connecté au compte AWS {account}.',
    'Copy the setup': 'Copier la configuration',
    'Copy the script': 'Copier le script',
    'Copy the template': 'Copier le modèle',
    'Accepted as {principal}': 'Accepté en tant que {principal}',
    'The token was minted, and no provider checked it.':
      'Le jeton a été émis, et aucun fournisseur ne l’a vérifié.',
    'Use it in a DAG': 'L’utiliser dans un DAG',
    'Add this to a DAG that the provider trusts, or to one of its steps. The steps then get short-lived credentials.':
      'Ajoutez ceci à un DAG auquel le fournisseur fait confiance, ou à l’une de ses étapes. Les étapes reçoivent alors des identifiants de courte durée.',
    'If the provider refused the token, the trust can still be right. The token names this test, not a DAG, and a provider that trusts one DAG refuses it. Run the DAG to check its trust.':
      'Si le fournisseur a refusé le jeton, la confiance peut quand même être correcte. Le jeton désigne ce test, et non un DAG, et un fournisseur qui fait confiance à un seul DAG le refuse. Exécutez le DAG pour vérifier sa confiance.',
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
    'The provider trusts each DAG by the path of its file, so each one needs a setup.':
      'Le fournisseur fait confiance à chaque DAG d’après le chemin de son fichier\u00a0: chacun demande une configuration.',
    'One namespace': 'Un espace de noms',
    'The provider trusts every DAG of the namespace, or of the workspace while namespaces are off.':
      'Le fournisseur fait confiance à tous les DAG de l’espace de noms, ou de l’espace de travail tant que les espaces de noms sont désactivés.',
    'The whole server': 'Tout le serveur',
    'The provider trusts every DAG of this server.':
      'Le fournisseur fait confiance à tous les DAG de ce serveur.',
  },
});
