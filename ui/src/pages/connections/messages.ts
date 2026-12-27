// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { defineMessages } from '@/features/workflow-workspace/messages/define';

/** The static messages of the Connections pages. */
export const connectionMessages = defineMessages({
  en: {
    'Accounts that DAGs in this workspace use by name. Dagu keeps and refreshes their tokens.':
      'Accounts that DAGs in this workspace use by name. Dagu keeps and refreshes their tokens.',
    Account: 'Account',
    'Loading connections…': 'Loading connections…',
    'No connections in this workspace.': 'No connections in this workspace.',
    'No connections in this namespace.': 'No connections in this namespace.',
    'Accounts that DAGs in this namespace use by name. Dagu keeps and refreshes their tokens.':
      'Accounts that DAGs in this namespace use by name. Dagu keeps and refreshes their tokens.',
    'Loading tools…': 'Loading tools…',
    'This connection has no MCP services.':
      'This connection has no MCP services.',
    'Listed {time}': 'Listed {time}',
    'The service lists no tools.': 'The service lists no tools.',
    'Read only': 'Read only',
    'Connection not found': 'Connection not found',
    'No connection {name} in workspace {workspace}.':
      'No connection {name} in workspace {workspace}.',
    'No connection {name} in this namespace.':
      'No connection {name} in this namespace.',
    'Back to connections': 'Back to connections',
    "Couldn't load the connection.": "Couldn't load the connection.",
    'The test failed.': 'The test failed.',
    'Could not remove the connection.': 'Could not remove the connection.',
    Connect: 'Connect',
    Reconnect: 'Reconnect',
    'Test results': 'Test results',
    'Last refreshed': 'Last refreshed',
    'Sign-in ends': 'Sign-in ends',
    'Read and write': 'Read and write',
    Read: 'Read',
    'Not granted. Reconnect to ask for the missing scopes:':
      'Not granted. Reconnect to ask for the missing scopes:',
    'Granted scopes': 'Granted scopes',
    'Remove connection': 'Remove connection',
    'Remove {name}? Its tokens and tool lists are deleted, and DAGs that name it fail when they start.':
      'Remove {name}? Its tokens and tool lists are deleted, and DAGs that name it fail when they start.',
    'Dagu also revokes its sign-in at Google, so connections on other servers that use a client of the same Google Cloud project may lose access.':
      'Dagu also revokes its sign-in at Google, so connections on other servers that use a client of the same Google Cloud project may lose access.',
    'Dagu also revokes its sign-in at the provider, so connections on other servers that use the same client may lose access.':
      'Dagu also revokes its sign-in at the provider, so connections on other servers that use the same client may lose access.',
    'Copy {name}': 'Copy {name}',
    'Start from a template': 'Start from a template',
    'Create DAG': 'Create DAG',
    'Could not create the DAG.': 'Could not create the DAG.',
    'Connections are kept on each server':
      'Connections are kept on each server',
    'Remote nodes do not serve their connections. Select the local server to see its connections.':
      'Remote nodes do not serve their connections. Select the local server to see its connections.',
    'Could not start signing in.': 'Could not start signing in.',
    'Could not sign in.': 'Could not sign in.',
    'Could not confirm.': 'Could not confirm.',
    'Connect {name}': 'Connect {name}',
    'Reconnect {name}': 'Reconnect {name}',
    'The live tokens stay in use until you confirm the account that signed in.':
      'The live tokens stay in use until you confirm the account that signed in.',
    '{name} is connected.': '{name} is connected.',
    'Signing in failed: {reason}': 'Signing in failed: {reason}',
    "This server has no public URL, so a web client can't receive the sign-in. Set public_url, or use an app with a desktop client.":
      "This server has no public URL, so a web client can't receive the sign-in. Set public_url, or use an app with a desktop client.",
    'After you consent, the popup ends on a page that fails to load. Copy that page’s address from the popup and paste it here.':
      'After you consent, the popup ends on a page that fails to load. Copy that page’s address from the popup and paste it here.',
    'Redirect URI to register in the client':
      'Redirect URI to register in the client',
    'Client ID, which a Workspace admin may have to trust':
      'Client ID, which a Workspace admin may have to trust',
    'Address the popup ended on': 'Address the popup ended on',
    'Confirm account': 'Confirm account',
    Continue: 'Continue',
    'Open sign-in': 'Open sign-in',
    'The browser blocked the popup. Open the sign-in page instead.':
      'The browser blocked the popup. Open the sign-in page instead.',
    'Waiting for consent in the popup…': 'Waiting for consent in the popup…',
    'Open sign-in page': 'Open sign-in page',
    'Copy sign-in link': 'Copy sign-in link',
    'The account’s owner may sign in from their own browser with the copied link. The session ends at {time}.':
      'The account’s owner may sign in from their own browser with the copied link. The session ends at {time}.',
    'The session ends at {time}.': 'The session ends at {time}.',
    'Signed in as': 'Signed in as',
    'This is not {account}, the account the connection holds now. Confirming replaces it.':
      'This is not {account}, the account the connection holds now. Confirming replaces it.',
    'Other connections in this workspace already hold this account through the same client: {names}.':
      'Other connections in this workspace already hold this account through the same client: {names}.',
    'The sign-in ends {date}.': 'The sign-in ends {date}.',
    'Service checks': 'Service checks',
    'Needs reconnect': 'Needs reconnect',
    Broken: 'Broken',
    'Other automation and mail': 'Other automation and mail',
    'Steps call Google’s REST APIs with http.request, such as the Gmail API to read and send mail.':
      'Steps call Google’s REST APIs with http.request, such as the Gmail API to read and send mail.',
    'Use only lowercase letters, digits, and hyphens, and start with a letter or digit.':
      'Use only lowercase letters, digits, and hyphens, and start with a letter or digit.',
    'This workspace already has a connection named {name}.':
      'This workspace already has a connection named {name}.',
    'Open it': 'Open it',
    'This server has no public URL, so it cannot sign in through a web client. Create a Desktop app client and upload its JSON instead.':
      'This server has no public URL, so it cannot sign in through a web client. Create a Desktop app client and upload its JSON instead.',
    'This server cannot sign in through a desktop client.':
      'This server cannot sign in through a desktop client.',
    'The app was registered, but this server cannot sign in with it.':
      'The app was registered, but this server cannot sign in with it.',
    'Could not create the connection.': 'Could not create the connection.',
    'Connect Google Workspace': 'Connect Google Workspace',
    'The connection belongs to workspace {workspace}.':
      'The connection belongs to workspace {workspace}.',
    'The connection belongs to namespace {namespace}.':
      'The connection belongs to namespace {namespace}.',
    'Create and sign in': 'Create and sign in',
    'Gmail, Calendar, Drive, Docs, and more.':
      'Gmail, Calendar, Drive, Docs, and more.',
    'Not available yet.': 'Not available yet.',
    'Needs permission to change DAGs.': 'Needs permission to change DAGs.',
    'DAGs name the connection with this. Up to 63 lowercase letters, digits, and hyphens, starting with a letter or digit.':
      'DAGs name the connection with this. Up to 63 lowercase letters, digits, and hyphens, starting with a letter or digit.',
    'Access for {service}': 'Access for {service}',
    'Preview services work only for accounts in Google’s Workspace Developer Preview program.':
      'Preview services work only for accounts in Google’s Workspace Developer Preview program.',
    'Scopes to ask for': 'Scopes to ask for',
    'AI agents': 'AI agents',
    'Steps call Google’s MCP servers with mcp.call, and AI steps use their tools.':
      'Steps call Google’s MCP servers with mcp.call, and AI steps use their tools.',
    'Who will use this connection?': 'Who will use this connection?',
    'Google requires separate OAuth clients for AI agents and for other automation, so each connection uses one kind. For both, add two connections.':
      'Google requires separate OAuth clients for AI agents and for other automation, so each connection uses one kind. For both, add two connections.',
    'OAuth app': 'OAuth app',
    'No Google app for AI agents fits this server yet.':
      'No Google app for AI agents fits this server yet.',
    'No Google app for other automation fits this server yet.':
      'No Google app for other automation fits this server yet.',
    'Register another app': 'Register another app',
    'DAGs that run on this server, rather than on a worker, run as Dagu’s user, so their authors can read this connection’s tokens.':
      'DAGs that run on this server, rather than on a worker, run as Dagu’s user, so their authors can read this connection’s tokens.',
    'Ask an admin to register a Google OAuth app with:':
      'Ask an admin to register a Google OAuth app with:',
    'Client type: Web application': 'Client type: Web application',
    'Client type: Desktop app': 'Client type: Desktop app',
    '“Use this client for an AI-powered agent” ticked':
      '“Use this client for an AI-powered agent” ticked',
    '“Use this client for an AI-powered agent” not ticked':
      '“Use this client for an AI-powered agent” not ticked',
    'Could not register the app.': 'Could not register the app.',
    'Enable the APIs': 'Enable the APIs',
    'Enable APIs in Google Cloud': 'Enable APIs in Google Cloud',
    'The chosen services need no API.': 'The chosen services need no API.',
    'Set up the consent screen': 'Set up the consent screen',
    'Open the consent screen': 'Open the consent screen',
    'An app in Testing status accepts only its test users, and their sign-ins end after seven days. Publish the app to Production, or make it Internal in a Workspace organization, to avoid both.':
      'An app in Testing status accepts only its test users, and their sign-ins end after seven days. Publish the app to Production, or make it Internal in a Workspace organization, to avoid both.',
    'An app that Google has not verified shows “Google hasn’t verified this app” at sign-in. That is expected for your own app.':
      'An app that Google has not verified shows “Google hasn’t verified this app” at sign-in. That is expected for your own app.',
    'Create the OAuth client': 'Create the OAuth client',
    'Open Google Cloud clients': 'Open Google Cloud clients',
    'Choose the application type Web application.':
      'Choose the application type Web application.',
    'Choose the application type Desktop app. This server has no public URL, so the sign-in ends on a page whose address you paste back.':
      'Choose the application type Desktop app. This server has no public URL, so the sign-in ends on a page whose address you paste back.',
    'Tick “Use this client for an AI-powered agent”.':
      'Tick “Use this client for an AI-powered agent”.',
    'Upload the client JSON': 'Upload the client JSON',
    'App name': 'App name',
    'Client JSON file': 'Client JSON file',
    'Register app': 'Register app',
    'Sign-in ends {when}': 'Sign-in ends {when}',
    'Sign-in ended {when}': 'Sign-in ended {when}',
    '({when})': '({when})',
    'Try it': 'Try it',
    'Copy as step': 'Copy as step',
    'Calling {tool}…': 'Calling {tool}…',
    'Call again': 'Call again',
    'Call {tool}?': 'Call {tool}?',
    Call: 'Call',
    '{tool} is not marked read-only, so the call may change data in the connected account.':
      '{tool} is not marked read-only, so the call may change data in the connected account.',
    'This server no longer holds the call. It ended, or another server holds it.':
      'This server no longer holds the call. It ended, or another server holds it.',
    'The call failed.': 'The call failed.',
    'Confirmation request': 'Confirmation request',
    'The MCP server asks to confirm the action:':
      'The MCP server asks to confirm the action:',
    'Answer by {time}.': 'Answer by {time}.',
    Decline: 'Decline',
    Accept: 'Accept',
    'The tool reported an error.': 'The tool reported an error.',
    'The server did not answer in time.': 'The server did not answer in time.',
    'The call has ended.': 'The call has ended.',
    'Custom OAuth2': 'Custom OAuth2',
    'Any OAuth 2.0 server, by its endpoints, scopes, and hosts.':
      'Any OAuth 2.0 server, by its endpoints, scopes, and hosts.',
    'Connect an OAuth2 server': 'Connect an OAuth2 server',
    'No OAuth2 app fits this server yet.':
      'No OAuth2 app fits this server yet.',
    'Client secret set': 'Client secret set',
    'Ask an admin to register an OAuth2 app with the server’s authorization and token URLs, and:':
      'Ask an admin to register an OAuth2 app with the server’s authorization and token URLs, and:',
    'Register an OAuth2 app': 'Register an OAuth2 app',
    'Authorization URL': 'Authorization URL',
    'Token URL': 'Token URL',
    'Revocation URL': 'Revocation URL',
    'Device authorization URL': 'Device authorization URL',
    'Needed to sign in an account. Leave it empty for an app used only with client credentials.':
      'Needed to sign in an account. Leave it empty for an app used only with client credentials.',
    'Optional. Where a removed connection’s refresh token is revoked. Without it, Dagu revokes nothing.':
      'Optional. Where a removed connection’s refresh token is revoked. Without it, Dagu revokes nothing.',
    'Needed for a public client, which signs in with a code. Optional otherwise.':
      'Needed for a public client, which signs in with a code. Optional otherwise.',
    'Enter a full URL, such as https://auth.example.com/token.':
      'Enter a full URL, such as https://auth.example.com/token.',
    'The URL names no host.': 'The URL names no host.',
    'The URL holds a user name or password. Remove it.':
      'The URL holds a user name or password. Remove it.',
    'The URL has a fragment (#). Remove it.':
      'The URL has a fragment (#). Remove it.',
    'The URL holds a credential in its query. Remove it, and give the client secret in its own field.':
      'The URL holds a credential in its query. Remove it, and give the client secret in its own field.',
    'Use HTTPS. Plain HTTP works only to a loopback address, such as http://127.0.0.1.':
      'Use HTTPS. Plain HTTP works only to a loopback address, such as http://127.0.0.1.',
    'Client secret': 'Client secret',
    'Optional. Leave it empty for a client without a secret, such as a desktop app that uses PKCE. Dagu stores the secret encrypted and never shows it again.':
      'Optional. Leave it empty for a client without a secret, such as a desktop app that uses PKCE. Dagu stores the secret encrypted and never shows it again.',
    'Client type': 'Client type',
    'Web application': 'Web application',
    'Desktop app': 'Desktop app',
    'Use PKCE': 'Use PKCE',
    'Turn it off only for a server that rejects PKCE.':
      'Turn it off only for a server that rejects PKCE.',
    'How the client sends its secret': 'How the client sends its secret',
    'HTTP Basic (client_secret_basic)': 'HTTP Basic (client_secret_basic)',
    'In the form (client_secret_post)': 'In the form (client_secret_post)',
    'Authorization parameters': 'Authorization parameters',
    'Write one key=value per line, each key once.':
      'Write one key=value per line, each key once.',
    'Optional. Parameters that the sign-in URL carries, such as access_type=offline. For accounts.google.com, Dagu sends access_type=offline and prompt=consent unless you set them.':
      'Optional. Parameters that the sign-in URL carries, such as access_type=offline. For accounts.google.com, Dagu sends access_type=offline and prompt=consent unless you set them.',
    'Sign in an account': 'Sign in an account',
    'Steps act as the account that signs in.':
      'Steps act as the account that signs in.',
    'The app names no authorization URL, or this server cannot receive its sign-in.':
      'The app names no authorization URL, or this server cannot receive its sign-in.',
    'Client credentials': 'Client credentials',
    'The connection acts as the OAuth app itself, with no account to sign in. Dagu fetches the client’s own token now and again when it expires. Only an admin adds or changes such a connection.':
      'The connection acts as the OAuth app itself, with no account to sign in. Dagu fetches the client’s own token now and again when it expires. Only an admin adds or changes such a connection.',
    'The app has no client secret, which this grant needs.':
      'The app has no client secret, which this grant needs.',
    Scopes: 'Scopes',
    'Not a scope: {scopes}. A scope is one word of printable ASCII, without quotes or backslashes.':
      'Not a scope: {scopes}. A scope is one word of printable ASCII, without quotes or backslashes.',
    'Separate scopes with spaces. Add openid to show the account that signed in.':
      'Separate scopes with spaces. Add openid to show the account that signed in.',
    'Bound hosts': 'Bound hosts',
    'Not a host: {hosts}. Give a hostname or host:port, without a scheme, path, or wildcard.':
      'Not a host: {hosts}. Give a hostname or host:port, without a scheme, path, or wildcard.',
    'The hosts that may receive the token, separated by spaces or commas. Dagu sends it to no other host.':
      'The hosts that may receive the token, separated by spaces or commas. Dagu sends it to no other host.',
    Grant: 'Grant',
    'Could not change the connection.': 'Could not change the connection.',
    'Edit scopes and hosts': 'Edit scopes and hosts',
    'Reconnect to ask for the new scopes.':
      'Reconnect to ask for the new scopes.',
    'Saving new scopes fetches a token for them at once.':
      'Saving new scopes fetches a token for them at once.',
    'The token keeps its scopes until the next reconnect asks for the new ones.':
      'The token keeps its scopes until the next reconnect asks for the new ones.',
    'Could not fetch a token.': 'Could not fetch a token.',
    'An app needs an authorization URL this server can sign in through, or a client secret for client credentials.':
      'An app needs an authorization URL this server can sign in through, or a client secret for client credentials.',
    'A comma does not separate scopes: {scopes}. Separate scopes with spaces.':
      'A comma does not separate scopes: {scopes}. Separate scopes with spaces.',
    'Any MCP server': 'Any MCP server',
    'Any remote MCP server, by its URL, with a sign-in, a token, or headers.':
      'Any remote MCP server, by its URL, with a sign-in, a token, or headers.',
    'Connect an MCP server': 'Connect an MCP server',
    'Try again with DCR': 'Try again with DCR',
    'Enter a full URL, such as https://mcp.example.com/mcp.':
      'Enter a full URL, such as https://mcp.example.com/mcp.',
    'The URL holds a credential in its query. Remove it.':
      'The URL holds a credential in its query. Remove it.',
    'Use HTTPS. Dagu sends the connection’s token only over HTTPS.':
      'Use HTTPS. Dagu sends the connection’s token only over HTTPS.',
    Automatic: 'Automatic',
    'CIMD when the authorization server takes it and this server has a public HTTPS URL, else DCR.':
      'CIMD when the authorization server takes it and this server has a public HTTPS URL, else DCR.',
    'Client ID Metadata Document (CIMD)': 'Client ID Metadata Document (CIMD)',
    'The authorization server fetches this server’s client metadata from its public URL, which must be reachable from the internet.':
      'The authorization server fetches this server’s client metadata from its public URL, which must be reachable from the internet.',
    'Dynamic client registration (DCR)': 'Dynamic client registration (DCR)',
    'Dagu registers a client for this connection alone, and deletes it with the connection.':
      'Dagu registers a client for this connection alone, and deletes it with the connection.',
    'An MCP app an admin added': 'An MCP app an admin added',
    'For an authorization server that takes neither. Dagu skips discovery and signs in through the app.':
      'For an authorization server that takes neither. Dagu skips discovery and signs in through the app.',
    'MCP server URL': 'MCP server URL',
    'Dagu reads the server’s authorization metadata when the connection is created, and sends its token only to this URL.':
      'Dagu reads the server’s authorization metadata when the connection is created, and sends its token only to this URL.',
    'Advanced settings': 'Advanced settings',
    'OAuth client': 'OAuth client',
    'No MCP app fits this server yet.': 'No MCP app fits this server yet.',
    'Separate scopes with spaces. The app skips discovery, so give the scopes the server needs.':
      'Separate scopes with spaces. The app skips discovery, so give the scopes the server needs.',
    'Optional. Separate scopes with spaces. Leave it empty to ask for the scopes the server names.':
      'Optional. Separate scopes with spaces. Leave it empty to ask for the scopes the server names.',
    'Could not add the connection again.':
      'Could not add the connection again.',
    'The authorization server refused this server’s Client ID Metadata Document. Add {name} again with a client that Dagu registers for it alone (DCR).':
      'The authorization server refused this server’s Client ID Metadata Document. Add {name} again with a client that Dagu registers for it alone (DCR).',
    '{name} was removed, but adding it again failed: {reason}':
      '{name} was removed, but adding it again failed: {reason}',
    'Add again with DCR': 'Add again with DCR',
    'MCP server': 'MCP server',
    'Notification connection': 'Notification connection',
    'Email notifications sign in through this connection. It belongs to no workspace, and no DAG can name it.':
      'Email notifications sign in through this connection. It belongs to no workspace, and no DAG can name it.',
    'No notification connection yet. Create one on an oauth2 app whose bound hosts include the SMTP host.':
      'No notification connection yet. Create one on an oauth2 app whose bound hosts include the SMTP host.',
    'No oauth2 app yet. An admin adds one on the Connections page.':
      'No oauth2 app yet. An admin adds one on the Connections page.',
    'Remove notification connection': 'Remove notification connection',
    'Remove the notification connection? Its tokens are deleted, and email notifications that sign in through it fail until one is connected again.':
      'Remove the notification connection? Its tokens are deleted, and email notifications that sign in through it fail until one is connected again.',
    "Couldn't load the OAuth apps.": "Couldn't load the OAuth apps.",
    'Choose an app': 'Choose an app',
    'The notification connection needs reconnecting.':
      'The notification connection needs reconnecting.',
    'The notification connection’s sign-in ends within two days or has ended.':
      'The notification connection’s sign-in ends within two days or has ended.',
    'Public client (device code)': 'Public client (device code)',
    'A public client needs a device authorization URL, where an account signs in with a code.':
      'A public client needs a device authorization URL, where an account signs in with a code.',
    'Sign in with a code': 'Sign in with a code',
    'Steps act as the account that signs in by entering a code on any device.':
      'Steps act as the account that signs in by entering a code on any device.',
    'The app is not a public client with a device authorization URL.':
      'The app is not a public client with a device authorization URL.',
    'Too many sign-ins with a code are waiting on this server. Try again once one ends.':
      'Too many sign-ins with a code are waiting on this server. Try again once one ends.',
    'Get a sign-in code': 'Get a sign-in code',
    'Waiting for the code to be entered on any device…':
      'Waiting for the code to be entered on any device…',
    'Code to enter': 'Code to enter',
    'Where to enter the code': 'Where to enter the code',
    'The sign-in was denied.': 'The sign-in was denied.',
    'The code expired before anyone entered it. Try again for a new code.':
      'The code expired before anyone entered it. Try again for a new code.',
    Preset: 'Preset',
    'Pick a provider': 'Pick a provider',
    'The preset fills the protocols, base URLs, and auth forms. custom serves any provider.':
      'The preset fills the protocols, base URLs, and auth forms. custom serves any provider.',
    Protocols: 'Protocols',
    Protocol: 'Protocol',
    'Base URL of {protocol}': 'Base URL of {protocol}',
    'Auth of {protocol}': 'Auth of {protocol}',
    'Models URL': 'Models URL',
    'Optional. Dagu reads the model list here with the key and auth of the protocol you pick. Without one, the connection has no model list.':
      'Optional. Dagu reads the model list here with the key and auth of the protocol you pick. Without one, the connection has no model list.',
    'Protocol of the models URL': 'Protocol of the models URL',
    'Own key': 'Own key',
    'Dagu keeps the key encrypted and never shows it again.':
      'Dagu keeps the key encrypted and never shows it again.',
    'No key': 'No key',
    'For a local model that takes no key.':
      'For a local model that takes no key.',
    'A URL uses http, so the key crosses the network unencrypted. Use http only on a network you trust.':
      'A URL uses http, so the key crosses the network unencrypted. Use http only on a network you trust.',
    'No key set': 'No key set',
    'Key set {time}': 'Key set {time}',
    'Key set': 'Key set',
    'Could not read the models.': 'Could not read the models.',
    'Model API': 'Model API',
    'Allowed models': 'Allowed models',
    'Every model': 'Every model',
    'Works with': 'Works with',
    Models: 'Models',
    'No models URL, so Dagu reads no model list.':
      'No models URL, so Dagu reads no model list.',
    'Could not read the model list.': 'Could not read the model list.',
    '{count} model, read {time}': '{count} model, read {time}',
    '{count} models, read {time}': '{count} models, read {time}',
    'Not read yet.': 'Not read yet.',
    'The provider lists more than Dagu keeps.':
      'The provider lists more than Dagu keeps.',
    'The last read failed {time}. {error}':
      'The last read failed {time}. {error}',
    'Could not rotate the key.': 'Could not rotate the key.',
    'Rotate the key of {name}': 'Rotate the key of {name}',
    'The new key replaces the stored one, and the next request of each step sends it.':
      'The new key replaces the stored one, and the next request of each step sends it.',
    'Rotate key': 'Rotate key',
    'Connect a model API': 'Connect a model API',
    'Anthropic, OpenAI, a local model, and more, by API key.':
      'Anthropic, OpenAI, a local model, and more, by API key.',
    'Remove {name}? Its key and model list are deleted, and DAGs that name it fail when they start.':
      'Remove {name}? Its key and model list are deleted, and DAGs that name it fail when they start.',
    'Key rejected': 'Key rejected',
    'Works with {consumers}': 'Works with {consumers}',
    'Pick the protocol that reads the models URL.':
      'Pick the protocol that reads the models URL.',
    'Shared key': 'Shared key',
    'One key that several namespaces or workspaces use: each one you share it with gets a connection of this name.':
      'One key that several namespaces or workspaces use: each one you share it with gets a connection of this name.',
    'Shared key {name}': 'Shared key {name}',
    'Remove {name}? DAGs that name it fail when they start. The shared key {key} and its other connections stay.':
      'Remove {name}? DAGs that name it fail when they start. The shared key {key} and its other connections stay.',
    'Could not share the key.': 'Could not share the key.',
    'Share with': 'Share with',
    'All namespaces, and each namespace created later':
      'All namespaces, and each namespace created later',
    'Each namespace gets a connection of the key’s name. A namespace that has a connection of that name refuses the share.':
      'Each namespace gets a connection of the key’s name. A namespace that has a connection of that name refuses the share.',
    'Each workspace gets a connection of the key’s name. A workspace that has a connection of that name refuses the share.':
      'Each workspace gets a connection of the key’s name. A workspace that has a connection of that name refuses the share.',
    'Shared keys': 'Shared keys',
    'Model API keys of this server that an admin shares. Only admins see them.':
      'Model API keys of this server that an admin shares. Only admins see them.',
    'Could not delete the shared key.': 'Could not delete the shared key.',
    'Every connection of this name that Share created uses this key.':
      'Every connection of this name that Share created uses this key.',
    'Shared with': 'Shared with',
    'Could not read where the key is shared.':
      'Could not read where the key is shared.',
    'Not shared yet.': 'Not shared yet.',
    Share: 'Share',
    'Delete shared key': 'Delete shared key',
    'Delete {name}? Dagu refuses while a namespace has a connection on it; remove those connections first.':
      'Delete {name}? Dagu refuses while a namespace has a connection on it; remove those connections first.',
    'Delete {name}? Dagu refuses while a workspace has a connection on it; remove those connections first.':
      'Delete {name}? Dagu refuses while a workspace has a connection on it; remove those connections first.',
    'Could not create the shared key.': 'Could not create the shared key.',
    'Dagu created the shared key {name}. Pick where to share it, or close and share it later from Shared keys.':
      'Dagu created the shared key {name}. Pick where to share it, or close and share it later from Shared keys.',
    'Create and share': 'Create and share',
    'A namespace already has a connection on this key, so Share picks namespaces one by one.':
      'A namespace already has a connection on this key, so Share picks namespaces one by one.',
    'A workspace with uppercase letters cannot hold connections, since DAG workspace labels are lowercased.':
      'A workspace with uppercase letters cannot hold connections, since DAG workspace labels are lowercased.',
    'Each namespace created later': 'Each namespace created later',
    'Sign in': 'Sign in',
    'Sign in with OAuth, for a server that follows the MCP specification for sign-in.':
      'Sign in with OAuth, for a server that follows the MCP specification for sign-in.',
    'A token that Dagu sends as authorization: Bearer.':
      'A token that Dagu sends as authorization: Bearer.',
    Headers: 'Headers',
    'Fixed headers, such as an API key header.':
      'Fixed headers, such as an API key header.',
    'No credential, for a server that needs none.':
      'No credential, for a server that needs none.',
    Credential: 'Credential',
    'Name of header {number}': 'Name of header {number}',
    'Value of header {number}': 'Value of header {number}',
    'Remove header {number}': 'Remove header {number}',
    'A header name starts with a letter, and has up to 64 letters, digits, and hyphens.':
      'A header name starts with a letter, and has up to 64 letters, digits, and hyphens.',
    'Add header': 'Add header',
    'At most {limit} headers. Dagu never shows a value again.':
      'At most {limit} headers. Dagu never shows a value again.',
    'Dagu lists the server’s tools when the connection is created, and sends the credential only to this URL. Pages show only its host.':
      'Dagu lists the server’s tools when the connection is created, and sends the credential only to this URL. Pages show only its host.',
    'Token set': 'Token set',
    'Headers {names}': 'Headers {names}',
    'No credential': 'No credential',
    'Could not list the tools.': 'Could not list the tools.',
    '1 tool': '1 tool',
    '{count} tools': '{count} tools',
    'Rotate the credential of {name}': 'Rotate the credential of {name}',
    'The new values replace every stored one, and Dagu lists the server’s tools with them.':
      'The new values replace every stored one, and Dagu lists the server’s tools with them.',
    'Could not rotate the credential.': 'Could not rotate the credential.',
    'Rotate credentials': 'Rotate credentials',
    'Credential rejected': 'Credential rejected',
    'Remove {name}? Its credential and tool list are deleted, and DAGs that name it fail when they start.':
      'Remove {name}? Its credential and tool list are deleted, and DAGs that name it fail when they start.',
    'Two headers have the name {name}. Header names ignore case.':
      'Two headers have the name {name}. Header names ignore case.',
    'New MCP server URL': 'New MCP server URL',
    'The connection holds no URL that Dagu can read. Enter the server’s URL again.':
      'The connection holds no URL that Dagu can read. Enter the server’s URL again.',
    'Optional. Leave it empty to keep the URL of {host}.':
      'Optional. Leave it empty to keep the URL of {host}.',
  },
  'zh-CN': {
    'Accounts that DAGs in this workspace use by name. Dagu keeps and refreshes their tokens.':
      '此工作区的 DAG 按名称使用的账号。Dagu 保存并刷新其令牌。',
    Account: '账号',
    'Loading connections…': '正在加载连接…',
    'No connections in this workspace.': '此工作区没有连接。',
    'No connections in this namespace.': '此命名空间没有连接。',
    'Accounts that DAGs in this namespace use by name. Dagu keeps and refreshes their tokens.':
      '此命名空间的 DAG 按名称使用的账号。Dagu 保存并刷新其令牌。',
    'Loading tools…': '正在加载工具…',
    'This connection has no MCP services.': '此连接没有 MCP 服务。',
    'Listed {time}': '列出于 {time}',
    'The service lists no tools.': '该服务未列出任何工具。',
    'Read only': '只读',
    'Connection not found': '未找到连接',
    'No connection {name} in workspace {workspace}.':
      '工作区 {workspace} 中没有连接 {name}。',
    'No connection {name} in this namespace.': '此命名空间中没有连接 {name}。',
    'Back to connections': '返回连接',
    "Couldn't load the connection.": '无法加载连接。',
    'The test failed.': '测试失败。',
    'Could not remove the connection.': '无法移除连接。',
    Connect: '连接',
    Reconnect: '重新连接',
    'Test results': '测试结果',
    'Last refreshed': '上次刷新',
    'Sign-in ends': '登录到期',
    'Read and write': '读写',
    Read: '读取',
    'Not granted. Reconnect to ask for the missing scopes:':
      '未授予。重新连接以请求缺少的权限范围：',
    'Granted scopes': '已授予的权限范围',
    'Remove connection': '移除连接',
    'Remove {name}? Its tokens and tool lists are deleted, and DAGs that name it fail when they start.':
      '移除 {name}？其令牌和工具列表将被删除，引用它的 DAG 将在启动时失败。',
    'Dagu also revokes its sign-in at Google, so connections on other servers that use a client of the same Google Cloud project may lose access.':
      'Dagu 还会在 Google 撤销其登录，因此其他服务器上使用同一 Google Cloud 项目客户端的连接可能会失去访问权限。',
    'Dagu also revokes its sign-in at the provider, so connections on other servers that use the same client may lose access.':
      'Dagu 还会在提供方撤销其登录，因此其他服务器上使用同一客户端的连接可能会失去访问权限。',
    'Copy {name}': '复制{name}',
    'Start from a template': '从模板开始',
    'Create DAG': '创建 DAG',
    'Could not create the DAG.': '无法创建 DAG。',
    'Connections are kept on each server': '连接保存在各自的服务器上',
    'Remote nodes do not serve their connections. Select the local server to see its connections.':
      '远程节点不提供其连接。选择本地服务器以查看其连接。',
    'Could not start signing in.': '无法开始登录。',
    'Could not sign in.': '无法登录。',
    'Could not confirm.': '无法确认。',
    'Connect {name}': '连接 {name}',
    'Reconnect {name}': '重新连接 {name}',
    'The live tokens stay in use until you confirm the account that signed in.':
      '在你确认登录的账号之前，当前令牌会继续使用。',
    '{name} is connected.': '{name} 已连接。',
    'Signing in failed: {reason}': '登录失败：{reason}',
    "This server has no public URL, so a web client can't receive the sign-in. Set public_url, or use an app with a desktop client.":
      '此服务器没有公开 URL，因此 Web 客户端无法接收登录结果。请设置 public_url，或使用桌面客户端的应用。',
    'After you consent, the popup ends on a page that fails to load. Copy that page’s address from the popup and paste it here.':
      '同意后，弹出窗口会停在一个无法加载的页面。从弹出窗口复制该页面的地址并粘贴到这里。',
    'Redirect URI to register in the client': '要在客户端中注册的重定向 URI',
    'Client ID, which a Workspace admin may have to trust':
      '客户端 ID（Workspace 管理员可能需要信任它）',
    'Address the popup ended on': '弹出窗口最终停留的地址',
    'Confirm account': '确认账号',
    Continue: '继续',
    'Open sign-in': '打开登录',
    'The browser blocked the popup. Open the sign-in page instead.':
      '浏览器拦截了弹出窗口。请改为打开登录页面。',
    'Waiting for consent in the popup…': '正在等待弹出窗口中的同意…',
    'Open sign-in page': '打开登录页面',
    'Copy sign-in link': '复制登录链接',
    'The account’s owner may sign in from their own browser with the copied link. The session ends at {time}.':
      '账号所有者可以用复制的链接在自己的浏览器中登录。会话于 {time} 结束。',
    'The session ends at {time}.': '会话于 {time} 结束。',
    'Signed in as': '登录账号',
    'This is not {account}, the account the connection holds now. Confirming replaces it.':
      '这不是该连接当前持有的账号 {account}。确认后将替换它。',
    'Other connections in this workspace already hold this account through the same client: {names}.':
      '此工作区中已有其他连接通过同一客户端持有此账号：{names}。',
    'The sign-in ends {date}.': '登录于 {date} 到期。',
    'Service checks': '服务检查',
    'Needs reconnect': '需要重新连接',
    Broken: '已损坏',
    'Other automation and mail': '其他自动化和邮件',
    'Steps call Google’s REST APIs with http.request, such as the Gmail API to read and send mail.':
      '步骤通过 http.request 调用 Google 的 REST API，例如用 Gmail API 读取和发送邮件。',
    'Use only lowercase letters, digits, and hyphens, and start with a letter or digit.':
      '只能使用小写字母、数字和连字符，并以字母或数字开头。',
    'This workspace already has a connection named {name}.':
      '此工作区已有名为 {name} 的连接。',
    'Open it': '打开',
    'This server has no public URL, so it cannot sign in through a web client. Create a Desktop app client and upload its JSON instead.':
      '此服务器没有公开 URL，无法通过 Web 客户端登录。请改为创建桌面应用客户端并上传其 JSON。',
    'This server cannot sign in through a desktop client.':
      '此服务器无法通过桌面客户端登录。',
    'The app was registered, but this server cannot sign in with it.':
      '应用已注册，但此服务器无法通过它登录。',
    'Could not create the connection.': '无法创建连接。',
    'Connect Google Workspace': '连接 Google Workspace',
    'The connection belongs to workspace {workspace}.':
      '该连接属于工作区 {workspace}。',
    'The connection belongs to namespace {namespace}.':
      '该连接属于命名空间 {namespace}。',
    'Create and sign in': '创建并登录',
    'Gmail, Calendar, Drive, Docs, and more.':
      'Gmail、Calendar、Drive、Docs 等。',
    'Not available yet.': '暂不可用。',
    'Needs permission to change DAGs.': '需要更改 DAG 的权限。',
    'DAGs name the connection with this. Up to 63 lowercase letters, digits, and hyphens, starting with a letter or digit.':
      'DAG 用此名称引用连接。最多 63 个小写字母、数字和连字符，以字母或数字开头。',
    'Access for {service}': '{service} 的访问权限',
    'Preview services work only for accounts in Google’s Workspace Developer Preview program.':
      '预览服务仅适用于加入 Google Workspace Developer Preview 计划的账号。',
    'Scopes to ask for': '要请求的权限范围',
    'AI agents': 'AI 智能体',
    'Steps call Google’s MCP servers with mcp.call, and AI steps use their tools.':
      '步骤通过 mcp.call 调用 Google 的 MCP 服务器，AI 步骤使用其工具。',
    'Who will use this connection?': '谁将使用此连接？',
    'Google requires separate OAuth clients for AI agents and for other automation, so each connection uses one kind. For both, add two connections.':
      'Google 要求 AI 智能体和其他自动化使用不同的 OAuth 客户端，因此每个连接只使用一种。两者都需要时，请添加两个连接。',
    'OAuth app': 'OAuth 应用',
    'No Google app for AI agents fits this server yet.':
      '尚无适用于此服务器的 AI 智能体 Google 应用。',
    'No Google app for other automation fits this server yet.':
      '尚无适用于此服务器的其他自动化 Google 应用。',
    'Register another app': '注册其他应用',
    'DAGs that run on this server, rather than on a worker, run as Dagu’s user, so their authors can read this connection’s tokens.':
      '在此服务器上（而非 worker 上）运行的 DAG 以 Dagu 的用户身份运行，因此其作者可以读取此连接的令牌。',
    'Ask an admin to register a Google OAuth app with:':
      '请管理员注册具有以下设置的 Google OAuth 应用：',
    'Client type: Web application': '客户端类型：Web 应用',
    'Client type: Desktop app': '客户端类型：桌面应用',
    '“Use this client for an AI-powered agent” ticked':
      '勾选“Use this client for an AI-powered agent”',
    '“Use this client for an AI-powered agent” not ticked':
      '不勾选“Use this client for an AI-powered agent”',
    'Could not register the app.': '无法注册应用。',
    'Enable the APIs': '启用 API',
    'Enable APIs in Google Cloud': '在 Google Cloud 中启用 API',
    'The chosen services need no API.': '所选服务无需启用 API。',
    'Set up the consent screen': '设置同意屏幕',
    'Open the consent screen': '打开同意屏幕',
    'An app in Testing status accepts only its test users, and their sign-ins end after seven days. Publish the app to Production, or make it Internal in a Workspace organization, to avoid both.':
      '处于 Testing 状态的应用只接受其测试用户，且登录在七天后失效。将应用发布到 Production，或在 Workspace 组织中设为 Internal，即可避免这两点。',
    'An app that Google has not verified shows “Google hasn’t verified this app” at sign-in. That is expected for your own app.':
      '未经 Google 验证的应用在登录时会显示“Google hasn’t verified this app”。对于你自己的应用，这是正常的。',
    'Create the OAuth client': '创建 OAuth 客户端',
    'Open Google Cloud clients': '打开 Google Cloud 客户端',
    'Choose the application type Web application.': '选择应用类型“Web 应用”。',
    'Choose the application type Desktop app. This server has no public URL, so the sign-in ends on a page whose address you paste back.':
      '选择应用类型“桌面应用”。此服务器没有公开 URL，因此登录会停在一个页面上，你需要把该页面的地址粘贴回来。',
    'Tick “Use this client for an AI-powered agent”.':
      '勾选“Use this client for an AI-powered agent”。',
    'Upload the client JSON': '上传客户端 JSON',
    'App name': '应用名称',
    'Client JSON file': '客户端 JSON 文件',
    'Register app': '注册应用',
    'Sign-in ends {when}': '登录到期：{when}',
    'Sign-in ended {when}': '登录已到期：{when}',
    '({when})': '（{when}）',
    'Try it': '试用',
    'Copy as step': '复制为步骤',
    'Calling {tool}…': '正在调用 {tool}…',
    'Call again': '重新调用',
    'Call {tool}?': '调用 {tool}？',
    Call: '调用',
    '{tool} is not marked read-only, so the call may change data in the connected account.':
      '{tool} 未标记为只读，调用可能会更改已连接账号中的数据。',
    'This server no longer holds the call. It ended, or another server holds it.':
      '此服务器已不再保留该调用。调用已结束，或由另一台服务器保留。',
    'The call failed.': '调用失败。',
    'Confirmation request': '确认请求',
    'The MCP server asks to confirm the action:': 'MCP 服务器请求确认此操作：',
    'Answer by {time}.': '请在 {time} 前回复。',
    Decline: '拒绝',
    Accept: '接受',
    'The tool reported an error.': '工具报告了错误。',
    'The server did not answer in time.': '服务器未及时响应。',
    'The call has ended.': '调用已结束。',
    'Custom OAuth2': '自定义 OAuth2',
    'Any OAuth 2.0 server, by its endpoints, scopes, and hosts.':
      '任意 OAuth 2.0 服务器，按其端点、权限范围和主机配置。',
    'Connect an OAuth2 server': '连接 OAuth2 服务器',
    'No OAuth2 app fits this server yet.': '还没有适合此服务器的 OAuth2 应用。',
    'Client secret set': '已设置客户端密钥',
    'Ask an admin to register an OAuth2 app with the server’s authorization and token URLs, and:':
      '请管理员注册一个 OAuth2 应用，提供服务器的授权 URL 和令牌 URL，并且：',
    'Register an OAuth2 app': '注册 OAuth2 应用',
    'Authorization URL': '授权 URL',
    'Token URL': '令牌 URL',
    'Revocation URL': '撤销 URL',
    'Device authorization URL': '设备授权 URL',
    'Needed to sign in an account. Leave it empty for an app used only with client credentials.':
      '登录账号时需要。仅用于客户端凭据的应用可留空。',
    'Optional. Where a removed connection’s refresh token is revoked. Without it, Dagu revokes nothing.':
      '可选。删除连接时在此撤销其刷新令牌。未填写时，Dagu 不撤销任何令牌。',
    'Needed for a public client, which signs in with a code. Optional otherwise.':
      '公共客户端需要此项，它用代码登录。其他情况下可选。',
    'Enter a full URL, such as https://auth.example.com/token.':
      '请输入完整的 URL，例如 https://auth.example.com/token。',
    'The URL names no host.': '该 URL 未指定主机。',
    'The URL holds a user name or password. Remove it.':
      '该 URL 包含用户名或密码。请删除。',
    'The URL has a fragment (#). Remove it.': '该 URL 包含片段 (#)。请删除。',
    'The URL holds a credential in its query. Remove it, and give the client secret in its own field.':
      '该 URL 的查询参数中包含凭据。请删除，并在单独的字段中填写客户端密钥。',
    'Use HTTPS. Plain HTTP works only to a loopback address, such as http://127.0.0.1.':
      '请使用 HTTPS。纯 HTTP 仅适用于环回地址，例如 http://127.0.0.1。',
    'Client secret': '客户端密钥',
    'Optional. Leave it empty for a client without a secret, such as a desktop app that uses PKCE. Dagu stores the secret encrypted and never shows it again.':
      '可选。没有密钥的客户端（如使用 PKCE 的桌面应用）请留空。Dagu 会加密保存密钥，且不会再次显示。',
    'Client type': '客户端类型',
    'Web application': 'Web 应用',
    'Desktop app': '桌面应用',
    'Use PKCE': '使用 PKCE',
    'Turn it off only for a server that rejects PKCE.':
      '仅在服务器拒绝 PKCE 时关闭。',
    'How the client sends its secret': '客户端发送密钥的方式',
    'HTTP Basic (client_secret_basic)': 'HTTP Basic (client_secret_basic)',
    'In the form (client_secret_post)': '表单参数 (client_secret_post)',
    'Authorization parameters': '授权参数',
    'Write one key=value per line, each key once.':
      '每行写一个 key=value，每个 key 只出现一次。',
    'Optional. Parameters that the sign-in URL carries, such as access_type=offline. For accounts.google.com, Dagu sends access_type=offline and prompt=consent unless you set them.':
      '可选。登录 URL 附带的参数，例如 access_type=offline。对于 accounts.google.com，除非你自行设置，Dagu 会发送 access_type=offline 和 prompt=consent。',
    'Sign in an account': '登录账号',
    'Steps act as the account that signs in.': '步骤以登录的账号身份执行。',
    'The app names no authorization URL, or this server cannot receive its sign-in.':
      '该应用未指定授权 URL，或此服务器无法接收其登录。',
    'Client credentials': '客户端凭据',
    'The connection acts as the OAuth app itself, with no account to sign in. Dagu fetches the client’s own token now and again when it expires. Only an admin adds or changes such a connection.':
      '连接以 OAuth 应用本身的身份执行，无需登录账号。Dagu 现在获取客户端自己的令牌，并在令牌过期时重新获取。只有管理员可以添加或更改此类连接。',
    'The app has no client secret, which this grant needs.':
      '该应用没有客户端密钥，而此授权方式需要密钥。',
    Scopes: '权限范围',
    'Not a scope: {scopes}. A scope is one word of printable ASCII, without quotes or backslashes.':
      '无效的权限范围：{scopes}。权限范围是一个由可打印 ASCII 字符组成的单词，不含引号或反斜杠。',
    'Separate scopes with spaces. Add openid to show the account that signed in.':
      '用空格分隔权限范围。添加 openid 可显示登录的账号。',
    'Bound hosts': '绑定主机',
    'Not a host: {hosts}. Give a hostname or host:port, without a scheme, path, or wildcard.':
      '无效的主机：{hosts}。请填写主机名或 host:port，不含协议、路径或通配符。',
    'The hosts that may receive the token, separated by spaces or commas. Dagu sends it to no other host.':
      '可以接收令牌的主机，用空格或逗号分隔。Dagu 不会将令牌发送到其他主机。',
    Grant: '授权方式',
    'Could not change the connection.': '无法更改连接。',
    'Edit scopes and hosts': '编辑权限范围和主机',
    'Reconnect to ask for the new scopes.': '重新连接以请求新的权限范围。',
    'Saving new scopes fetches a token for them at once.':
      '保存新的权限范围后会立即为其获取令牌。',
    'The token keeps its scopes until the next reconnect asks for the new ones.':
      '令牌保持原有权限范围，直到下次重新连接时请求新的权限范围。',
    'Could not fetch a token.': '无法获取令牌。',
    'An app needs an authorization URL this server can sign in through, or a client secret for client credentials.':
      '应用需要此服务器可用于登录的授权 URL，或用于客户端凭据的客户端密钥。',
    'A comma does not separate scopes: {scopes}. Separate scopes with spaces.':
      '逗号不能分隔权限范围：{scopes}。请用空格分隔权限范围。',
    'Any MCP server': '任意 MCP 服务器',
    'Any remote MCP server, by its URL, with a sign-in, a token, or headers.':
      '任意远程 MCP 服务器，按其 URL 配置，可使用登录、令牌或请求头。',
    'Connect an MCP server': '连接 MCP 服务器',
    'Try again with DCR': '改用 DCR 重试',
    'Enter a full URL, such as https://mcp.example.com/mcp.':
      '请输入完整的 URL，例如 https://mcp.example.com/mcp。',
    'The URL holds a credential in its query. Remove it.':
      '该 URL 的查询参数中包含凭据。请将其删除。',
    'Use HTTPS. Dagu sends the connection’s token only over HTTPS.':
      '请使用 HTTPS。Dagu 只通过 HTTPS 发送连接的令牌。',
    Automatic: '自动',
    'CIMD when the authorization server takes it and this server has a public HTTPS URL, else DCR.':
      '授权服务器接受 CIMD 且此服务器有公开的 HTTPS URL 时使用 CIMD，否则使用 DCR。',
    'Client ID Metadata Document (CIMD)': '客户端 ID 元数据文档（CIMD）',
    'The authorization server fetches this server’s client metadata from its public URL, which must be reachable from the internet.':
      '授权服务器从此服务器的公开 URL 获取客户端元数据，因此该 URL 必须能从互联网访问。',
    'Dynamic client registration (DCR)': '动态客户端注册（DCR）',
    'Dagu registers a client for this connection alone, and deletes it with the connection.':
      'Dagu 为此连接单独注册一个客户端，并在删除连接时一并删除。',
    'An MCP app an admin added': '管理员添加的 MCP 应用',
    'For an authorization server that takes neither. Dagu skips discovery and signs in through the app.':
      '适用于两者都不接受的授权服务器。Dagu 跳过发现，通过该应用登录。',
    'MCP server URL': 'MCP 服务器 URL',
    'Dagu reads the server’s authorization metadata when the connection is created, and sends its token only to this URL.':
      'Dagu 在创建连接时读取服务器的授权元数据，并且只将其令牌发送到此 URL。',
    'Advanced settings': '高级设置',
    'OAuth client': 'OAuth 客户端',
    'No MCP app fits this server yet.': '还没有适合此服务器的 MCP 应用。',
    'Separate scopes with spaces. The app skips discovery, so give the scopes the server needs.':
      '请用空格分隔权限范围。该应用会跳过发现，因此请填写服务器所需的权限范围。',
    'Optional. Separate scopes with spaces. Leave it empty to ask for the scopes the server names.':
      '可选。请用空格分隔权限范围。留空则请求服务器指定的权限范围。',
    'Could not add the connection again.': '无法重新添加连接。',
    'The authorization server refused this server’s Client ID Metadata Document. Add {name} again with a client that Dagu registers for it alone (DCR).':
      '授权服务器拒绝了此服务器的客户端 ID 元数据文档。请使用 Dagu 为其单独注册的客户端（DCR）重新添加 {name}。',
    '{name} was removed, but adding it again failed: {reason}':
      '{name} 已删除，但重新添加失败：{reason}',
    'Add again with DCR': '使用 DCR 重新添加',
    'MCP server': 'MCP 服务器',
    'Notification connection': '通知连接',
    'Email notifications sign in through this connection. It belongs to no workspace, and no DAG can name it.':
      '邮件通知通过此连接登录。它不属于任何工作区，DAG 也无法引用它。',
    'No notification connection yet. Create one on an oauth2 app whose bound hosts include the SMTP host.':
      '尚无通知连接。请在 oauth2 应用上创建一个，其绑定主机需包含 SMTP 主机。',
    'No oauth2 app yet. An admin adds one on the Connections page.':
      '尚无 oauth2 应用。管理员可在“连接”页面添加。',
    'Remove notification connection': '移除通知连接',
    'Remove the notification connection? Its tokens are deleted, and email notifications that sign in through it fail until one is connected again.':
      '要移除通知连接吗？其令牌将被删除，通过它登录的邮件通知会失败，直到重新连接一个为止。',
    "Couldn't load the OAuth apps.": '无法加载 OAuth 应用。',
    'Choose an app': '选择应用',
    'The notification connection needs reconnecting.': '通知连接需要重新连接。',
    'The notification connection’s sign-in ends within two days or has ended.':
      '通知连接的登录将在两天内到期或已到期。',
    'Public client (device code)': '公共客户端（设备代码）',
    'A public client needs a device authorization URL, where an account signs in with a code.':
      '公共客户端需要设备授权 URL，账号在该处用代码登录。',
    'Sign in with a code': '用代码登录',
    'Steps act as the account that signs in by entering a code on any device.':
      '步骤以在任意设备上输入代码登录的账号身份运行。',
    'The app is not a public client with a device authorization URL.':
      '该应用不是带设备授权 URL 的公共客户端。',
    'Too many sign-ins with a code are waiting on this server. Try again once one ends.':
      '此服务器上等待中的代码登录过多。请在其中一个结束后重试。',
    'Get a sign-in code': '获取登录代码',
    'Waiting for the code to be entered on any device…':
      '正在等待在任意设备上输入代码…',
    'Code to enter': '要输入的代码',
    'Where to enter the code': '输入代码的地址',
    'The sign-in was denied.': '登录被拒绝。',
    'The code expired before anyone entered it. Try again for a new code.':
      '代码在输入前已过期。请重试以获取新代码。',
    Preset: '预设',
    'Pick a provider': '选择提供商',
    'The preset fills the protocols, base URLs, and auth forms. custom serves any provider.':
      '预设会填入协议、基础 URL 和认证方式。custom 适用于任何提供商。',
    Protocols: '协议',
    Protocol: '协议',
    'Base URL of {protocol}': '{protocol} 的基础 URL',
    'Auth of {protocol}': '{protocol} 的认证方式',
    'Models URL': '模型列表 URL',
    'Optional. Dagu reads the model list here with the key and auth of the protocol you pick. Without one, the connection has no model list.':
      '可选。Dagu 使用所选协议的密钥和认证方式从此处读取模型列表。不填写时，该连接没有模型列表。',
    'Protocol of the models URL': '模型列表 URL 的协议',
    'Own key': '自有密钥',
    'Dagu keeps the key encrypted and never shows it again.':
      'Dagu 加密保存密钥，之后不再显示。',
    'No key': '无密钥',
    'For a local model that takes no key.': '用于不需要密钥的本地模型。',
    'A URL uses http, so the key crosses the network unencrypted. Use http only on a network you trust.':
      '有 URL 使用 http，密钥会以未加密形式经过网络。仅在可信网络中使用 http。',
    'No key set': '未设置密钥',
    'Key set {time}': '密钥设置于 {time}',
    'Key set': '已设置密钥',
    'Could not read the models.': '无法读取模型。',
    'Model API': '模型 API',
    'Allowed models': '允许的模型',
    'Every model': '所有模型',
    'Works with': '可用于',
    Models: '模型',
    'No models URL, so Dagu reads no model list.':
      '没有模型列表 URL，因此 Dagu 不读取模型列表。',
    'Could not read the model list.': '无法读取模型列表。',
    '{count} model, read {time}': '{count} 个模型，读取于 {time}',
    '{count} models, read {time}': '{count} 个模型，读取于 {time}',
    'Not read yet.': '尚未读取。',
    'The provider lists more than Dagu keeps.':
      '提供商列出的模型多于 Dagu 保存的数量。',
    'The last read failed {time}. {error}': '上次读取于 {time} 失败。{error}',
    'Could not rotate the key.': '无法轮换密钥。',
    'Rotate the key of {name}': '轮换 {name} 的密钥',
    'The new key replaces the stored one, and the next request of each step sends it.':
      '新密钥会替换已保存的密钥，每个步骤的下一个请求将发送它。',
    'Rotate key': '轮换密钥',
    'Connect a model API': '连接模型 API',
    'Anthropic, OpenAI, a local model, and more, by API key.':
      'Anthropic、OpenAI、本地模型等，通过 API 密钥连接。',
    'Remove {name}? Its key and model list are deleted, and DAGs that name it fail when they start.':
      '移除 {name}？其密钥和模型列表将被删除，引用它的 DAG 将在启动时失败。',
    'Key rejected': '密钥被拒绝',
    'Works with {consumers}': '可用于 {consumers}',
    'Pick the protocol that reads the models URL.':
      '请选择读取模型列表 URL 的协议。',
    'Shared key': '共享密钥',
    'One key that several namespaces or workspaces use: each one you share it with gets a connection of this name.':
      '供多个命名空间或工作区使用的一个密钥：共享到的每一处都会获得一个同名连接。',
    'Shared key {name}': '共享密钥 {name}',
    'Remove {name}? DAGs that name it fail when they start. The shared key {key} and its other connections stay.':
      '移除 {name}？引用它的 DAG 将在启动时失败。共享密钥 {key} 及其其他连接保持不变。',
    'Could not share the key.': '无法共享该密钥。',
    'Share with': '共享给',
    'All namespaces, and each namespace created later':
      '所有命名空间，以及之后创建的每个命名空间',
    'Each namespace gets a connection of the key’s name. A namespace that has a connection of that name refuses the share.':
      '每个命名空间都会获得一个与密钥同名的连接。已有同名连接的命名空间会拒绝共享。',
    'Each workspace gets a connection of the key’s name. A workspace that has a connection of that name refuses the share.':
      '每个工作区都会获得一个与密钥同名的连接。已有同名连接的工作区会拒绝共享。',
    'Shared keys': '共享密钥',
    'Model API keys of this server that an admin shares. Only admins see them.':
      '管理员共享的本服务器模型 API 密钥。仅管理员可见。',
    'Could not delete the shared key.': '无法删除共享密钥。',
    'Every connection of this name that Share created uses this key.':
      'Share 创建的每个同名连接都使用此密钥。',
    'Shared with': '已共享给',
    'Could not read where the key is shared.': '无法读取该密钥的共享范围。',
    'Not shared yet.': '尚未共享。',
    Share: '共享',
    'Delete shared key': '删除共享密钥',
    'Delete {name}? Dagu refuses while a namespace has a connection on it; remove those connections first.':
      '删除 {name}？只要有命名空间中的连接使用它，Dagu 就会拒绝；请先移除这些连接。',
    'Delete {name}? Dagu refuses while a workspace has a connection on it; remove those connections first.':
      '删除 {name}？只要有工作区中的连接使用它，Dagu 就会拒绝；请先移除这些连接。',
    'Could not create the shared key.': '无法创建共享密钥。',
    'Dagu created the shared key {name}. Pick where to share it, or close and share it later from Shared keys.':
      'Dagu 已创建共享密钥 {name}。请选择共享范围，或关闭后从“共享密钥”中再共享。',
    'Create and share': '创建并共享',
    'A namespace already has a connection on this key, so Share picks namespaces one by one.':
      '已有命名空间在此密钥上有连接，因此只能逐个选择命名空间共享。',
    'A workspace with uppercase letters cannot hold connections, since DAG workspace labels are lowercased.':
      '含大写字母的工作区不能拥有连接，因为 DAG 的工作区标签会转为小写。',
    'Each namespace created later': '之后创建的每个命名空间',
    'Sign in': '登录',
    'Sign in with OAuth, for a server that follows the MCP specification for sign-in.':
      '通过 OAuth 登录，适用于遵循 MCP 授权规范的服务器。',
    'A token that Dagu sends as authorization: Bearer.':
      'Dagu 以 authorization: Bearer 发送的令牌。',
    Headers: '请求头',
    'Fixed headers, such as an API key header.':
      '固定的请求头，例如 API 密钥头。',
    'No credential, for a server that needs none.':
      '无凭据，适用于不需要凭据的服务器。',
    Credential: '凭据',
    'Name of header {number}': '请求头 {number} 的名称',
    'Value of header {number}': '请求头 {number} 的值',
    'Remove header {number}': '移除请求头 {number}',
    'A header name starts with a letter, and has up to 64 letters, digits, and hyphens.':
      '请求头名称以字母开头，最多 64 个字母、数字和连字符。',
    'Add header': '添加请求头',
    'At most {limit} headers. Dagu never shows a value again.':
      '最多 {limit} 个请求头。Dagu 不会再次显示任何值。',
    'Dagu lists the server’s tools when the connection is created, and sends the credential only to this URL. Pages show only its host.':
      '创建连接时 Dagu 会列出服务器的工具，并且只把凭据发送到此 URL。页面只显示其主机。',
    'Token set': '已设置令牌',
    'Headers {names}': '请求头 {names}',
    'No credential': '无凭据',
    'Could not list the tools.': '无法列出工具。',
    '1 tool': '1 个工具',
    '{count} tools': '{count} 个工具',
    'Rotate the credential of {name}': '轮换 {name} 的凭据',
    'The new values replace every stored one, and Dagu lists the server’s tools with them.':
      '新值将替换所有已存储的值，Dagu 会用它们列出服务器的工具。',
    'Could not rotate the credential.': '无法轮换凭据。',
    'Rotate credentials': '轮换凭据',
    'Credential rejected': '凭据被拒绝',
    'Remove {name}? Its credential and tool list are deleted, and DAGs that name it fail when they start.':
      '移除 {name}？其凭据和工具列表将被删除，引用它的 DAG 将在启动时失败。',
    'Two headers have the name {name}. Header names ignore case.':
      '有两个请求头名为 {name}。请求头名称不区分大小写。',
    'New MCP server URL': '新的 MCP 服务器 URL',
    'The connection holds no URL that Dagu can read. Enter the server’s URL again.':
      '此连接没有 Dagu 可读取的 URL。请重新输入服务器的 URL。',
    'Optional. Leave it empty to keep the URL of {host}.':
      '可选。留空则保留 {host} 的 URL。',
  },
  ja: {
    'Accounts that DAGs in this workspace use by name. Dagu keeps and refreshes their tokens.':
      'このワークスペースの DAG が名前で使うアカウントです。トークンは Dagu が保管し、更新します。',
    Account: 'アカウント',
    'Loading connections…': '接続を読み込んでいます…',
    'No connections in this workspace.':
      'このワークスペースに接続はありません。',
    'No connections in this namespace.': 'この名前空間に接続はありません。',
    'Accounts that DAGs in this namespace use by name. Dagu keeps and refreshes their tokens.':
      'この名前空間の DAG が名前で使うアカウントです。トークンは Dagu が保管し、更新します。',
    'Loading tools…': 'ツールを読み込んでいます…',
    'This connection has no MCP services.':
      'この接続には MCP サービスがありません。',
    'Listed {time}': '{time} に取得',
    'The service lists no tools.': 'このサービスにはツールがありません。',
    'Read only': '読み取り専用',
    'Connection not found': '接続が見つかりません',
    'No connection {name} in workspace {workspace}.':
      'ワークスペース {workspace} に接続 {name} はありません。',
    'No connection {name} in this namespace.':
      'この名前空間に接続 {name} はありません。',
    'Back to connections': '接続一覧に戻る',
    "Couldn't load the connection.": '接続を読み込めませんでした。',
    'The test failed.': 'テストに失敗しました。',
    'Could not remove the connection.': '接続を削除できませんでした。',
    Connect: '接続',
    Reconnect: '再接続',
    'Test results': 'テスト結果',
    'Last refreshed': '最終更新',
    'Sign-in ends': 'サインインの期限',
    'Read and write': '読み取りと書き込み',
    Read: '読み取り',
    'Not granted. Reconnect to ask for the missing scopes:':
      '許可されていません。再接続して不足しているスコープを要求してください:',
    'Granted scopes': '許可されたスコープ',
    'Remove connection': '接続を削除',
    'Remove {name}? Its tokens and tool lists are deleted, and DAGs that name it fail when they start.':
      '{name} を削除しますか？トークンとツール一覧が削除され、この接続を指定する DAG は開始時に失敗します。',
    'Dagu also revokes its sign-in at Google, so connections on other servers that use a client of the same Google Cloud project may lose access.':
      'Dagu は Google でのサインインも取り消すため、同じ Google Cloud プロジェクトのクライアントを使う他のサーバーの接続がアクセスを失うことがあります。',
    'Dagu also revokes its sign-in at the provider, so connections on other servers that use the same client may lose access.':
      'Dagu はプロバイダーでのサインインも取り消すため、同じクライアントを使う他のサーバーの接続がアクセスを失うことがあります。',
    'Copy {name}': '{name}をコピー',
    'Start from a template': 'テンプレートから始める',
    'Create DAG': 'DAG を作成',
    'Could not create the DAG.': 'DAG を作成できませんでした。',
    'Connections are kept on each server': '接続は各サーバーに保存されます',
    'Remote nodes do not serve their connections. Select the local server to see its connections.':
      'リモートノードは接続を提供しません。接続を見るにはローカルサーバーを選択してください。',
    'Could not start signing in.': 'サインインを開始できませんでした。',
    'Could not sign in.': 'サインインできませんでした。',
    'Could not confirm.': '確認できませんでした。',
    'Connect {name}': '{name} を接続',
    'Reconnect {name}': '{name} を再接続',
    'The live tokens stay in use until you confirm the account that signed in.':
      'サインインしたアカウントを確認するまで、現在のトークンが使われ続けます。',
    '{name} is connected.': '{name} を接続しました。',
    'Signing in failed: {reason}': 'サインインに失敗しました: {reason}',
    "This server has no public URL, so a web client can't receive the sign-in. Set public_url, or use an app with a desktop client.":
      'このサーバーには公開 URL がないため、ウェブクライアントはサインインを受け取れません。public_url を設定するか、デスクトップクライアントのアプリを使ってください。',
    'After you consent, the popup ends on a page that fails to load. Copy that page’s address from the popup and paste it here.':
      '同意すると、ポップアップは読み込めないページで止まります。そのページのアドレスをポップアップからコピーして、ここに貼り付けてください。',
    'Redirect URI to register in the client':
      'クライアントに登録するリダイレクト URI',
    'Client ID, which a Workspace admin may have to trust':
      'クライアント ID（Workspace 管理者による信頼の設定が必要な場合があります）',
    'Address the popup ended on': 'ポップアップが最後に表示したアドレス',
    'Confirm account': 'アカウントを確認',
    Continue: '続行',
    'Open sign-in': 'サインインを開く',
    'The browser blocked the popup. Open the sign-in page instead.':
      'ブラウザーがポップアップをブロックしました。代わりにサインインページを開いてください。',
    'Waiting for consent in the popup…': 'ポップアップでの同意を待っています…',
    'Open sign-in page': 'サインインページを開く',
    'Copy sign-in link': 'サインインリンクをコピー',
    'The account’s owner may sign in from their own browser with the copied link. The session ends at {time}.':
      'アカウントの所有者は、コピーしたリンクから自分のブラウザーでサインインできます。セッションは {time} に終了します。',
    'The session ends at {time}.': 'セッションは {time} に終了します。',
    'Signed in as': 'サインインしたアカウント',
    'This is not {account}, the account the connection holds now. Confirming replaces it.':
      'これは接続が現在使っているアカウント {account} ではありません。確認すると置き換わります。',
    'Other connections in this workspace already hold this account through the same client: {names}.':
      'このワークスペースの他の接続が、同じクライアントでこのアカウントを使っています: {names}。',
    'The sign-in ends {date}.': 'サインインは {date} に期限切れになります。',
    'Service checks': 'サービスのチェック',
    'Needs reconnect': '再接続が必要',
    Broken: '破損',
    'Other automation and mail': 'その他の自動化とメール',
    'Steps call Google’s REST APIs with http.request, such as the Gmail API to read and send mail.':
      'ステップは http.request で Google の REST API を呼び出します。たとえば Gmail API でメールを読み書きします。',
    'Use only lowercase letters, digits, and hyphens, and start with a letter or digit.':
      '小文字・数字・ハイフンだけを使い、英字か数字で始めてください。',
    'This workspace already has a connection named {name}.':
      'このワークスペースには {name} という接続がすでにあります。',
    'Open it': '開く',
    'This server has no public URL, so it cannot sign in through a web client. Create a Desktop app client and upload its JSON instead.':
      'このサーバーには公開 URL がないため、ウェブクライアントではサインインできません。代わりにデスクトップ アプリのクライアントを作成し、その JSON をアップロードしてください。',
    'This server cannot sign in through a desktop client.':
      'このサーバーはデスクトップ クライアントではサインインできません。',
    'The app was registered, but this server cannot sign in with it.':
      'アプリは登録されましたが、このサーバーはそのアプリでサインインできません。',
    'Could not create the connection.': '接続を作成できませんでした。',
    'Connect Google Workspace': 'Google Workspace を接続',
    'The connection belongs to workspace {workspace}.':
      'この接続はワークスペース {workspace} に属します。',
    'The connection belongs to namespace {namespace}.':
      'この接続は名前空間 {namespace} に属します。',
    'Create and sign in': '作成してサインイン',
    'Gmail, Calendar, Drive, Docs, and more.':
      'Gmail、Calendar、Drive、Docs など。',
    'Not available yet.': 'まだ利用できません。',
    'Needs permission to change DAGs.': 'DAG を変更する権限が必要です。',
    'DAGs name the connection with this. Up to 63 lowercase letters, digits, and hyphens, starting with a letter or digit.':
      'DAG はこの名前で接続を指定します。小文字・数字・ハイフンで 63 文字まで、先頭は英字か数字です。',
    'Access for {service}': '{service} のアクセス',
    'Preview services work only for accounts in Google’s Workspace Developer Preview program.':
      'プレビューのサービスは、Google の Workspace Developer Preview プログラムに参加しているアカウントでのみ使えます。',
    'Scopes to ask for': '要求するスコープ',
    'AI agents': 'AI エージェント',
    'Steps call Google’s MCP servers with mcp.call, and AI steps use their tools.':
      'ステップは mcp.call で Google の MCP サーバーを呼び出し、AI ステップはそのツールを使います。',
    'Who will use this connection?': 'この接続を使うのは？',
    'Google requires separate OAuth clients for AI agents and for other automation, so each connection uses one kind. For both, add two connections.':
      'Google では AI エージェントとその他の自動化に別々の OAuth クライアントが必要なため、1 つの接続はどちらか一方を使います。両方使う場合は接続を 2 つ追加してください。',
    'OAuth app': 'OAuth アプリ',
    'No Google app for AI agents fits this server yet.':
      'このサーバーに合う AI エージェント用の Google アプリはまだありません。',
    'No Google app for other automation fits this server yet.':
      'このサーバーに合うその他の自動化用の Google アプリはまだありません。',
    'Register another app': '別のアプリを登録',
    'DAGs that run on this server, rather than on a worker, run as Dagu’s user, so their authors can read this connection’s tokens.':
      'ワーカーではなくこのサーバーで動く DAG は Dagu のユーザーとして実行されるため、その作成者はこの接続のトークンを読めます。',
    'Ask an admin to register a Google OAuth app with:':
      '管理者に、次の設定の Google OAuth アプリの登録を依頼してください:',
    'Client type: Web application':
      'クライアントの種類: ウェブ アプリケーション',
    'Client type: Desktop app': 'クライアントの種類: デスクトップ アプリ',
    '“Use this client for an AI-powered agent” ticked':
      '「Use this client for an AI-powered agent」をオン',
    '“Use this client for an AI-powered agent” not ticked':
      '「Use this client for an AI-powered agent」をオフ',
    'Could not register the app.': 'アプリを登録できませんでした。',
    'Enable the APIs': 'API を有効にする',
    'Enable APIs in Google Cloud': 'Google Cloud で API を有効にする',
    'The chosen services need no API.':
      '選んだサービスに有効にする API はありません。',
    'Set up the consent screen': '同意画面を設定する',
    'Open the consent screen': '同意画面を開く',
    'An app in Testing status accepts only its test users, and their sign-ins end after seven days. Publish the app to Production, or make it Internal in a Workspace organization, to avoid both.':
      'Testing 状態のアプリはテストユーザーしか受け付けず、サインインは 7 日で期限切れになります。アプリを Production に公開するか、Workspace 組織で Internal にすると、どちらも避けられます。',
    'An app that Google has not verified shows “Google hasn’t verified this app” at sign-in. That is expected for your own app.':
      'Google が確認していないアプリでは、サインイン時に「Google hasn’t verified this app」と表示されます。自分のアプリでは想定どおりです。',
    'Create the OAuth client': 'OAuth クライアントを作成する',
    'Open Google Cloud clients': 'Google Cloud のクライアントを開く',
    'Choose the application type Web application.':
      'アプリケーションの種類で「ウェブ アプリケーション」を選びます。',
    'Choose the application type Desktop app. This server has no public URL, so the sign-in ends on a page whose address you paste back.':
      'アプリケーションの種類で「デスクトップ アプリ」を選びます。このサーバーには公開 URL がないため、サインインはあるページで止まり、そのアドレスを貼り付けて戻します。',
    'Tick “Use this client for an AI-powered agent”.':
      '「Use this client for an AI-powered agent」をオンにします。',
    'Upload the client JSON': 'クライアント JSON をアップロードする',
    'App name': 'アプリ名',
    'Client JSON file': 'クライアント JSON ファイル',
    'Register app': 'アプリを登録',
    'Sign-in ends {when}': 'サインインの期限: {when}',
    'Sign-in ended {when}': 'サインインの期限切れ: {when}',
    '({when})': '（{when}）',
    'Try it': '試す',
    'Copy as step': 'ステップとしてコピー',
    'Calling {tool}…': '{tool} を呼び出しています…',
    'Call again': 'もう一度呼び出す',
    'Call {tool}?': '{tool} を呼び出しますか？',
    Call: '呼び出す',
    '{tool} is not marked read-only, so the call may change data in the connected account.':
      '{tool} は読み取り専用として示されていないため、呼び出すと接続先アカウントのデータが変更される可能性があります。',
    'This server no longer holds the call. It ended, or another server holds it.':
      'このサーバーはもうこの呼び出しを保持していません。呼び出しが終了したか、別のサーバーが保持しています。',
    'The call failed.': '呼び出しに失敗しました。',
    'Confirmation request': '確認リクエスト',
    'The MCP server asks to confirm the action:':
      'MCP サーバーが操作の確認を求めています:',
    'Answer by {time}.': '{time} までに回答してください。',
    Decline: '拒否',
    Accept: '承認',
    'The tool reported an error.': 'ツールがエラーを報告しました。',
    'The server did not answer in time.':
      'サーバーが時間内に応答しませんでした。',
    'The call has ended.': '呼び出しは終了しました。',
    'Custom OAuth2': 'カスタム OAuth2',
    'Any OAuth 2.0 server, by its endpoints, scopes, and hosts.':
      '任意の OAuth 2.0 サーバー。エンドポイント、スコープ、ホストで指定します。',
    'Connect an OAuth2 server': 'OAuth2 サーバーに接続',
    'No OAuth2 app fits this server yet.':
      'このサーバーに合う OAuth2 アプリはまだありません。',
    'Client secret set': 'クライアント シークレット設定済み',
    'Ask an admin to register an OAuth2 app with the server’s authorization and token URLs, and:':
      'サーバーの認可 URL とトークン URL を指定し、次の条件で OAuth2 アプリを登録するよう管理者に依頼してください:',
    'Register an OAuth2 app': 'OAuth2 アプリを登録',
    'Authorization URL': '認可 URL',
    'Token URL': 'トークン URL',
    'Revocation URL': '失効 URL',
    'Device authorization URL': 'デバイス認可 URL',
    'Needed to sign in an account. Leave it empty for an app used only with client credentials.':
      'アカウントのサインインに必要です。クライアント資格情報だけで使うアプリでは空のままにします。',
    'Optional. Where a removed connection’s refresh token is revoked. Without it, Dagu revokes nothing.':
      '任意。削除した接続のリフレッシュ トークンを失効させる場所です。指定しない場合、Dagu は何も失効させません。',
    'Needed for a public client, which signs in with a code. Optional otherwise.':
      'パブリッククライアントでは必須です。コードでサインインします。それ以外では任意です。',
    'Enter a full URL, such as https://auth.example.com/token.':
      'https://auth.example.com/token のような完全な URL を入力してください。',
    'The URL names no host.': 'URL にホストがありません。',
    'The URL holds a user name or password. Remove it.':
      'URL にユーザー名かパスワードが含まれています。削除してください。',
    'The URL has a fragment (#). Remove it.':
      'URL にフラグメント (#) があります。削除してください。',
    'The URL holds a credential in its query. Remove it, and give the client secret in its own field.':
      'URL のクエリに資格情報が含まれています。削除し、クライアント シークレットは専用の欄に入力してください。',
    'Use HTTPS. Plain HTTP works only to a loopback address, such as http://127.0.0.1.':
      'HTTPS を使ってください。プレーンな HTTP はループバック アドレス (http://127.0.0.1 など) にのみ使えます。',
    'Client secret': 'クライアント シークレット',
    'Optional. Leave it empty for a client without a secret, such as a desktop app that uses PKCE. Dagu stores the secret encrypted and never shows it again.':
      '任意。PKCE を使うデスクトップアプリなど、シークレットのないクライアントでは空のままにします。Dagu はシークレットを暗号化して保存し、再び表示することはありません。',
    'Client type': 'クライアントの種類',
    'Web application': 'Web アプリケーション',
    'Desktop app': 'デスクトップ アプリ',
    'Use PKCE': 'PKCE を使う',
    'Turn it off only for a server that rejects PKCE.':
      'PKCE を拒否するサーバーの場合にのみオフにします。',
    'How the client sends its secret': 'クライアントがシークレットを送る方法',
    'HTTP Basic (client_secret_basic)': 'HTTP Basic (client_secret_basic)',
    'In the form (client_secret_post)': 'フォーム内 (client_secret_post)',
    'Authorization parameters': '認可パラメーター',
    'Write one key=value per line, each key once.':
      '1 行に 1 つずつ key=value の形で入力してください。同じ key は 1 回だけです。',
    'Optional. Parameters that the sign-in URL carries, such as access_type=offline. For accounts.google.com, Dagu sends access_type=offline and prompt=consent unless you set them.':
      '任意。サインイン URL に付けるパラメーターです (例: access_type=offline)。accounts.google.com の場合、指定がなければ Dagu は access_type=offline と prompt=consent を送ります。',
    'Sign in an account': 'アカウントでサインイン',
    'Steps act as the account that signs in.':
      'ステップはサインインしたアカウントとして動作します。',
    'The app names no authorization URL, or this server cannot receive its sign-in.':
      'このアプリには認可 URL がないか、このサーバーがそのサインインを受け取れません。',
    'Client credentials': 'クライアント資格情報',
    'The connection acts as the OAuth app itself, with no account to sign in. Dagu fetches the client’s own token now and again when it expires. Only an admin adds or changes such a connection.':
      '接続は OAuth アプリ自身として動作し、サインインするアカウントはありません。Dagu はクライアント自身のトークンを今取得し、期限切れのたびに再取得します。このような接続を追加・変更できるのは管理者だけです。',
    'The app has no client secret, which this grant needs.':
      'このアプリにはこのグラントに必要なクライアント シークレットがありません。',
    Scopes: 'スコープ',
    'Not a scope: {scopes}. A scope is one word of printable ASCII, without quotes or backslashes.':
      'スコープではありません: {scopes}。スコープは印字可能な ASCII からなる 1 語で、引用符とバックスラッシュは使えません。',
    'Separate scopes with spaces. Add openid to show the account that signed in.':
      'スコープはスペースで区切ります。サインインしたアカウントを表示するには openid を追加します。',
    'Bound hosts': 'バインド ホスト',
    'Not a host: {hosts}. Give a hostname or host:port, without a scheme, path, or wildcard.':
      'ホストではありません: {hosts}。ホスト名か host:port を、スキーム、パス、ワイルドカードなしで指定してください。',
    'The hosts that may receive the token, separated by spaces or commas. Dagu sends it to no other host.':
      'トークンを受け取れるホストです。スペースかカンマで区切ります。Dagu はほかのホストにトークンを送りません。',
    Grant: 'グラント',
    'Could not change the connection.': '接続を変更できませんでした。',
    'Edit scopes and hosts': 'スコープとホストを編集',
    'Reconnect to ask for the new scopes.':
      '新しいスコープを要求するには再接続してください。',
    'Saving new scopes fetches a token for them at once.':
      '新しいスコープを保存すると、そのスコープのトークンをすぐに取得します。',
    'The token keeps its scopes until the next reconnect asks for the new ones.':
      'トークンのスコープは、次の再接続で新しいスコープを要求するまで変わりません。',
    'Could not fetch a token.': 'トークンを取得できませんでした。',
    'An app needs an authorization URL this server can sign in through, or a client secret for client credentials.':
      'アプリには、このサーバーがサインインに使える認可 URL か、クライアント資格情報用のクライアント シークレットが必要です。',
    'A comma does not separate scopes: {scopes}. Separate scopes with spaces.':
      'カンマではスコープを区切れません: {scopes}。スコープはスペースで区切ってください。',
    'Any MCP server': '任意の MCP サーバー',
    'Any remote MCP server, by its URL, with a sign-in, a token, or headers.':
      '任意のリモート MCP サーバー。URL で指定し、サインイン、トークン、ヘッダーのいずれかを使います。',
    'Connect an MCP server': 'MCP サーバーに接続',
    'Try again with DCR': 'DCR で再試行',
    'Enter a full URL, such as https://mcp.example.com/mcp.':
      'https://mcp.example.com/mcp のような完全な URL を入力してください。',
    'The URL holds a credential in its query. Remove it.':
      'URL のクエリに認証情報が含まれています。削除してください。',
    'Use HTTPS. Dagu sends the connection’s token only over HTTPS.':
      'HTTPS を使ってください。Dagu は接続のトークンを HTTPS でのみ送信します。',
    Automatic: '自動',
    'CIMD when the authorization server takes it and this server has a public HTTPS URL, else DCR.':
      '認可サーバーが CIMD を受け付け、このサーバーに公開 HTTPS URL があれば CIMD、それ以外は DCR を使います。',
    'Client ID Metadata Document (CIMD)':
      'クライアント ID メタデータ ドキュメント (CIMD)',
    'The authorization server fetches this server’s client metadata from its public URL, which must be reachable from the internet.':
      '認可サーバーはこのサーバーの公開 URL からクライアント メタデータを取得するため、その URL にインターネットから到達できる必要があります。',
    'Dynamic client registration (DCR)': '動的クライアント登録 (DCR)',
    'Dagu registers a client for this connection alone, and deletes it with the connection.':
      'Dagu はこの接続専用のクライアントを登録し、接続とともに削除します。',
    'An MCP app an admin added': '管理者が追加した MCP アプリ',
    'For an authorization server that takes neither. Dagu skips discovery and signs in through the app.':
      'どちらも受け付けない認可サーバー向けです。Dagu は検出を行わず、アプリを通じてサインインします。',
    'MCP server URL': 'MCP サーバー URL',
    'Dagu reads the server’s authorization metadata when the connection is created, and sends its token only to this URL.':
      'Dagu は接続の作成時にサーバーの認可メタデータを読み取り、トークンをこの URL にのみ送信します。',
    'Advanced settings': '詳細設定',
    'OAuth client': 'OAuth クライアント',
    'No MCP app fits this server yet.':
      'このサーバーに合う MCP アプリはまだありません。',
    'Separate scopes with spaces. The app skips discovery, so give the scopes the server needs.':
      'スコープはスペースで区切ってください。アプリは検出を行わないため、サーバーが必要とするスコープを指定してください。',
    'Optional. Separate scopes with spaces. Leave it empty to ask for the scopes the server names.':
      '任意。スコープはスペースで区切ってください。空欄の場合、サーバーが示すスコープを要求します。',
    'Could not add the connection again.': '接続を再追加できませんでした。',
    'The authorization server refused this server’s Client ID Metadata Document. Add {name} again with a client that Dagu registers for it alone (DCR).':
      '認可サーバーがこのサーバーのクライアント ID メタデータ ドキュメントを拒否しました。Dagu が専用に登録するクライアント (DCR) で {name} を再追加してください。',
    '{name} was removed, but adding it again failed: {reason}':
      '{name} は削除されましたが、再追加に失敗しました: {reason}',
    'Add again with DCR': 'DCR で再追加',
    'MCP server': 'MCP サーバー',
    'Notification connection': '通知の接続',
    'Email notifications sign in through this connection. It belongs to no workspace, and no DAG can name it.':
      'メール通知はこの接続でサインインします。どのワークスペースにも属さず、DAG から名前で指定することはできません。',
    'No notification connection yet. Create one on an oauth2 app whose bound hosts include the SMTP host.':
      '通知の接続はまだありません。SMTP ホストをバインド先ホストに含む oauth2 アプリで作成してください。',
    'No oauth2 app yet. An admin adds one on the Connections page.':
      'oauth2 アプリはまだありません。管理者が接続ページで追加します。',
    'Remove notification connection': '通知の接続を削除',
    'Remove the notification connection? Its tokens are deleted, and email notifications that sign in through it fail until one is connected again.':
      '通知の接続を削除しますか？トークンは削除され、この接続でサインインするメール通知は、再び接続されるまで失敗します。',
    "Couldn't load the OAuth apps.": 'OAuth アプリを読み込めませんでした。',
    'Choose an app': 'アプリを選択',
    'The notification connection needs reconnecting.':
      '通知の接続は再接続が必要です。',
    'The notification connection’s sign-in ends within two days or has ended.':
      '通知の接続のサインインは 2 日以内に終了するか、すでに終了しています。',
    'Public client (device code)': 'パブリッククライアント（デバイスコード）',
    'A public client needs a device authorization URL, where an account signs in with a code.':
      'パブリッククライアントには、アカウントがコードでサインインするデバイス認可 URL が必要です。',
    'Sign in with a code': 'コードでサインイン',
    'Steps act as the account that signs in by entering a code on any device.':
      'ステップは、任意のデバイスでコードを入力してサインインしたアカウントとして動作します。',
    'The app is not a public client with a device authorization URL.':
      'このアプリは、デバイス認可 URL を持つパブリッククライアントではありません。',
    'Too many sign-ins with a code are waiting on this server. Try again once one ends.':
      'このサーバーで待機中のコードによるサインインが多すぎます。いずれかが終了してから再試行してください。',
    'Get a sign-in code': 'サインインコードを取得',
    'Waiting for the code to be entered on any device…':
      '任意のデバイスでコードが入力されるのを待っています…',
    'Code to enter': '入力するコード',
    'Where to enter the code': 'コードを入力する場所',
    'The sign-in was denied.': 'サインインが拒否されました。',
    'The code expired before anyone entered it. Try again for a new code.':
      'コードは入力される前に期限切れになりました。再試行して新しいコードを取得してください。',
    Preset: 'プリセット',
    'Pick a provider': 'プロバイダーを選択',
    'The preset fills the protocols, base URLs, and auth forms. custom serves any provider.':
      'プリセットがプロトコル、ベース URL、認証方式を入力します。custom は任意のプロバイダーに使えます。',
    Protocols: 'プロトコル',
    Protocol: 'プロトコル',
    'Base URL of {protocol}': '{protocol} のベース URL',
    'Auth of {protocol}': '{protocol} の認証方式',
    'Models URL': 'モデル一覧 URL',
    'Optional. Dagu reads the model list here with the key and auth of the protocol you pick. Without one, the connection has no model list.':
      '任意。Dagu は選んだプロトコルのキーと認証方式でここからモデル一覧を読み取ります。指定しない場合、接続にモデル一覧はありません。',
    'Protocol of the models URL': 'モデル一覧 URL のプロトコル',
    'Own key': '自分のキー',
    'Dagu keeps the key encrypted and never shows it again.':
      'Dagu はキーを暗号化して保存し、二度と表示しません。',
    'No key': 'キーなし',
    'For a local model that takes no key.':
      'キーを使わないローカルモデル向けです。',
    'A URL uses http, so the key crosses the network unencrypted. Use http only on a network you trust.':
      'http の URL があるため、キーは暗号化されずにネットワークを通ります。http は信頼できるネットワークでのみ使ってください。',
    'No key set': 'キー未設定',
    'Key set {time}': 'キー設定日時 {time}',
    'Key set': 'キー設定済み',
    'Could not read the models.': 'モデルを読み取れませんでした。',
    'Model API': 'モデル API',
    'Allowed models': '許可するモデル',
    'Every model': 'すべてのモデル',
    'Works with': '対応',
    Models: 'モデル',
    'No models URL, so Dagu reads no model list.':
      'モデル一覧 URL がないため、Dagu はモデル一覧を読み取りません。',
    'Could not read the model list.': 'モデル一覧を読み取れませんでした。',
    '{count} model, read {time}': '{count} 個のモデル、{time} に読み取り',
    '{count} models, read {time}': '{count} 個のモデル、{time} に読み取り',
    'Not read yet.': 'まだ読み取っていません。',
    'The provider lists more than Dagu keeps.':
      'プロバイダーの一覧は Dagu が保持する数を超えています。',
    'The last read failed {time}. {error}':
      '{time} の前回の読み取りに失敗しました。{error}',
    'Could not rotate the key.': 'キーをローテーションできませんでした。',
    'Rotate the key of {name}': '{name} のキーをローテーション',
    'The new key replaces the stored one, and the next request of each step sends it.':
      '新しいキーは保存済みのキーを置き換え、各ステップの次のリクエストから送信されます。',
    'Rotate key': 'キーをローテーション',
    'Connect a model API': 'モデル API に接続',
    'Anthropic, OpenAI, a local model, and more, by API key.':
      'Anthropic、OpenAI、ローカルモデルなどを API キーで接続します。',
    'Remove {name}? Its key and model list are deleted, and DAGs that name it fail when they start.':
      '{name} を削除しますか？キーとモデル一覧が削除され、この接続を指定する DAG は開始時に失敗します。',
    'Key rejected': 'キーが拒否されました',
    'Works with {consumers}': '{consumers} で使用可能',
    'Pick the protocol that reads the models URL.':
      'モデル一覧 URL を読み取るプロトコルを選んでください。',
    'Shared key': '共有キー',
    'One key that several namespaces or workspaces use: each one you share it with gets a connection of this name.':
      '複数の名前空間やワークスペースで使う 1 つのキーです。共有先ごとに同じ名前の接続ができます。',
    'Shared key {name}': '共有キー {name}',
    'Remove {name}? DAGs that name it fail when they start. The shared key {key} and its other connections stay.':
      '{name} を削除しますか？この接続を指定する DAG は開始時に失敗します。共有キー {key} とその他の接続は残ります。',
    'Could not share the key.': 'キーを共有できませんでした。',
    'Share with': '共有先',
    'All namespaces, and each namespace created later':
      'すべての名前空間（今後作成されるものを含む）',
    'Each namespace gets a connection of the key’s name. A namespace that has a connection of that name refuses the share.':
      '各名前空間にキーと同じ名前の接続ができます。その名前の接続を持つ名前空間は共有を拒否します。',
    'Each workspace gets a connection of the key’s name. A workspace that has a connection of that name refuses the share.':
      '各ワークスペースにキーと同じ名前の接続ができます。その名前の接続を持つワークスペースは共有を拒否します。',
    'Shared keys': '共有キー',
    'Model API keys of this server that an admin shares. Only admins see them.':
      '管理者が共有する、このサーバーのモデル API キーです。管理者にのみ表示されます。',
    'Could not delete the shared key.': '共有キーを削除できませんでした。',
    'Every connection of this name that Share created uses this key.':
      'Share が作成したこの名前の接続はすべてこのキーを使います。',
    'Shared with': '共有先',
    'Could not read where the key is shared.':
      'キーの共有先を読み取れませんでした。',
    'Not shared yet.': 'まだ共有されていません。',
    Share: '共有',
    'Delete shared key': '共有キーを削除',
    'Delete {name}? Dagu refuses while a namespace has a connection on it; remove those connections first.':
      '{name} を削除しますか？名前空間にこのキーの接続がある間は拒否されます。先にそれらの接続を削除してください。',
    'Delete {name}? Dagu refuses while a workspace has a connection on it; remove those connections first.':
      '{name} を削除しますか？ワークスペースにこのキーの接続がある間は拒否されます。先にそれらの接続を削除してください。',
    'Could not create the shared key.': '共有キーを作成できませんでした。',
    'Dagu created the shared key {name}. Pick where to share it, or close and share it later from Shared keys.':
      '共有キー {name} を作成しました。共有先を選ぶか、閉じて後で「共有キー」から共有してください。',
    'Create and share': '作成して共有',
    'A namespace already has a connection on this key, so Share picks namespaces one by one.':
      'このキーの接続を持つ名前空間があるため、共有先は名前空間を個別に選びます。',
    'A workspace with uppercase letters cannot hold connections, since DAG workspace labels are lowercased.':
      '大文字を含むワークスペースは接続を持てません。DAG のワークスペースラベルは小文字になるためです。',
    'Each namespace created later': '今後作成される各名前空間',
    'Sign in': 'サインイン',
    'Sign in with OAuth, for a server that follows the MCP specification for sign-in.':
      'OAuth でサインインします。MCP 認可仕様に従うサーバー向けです。',
    'A token that Dagu sends as authorization: Bearer.':
      'Dagu が authorization: Bearer として送るトークン。',
    Headers: 'ヘッダー',
    'Fixed headers, such as an API key header.':
      'API キーのヘッダーなどの固定ヘッダー。',
    'No credential, for a server that needs none.':
      '認証情報なし。認証情報が不要なサーバー向けです。',
    Credential: '認証情報',
    'Name of header {number}': 'ヘッダー {number} の名前',
    'Value of header {number}': 'ヘッダー {number} の値',
    'Remove header {number}': 'ヘッダー {number} を削除',
    'A header name starts with a letter, and has up to 64 letters, digits, and hyphens.':
      'ヘッダー名は英字で始まり、英数字とハイフンで最大 64 文字です。',
    'Add header': 'ヘッダーを追加',
    'At most {limit} headers. Dagu never shows a value again.':
      'ヘッダーは最大 {limit} 個です。Dagu が値を再び表示することはありません。',
    'Dagu lists the server’s tools when the connection is created, and sends the credential only to this URL. Pages show only its host.':
      '接続の作成時に Dagu はサーバーのツールを一覧し、認証情報はこの URL にだけ送ります。ページにはホストだけが表示されます。',
    'Token set': 'トークン設定済み',
    'Headers {names}': 'ヘッダー {names}',
    'No credential': '認証情報なし',
    'Could not list the tools.': 'ツールを一覧できませんでした。',
    '1 tool': 'ツール 1 個',
    '{count} tools': 'ツール {count} 個',
    'Rotate the credential of {name}': '{name} の認証情報をローテーション',
    'The new values replace every stored one, and Dagu lists the server’s tools with them.':
      '新しい値が保存済みの値をすべて置き換え、Dagu はそれを使ってサーバーのツールを一覧します。',
    'Could not rotate the credential.':
      '認証情報をローテーションできませんでした。',
    'Rotate credentials': '認証情報をローテーション',
    'Credential rejected': '認証情報が拒否されました',
    'Remove {name}? Its credential and tool list are deleted, and DAGs that name it fail when they start.':
      '{name} を削除しますか？認証情報とツール一覧が削除され、これを指定する DAG は開始時に失敗します。',
    'Two headers have the name {name}. Header names ignore case.':
      '2 つのヘッダーが {name} という名前です。ヘッダー名は大文字と小文字を区別しません。',
    'New MCP server URL': '新しい MCP サーバー URL',
    'The connection holds no URL that Dagu can read. Enter the server’s URL again.':
      'この接続には Dagu が読み取れる URL がありません。サーバーの URL を再入力してください。',
    'Optional. Leave it empty to keep the URL of {host}.':
      '任意。空欄のままにすると {host} の URL を維持します。',
  },
  de: {
    'Accounts that DAGs in this workspace use by name. Dagu keeps and refreshes their tokens.':
      'Konten, die DAGs in diesem Arbeitsbereich per Namen nutzen. Dagu speichert und erneuert ihre Tokens.',
    Account: 'Konto',
    'Loading connections…': 'Verbindungen werden geladen…',
    'No connections in this workspace.':
      'Keine Verbindungen in diesem Arbeitsbereich.',
    'No connections in this namespace.':
      'Keine Verbindungen in diesem Namespace.',
    'Accounts that DAGs in this namespace use by name. Dagu keeps and refreshes their tokens.':
      'Konten, die DAGs in diesem Namespace per Namen nutzen. Dagu speichert und erneuert ihre Tokens.',
    'Loading tools…': 'Tools werden geladen…',
    'This connection has no MCP services.':
      'Diese Verbindung hat keine MCP-Dienste.',
    'Listed {time}': 'Abgerufen {time}',
    'The service lists no tools.': 'Der Dienst bietet keine Tools an.',
    'Read only': 'Nur lesen',
    'Connection not found': 'Verbindung nicht gefunden',
    'No connection {name} in workspace {workspace}.':
      'Keine Verbindung {name} im Arbeitsbereich {workspace}.',
    'No connection {name} in this namespace.':
      'Keine Verbindung {name} in diesem Namespace.',
    'Back to connections': 'Zurück zu den Verbindungen',
    "Couldn't load the connection.":
      'Die Verbindung konnte nicht geladen werden.',
    'The test failed.': 'Der Test ist fehlgeschlagen.',
    'Could not remove the connection.':
      'Die Verbindung konnte nicht entfernt werden.',
    Connect: 'Verbinden',
    Reconnect: 'Neu verbinden',
    'Test results': 'Testergebnisse',
    'Last refreshed': 'Zuletzt erneuert',
    'Sign-in ends': 'Anmeldung endet',
    'Read and write': 'Lesen und schreiben',
    Read: 'Lesen',
    'Not granted. Reconnect to ask for the missing scopes:':
      'Nicht gewährt. Neu verbinden, um die fehlenden Scopes anzufordern:',
    'Granted scopes': 'Gewährte Scopes',
    'Remove connection': 'Verbindung entfernen',
    'Remove {name}? Its tokens and tool lists are deleted, and DAGs that name it fail when they start.':
      '{name} entfernen? Seine Tokens und Tool-Listen werden gelöscht, und DAGs, die es nennen, schlagen beim Start fehl.',
    'Dagu also revokes its sign-in at Google, so connections on other servers that use a client of the same Google Cloud project may lose access.':
      'Dagu widerruft auch die Anmeldung bei Google. Verbindungen auf anderen Servern, die einen Client desselben Google-Cloud-Projekts nutzen, können den Zugriff verlieren.',
    'Dagu also revokes its sign-in at the provider, so connections on other servers that use the same client may lose access.':
      'Dagu widerruft auch die Anmeldung beim Anbieter. Verbindungen auf anderen Servern, die denselben Client nutzen, können den Zugriff verlieren.',
    'Copy {name}': '{name} kopieren',
    'Start from a template': 'Mit einer Vorlage beginnen',
    'Create DAG': 'DAG erstellen',
    'Could not create the DAG.': 'Der DAG konnte nicht erstellt werden.',
    'Connections are kept on each server':
      'Verbindungen liegen auf jedem Server',
    'Remote nodes do not serve their connections. Select the local server to see its connections.':
      'Remote-Knoten stellen ihre Verbindungen nicht bereit. Wählen Sie den lokalen Server, um seine Verbindungen zu sehen.',
    'Could not start signing in.': 'Die Anmeldung konnte nicht starten.',
    'Could not sign in.': 'Die Anmeldung ist fehlgeschlagen.',
    'Could not confirm.': 'Bestätigen fehlgeschlagen.',
    'Connect {name}': '{name} verbinden',
    'Reconnect {name}': '{name} neu verbinden',
    'The live tokens stay in use until you confirm the account that signed in.':
      'Die aktuellen Tokens bleiben in Gebrauch, bis Sie das angemeldete Konto bestätigen.',
    '{name} is connected.': '{name} ist verbunden.',
    'Signing in failed: {reason}': 'Anmeldung fehlgeschlagen: {reason}',
    "This server has no public URL, so a web client can't receive the sign-in. Set public_url, or use an app with a desktop client.":
      'Dieser Server hat keine öffentliche URL, daher kann ein Web-Client die Anmeldung nicht empfangen. Setzen Sie public_url oder nutzen Sie eine App mit Desktop-Client.',
    'After you consent, the popup ends on a page that fails to load. Copy that page’s address from the popup and paste it here.':
      'Nach der Zustimmung endet das Popup auf einer Seite, die nicht lädt. Kopieren Sie deren Adresse aus dem Popup und fügen Sie sie hier ein.',
    'Redirect URI to register in the client':
      'Im Client zu registrierende Weiterleitungs-URI',
    'Client ID, which a Workspace admin may have to trust':
      'Client-ID, der ein Workspace-Admin eventuell vertrauen muss',
    'Address the popup ended on': 'Adresse, auf der das Popup endete',
    'Confirm account': 'Konto bestätigen',
    Continue: 'Weiter',
    'Open sign-in': 'Anmeldung öffnen',
    'The browser blocked the popup. Open the sign-in page instead.':
      'Der Browser hat das Popup blockiert. Öffnen Sie stattdessen die Anmeldeseite.',
    'Waiting for consent in the popup…': 'Warte auf die Zustimmung im Popup…',
    'Open sign-in page': 'Anmeldeseite öffnen',
    'Copy sign-in link': 'Anmeldelink kopieren',
    'The account’s owner may sign in from their own browser with the copied link. The session ends at {time}.':
      'Der Inhaber des Kontos kann sich mit dem kopierten Link in seinem eigenen Browser anmelden. Die Sitzung endet um {time}.',
    'The session ends at {time}.': 'Die Sitzung endet um {time}.',
    'Signed in as': 'Angemeldet als',
    'This is not {account}, the account the connection holds now. Confirming replaces it.':
      'Dies ist nicht {account}, das Konto der Verbindung. Bestätigen ersetzt es.',
    'Other connections in this workspace already hold this account through the same client: {names}.':
      'Andere Verbindungen in diesem Arbeitsbereich nutzen dieses Konto bereits über denselben Client: {names}.',
    'The sign-in ends {date}.': 'Die Anmeldung endet am {date}.',
    'Service checks': 'Dienstprüfungen',
    'Needs reconnect': 'Neu verbinden nötig',
    Broken: 'Defekt',
    'Other automation and mail': 'Andere Automatisierung und E-Mail',
    'Steps call Google’s REST APIs with http.request, such as the Gmail API to read and send mail.':
      'Schritte rufen die REST-APIs von Google mit http.request auf, etwa die Gmail-API, um E-Mails zu lesen und zu senden.',
    'Use only lowercase letters, digits, and hyphens, and start with a letter or digit.':
      'Verwenden Sie nur Kleinbuchstaben, Ziffern und Bindestriche, und beginnen Sie mit einem Buchstaben oder einer Ziffer.',
    'This workspace already has a connection named {name}.':
      'Dieser Arbeitsbereich hat bereits eine Verbindung namens {name}.',
    'Open it': 'Öffnen',
    'This server has no public URL, so it cannot sign in through a web client. Create a Desktop app client and upload its JSON instead.':
      'Dieser Server hat keine öffentliche URL und kann sich daher nicht über einen Web-Client anmelden. Erstellen Sie stattdessen einen Desktop-App-Client und laden Sie dessen JSON hoch.',
    'This server cannot sign in through a desktop client.':
      'Dieser Server kann sich nicht über einen Desktop-Client anmelden.',
    'The app was registered, but this server cannot sign in with it.':
      'Die App wurde registriert, aber dieser Server kann sich damit nicht anmelden.',
    'Could not create the connection.':
      'Die Verbindung konnte nicht erstellt werden.',
    'Connect Google Workspace': 'Google Workspace verbinden',
    'The connection belongs to workspace {workspace}.':
      'Die Verbindung gehört zum Arbeitsbereich {workspace}.',
    'The connection belongs to namespace {namespace}.':
      'Die Verbindung gehört zum Namespace {namespace}.',
    'Create and sign in': 'Erstellen und anmelden',
    'Gmail, Calendar, Drive, Docs, and more.':
      'Gmail, Calendar, Drive, Docs und mehr.',
    'Not available yet.': 'Noch nicht verfügbar.',
    'Needs permission to change DAGs.':
      'Erfordert die Berechtigung, DAGs zu ändern.',
    'DAGs name the connection with this. Up to 63 lowercase letters, digits, and hyphens, starting with a letter or digit.':
      'DAGs nennen die Verbindung mit diesem Namen. Bis zu 63 Kleinbuchstaben, Ziffern und Bindestriche, beginnend mit einem Buchstaben oder einer Ziffer.',
    'Access for {service}': 'Zugriff für {service}',
    'Preview services work only for accounts in Google’s Workspace Developer Preview program.':
      'Vorschau-Dienste funktionieren nur für Konten im Workspace Developer Preview-Programm von Google.',
    'Scopes to ask for': 'Anzufordernde Scopes',
    'AI agents': 'KI-Agenten',
    'Steps call Google’s MCP servers with mcp.call, and AI steps use their tools.':
      'Schritte rufen die MCP-Server von Google mit mcp.call auf, und KI-Schritte nutzen ihre Tools.',
    'Who will use this connection?': 'Wer nutzt diese Verbindung?',
    'Google requires separate OAuth clients for AI agents and for other automation, so each connection uses one kind. For both, add two connections.':
      'Google verlangt getrennte OAuth-Clients für KI-Agenten und für andere Automatisierung, daher nutzt jede Verbindung eine Art. Für beides fügen Sie zwei Verbindungen hinzu.',
    'OAuth app': 'OAuth-App',
    'No Google app for AI agents fits this server yet.':
      'Noch keine Google-App für KI-Agenten passt zu diesem Server.',
    'No Google app for other automation fits this server yet.':
      'Noch keine Google-App für andere Automatisierung passt zu diesem Server.',
    'Register another app': 'Weitere App registrieren',
    'DAGs that run on this server, rather than on a worker, run as Dagu’s user, so their authors can read this connection’s tokens.':
      'DAGs, die auf diesem Server statt auf einem Worker laufen, laufen als Dagus Benutzer, daher können ihre Autoren die Tokens dieser Verbindung lesen.',
    'Ask an admin to register a Google OAuth app with:':
      'Bitten Sie einen Admin, eine Google-OAuth-App zu registrieren mit:',
    'Client type: Web application': 'Client-Typ: Webanwendung',
    'Client type: Desktop app': 'Client-Typ: Desktop-App',
    '“Use this client for an AI-powered agent” ticked':
      '„Use this client for an AI-powered agent“ angehakt',
    '“Use this client for an AI-powered agent” not ticked':
      '„Use this client for an AI-powered agent“ nicht angehakt',
    'Could not register the app.': 'Die App konnte nicht registriert werden.',
    'Enable the APIs': 'APIs aktivieren',
    'Enable APIs in Google Cloud': 'APIs in Google Cloud aktivieren',
    'The chosen services need no API.':
      'Die gewählten Dienste brauchen keine API.',
    'Set up the consent screen': 'Zustimmungsbildschirm einrichten',
    'Open the consent screen': 'Zustimmungsbildschirm öffnen',
    'An app in Testing status accepts only its test users, and their sign-ins end after seven days. Publish the app to Production, or make it Internal in a Workspace organization, to avoid both.':
      'Eine App im Status Testing akzeptiert nur ihre Testnutzer, und deren Anmeldungen enden nach sieben Tagen. Veröffentlichen Sie die App in Production oder machen Sie sie in einer Workspace-Organisation Internal, um beides zu vermeiden.',
    'An app that Google has not verified shows “Google hasn’t verified this app” at sign-in. That is expected for your own app.':
      'Eine von Google nicht geprüfte App zeigt bei der Anmeldung „Google hasn’t verified this app“. Für Ihre eigene App ist das zu erwarten.',
    'Create the OAuth client': 'OAuth-Client erstellen',
    'Open Google Cloud clients': 'Google-Cloud-Clients öffnen',
    'Choose the application type Web application.':
      'Wählen Sie den Anwendungstyp Webanwendung.',
    'Choose the application type Desktop app. This server has no public URL, so the sign-in ends on a page whose address you paste back.':
      'Wählen Sie den Anwendungstyp Desktop-App. Dieser Server hat keine öffentliche URL, daher endet die Anmeldung auf einer Seite, deren Adresse Sie zurück einfügen.',
    'Tick “Use this client for an AI-powered agent”.':
      'Haken Sie „Use this client for an AI-powered agent“ an.',
    'Upload the client JSON': 'Client-JSON hochladen',
    'App name': 'App-Name',
    'Client JSON file': 'Client-JSON-Datei',
    'Register app': 'App registrieren',
    'Sign-in ends {when}': 'Anmeldung endet {when}',
    'Sign-in ended {when}': 'Anmeldung endete {when}',
    '({when})': '({when})',
    'Try it': 'Ausprobieren',
    'Copy as step': 'Als Schritt kopieren',
    'Calling {tool}…': '{tool} wird aufgerufen…',
    'Call again': 'Erneut aufrufen',
    'Call {tool}?': '{tool} aufrufen?',
    Call: 'Aufrufen',
    '{tool} is not marked read-only, so the call may change data in the connected account.':
      '{tool} ist nicht als schreibgeschützt markiert, daher kann der Aufruf Daten im verbundenen Konto ändern.',
    'This server no longer holds the call. It ended, or another server holds it.':
      'Dieser Server hält den Aufruf nicht mehr. Er ist beendet, oder ein anderer Server hält ihn.',
    'The call failed.': 'Der Aufruf ist fehlgeschlagen.',
    'Confirmation request': 'Bestätigungsanfrage',
    'The MCP server asks to confirm the action:':
      'Der MCP-Server bittet, die Aktion zu bestätigen:',
    'Answer by {time}.': 'Antworten Sie bis {time}.',
    Decline: 'Ablehnen',
    Accept: 'Annehmen',
    'The tool reported an error.': 'Das Tool hat einen Fehler gemeldet.',
    'The server did not answer in time.':
      'Der Server hat nicht rechtzeitig geantwortet.',
    'The call has ended.': 'Der Aufruf ist beendet.',
    'Custom OAuth2': 'Eigener OAuth2-Server',
    'Any OAuth 2.0 server, by its endpoints, scopes, and hosts.':
      'Jeder OAuth 2.0-Server, über seine Endpunkte, Scopes und Hosts.',
    'Connect an OAuth2 server': 'OAuth2-Server verbinden',
    'No OAuth2 app fits this server yet.':
      'Noch keine OAuth2-App passt zu diesem Server.',
    'Client secret set': 'Client-Secret gesetzt',
    'Ask an admin to register an OAuth2 app with the server’s authorization and token URLs, and:':
      'Bitten Sie einen Admin, eine OAuth2-App mit der Autorisierungs- und Token-URL des Servers zu registrieren, und mit:',
    'Register an OAuth2 app': 'OAuth2-App registrieren',
    'Authorization URL': 'Autorisierungs-URL',
    'Token URL': 'Token-URL',
    'Revocation URL': 'Widerrufs-URL',
    'Device authorization URL': 'Geräteautorisierungs-URL',
    'Needed to sign in an account. Leave it empty for an app used only with client credentials.':
      'Nötig, um ein Konto anzumelden. Leer lassen für eine App, die nur Client-Anmeldedaten nutzt.',
    'Optional. Where a removed connection’s refresh token is revoked. Without it, Dagu revokes nothing.':
      'Optional. Hier wird das Refresh-Token einer entfernten Verbindung widerrufen. Ohne sie widerruft Dagu nichts.',
    'Needed for a public client, which signs in with a code. Optional otherwise.':
      'Für einen öffentlichen Client nötig, der sich mit einem Code anmeldet. Sonst optional.',
    'Enter a full URL, such as https://auth.example.com/token.':
      'Geben Sie eine vollständige URL ein, etwa https://auth.example.com/token.',
    'The URL names no host.': 'Die URL nennt keinen Host.',
    'The URL holds a user name or password. Remove it.':
      'Die URL enthält einen Benutzernamen oder ein Passwort. Entfernen Sie es.',
    'The URL has a fragment (#). Remove it.':
      'Die URL hat ein Fragment (#). Entfernen Sie es.',
    'The URL holds a credential in its query. Remove it, and give the client secret in its own field.':
      'Die URL enthält Anmeldedaten in ihrer Query. Entfernen Sie sie und geben Sie das Client-Secret in seinem eigenen Feld an.',
    'Use HTTPS. Plain HTTP works only to a loopback address, such as http://127.0.0.1.':
      'Verwenden Sie HTTPS. Reines HTTP geht nur an eine Loopback-Adresse, etwa http://127.0.0.1.',
    'Client secret': 'Client-Secret',
    'Optional. Leave it empty for a client without a secret, such as a desktop app that uses PKCE. Dagu stores the secret encrypted and never shows it again.':
      'Optional. Für einen Client ohne Secret, etwa eine Desktop-App mit PKCE, leer lassen. Dagu speichert das Secret verschlüsselt und zeigt es nie wieder an.',
    'Client type': 'Client-Typ',
    'Web application': 'Webanwendung',
    'Desktop app': 'Desktop-App',
    'Use PKCE': 'PKCE verwenden',
    'Turn it off only for a server that rejects PKCE.':
      'Nur für einen Server ausschalten, der PKCE ablehnt.',
    'How the client sends its secret': 'Wie der Client sein Secret sendet',
    'HTTP Basic (client_secret_basic)': 'HTTP Basic (client_secret_basic)',
    'In the form (client_secret_post)': 'Im Formular (client_secret_post)',
    'Authorization parameters': 'Autorisierungsparameter',
    'Write one key=value per line, each key once.':
      'Ein key=value pro Zeile schreiben, jeden Schlüssel nur einmal.',
    'Optional. Parameters that the sign-in URL carries, such as access_type=offline. For accounts.google.com, Dagu sends access_type=offline and prompt=consent unless you set them.':
      'Optional. Parameter, die die Anmelde-URL trägt, etwa access_type=offline. Für accounts.google.com sendet Dagu access_type=offline und prompt=consent, sofern Sie sie nicht selbst setzen.',
    'Sign in an account': 'Konto anmelden',
    'Steps act as the account that signs in.':
      'Schritte handeln als das angemeldete Konto.',
    'The app names no authorization URL, or this server cannot receive its sign-in.':
      'Die App nennt keine Autorisierungs-URL, oder dieser Server kann ihre Anmeldung nicht empfangen.',
    'Client credentials': 'Client-Anmeldedaten',
    'The connection acts as the OAuth app itself, with no account to sign in. Dagu fetches the client’s own token now and again when it expires. Only an admin adds or changes such a connection.':
      'Die Verbindung handelt als die OAuth-App selbst, ohne Konto zum Anmelden. Dagu holt das eigene Token des Clients jetzt und erneut, wenn es abläuft. Nur ein Admin fügt eine solche Verbindung hinzu oder ändert sie.',
    'The app has no client secret, which this grant needs.':
      'Die App hat kein Client-Secret, das dieser Grant braucht.',
    Scopes: 'Scopes',
    'Not a scope: {scopes}. A scope is one word of printable ASCII, without quotes or backslashes.':
      'Kein Scope: {scopes}. Ein Scope ist ein Wort aus druckbarem ASCII, ohne Anführungszeichen oder Backslashes.',
    'Separate scopes with spaces. Add openid to show the account that signed in.':
      'Trennen Sie Scopes durch Leerzeichen. Fügen Sie openid hinzu, um das angemeldete Konto anzuzeigen.',
    'Bound hosts': 'Gebundene Hosts',
    'Not a host: {hosts}. Give a hostname or host:port, without a scheme, path, or wildcard.':
      'Kein Host: {hosts}. Geben Sie einen Hostnamen oder host:port an, ohne Schema, Pfad oder Platzhalter.',
    'The hosts that may receive the token, separated by spaces or commas. Dagu sends it to no other host.':
      'Die Hosts, die das Token erhalten dürfen, durch Leerzeichen oder Kommas getrennt. Dagu sendet es an keinen anderen Host.',
    Grant: 'Grant',
    'Could not change the connection.':
      'Die Verbindung konnte nicht geändert werden.',
    'Edit scopes and hosts': 'Scopes und Hosts bearbeiten',
    'Reconnect to ask for the new scopes.':
      'Verbinden Sie neu, um die neuen Scopes anzufordern.',
    'Saving new scopes fetches a token for them at once.':
      'Beim Speichern neuer Scopes wird sofort ein Token für sie geholt.',
    'The token keeps its scopes until the next reconnect asks for the new ones.':
      'Das Token behält seine Scopes, bis die nächste Neuverbindung die neuen anfordert.',
    'Could not fetch a token.': 'Es konnte kein Token geholt werden.',
    'An app needs an authorization URL this server can sign in through, or a client secret for client credentials.':
      'Eine App braucht eine Autorisierungs-URL, über die dieser Server anmelden kann, oder ein Client-Secret für Client-Anmeldedaten.',
    'A comma does not separate scopes: {scopes}. Separate scopes with spaces.':
      'Ein Komma trennt keine Scopes: {scopes}. Trennen Sie Scopes durch Leerzeichen.',
    'Any MCP server': 'Beliebiger MCP-Server',
    'Any remote MCP server, by its URL, with a sign-in, a token, or headers.':
      'Jeder entfernte MCP-Server, über seine URL, mit Anmeldung, Token oder Headern.',
    'Connect an MCP server': 'MCP-Server verbinden',
    'Try again with DCR': 'Mit DCR erneut versuchen',
    'Enter a full URL, such as https://mcp.example.com/mcp.':
      'Geben Sie eine vollständige URL ein, etwa https://mcp.example.com/mcp.',
    'The URL holds a credential in its query. Remove it.':
      'Die Abfrage der URL enthält Zugangsdaten. Entfernen Sie sie.',
    'Use HTTPS. Dagu sends the connection’s token only over HTTPS.':
      'Verwenden Sie HTTPS. Dagu sendet das Token der Verbindung nur über HTTPS.',
    Automatic: 'Automatisch',
    'CIMD when the authorization server takes it and this server has a public HTTPS URL, else DCR.':
      'CIMD, wenn der Autorisierungsserver es akzeptiert und dieser Server eine öffentliche HTTPS-URL hat, sonst DCR.',
    'Client ID Metadata Document (CIMD)': 'Client-ID-Metadatendokument (CIMD)',
    'The authorization server fetches this server’s client metadata from its public URL, which must be reachable from the internet.':
      'Der Autorisierungsserver ruft die Client-Metadaten dieses Servers von dessen öffentlicher URL ab, die aus dem Internet erreichbar sein muss.',
    'Dynamic client registration (DCR)':
      'Dynamische Client-Registrierung (DCR)',
    'Dagu registers a client for this connection alone, and deletes it with the connection.':
      'Dagu registriert einen Client nur für diese Verbindung und löscht ihn mit der Verbindung.',
    'An MCP app an admin added': 'Eine MCP-App, die ein Admin hinzugefügt hat',
    'For an authorization server that takes neither. Dagu skips discovery and signs in through the app.':
      'Für einen Autorisierungsserver, der keines von beiden akzeptiert. Dagu überspringt die Erkennung und meldet sich über die App an.',
    'MCP server URL': 'MCP-Server-URL',
    'Dagu reads the server’s authorization metadata when the connection is created, and sends its token only to this URL.':
      'Dagu liest die Autorisierungsmetadaten des Servers beim Erstellen der Verbindung und sendet sein Token nur an diese URL.',
    'Advanced settings': 'Erweiterte Einstellungen',
    'OAuth client': 'OAuth-Client',
    'No MCP app fits this server yet.':
      'Noch keine MCP-App passt zu diesem Server.',
    'Separate scopes with spaces. The app skips discovery, so give the scopes the server needs.':
      'Trennen Sie Scopes durch Leerzeichen. Die App überspringt die Erkennung, geben Sie also die Scopes an, die der Server braucht.',
    'Optional. Separate scopes with spaces. Leave it empty to ask for the scopes the server names.':
      'Optional. Trennen Sie Scopes durch Leerzeichen. Leer gelassen, werden die Scopes angefragt, die der Server nennt.',
    'Could not add the connection again.':
      'Die Verbindung konnte nicht erneut hinzugefügt werden.',
    'The authorization server refused this server’s Client ID Metadata Document. Add {name} again with a client that Dagu registers for it alone (DCR).':
      'Der Autorisierungsserver hat das Client-ID-Metadatendokument dieses Servers abgelehnt. Fügen Sie {name} erneut mit einem Client hinzu, den Dagu nur dafür registriert (DCR).',
    '{name} was removed, but adding it again failed: {reason}':
      '{name} wurde entfernt, aber das erneute Hinzufügen ist fehlgeschlagen: {reason}',
    'Add again with DCR': 'Mit DCR erneut hinzufügen',
    'MCP server': 'MCP-Server',
    'Notification connection': 'Benachrichtigungsverbindung',
    'Email notifications sign in through this connection. It belongs to no workspace, and no DAG can name it.':
      'E-Mail-Benachrichtigungen melden sich über diese Verbindung an. Sie gehört zu keinem Workspace, und kein DAG kann sie benennen.',
    'No notification connection yet. Create one on an oauth2 app whose bound hosts include the SMTP host.':
      'Noch keine Benachrichtigungsverbindung. Erstellen Sie eine mit einer oauth2-App, deren gebundene Hosts den SMTP-Host enthalten.',
    'No oauth2 app yet. An admin adds one on the Connections page.':
      'Noch keine oauth2-App. Ein Admin fügt sie auf der Seite „Verbindungen“ hinzu.',
    'Remove notification connection': 'Benachrichtigungsverbindung entfernen',
    'Remove the notification connection? Its tokens are deleted, and email notifications that sign in through it fail until one is connected again.':
      'Benachrichtigungsverbindung entfernen? Ihre Tokens werden gelöscht, und E-Mail-Benachrichtigungen, die sich über sie anmelden, schlagen fehl, bis wieder eine verbunden ist.',
    "Couldn't load the OAuth apps.":
      'Die OAuth-Apps konnten nicht geladen werden.',
    'Choose an app': 'App auswählen',
    'The notification connection needs reconnecting.':
      'Die Benachrichtigungsverbindung muss neu verbunden werden.',
    'The notification connection’s sign-in ends within two days or has ended.':
      'Die Anmeldung der Benachrichtigungsverbindung endet innerhalb von zwei Tagen oder ist abgelaufen.',
    'Public client (device code)': 'Öffentlicher Client (Gerätecode)',
    'A public client needs a device authorization URL, where an account signs in with a code.':
      'Ein öffentlicher Client braucht eine Geräteautorisierungs-URL, an der sich ein Konto mit einem Code anmeldet.',
    'Sign in with a code': 'Mit einem Code anmelden',
    'Steps act as the account that signs in by entering a code on any device.':
      'Schritte handeln als das Konto, das sich durch Eingabe eines Codes auf einem beliebigen Gerät anmeldet.',
    'The app is not a public client with a device authorization URL.':
      'Die App ist kein öffentlicher Client mit einer Geräteautorisierungs-URL.',
    'Too many sign-ins with a code are waiting on this server. Try again once one ends.':
      'Auf diesem Server warten zu viele Anmeldungen mit Code. Versuchen Sie es erneut, sobald eine endet.',
    'Get a sign-in code': 'Anmeldecode anfordern',
    'Waiting for the code to be entered on any device…':
      'Warten auf die Eingabe des Codes auf einem beliebigen Gerät…',
    'Code to enter': 'Einzugebender Code',
    'Where to enter the code': 'Wo der Code eingegeben wird',
    'The sign-in was denied.': 'Die Anmeldung wurde abgelehnt.',
    'The code expired before anyone entered it. Try again for a new code.':
      'Der Code ist abgelaufen, bevor ihn jemand eingegeben hat. Versuchen Sie es erneut, um einen neuen Code zu erhalten.',
    Preset: 'Vorlage',
    'Pick a provider': 'Anbieter wählen',
    'The preset fills the protocols, base URLs, and auth forms. custom serves any provider.':
      'Die Vorlage füllt Protokolle, Basis-URLs und Authentifizierungsarten aus. custom passt zu jedem Anbieter.',
    Protocols: 'Protokolle',
    Protocol: 'Protokoll',
    'Base URL of {protocol}': 'Basis-URL von {protocol}',
    'Auth of {protocol}': 'Authentifizierung von {protocol}',
    'Models URL': 'Modell-URL',
    'Optional. Dagu reads the model list here with the key and auth of the protocol you pick. Without one, the connection has no model list.':
      'Optional. Dagu liest hier die Modellliste mit dem Schlüssel und der Authentifizierung des gewählten Protokolls. Ohne URL hat die Verbindung keine Modellliste.',
    'Protocol of the models URL': 'Protokoll der Modell-URL',
    'Own key': 'Eigener Schlüssel',
    'Dagu keeps the key encrypted and never shows it again.':
      'Dagu speichert den Schlüssel verschlüsselt und zeigt ihn nie wieder an.',
    'No key': 'Kein Schlüssel',
    'For a local model that takes no key.':
      'Für ein lokales Modell, das keinen Schlüssel braucht.',
    'A URL uses http, so the key crosses the network unencrypted. Use http only on a network you trust.':
      'Eine URL verwendet http, daher läuft der Schlüssel unverschlüsselt durch das Netzwerk. Verwenden Sie http nur in einem vertrauenswürdigen Netzwerk.',
    'No key set': 'Kein Schlüssel gesetzt',
    'Key set {time}': 'Schlüssel gesetzt am {time}',
    'Key set': 'Schlüssel gesetzt',
    'Could not read the models.': 'Die Modelle konnten nicht gelesen werden.',
    'Model API': 'Modell-API',
    'Allowed models': 'Erlaubte Modelle',
    'Every model': 'Alle Modelle',
    'Works with': 'Funktioniert mit',
    Models: 'Modelle',
    'No models URL, so Dagu reads no model list.':
      'Keine Modell-URL, daher liest Dagu keine Modellliste.',
    'Could not read the model list.':
      'Die Modellliste konnte nicht gelesen werden.',
    '{count} model, read {time}': '{count} Modell, gelesen am {time}',
    '{count} models, read {time}': '{count} Modelle, gelesen am {time}',
    'Not read yet.': 'Noch nicht gelesen.',
    'The provider lists more than Dagu keeps.':
      'Der Anbieter listet mehr, als Dagu speichert.',
    'The last read failed {time}. {error}':
      'Das letzte Lesen am {time} ist fehlgeschlagen. {error}',
    'Could not rotate the key.': 'Der Schlüssel konnte nicht rotiert werden.',
    'Rotate the key of {name}': 'Schlüssel von {name} rotieren',
    'The new key replaces the stored one, and the next request of each step sends it.':
      'Der neue Schlüssel ersetzt den gespeicherten, und die nächste Anfrage jedes Schritts sendet ihn.',
    'Rotate key': 'Schlüssel rotieren',
    'Connect a model API': 'Modell-API verbinden',
    'Anthropic, OpenAI, a local model, and more, by API key.':
      'Anthropic, OpenAI, ein lokales Modell und mehr, per API-Schlüssel.',
    'Remove {name}? Its key and model list are deleted, and DAGs that name it fail when they start.':
      '{name} entfernen? Schlüssel und Modellliste werden gelöscht, und DAGs, die die Verbindung nennen, schlagen beim Start fehl.',
    'Key rejected': 'Schlüssel abgelehnt',
    'Works with {consumers}': 'Funktioniert mit {consumers}',
    'Pick the protocol that reads the models URL.':
      'Wählen Sie das Protokoll, das die Modell-URL liest.',
    'Shared key': 'Geteilter Schlüssel',
    'One key that several namespaces or workspaces use: each one you share it with gets a connection of this name.':
      'Ein Schlüssel für mehrere Namespaces oder Arbeitsbereiche: Jeder, mit dem Sie ihn teilen, erhält eine Verbindung dieses Namens.',
    'Shared key {name}': 'Geteilter Schlüssel {name}',
    'Remove {name}? DAGs that name it fail when they start. The shared key {key} and its other connections stay.':
      '{name} entfernen? DAGs, die die Verbindung nennen, schlagen beim Start fehl. Der geteilte Schlüssel {key} und seine anderen Verbindungen bleiben.',
    'Could not share the key.': 'Der Schlüssel konnte nicht geteilt werden.',
    'Share with': 'Teilen mit',
    'All namespaces, and each namespace created later':
      'Alle Namespaces, auch später erstellte',
    'Each namespace gets a connection of the key’s name. A namespace that has a connection of that name refuses the share.':
      'Jeder Namespace erhält eine Verbindung mit dem Namen des Schlüssels. Ein Namespace, der bereits eine Verbindung dieses Namens hat, lehnt das Teilen ab.',
    'Each workspace gets a connection of the key’s name. A workspace that has a connection of that name refuses the share.':
      'Jeder Arbeitsbereich erhält eine Verbindung mit dem Namen des Schlüssels. Ein Arbeitsbereich, der bereits eine Verbindung dieses Namens hat, lehnt das Teilen ab.',
    'Shared keys': 'Geteilte Schlüssel',
    'Model API keys of this server that an admin shares. Only admins see them.':
      'Modell-API-Schlüssel dieses Servers, die ein Admin teilt. Nur Admins sehen sie.',
    'Could not delete the shared key.':
      'Der geteilte Schlüssel konnte nicht gelöscht werden.',
    'Every connection of this name that Share created uses this key.':
      'Jede Verbindung dieses Namens, die Teilen erstellt hat, nutzt diesen Schlüssel.',
    'Shared with': 'Geteilt mit',
    'Could not read where the key is shared.':
      'Es konnte nicht gelesen werden, mit wem der Schlüssel geteilt ist.',
    'Not shared yet.': 'Noch nicht geteilt.',
    Share: 'Teilen',
    'Delete shared key': 'Geteilten Schlüssel löschen',
    'Delete {name}? Dagu refuses while a namespace has a connection on it; remove those connections first.':
      '{name} löschen? Dagu lehnt ab, solange ein Namespace eine Verbindung darauf hat; entfernen Sie diese Verbindungen zuerst.',
    'Delete {name}? Dagu refuses while a workspace has a connection on it; remove those connections first.':
      '{name} löschen? Dagu lehnt ab, solange ein Arbeitsbereich eine Verbindung darauf hat; entfernen Sie diese Verbindungen zuerst.',
    'Could not create the shared key.':
      'Der geteilte Schlüssel konnte nicht erstellt werden.',
    'Dagu created the shared key {name}. Pick where to share it, or close and share it later from Shared keys.':
      'Dagu hat den geteilten Schlüssel {name} erstellt. Wählen Sie, mit wem Sie ihn teilen, oder schließen Sie und teilen Sie ihn später unter Geteilte Schlüssel.',
    'Create and share': 'Erstellen und teilen',
    'A namespace already has a connection on this key, so Share picks namespaces one by one.':
      'Ein Namespace hat bereits eine Verbindung auf diesem Schlüssel, daher wählt Teilen Namespaces einzeln.',
    'A workspace with uppercase letters cannot hold connections, since DAG workspace labels are lowercased.':
      'Ein Arbeitsbereich mit Großbuchstaben kann keine Verbindungen haben, da DAG-Arbeitsbereichslabels kleingeschrieben werden.',
    'Each namespace created later': 'Jeder später erstellte Namespace',
    'Sign in': 'Anmelden',
    'Sign in with OAuth, for a server that follows the MCP specification for sign-in.':
      'Mit OAuth anmelden, für einen Server, der der MCP-Autorisierungsspezifikation folgt.',
    'A token that Dagu sends as authorization: Bearer.':
      'Ein Token, das Dagu als authorization: Bearer sendet.',
    Headers: 'Header',
    'Fixed headers, such as an API key header.':
      'Feste Header, etwa ein API-Schlüssel-Header.',
    'No credential, for a server that needs none.':
      'Keine Anmeldedaten, für einen Server, der keine braucht.',
    Credential: 'Anmeldedaten',
    'Name of header {number}': 'Name von Header {number}',
    'Value of header {number}': 'Wert von Header {number}',
    'Remove header {number}': 'Header {number} entfernen',
    'A header name starts with a letter, and has up to 64 letters, digits, and hyphens.':
      'Ein Headername beginnt mit einem Buchstaben und hat bis zu 64 Buchstaben, Ziffern und Bindestriche.',
    'Add header': 'Header hinzufügen',
    'At most {limit} headers. Dagu never shows a value again.':
      'Höchstens {limit} Header. Dagu zeigt keinen Wert erneut an.',
    'Dagu lists the server’s tools when the connection is created, and sends the credential only to this URL. Pages show only its host.':
      'Dagu listet die Tools des Servers, wenn die Verbindung erstellt wird, und sendet die Anmeldedaten nur an diese URL. Seiten zeigen nur ihren Host.',
    'Token set': 'Token gesetzt',
    'Headers {names}': 'Header {names}',
    'No credential': 'Keine Anmeldedaten',
    'Could not list the tools.': 'Die Tools konnten nicht gelistet werden.',
    '1 tool': '1 Tool',
    '{count} tools': '{count} Tools',
    'Rotate the credential of {name}': 'Anmeldedaten von {name} rotieren',
    'The new values replace every stored one, and Dagu lists the server’s tools with them.':
      'Die neuen Werte ersetzen alle gespeicherten, und Dagu listet damit die Tools des Servers.',
    'Could not rotate the credential.':
      'Die Anmeldedaten konnten nicht rotiert werden.',
    'Rotate credentials': 'Anmeldedaten rotieren',
    'Credential rejected': 'Anmeldedaten abgelehnt',
    'Remove {name}? Its credential and tool list are deleted, and DAGs that name it fail when they start.':
      '{name} entfernen? Die Anmeldedaten und die Tool-Liste werden gelöscht, und DAGs, die die Verbindung nennen, schlagen beim Start fehl.',
    'Two headers have the name {name}. Header names ignore case.':
      'Zwei Header heißen {name}. Headernamen unterscheiden keine Groß- und Kleinschreibung.',
    'New MCP server URL': 'Neue MCP-Server-URL',
    'The connection holds no URL that Dagu can read. Enter the server’s URL again.':
      'Die Verbindung enthält keine URL, die Dagu lesen kann. Geben Sie die URL des Servers erneut ein.',
    'Optional. Leave it empty to keep the URL of {host}.':
      'Optional. Leer lassen, um die URL von {host} zu behalten.',
  },
  fr: {
    'Accounts that DAGs in this workspace use by name. Dagu keeps and refreshes their tokens.':
      'Comptes que les DAG de cet espace de travail utilisent par leur nom. Dagu conserve et renouvelle leurs jetons.',
    Account: 'Compte',
    'Loading connections…': 'Chargement des connexions…',
    'No connections in this workspace.':
      'Aucune connexion dans cet espace de travail.',
    'No connections in this namespace.':
      'Aucune connexion dans cet espace de noms.',
    'Accounts that DAGs in this namespace use by name. Dagu keeps and refreshes their tokens.':
      'Comptes que les DAG de cet espace de noms utilisent par leur nom. Dagu conserve et renouvelle leurs jetons.',
    'Loading tools…': 'Chargement des outils…',
    'This connection has no MCP services.':
      'Cette connexion n’a aucun service MCP.',
    'Listed {time}': 'Listé le {time}',
    'The service lists no tools.': 'Le service ne liste aucun outil.',
    'Read only': 'Lecture seule',
    'Connection not found': 'Connexion introuvable',
    'No connection {name} in workspace {workspace}.':
      'Aucune connexion {name} dans l’espace de travail {workspace}.',
    'No connection {name} in this namespace.':
      'Aucune connexion {name} dans cet espace de noms.',
    'Back to connections': 'Retour aux connexions',
    "Couldn't load the connection.": 'Impossible de charger la connexion.',
    'The test failed.': 'Le test a échoué.',
    'Could not remove the connection.': 'Impossible de supprimer la connexion.',
    Connect: 'Connecter',
    Reconnect: 'Reconnecter',
    'Test results': 'Résultats du test',
    'Last refreshed': 'Dernier renouvellement',
    'Sign-in ends': 'Fin de l’accès',
    'Read and write': 'Lecture et écriture',
    Read: 'Lecture',
    'Not granted. Reconnect to ask for the missing scopes:':
      'Non accordé. Reconnectez pour demander les portées manquantes\u00a0:',
    'Granted scopes': 'Portées accordées',
    'Remove connection': 'Supprimer la connexion',
    'Remove {name}? Its tokens and tool lists are deleted, and DAGs that name it fail when they start.':
      'Supprimer {name}\u00a0? Ses jetons et ses listes d’outils sont supprimés, et les DAG qui la nomment échouent au démarrage.',
    'Dagu also revokes its sign-in at Google, so connections on other servers that use a client of the same Google Cloud project may lose access.':
      'Dagu révoque aussi sa connexion chez Google\u00a0: les connexions d’autres serveurs qui utilisent un client du même projet Google Cloud peuvent perdre l’accès.',
    'Dagu also revokes its sign-in at the provider, so connections on other servers that use the same client may lose access.':
      'Dagu révoque aussi sa connexion chez le fournisseur\u00a0: les connexions d’autres serveurs qui utilisent le même client peuvent perdre l’accès.',
    'Copy {name}': 'Copier\u00a0: {name}',
    'Start from a template': 'Partir d’un modèle',
    'Create DAG': 'Créer le DAG',
    'Could not create the DAG.': 'Impossible de créer le DAG.',
    'Connections are kept on each server':
      'Les connexions sont conservées sur chaque serveur',
    'Remote nodes do not serve their connections. Select the local server to see its connections.':
      'Les nœuds distants ne servent pas leurs connexions. Sélectionnez le serveur local pour voir ses connexions.',
    'Could not start signing in.':
      'Impossible de démarrer la connexion au compte.',
    'Could not sign in.': 'Impossible de se connecter.',
    'Could not confirm.': 'Impossible de confirmer.',
    'Connect {name}': 'Connecter {name}',
    'Reconnect {name}': 'Reconnecter {name}',
    'The live tokens stay in use until you confirm the account that signed in.':
      'Les jetons actuels restent utilisés jusqu’à ce que vous confirmiez le compte connecté.',
    '{name} is connected.': '{name} est connectée.',
    'Signing in failed: {reason}': 'La connexion a échoué\u00a0: {reason}',
    "This server has no public URL, so a web client can't receive the sign-in. Set public_url, or use an app with a desktop client.":
      'Ce serveur n’a pas d’URL publique\u00a0: un client web ne peut pas recevoir la connexion. Définissez public_url ou utilisez une application avec un client de bureau.',
    'After you consent, the popup ends on a page that fails to load. Copy that page’s address from the popup and paste it here.':
      'Après votre consentement, la fenêtre s’arrête sur une page qui ne se charge pas. Copiez l’adresse de cette page depuis la fenêtre et collez-la ici.',
    'Redirect URI to register in the client':
      'URI de redirection à enregistrer dans le client',
    'Client ID, which a Workspace admin may have to trust':
      'ID client, qu’un administrateur Workspace doit parfois approuver',
    'Address the popup ended on': 'Adresse finale de la fenêtre',
    'Confirm account': 'Confirmer le compte',
    Continue: 'Continuer',
    'Open sign-in': 'Ouvrir la connexion',
    'The browser blocked the popup. Open the sign-in page instead.':
      'Le navigateur a bloqué la fenêtre. Ouvrez plutôt la page de connexion.',
    'Waiting for consent in the popup…':
      'En attente du consentement dans la fenêtre…',
    'Open sign-in page': 'Ouvrir la page de connexion',
    'Copy sign-in link': 'Copier le lien de connexion',
    'The account’s owner may sign in from their own browser with the copied link. The session ends at {time}.':
      'Le titulaire du compte peut se connecter depuis son propre navigateur avec le lien copié. La session se termine à {time}.',
    'The session ends at {time}.': 'La session se termine à {time}.',
    'Signed in as': 'Connecté en tant que',
    'This is not {account}, the account the connection holds now. Confirming replaces it.':
      'Ce n’est pas {account}, le compte actuel de la connexion. Confirmer le remplace.',
    'Other connections in this workspace already hold this account through the same client: {names}.':
      'D’autres connexions de cet espace de travail utilisent déjà ce compte avec le même client\u00a0: {names}.',
    'The sign-in ends {date}.': 'L’accès prend fin le {date}.',
    'Service checks': 'Vérifications des services',
    'Needs reconnect': 'À reconnecter',
    Broken: 'En erreur',
    'Other automation and mail': 'Autres automatisations et e-mail',
    'Steps call Google’s REST APIs with http.request, such as the Gmail API to read and send mail.':
      'Les étapes appellent les API REST de Google avec http.request, par exemple l’API Gmail pour lire et envoyer des e-mails.',
    'Use only lowercase letters, digits, and hyphens, and start with a letter or digit.':
      'Utilisez uniquement des lettres minuscules, des chiffres et des tirets, en commençant par une lettre ou un chiffre.',
    'This workspace already has a connection named {name}.':
      'Cet espace de travail a déjà une connexion nommée {name}.',
    'Open it': 'L’ouvrir',
    'This server has no public URL, so it cannot sign in through a web client. Create a Desktop app client and upload its JSON instead.':
      'Ce serveur n’a pas d’URL publique et ne peut donc pas se connecter avec un client web. Créez plutôt un client Application de bureau et téléversez son JSON.',
    'This server cannot sign in through a desktop client.':
      'Ce serveur ne peut pas se connecter avec un client de bureau.',
    'The app was registered, but this server cannot sign in with it.':
      'L’application a été enregistrée, mais ce serveur ne peut pas se connecter avec elle.',
    'Could not create the connection.': 'Impossible de créer la connexion.',
    'Connect Google Workspace': 'Connecter Google Workspace',
    'The connection belongs to workspace {workspace}.':
      'La connexion appartient à l’espace de travail {workspace}.',
    'The connection belongs to namespace {namespace}.':
      'La connexion appartient à l’espace de noms {namespace}.',
    'Create and sign in': 'Créer et se connecter',
    'Gmail, Calendar, Drive, Docs, and more.':
      'Gmail, Calendar, Drive, Docs et plus encore.',
    'Not available yet.': 'Pas encore disponible.',
    'Needs permission to change DAGs.':
      'Nécessite l’autorisation de modifier les DAG.',
    'DAGs name the connection with this. Up to 63 lowercase letters, digits, and hyphens, starting with a letter or digit.':
      'Les DAG nomment la connexion ainsi. Jusqu’à 63 lettres minuscules, chiffres et tirets, commençant par une lettre ou un chiffre.',
    'Access for {service}': 'Accès pour {service}',
    'Preview services work only for accounts in Google’s Workspace Developer Preview program.':
      'Les services en préversion ne fonctionnent que pour les comptes inscrits au programme Workspace Developer Preview de Google.',
    'Scopes to ask for': 'Portées à demander',
    'AI agents': 'Agents IA',
    'Steps call Google’s MCP servers with mcp.call, and AI steps use their tools.':
      'Les étapes appellent les serveurs MCP de Google avec mcp.call, et les étapes IA utilisent leurs outils.',
    'Who will use this connection?': 'Qui utilisera cette connexion\u00a0?',
    'Google requires separate OAuth clients for AI agents and for other automation, so each connection uses one kind. For both, add two connections.':
      'Google exige des clients OAuth distincts pour les agents IA et pour les autres automatisations\u00a0: chaque connexion en utilise un seul type. Pour les deux, ajoutez deux connexions.',
    'OAuth app': 'Application OAuth',
    'No Google app for AI agents fits this server yet.':
      'Aucune application Google pour agents IA ne convient encore à ce serveur.',
    'No Google app for other automation fits this server yet.':
      'Aucune application Google pour les autres automatisations ne convient encore à ce serveur.',
    'Register another app': 'Enregistrer une autre application',
    'DAGs that run on this server, rather than on a worker, run as Dagu’s user, so their authors can read this connection’s tokens.':
      'Les DAG exécutés sur ce serveur, et non sur un worker, s’exécutent sous l’utilisateur de Dagu\u00a0: leurs auteurs peuvent donc lire les jetons de cette connexion.',
    'Ask an admin to register a Google OAuth app with:':
      'Demandez à un administrateur d’enregistrer une application OAuth Google avec\u00a0:',
    'Client type: Web application': 'Type de client\u00a0: application Web',
    'Client type: Desktop app': 'Type de client\u00a0: application de bureau',
    '“Use this client for an AI-powered agent” ticked':
      '«\u00a0Use this client for an AI-powered agent\u00a0» coché',
    '“Use this client for an AI-powered agent” not ticked':
      '«\u00a0Use this client for an AI-powered agent\u00a0» non coché',
    'Could not register the app.': 'Impossible d’enregistrer l’application.',
    'Enable the APIs': 'Activer les API',
    'Enable APIs in Google Cloud': 'Activer les API dans Google Cloud',
    'The chosen services need no API.':
      'Les services choisis ne nécessitent aucune API.',
    'Set up the consent screen': 'Configurer l’écran de consentement',
    'Open the consent screen': 'Ouvrir l’écran de consentement',
    'An app in Testing status accepts only its test users, and their sign-ins end after seven days. Publish the app to Production, or make it Internal in a Workspace organization, to avoid both.':
      'Une application en statut Testing n’accepte que ses utilisateurs de test, et leurs connexions expirent après sept jours. Publiez l’application en Production, ou rendez-la Internal dans une organisation Workspace, pour éviter les deux.',
    'An app that Google has not verified shows “Google hasn’t verified this app” at sign-in. That is expected for your own app.':
      'Une application que Google n’a pas vérifiée affiche «\u00a0Google hasn’t verified this app\u00a0» à la connexion. C’est normal pour votre propre application.',
    'Create the OAuth client': 'Créer le client OAuth',
    'Open Google Cloud clients': 'Ouvrir les clients Google Cloud',
    'Choose the application type Web application.':
      'Choisissez le type d’application Application Web.',
    'Choose the application type Desktop app. This server has no public URL, so the sign-in ends on a page whose address you paste back.':
      'Choisissez le type d’application Application de bureau. Ce serveur n’a pas d’URL publique\u00a0: la connexion se termine sur une page dont vous recollez l’adresse.',
    'Tick “Use this client for an AI-powered agent”.':
      'Cochez «\u00a0Use this client for an AI-powered agent\u00a0».',
    'Upload the client JSON': 'Téléverser le JSON du client',
    'App name': 'Nom de l’application',
    'Client JSON file': 'Fichier JSON du client',
    'Register app': 'Enregistrer l’application',
    'Sign-in ends {when}': 'L’accès expire {when}',
    'Sign-in ended {when}': 'L’accès a expiré {when}',
    '({when})': '({when})',
    'Try it': 'Essayer',
    'Copy as step': 'Copier comme étape',
    'Calling {tool}…': 'Appel de {tool}…',
    'Call again': 'Appeler à nouveau',
    'Call {tool}?': 'Appeler {tool}\u00a0?',
    Call: 'Appeler',
    '{tool} is not marked read-only, so the call may change data in the connected account.':
      '{tool} n’est pas marqué en lecture seule\u00a0: l’appel peut modifier des données du compte connecté.',
    'This server no longer holds the call. It ended, or another server holds it.':
      'Ce serveur ne détient plus l’appel. Il est terminé, ou un autre serveur le détient.',
    'The call failed.': 'L’appel a échoué.',
    'Confirmation request': 'Demande de confirmation',
    'The MCP server asks to confirm the action:':
      'Le serveur MCP demande de confirmer l’action\u00a0:',
    'Answer by {time}.': 'Répondez avant {time}.',
    Decline: 'Refuser',
    Accept: 'Accepter',
    'The tool reported an error.': 'L’outil a signalé une erreur.',
    'The server did not answer in time.': 'Le serveur n’a pas répondu à temps.',
    'The call has ended.': 'L’appel est terminé.',
    'Custom OAuth2': 'OAuth2 personnalisé',
    'Any OAuth 2.0 server, by its endpoints, scopes, and hosts.':
      'Tout serveur OAuth 2.0, par ses points de terminaison, ses portées et ses hôtes.',
    'Connect an OAuth2 server': 'Connecter un serveur OAuth2',
    'No OAuth2 app fits this server yet.':
      'Aucune application OAuth2 ne convient encore à ce serveur.',
    'Client secret set': 'Secret client défini',
    'Ask an admin to register an OAuth2 app with the server’s authorization and token URLs, and:':
      'Demandez à un administrateur d’enregistrer une application OAuth2 avec les URL d’autorisation et de jeton du serveur, et\u00a0:',
    'Register an OAuth2 app': 'Enregistrer une application OAuth2',
    'Authorization URL': 'URL d’autorisation',
    'Token URL': 'URL de jeton',
    'Revocation URL': 'URL de révocation',
    'Device authorization URL': 'URL d’autorisation d’appareil',
    'Needed to sign in an account. Leave it empty for an app used only with client credentials.':
      'Nécessaire pour connecter un compte. Laissez-la vide pour une application utilisée uniquement avec les identifiants client.',
    'Optional. Where a removed connection’s refresh token is revoked. Without it, Dagu revokes nothing.':
      'Facultatif. Là où le jeton d’actualisation d’une connexion supprimée est révoqué. Sans elle, Dagu ne révoque rien.',
    'Needed for a public client, which signs in with a code. Optional otherwise.':
      'Nécessaire pour un client public, qui se connecte avec un code. Facultatif sinon.',
    'Enter a full URL, such as https://auth.example.com/token.':
      'Saisissez une URL complète, par exemple https://auth.example.com/token.',
    'The URL names no host.': 'L’URL ne nomme aucun hôte.',
    'The URL holds a user name or password. Remove it.':
      'L’URL contient un nom d’utilisateur ou un mot de passe. Supprimez-le.',
    'The URL has a fragment (#). Remove it.':
      'L’URL contient un fragment (#). Supprimez-le.',
    'The URL holds a credential in its query. Remove it, and give the client secret in its own field.':
      'L’URL contient un identifiant dans sa requête. Supprimez-le, et indiquez le secret client dans son propre champ.',
    'Use HTTPS. Plain HTTP works only to a loopback address, such as http://127.0.0.1.':
      'Utilisez HTTPS. Le HTTP simple ne fonctionne que vers une adresse de bouclage, comme http://127.0.0.1.',
    'Client secret': 'Secret client',
    'Optional. Leave it empty for a client without a secret, such as a desktop app that uses PKCE. Dagu stores the secret encrypted and never shows it again.':
      'Facultatif. Laissez-le vide pour un client sans secret, comme une application de bureau qui utilise PKCE. Dagu stocke le secret chiffré et ne l’affiche plus jamais.',
    'Client type': 'Type de client',
    'Web application': 'Application Web',
    'Desktop app': 'Application de bureau',
    'Use PKCE': 'Utiliser PKCE',
    'Turn it off only for a server that rejects PKCE.':
      'Désactivez-le uniquement pour un serveur qui refuse PKCE.',
    'How the client sends its secret': 'Comment le client envoie son secret',
    'HTTP Basic (client_secret_basic)':
      'Authentification HTTP Basic (client_secret_basic)',
    'In the form (client_secret_post)':
      'Dans le formulaire (client_secret_post)',
    'Authorization parameters': 'Paramètres d’autorisation',
    'Write one key=value per line, each key once.':
      'Écrivez un key=value par ligne, chaque clé une seule fois.',
    'Optional. Parameters that the sign-in URL carries, such as access_type=offline. For accounts.google.com, Dagu sends access_type=offline and prompt=consent unless you set them.':
      'Facultatif. Paramètres que porte l’URL de connexion, comme access_type=offline. Pour accounts.google.com, Dagu envoie access_type=offline et prompt=consent, sauf si vous les définissez.',
    'Sign in an account': 'Connecter un compte',
    'Steps act as the account that signs in.':
      'Les étapes agissent en tant que compte connecté.',
    'The app names no authorization URL, or this server cannot receive its sign-in.':
      'L’application ne nomme aucune URL d’autorisation, ou ce serveur ne peut pas recevoir sa connexion.',
    'Client credentials': 'Identifiants client',
    'The connection acts as the OAuth app itself, with no account to sign in. Dagu fetches the client’s own token now and again when it expires. Only an admin adds or changes such a connection.':
      'La connexion agit en tant qu’application OAuth elle-même, sans compte à connecter. Dagu récupère le jeton propre au client maintenant, puis à nouveau à son expiration. Seul un administrateur ajoute ou modifie une telle connexion.',
    'The app has no client secret, which this grant needs.':
      'L’application n’a pas de secret client, dont ce type d’autorisation a besoin.',
    Scopes: 'Portées',
    'Not a scope: {scopes}. A scope is one word of printable ASCII, without quotes or backslashes.':
      'Portée invalide\u00a0: {scopes}. Une portée est un mot en ASCII imprimable, sans guillemets ni barres obliques inverses.',
    'Separate scopes with spaces. Add openid to show the account that signed in.':
      'Séparez les portées par des espaces. Ajoutez openid pour afficher le compte connecté.',
    'Bound hosts': 'Hôtes liés',
    'Not a host: {hosts}. Give a hostname or host:port, without a scheme, path, or wildcard.':
      'Hôte invalide\u00a0: {hosts}. Indiquez un nom d’hôte ou host:port, sans schéma, chemin ni caractère générique.',
    'The hosts that may receive the token, separated by spaces or commas. Dagu sends it to no other host.':
      'Les hôtes qui peuvent recevoir le jeton, séparés par des espaces ou des virgules. Dagu ne l’envoie à aucun autre hôte.',
    Grant: 'Type d’autorisation',
    'Could not change the connection.': 'Impossible de modifier la connexion.',
    'Edit scopes and hosts': 'Modifier les portées et les hôtes',
    'Reconnect to ask for the new scopes.':
      'Reconnectez pour demander les nouvelles portées.',
    'Saving new scopes fetches a token for them at once.':
      'L’enregistrement de nouvelles portées récupère aussitôt un jeton pour elles.',
    'The token keeps its scopes until the next reconnect asks for the new ones.':
      'Le jeton garde ses portées jusqu’à la prochaine reconnexion, qui demande les nouvelles.',
    'Could not fetch a token.': 'Impossible de récupérer un jeton.',
    'An app needs an authorization URL this server can sign in through, or a client secret for client credentials.':
      'Une application a besoin d’une URL d’autorisation par laquelle ce serveur peut connecter un compte, ou d’un secret client pour les identifiants client.',
    'A comma does not separate scopes: {scopes}. Separate scopes with spaces.':
      'Une virgule ne sépare pas les portées\u00a0: {scopes}. Séparez les portées par des espaces.',
    'Any MCP server': 'Tout serveur MCP',
    'Any remote MCP server, by its URL, with a sign-in, a token, or headers.':
      'Tout serveur MCP distant, par son URL, avec une connexion, un jeton ou des en-têtes.',
    'Connect an MCP server': 'Connecter un serveur MCP',
    'Try again with DCR': 'Réessayer avec DCR',
    'Enter a full URL, such as https://mcp.example.com/mcp.':
      'Saisissez une URL complète, par exemple https://mcp.example.com/mcp.',
    'The URL holds a credential in its query. Remove it.':
      'La requête de l’URL contient un identifiant secret. Supprimez-le.',
    'Use HTTPS. Dagu sends the connection’s token only over HTTPS.':
      'Utilisez HTTPS. Dagu n’envoie le jeton de la connexion que par HTTPS.',
    Automatic: 'Automatique',
    'CIMD when the authorization server takes it and this server has a public HTTPS URL, else DCR.':
      'CIMD si le serveur d’autorisation l’accepte et que ce serveur a une URL HTTPS publique, sinon DCR.',
    'Client ID Metadata Document (CIMD)':
      'Document de métadonnées d’ID client (CIMD)',
    'The authorization server fetches this server’s client metadata from its public URL, which must be reachable from the internet.':
      'Le serveur d’autorisation récupère les métadonnées client de ce serveur depuis son URL publique, qui doit être joignable depuis Internet.',
    'Dynamic client registration (DCR)':
      'Enregistrement dynamique du client (DCR)',
    'Dagu registers a client for this connection alone, and deletes it with the connection.':
      'Dagu enregistre un client pour cette seule connexion, et le supprime avec elle.',
    'An MCP app an admin added':
      'Une application MCP ajoutée par un administrateur',
    'For an authorization server that takes neither. Dagu skips discovery and signs in through the app.':
      'Pour un serveur d’autorisation qui n’accepte aucun des deux. Dagu saute la découverte et connecte le compte par l’application.',
    'MCP server URL': 'URL du serveur MCP',
    'Dagu reads the server’s authorization metadata when the connection is created, and sends its token only to this URL.':
      'Dagu lit les métadonnées d’autorisation du serveur à la création de la connexion, et n’envoie son jeton qu’à cette URL.',
    'Advanced settings': 'Réglages avancés',
    'OAuth client': 'Client OAuth',
    'No MCP app fits this server yet.':
      'Aucune application MCP ne convient encore à ce serveur.',
    'Separate scopes with spaces. The app skips discovery, so give the scopes the server needs.':
      'Séparez les portées par des espaces. L’application saute la découverte, indiquez donc les portées dont le serveur a besoin.',
    'Optional. Separate scopes with spaces. Leave it empty to ask for the scopes the server names.':
      'Facultatif. Séparez les portées par des espaces. Laissez vide pour demander les portées que le serveur indique.',
    'Could not add the connection again.':
      'Impossible d’ajouter la connexion à nouveau.',
    'The authorization server refused this server’s Client ID Metadata Document. Add {name} again with a client that Dagu registers for it alone (DCR).':
      'Le serveur d’autorisation a refusé le document de métadonnées d’ID client de ce serveur. Ajoutez {name} à nouveau avec un client que Dagu enregistre pour elle seule (DCR).',
    '{name} was removed, but adding it again failed: {reason}':
      '{name} a été supprimée, mais son nouvel ajout a échoué\u00a0: {reason}',
    'Add again with DCR': 'Ajouter à nouveau avec DCR',
    'MCP server': 'Serveur MCP',
    'Notification connection': 'Connexion des notifications',
    'Email notifications sign in through this connection. It belongs to no workspace, and no DAG can name it.':
      'Les notifications par e-mail se connectent par cette connexion. Elle n’appartient à aucun espace de travail, et aucun DAG ne peut la nommer.',
    'No notification connection yet. Create one on an oauth2 app whose bound hosts include the SMTP host.':
      'Pas encore de connexion des notifications. Créez-en une sur une application oauth2 dont les hôtes liés comprennent l’hôte SMTP.',
    'No oauth2 app yet. An admin adds one on the Connections page.':
      'Pas encore d’application oauth2. Un administrateur en ajoute une sur la page Connexions.',
    'Remove notification connection':
      'Supprimer la connexion des notifications',
    'Remove the notification connection? Its tokens are deleted, and email notifications that sign in through it fail until one is connected again.':
      'Supprimer la connexion des notifications ? Ses jetons sont supprimés, et les notifications par e-mail qui se connectent par elle échouent jusqu’à ce qu’une connexion soit rétablie.',
    "Couldn't load the OAuth apps.":
      'Impossible de charger les applications OAuth.',
    'Choose an app': 'Choisir une application',
    'The notification connection needs reconnecting.':
      'La connexion des notifications doit être reconnectée.',
    'The notification connection’s sign-in ends within two days or has ended.':
      'L’accès de la connexion des notifications prend fin dans moins de deux jours ou a pris fin.',
    'Public client (device code)': 'Client public (code d’appareil)',
    'A public client needs a device authorization URL, where an account signs in with a code.':
      'Un client public a besoin d’une URL d’autorisation d’appareil, où un compte se connecte avec un code.',
    'Sign in with a code': 'Se connecter avec un code',
    'Steps act as the account that signs in by entering a code on any device.':
      'Les étapes agissent en tant que compte qui se connecte en saisissant un code sur n’importe quel appareil.',
    'The app is not a public client with a device authorization URL.':
      'L’application n’est pas un client public doté d’une URL d’autorisation d’appareil.',
    'Too many sign-ins with a code are waiting on this server. Try again once one ends.':
      'Trop de connexions avec un code sont en attente sur ce serveur. Réessayez quand l’une d’elles se termine.',
    'Get a sign-in code': 'Obtenir un code de connexion',
    'Waiting for the code to be entered on any device…':
      'En attente de la saisie du code sur un appareil…',
    'Code to enter': 'Code à saisir',
    'Where to enter the code': 'Où saisir le code',
    'The sign-in was denied.': 'La connexion a été refusée.',
    'The code expired before anyone entered it. Try again for a new code.':
      'Le code a expiré avant d’être saisi. Réessayez pour obtenir un nouveau code.',
    Preset: 'Préréglage',
    'Pick a provider': 'Choisir un fournisseur',
    'The preset fills the protocols, base URLs, and auth forms. custom serves any provider.':
      'Le préréglage remplit les protocoles, les URL de base et les modes d’authentification. custom convient à tout fournisseur.',
    Protocols: 'Protocoles',
    Protocol: 'Protocole',
    'Base URL of {protocol}': 'URL de base de {protocol}',
    'Auth of {protocol}': 'Authentification de {protocol}',
    'Models URL': 'URL des modèles',
    'Optional. Dagu reads the model list here with the key and auth of the protocol you pick. Without one, the connection has no model list.':
      'Facultatif. Dagu lit ici la liste des modèles avec la clé et l’authentification du protocole choisi. Sans URL, la connexion n’a pas de liste de modèles.',
    'Protocol of the models URL': 'Protocole de l’URL des modèles',
    'Own key': 'Clé propre',
    'Dagu keeps the key encrypted and never shows it again.':
      'Dagu conserve la clé chiffrée et ne l’affiche plus jamais.',
    'No key': 'Aucune clé',
    'For a local model that takes no key.':
      'Pour un modèle local qui ne demande pas de clé.',
    'A URL uses http, so the key crosses the network unencrypted. Use http only on a network you trust.':
      'Une URL utilise http, donc la clé traverse le réseau sans chiffrement. N’utilisez http que sur un réseau de confiance.',
    'No key set': 'Aucune clé définie',
    'Key set {time}': 'Clé définie le {time}',
    'Key set': 'Clé définie',
    'Could not read the models.': 'Impossible de lire les modèles.',
    'Model API': 'API de modèle',
    'Allowed models': 'Modèles autorisés',
    'Every model': 'Tous les modèles',
    'Works with': 'Fonctionne avec',
    Models: 'Modèles',
    'No models URL, so Dagu reads no model list.':
      'Aucune URL des modèles, donc Dagu ne lit pas de liste de modèles.',
    'Could not read the model list.':
      'Impossible de lire la liste des modèles.',
    '{count} model, read {time}': '{count} modèle, lu le {time}',
    '{count} models, read {time}': '{count} modèles, lus le {time}',
    'Not read yet.': 'Pas encore lu.',
    'The provider lists more than Dagu keeps.':
      'Le fournisseur en liste plus que Dagu n’en garde.',
    'The last read failed {time}. {error}':
      'La dernière lecture a échoué le {time}. {error}',
    'Could not rotate the key.': 'Impossible de renouveler la clé.',
    'Rotate the key of {name}': 'Renouveler la clé de {name}',
    'The new key replaces the stored one, and the next request of each step sends it.':
      'La nouvelle clé remplace celle enregistrée, et la prochaine requête de chaque étape l’envoie.',
    'Rotate key': 'Renouveler la clé',
    'Connect a model API': 'Connecter une API de modèle',
    'Anthropic, OpenAI, a local model, and more, by API key.':
      'Anthropic, OpenAI, un modèle local et plus encore, par clé d’API.',
    'Remove {name}? Its key and model list are deleted, and DAGs that name it fail when they start.':
      'Supprimer {name}\u00a0? Sa clé et sa liste de modèles sont supprimées, et les DAG qui la nomment échouent au démarrage.',
    'Key rejected': 'Clé refusée',
    'Works with {consumers}': 'Fonctionne avec {consumers}',
    'Pick the protocol that reads the models URL.':
      'Choisissez le protocole qui lit l’URL des modèles.',
    'Shared key': 'Clé partagée',
    'One key that several namespaces or workspaces use: each one you share it with gets a connection of this name.':
      'Une clé pour plusieurs espaces de noms ou espaces de travail\u00a0: chacun avec qui vous la partagez reçoit une connexion de ce nom.',
    'Shared key {name}': 'Clé partagée {name}',
    'Remove {name}? DAGs that name it fail when they start. The shared key {key} and its other connections stay.':
      'Supprimer {name}\u00a0? Les DAG qui la nomment échouent au démarrage. La clé partagée {key} et ses autres connexions restent.',
    'Could not share the key.': 'Impossible de partager la clé.',
    'Share with': 'Partager avec',
    'All namespaces, and each namespace created later':
      'Tous les espaces de noms, y compris ceux créés plus tard',
    'Each namespace gets a connection of the key’s name. A namespace that has a connection of that name refuses the share.':
      'Chaque espace de noms reçoit une connexion du nom de la clé. Un espace de noms qui a déjà une connexion de ce nom refuse le partage.',
    'Each workspace gets a connection of the key’s name. A workspace that has a connection of that name refuses the share.':
      'Chaque espace de travail reçoit une connexion du nom de la clé. Un espace de travail qui a déjà une connexion de ce nom refuse le partage.',
    'Shared keys': 'Clés partagées',
    'Model API keys of this server that an admin shares. Only admins see them.':
      'Clés d’API de modèle de ce serveur qu’un administrateur partage. Seuls les administrateurs les voient.',
    'Could not delete the shared key.':
      'Impossible de supprimer la clé partagée.',
    'Every connection of this name that Share created uses this key.':
      'Chaque connexion de ce nom créée par le partage utilise cette clé.',
    'Shared with': 'Partagée avec',
    'Could not read where the key is shared.':
      'Impossible de lire avec qui la clé est partagée.',
    'Not shared yet.': 'Pas encore partagée.',
    Share: 'Partager',
    'Delete shared key': 'Supprimer la clé partagée',
    'Delete {name}? Dagu refuses while a namespace has a connection on it; remove those connections first.':
      'Supprimer {name}\u00a0? Dagu refuse tant qu’un espace de noms a une connexion dessus\u00a0; supprimez d’abord ces connexions.',
    'Delete {name}? Dagu refuses while a workspace has a connection on it; remove those connections first.':
      'Supprimer {name}\u00a0? Dagu refuse tant qu’un espace de travail a une connexion dessus\u00a0; supprimez d’abord ces connexions.',
    'Could not create the shared key.': 'Impossible de créer la clé partagée.',
    'Dagu created the shared key {name}. Pick where to share it, or close and share it later from Shared keys.':
      'Dagu a créé la clé partagée {name}. Choisissez avec qui la partager, ou fermez et partagez-la plus tard depuis Clés partagées.',
    'Create and share': 'Créer et partager',
    'A namespace already has a connection on this key, so Share picks namespaces one by one.':
      'Un espace de noms a déjà une connexion sur cette clé, le partage choisit donc les espaces de noms un par un.',
    'A workspace with uppercase letters cannot hold connections, since DAG workspace labels are lowercased.':
      'Un espace de travail avec des majuscules ne peut pas avoir de connexions, car les libellés d’espace de travail des DAG sont en minuscules.',
    'Each namespace created later': 'Chaque espace de noms créé plus tard',
    'Sign in': 'Se connecter',
    'Sign in with OAuth, for a server that follows the MCP specification for sign-in.':
      'Se connecter avec OAuth, pour un serveur qui suit la spécification d’autorisation MCP.',
    'A token that Dagu sends as authorization: Bearer.':
      'Un jeton que Dagu envoie dans l’en-tête authorization, avec le schéma Bearer.',
    Headers: 'En-têtes',
    'Fixed headers, such as an API key header.':
      'Des en-têtes fixes, comme un en-tête de clé d’API.',
    'No credential, for a server that needs none.':
      'Aucun identifiant, pour un serveur qui n’en demande pas.',
    Credential: 'Identifiants',
    'Name of header {number}': 'Nom de l’en-tête {number}',
    'Value of header {number}': 'Valeur de l’en-tête {number}',
    'Remove header {number}': 'Retirer l’en-tête {number}',
    'A header name starts with a letter, and has up to 64 letters, digits, and hyphens.':
      'Un nom d’en-tête commence par une lettre et compte jusqu’à 64 lettres, chiffres et tirets.',
    'Add header': 'Ajouter un en-tête',
    'At most {limit} headers. Dagu never shows a value again.':
      'Au plus {limit} en-têtes. Dagu n’affiche plus jamais une valeur.',
    'Dagu lists the server’s tools when the connection is created, and sends the credential only to this URL. Pages show only its host.':
      'Dagu liste les outils du serveur à la création de la connexion et n’envoie les identifiants qu’à cette URL. Les pages n’en montrent que l’hôte.',
    'Token set': 'Jeton défini',
    'Headers {names}': 'En-têtes {names}',
    'No credential': 'Aucun identifiant',
    'Could not list the tools.': 'Impossible de lister les outils.',
    '1 tool': '1 outil',
    '{count} tools': '{count} outils',
    'Rotate the credential of {name}': 'Renouveler les identifiants de {name}',
    'The new values replace every stored one, and Dagu lists the server’s tools with them.':
      'Les nouvelles valeurs remplacent toutes celles enregistrées, et Dagu liste avec elles les outils du serveur.',
    'Could not rotate the credential.':
      'Impossible de renouveler les identifiants.',
    'Rotate credentials': 'Renouveler les identifiants',
    'Credential rejected': 'Identifiants refusés',
    'Remove {name}? Its credential and tool list are deleted, and DAGs that name it fail when they start.':
      'Supprimer {name}\u00a0? Ses identifiants et sa liste d’outils sont supprimés, et les DAG qui la nomment échouent au démarrage.',
    'Two headers have the name {name}. Header names ignore case.':
      'Deux en-têtes portent le nom {name}. Les noms d’en-tête ignorent la casse.',
    'New MCP server URL': 'Nouvelle URL du serveur MCP',
    'The connection holds no URL that Dagu can read. Enter the server’s URL again.':
      'La connexion ne contient aucune URL lisible par Dagu. Saisissez de nouveau l’URL du serveur.',
    'Optional. Leave it empty to keep the URL of {host}.':
      'Facultatif. Laissez vide pour conserver l’URL de {host}.',
  },
});
