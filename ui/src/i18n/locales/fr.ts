// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { backfillMessages } from '@/features/backfills/messages';
import { addWorkerMessages } from '@/features/workers/add-worker/messages';
import { workerScreenMessages } from '@/features/workers/screens/messages';
import { identityMessages } from '@/features/identities/messages';
import { mcpClientMessages } from '@/features/mcp-clients/messages';
import { workspaceMessages } from '@/features/workflow-workspace/messages';
import { connectionMessages } from '@/pages/connections/messages';
import { libraryMessages } from '@/pages/library/messages';
import { skillMessages } from '@/pages/skills/messages';
import { sandboxMessages } from '@/pages/sandboxes/messages';
import { terminalMessages } from '@/features/terminal/messages';
import { gitSyncMessages } from '@/pages/git-sync/messages';
import { namespaceMessages } from '@/pages/namespaces/messages';
import { inventoryMessages } from '@/pages/nodes/inventories/messages';
import { nodeTestMessages, workerNodeMessages } from '@/pages/nodes/messages';
import { workerAdminMessages } from '@/features/workers/messages';
import type { BaseStaticMessage, StaticMessage } from './en';

export const baseFrench = {
  'Plan & features': 'Offre et fonctionnalités',
  'Manage plan & features': 'Gérer l’offre et les fonctionnalités',
  'Checking license…': 'Vérification de la licence…',
  'License status unavailable': 'Statut de la licence indisponible',
  Community: 'Community',
  Licensed: 'Sous licence',
  Trial: 'Essai',
  'Expires today': 'Expire aujourd’hui',
  'Ask your administrator to manage the license and available features.':
    'Demandez à votre administrateur de gérer la licence et les fonctionnalités disponibles.',
  'Manage license': 'Gérer la licence',
  'Start free trial': 'Démarrer l’essai gratuit',
  'View plans': 'Voir les offres',
  'Renew license': 'Renouveler la licence',
  'Activate a key': 'Activer une clé',
  'Audit logs': 'Journaux d’audit',
  'Trace who changed or ran workflows.':
    'Retracer qui a modifié ou exécuté des workflows.',
  'Role-based access': 'Accès basé sur les rôles',
  'Control what teammates can view and change.':
    'Contrôler ce que les membres de l’équipe peuvent voir et modifier.',
  'Single sign-on': 'Authentification unique (SSO)',
  'Sign in through your organization’s identity provider.':
    'Se connecter via le fournisseur d’identité de votre organisation.',
  'Incident routing': 'Routage des incidents',
  'Open and resolve incidents when workflows fail.':
    'Ouvrir et résoudre des incidents quand des workflows échouent.',
  'License status updated.': 'Statut de la licence mis à jour.',
  Included: 'Inclus',
  'Setup guide': 'Guide de configuration',
  'Open feature': 'Ouvrir la fonctionnalité',
  'This license is configured via an environment variable (DAGU_LICENSE or DAGU_LICENSE_KEY). To deactivate, remove the environment variable and restart Dagu.':
    'Cette licence est configurée par une variable d’environnement (DAGU_LICENSE ou DAGU_LICENSE_KEY). Pour la désactiver, supprimez la variable d’environnement et redémarrez Dagu.',
  'This will deactivate the license on this server. Paid features will become unavailable. Existing API keys remain active.':
    'La licence sera désactivée sur ce serveur. Les fonctionnalités payantes deviendront indisponibles. Les clés d’API existantes restent actives.',
  'Without a license, every user you add is an admin.':
    'Sans licence, chaque utilisateur que vous ajoutez est administrateur.',
  'contact your administrator': 'contacter votre administrateur',
  'Artifact preview': 'Aperçu de l’artefact',
  'Task artifacts': 'Artefacts de la tâche',
  'Referenced artifacts are not available for this DAG run yet.':
    'Les artefacts référencés ne sont pas encore disponibles pour cette exécution.',
  'Open DAG run': 'Ouvrir l’exécution',
  'Back to files': 'Retour aux fichiers',
  '↑↓ / j k navigate · ←→ folders · Enter preview':
    '↑↓ / j k\u00a0: naviguer · ←→\u00a0: dossiers · Entrée\u00a0: aperçu',
  '↑↓ / j k navigate · ←→ folders · Enter preview · / filter':
    '↑↓ / j k\u00a0: naviguer · ←→\u00a0: dossiers · Entrée\u00a0: aperçu · /\u00a0: filtrer',
  'Incoming webhook': 'Webhook entrant',
  'Bot destination': 'Destination du bot',
  'Webhook destination': 'Destination du webhook',
  'Local command': 'Commande locale',
  Command: 'Commande',
  'The Dagu server runs this command. Unix uses sh -c and Windows uses PowerShell. The server stops it after 30 seconds, and a non-zero exit fails delivery.':
    'Le serveur Dagu exécute cette commande, avec sh -c sous Unix et PowerShell sous Windows. Il l’arrête au bout de 30 secondes, et un code de sortie non nul fait échouer l’envoi.',
  'The command runs as written. Run values are environment variables, such as {dagEnv}, {statusEnv}, {errorEnv}, DAG_RUN_ID, and RUN_URL. Quote them, as in {quotedError}. {logEnv} is a temporary file with up to 1 MiB of the run log, including lifecycle-handler output, and is removed after the command exits. On Windows, PowerShell reads these as {windowsEnv} and so on.':
    'La commande s’exécute telle qu’elle est écrite. Les valeurs de l’exécution sont transmises par des variables d’environnement, comme {dagEnv}, {statusEnv}, {errorEnv}, DAG_RUN_ID et RUN_URL. Mettez-les entre guillemets, comme dans {quotedError}. {logEnv} est un fichier temporaire qui contient jusqu’à 1\u00a0Mio du journal de l’exécution, sortie des gestionnaires de cycle de vie comprise, et qui est supprimé une fois la commande terminée. Sous Windows, PowerShell les lit sous la forme {windowsEnv}, etc.',
  'Only admins can change or test local command channels.':
    'Seuls les administrateurs peuvent modifier ou tester les canaux de commande locale.',
  'This server does not run local commands. Enable permissions.write_dags and permissions.run_dags to deliver to this channel.':
    'Ce serveur n’exécute pas de commandes locales. Activez permissions.write_dags et permissions.run_dags pour envoyer vers ce canal.',
  'Set the rules of the selected namespace.':
    'Définir les règles de l’espace de noms sélectionné.',
  'Set Global defaults and workspace overrides.':
    'Définir les valeurs par défaut globales et les surcharges par espace de travail.',
  'Manage Slack, email, webhook, Telegram, and local command destinations.':
    'Gérer les destinations Slack, e-mail, webhook, Telegram et commande locale.',
  'Channel actions for {channel}': 'Actions du canal {channel}',
  'Delete channel': 'Supprimer le canal',
  '{count} channel': '{count} canal',
  '{count} channels': 'Total\u00a0: {count}',
  'Create reusable destinations, then choose events in Rules.':
    'Créez des destinations réutilisables, puis choisissez les événements dans «\u00a0Règles\u00a0».',
  'View rules': 'Voir les règles',
  'Search channels': 'Rechercher des canaux',
  'No matching channels': 'Aucun canal correspondant',
  'Try a different name or provider.':
    'Essayez un autre nom ou un autre fournisseur.',
  'Add a channel to create your first notification destination.':
    'Ajoutez un canal pour créer votre première destination de notification.',
  'Edit channel': 'Modifier le canal',
  'Save a destination, then use it in notification rules.':
    'Enregistrez une destination, puis utilisez-la dans les règles de notification.',
  'Create channel': 'Créer le canal',
  'Email delivery': 'Envoi des e-mails',
  'Shared sender for email channels.': 'Expéditeur commun aux canaux e-mail.',
  'Configure email delivery before testing an email channel.':
    'Configurez l’envoi des e-mails avant de tester un canal e-mail.',
  'Adding a channel does not send notifications. Set up a rule to start delivery.':
    'L’ajout d’un canal n’envoie aucune notification. Configurez une règle pour lancer les envois.',
  'Go to Rules': 'Aller aux règles',
  'Choose where this server sends workflow updates, and when.':
    'Choisir où ce serveur envoie les notifications des workflows, et à quel moment.',
  'Applies to': 'S’applique à',
  'Global defaults': 'Valeurs par défaut globales',
  'Used unless a workflow has its own rules.':
    'Utilisées sauf si un workflow a ses propres règles.',
  'Used unless a workspace or workflow has its own rules.':
    'Utilisées sauf si un espace de travail ou un workflow a ses propres règles.',
  'Workspace rules apply unless a workflow has its own rules.':
    'Les règles de l’espace de travail s’appliquent sauf si un workflow a ses propres règles.',
  'Add rule': 'Ajouter une règle',
  'Choose a destination for this rule.':
    'Choisissez une destination pour cette règle.',
  'Every channel already has a rule. Edit an existing rule or create another channel.':
    'Chaque canal a déjà une règle. Modifiez une règle existante ou créez un autre canal.',
  'Rule for {channel}': 'Règle pour {channel}',
  'Rule actions for {channel}': 'Actions de la règle pour {channel}',
  'Delete rule': 'Supprimer la règle',
  'Notify on': 'Événements à notifier',
  'Send a notification when any selected event occurs.':
    'Une notification est envoyée dès qu’un des événements sélectionnés se produit.',
  'This channel is missing. Choose another destination.':
    'Ce canal est introuvable. Choisissez une autre destination.',
  'This channel is off. Enable it in Channels to receive notifications.':
    'Ce canal est désactivé. Activez-le sur la page Canaux pour recevoir des notifications.',
  'Test channel': 'Tester le canal',
  'Sending...': 'Envoi…',
  'Sends a sample notification to this destination.':
    'Envoie une notification de test à cette destination.',
  'Test delivered': 'Test envoyé',
  'Delivery failed': 'Échec de l’envoi',
  'Failed to send test notification':
    'Impossible d’envoyer la notification de test',
  'Inheriting Global rules': 'Hérite des règles globales',
  'Workspace override': 'Surcharge de l’espace de travail',
  'Configure workspace rules to choose different events or destinations.':
    'Configurez des règles pour l’espace de travail afin de choisir d’autres événements ou destinations.',
  'These rules replace Global defaults for this workspace.':
    'Ces règles remplacent les valeurs par défaut globales pour cet espace de travail.',
  'Configure workspace': 'Configurer l’espace de travail',
  'Use Global rules': 'Utiliser les règles globales',
  'Notification rules': 'Règles de notification',
  '{count} rule': '{count} règle',
  '{count} rules': 'Règles\u00a0: {count}',
  'Rule settings': 'Réglages des règles',
  'Turn off all rules': 'Désactiver toutes les règles',
  'Turn on all rules': 'Activer toutes les règles',
  'All rules are off for this scope. Notifications will not be sent.':
    'Toutes les règles sont désactivées pour cette portée. Aucune notification ne sera envoyée.',
  'No notification rules yet': 'Aucune règle de notification pour l’instant',
  'Add a rule to choose a destination and the events to send.':
    'Ajoutez une règle pour choisir une destination et les événements à envoyer.',
  'One rule per channel. Select multiple events for each destination.':
    'Une règle par canal. Vous pouvez sélectionner plusieurs événements par destination.',
  'All changes saved': 'Toutes les modifications sont enregistrées',
  'Rules take effect after saving.':
    'Les règles s’appliquent après l’enregistrement.',
  'Namespace rules saved': 'Règles de l’espace de noms enregistrées',
  'Global rules saved': 'Règles globales enregistrées',
  'Workspace rules saved': 'Règles de l’espace de travail enregistrées',
  'Workspace now inherits Global rules':
    'L’espace de travail hérite désormais des règles globales',
  'Failed to resume the scheduler': 'Impossible de reprendre le planificateur',
  'Failed to update the scheduler pause state':
    'Impossible de modifier l’état de pause du planificateur',
  'Log options': 'Options du journal',
  'Lines per page': 'Lignes par page',
  'Live output for the submitted DAG run.':
    'Sortie en direct de l’exécution soumise.',
  'Loading run...': 'Chargement de l’exécution…',
  Pause: 'Mettre en pause',
  'Pause scheduled runs for every DAG? Manual, webhook, and sub-DAG runs keep working.':
    'Mettre en pause les exécutions planifiées de tous les DAG\u00a0? Les exécutions manuelles, par webhook et de sous-DAG continuent de fonctionner.',
  'Pause Scheduler': 'Mettre le planificateur en pause',
  'Pause scheduler-driven run creation':
    'Mettre en pause la création d’exécutions par le planificateur',
  'Pause the scheduler': 'Mettre le planificateur en pause',
  'paused by {user}': 'Mis en pause par {user}',
  'Please try again or check the server connection.':
    'Réessayez ou vérifiez la connexion au serveur.',
  'Queued scheduled runs are dropped and catch-up windows are discarded. Nothing replays on resume.':
    'Les exécutions planifiées en file d’attente sont supprimées et les fenêtres de récupération des exécutions manquées sont abandonnées. Rien n’est rejoué à la reprise.',
  Resume: 'Reprendre',
  'Resume scheduled runs for every DAG? Schedules pick up from the next tick.':
    'Reprendre les exécutions planifiées de tous les DAG\u00a0? Les planifications repartent du prochain cycle.',
  'Resume Scheduler': 'Reprendre le planificateur',
  'Resume scheduler-driven run creation':
    'Reprendre la création d’exécutions par le planificateur',
  'Resume the scheduler': 'Reprendre le planificateur',
  'Run progress': 'Progression de l’exécution',
  'Run progress stack': 'Pile des progressions d’exécution',
  'Run output': 'Sortie de l’exécution',
  'Scheduler is paused. No scheduled runs will start.':
    'Le planificateur est en pause. Aucune exécution planifiée ne démarrera.',
  Visualization: 'Visualisation',
  'Open run progress for {dagRunId}':
    'Ouvrir la progression de l’exécution {dagRunId}',
  'Dismiss run progress': 'Masquer la progression de l’exécution',
  'Step output': 'Sortie de l’étape',
  'Output for {step}': 'Sortie de l’étape {step}',
  '{count} failed': '{count} en échec',
  'Back to live': 'Revenir au direct',
  'Reading output': 'Lecture de la sortie',
  'New output available': 'Nouvelle sortie disponible',
  'Waiting for execution...': 'En attente d’exécution…',
  'Waiting for output...': 'En attente de sortie…',
  'No output recorded.': 'Aucune sortie enregistrée.',
  'Connection interrupted. Retrying...':
    'Connexion interrompue. Nouvelle tentative…',
  'Step details': 'Détails de l’étape',
  'View details': 'Voir les détails',
  ' (custom)': ' (personnalisé)',
  ' • Auto-refresh is disabled after loading older events':
    ' • L’actualisation automatique est désactivée après le chargement d’événements plus anciens',
  ' • Refreshing every 5 seconds': ' • Actualisation toutes les 5 secondes',
  ', and': ', et',
  '! Please': '\u00a0! Veuillez',
  '? This action cannot be undone.': '\u00a0? Cette action est irréversible.',
  '? This cannot be undone.': '\u00a0? Cette action est irréversible.',
  '. Are you sure?': '. Voulez-vous vraiment continuer\u00a0?',
  '. Discard changes?': '. Abandonner les modifications\u00a0?',
  '. Leave blank to keep the default Dagu payload.':
    '. Laissez vide pour conserver la charge utile par défaut de Dagu.',
  '. Password reset is available for all admins.':
    '. La réinitialisation du mot de passe est disponible pour tous les administrateurs.',
  '. Please': '. Veuillez',
  '· Run': '· Exécuter',
  '” will be removed for everyone with access to this workspace scope. Workflows are not affected.':
    '\u00a0» sera supprimé pour toutes les personnes ayant accès à la portée de cet espace de travail. Les workflows ne sont pas affectés.',
  '(empty message)': '(message vide)',
  '(empty)': '(vide)',
  '(estimated)': '(estimation)',
  '(more available)': '(autres lignes disponibles)',
  '(optional) can be used as an idempotency key.':
    '(facultatif) peut servir de clé d’idempotence.',
  main: 'DAG principal',
  '(Running)': '(En cours)',
  '(sha256=<hex>)': '(sha256=<hex>)',
  '(ungrouped)': '(sans groupe)',
  '(you)': '(vous)',
  '). To deactivate, remove the environment variable and restart Dagu.':
    '). Pour la désactiver, supprimez la variable d’environnement et redémarrez Dagu.',
  '←→ Select': '←→ Sélectionner',
  '←→ Scroll': '←→ Défiler',
  '↑↓ Navigate': '↑↓ Naviguer',
  '↻ until': '↻ jusqu’à',
  '↻ while': '↻ tant que',
  '+Click: new tab': '+clic\u00a0: nouvel onglet',
  '1. Scope': '1. Portée',
  '100 lines': '100 lignes',
  '1000 lines': '1\u00a0000 lignes',
  '10000 lines': '10\u00a0000 lignes',
  '2. Send notifications': '2. Envoyer les notifications',
  '3. Effective rules': '3. Règles effectives',
  '500 lines': '500 lignes',
  '5000 lines': '5\u00a0000 lignes',
  'A view with this name already exists.':
    'Une vue portant ce nom existe déjà.',
  aborted: 'interrompu',
  'Accepted Surfaces': 'Interfaces acceptées',
  Action: 'Action',
  Actions: 'Actions',
  Activate: 'Activer',
  'Activating...': 'Activation…',
  active: 'en service',
  Active: 'Actif',
  'Active only': 'Actifs uniquement',
  'Active Runs': 'Exécutions actives',
  Activity: 'Activité',
  Actor: 'Auteur',
  Add: 'Ajouter',
  'Add "': 'Ajouter «\u00a0',
  'Add an incident connection before configuring routing.':
    'Ajoutez une connexion d’incidents avant de configurer le routage.',
  'Add another route': 'Ajouter une autre route',
  'Add channel': 'Ajouter un canal',
  'Add connection': 'Ajouter une connexion',
  'Add custom': 'Ajouter une destination',
  'Add custom destination': 'Ajouter une destination personnalisée',
  'Add new tab': 'Ajouter un onglet',
  'Add node': 'Ajouter un nœud',
  'Add profile': 'Ajouter un profil',
  'Add remote node': 'Ajouter un nœud distant',
  'Add route': 'Ajouter une route',
  'Add secret ref': 'Ajouter une référence de secret',
  'Add user': 'Ajouter un utilisateur',
  Admin: 'Administrateur',
  'Admin - Full access': 'Administrateur – accès complet',
  Agent: 'Agent',
  'Agent conversations': 'Conversations de l’agent',
  'Algorithm:': 'Algorithme\u00a0:',
  All: 'Tout',
  'All audit entries': 'Toutes les entrées d’audit',
  'All Categories': 'Toutes les catégories',
  'All runs are displayed.': 'Toutes les exécutions sont affichées.',
  'All outcomes': 'Tous les résultats',
  'All requests have been submitted': 'Toutes les demandes ont été envoyées',
  'All artifacts': 'Tous les artefacts',
  'All runs': 'Toutes les exécutions',
  'All Statuses': 'Tous les statuts',
  'Without backfills': 'Sans les rattrapages',
  'Backfill runs only': 'Exécutions de rattrapage uniquement',
  'Backfill runs': 'Exécutions de rattrapage',
  'All workflows': 'Tous les workflows',
  'All workflows are displayed.': 'Tous les workflows sont affichés.',
  'All workspaces': 'Tous les espaces de travail',
  'Allow callers to select an approved profile with':
    'Permettre aux appelants de choisir un profil approuvé avec',
  'Allow for this Dagu session': 'Autoriser pour cette session Dagu',
  'Allow HTTP': 'Autoriser HTTP',
  'Allow once': 'Autoriser une fois',
  'Allow private network': 'Autoriser le réseau privé',
  'Allowed Values': 'Valeurs autorisées',
  any: 'tout type',
  Any: 'Tous',
  'Anyone holding this webhook credential can run the DAG with every profile selected here.':
    'Toute personne qui détient les identifiants de ce webhook peut exécuter le DAG avec chacun des profils sélectionnés ici.',
  'API Base URL': 'URL de base de l’API',
  'API Key Created': 'Clé d’API créée',
  'API Keys': 'Clés d’API',
  'API URL': 'URL de l’API',
  Apply: 'Appliquer',
  Approval: 'Approbation',
  Approve: 'Approuver',
  'Approve: {step}': 'Approuver\u00a0: {step}',
  'Approving...': 'Approbation…',
  'Approved by:': 'Approuvé par\u00a0:',
  'Are you sure you want to': 'Voulez-vous vraiment',
  'Are you sure you want to delete': 'Voulez-vous vraiment supprimer',
  'Are you sure you want to delete this webhook? Any applications using this webhook token will immediately lose access.':
    'Voulez-vous vraiment supprimer ce webhook\u00a0? Toutes les applications qui utilisent le jeton de ce webhook perdront immédiatement l’accès.',
  'Array Items': 'Éléments du tableau',
  'Artifact storage is not enabled for this DAG run.':
    'Le stockage des artefacts n’est pas activé pour cette exécution.',
  Artifacts: 'Artefacts',
  'Artifacts will appear here after a run writes files into {directory}.':
    'Les artefacts apparaîtront ici dès qu’une exécution écrira des fichiers dans {directory}.',
  Asc: 'Croiss.',
  'at sign-in.': 'à la connexion.',
  'Attach logs': 'Joindre les journaux',
  Attempt: 'Tentative',
  'Attempt ID': 'ID de tentative',
  'Attempt:': 'Tentative\u00a0:',
  Attribution: 'Attribution',
  Audit: 'Audit',
  'Audit entry': 'Entrée d’audit',
  'Audit entry views': 'Vues de l’entrée d’audit',
  'Audit Logs': 'Journaux d’audit',
  'Audit quick filters': 'Filtres rapides de l’audit',
  Auth: 'Authentification',
  'Auth mode': 'Mode d’authentification',
  'Auth:': 'Authentification\u00a0:',
  Authentication: 'Authentification',
  'Auto-generated if empty': 'Généré automatiquement si vide',
  'Auto-sync': 'Synchronisation automatique',
  'Available actions': 'Actions disponibles',
  'Available Tools (': 'Outils disponibles (',
  Back: 'Retour',
  'Back one level (Esc)': 'Remonter d’un niveau (Échap)',
  'Back to queues': 'Retour aux files d’attente',
  Backlinks: 'Rétroliens',
  Base: 'Base',
  'Base config scope': 'Portée de la configuration de base',
  'Base Configuration': 'Configuration de base',
  'Basic Auth': 'Authentification Basic',
  'Batch action': 'Action groupée',
  Bcc: 'Cci',
  'Bearer Token': 'Jeton Bearer',
  'Binary artifact': 'Artefact binaire',
  'Binary file. Content comparison is not available.':
    'Fichier binaire. La comparaison du contenu n’est pas disponible.',
  Blank: 'Vierge',
  Branch: 'Branche',
  breadcrumb: 'fil d’Ariane',
  by: 'par',
  'By request': 'Sur demande',
  'By:': 'Par\u00a0:',
  'Bypass step preconditions': 'Ignorer les préconditions des étapes',
  bytes: 'o',
  'Calling:': 'Appel\u00a0:',
  Cancel: 'Annuler',
  capacity: 'capacité',
  Capacity: 'Capacité',
  Category: 'Catégorie',
  Cc: 'Cc',
  'Change status': 'Modifier le statut',
  channel: 'canal',
  'Channel name': 'Nom du canal',
  Channels: 'Canaux',
  Chat: 'Chat',
  'Chat ID': 'ID du chat',
  Checked: 'Vérifié',
  'Checking whether the selected DAG runs still have their original DAG files.':
    'Vérification de la disponibilité des fichiers DAG d’origine des exécutions sélectionnées.',
  'Choose a file from the left panel':
    'Choisissez un fichier dans le panneau de gauche',
  'Choose how requests authenticate to this webhook. If you enable HMAC, callers must send':
    'Choisissez comment les requêtes s’authentifient auprès de ce webhook. Si vous activez HMAC, les appelants doivent envoyer',
  'Choose visible columns and arrange their display order.':
    'Choisissez les colonnes visibles et leur ordre d’affichage.',
  Clear: 'Effacer',
  'Clear all': 'Tout effacer',
  'Clear all filters': 'Effacer tous les filtres',
  'Clear all labels': 'Effacer toutes les étiquettes',
  'Clear filter': 'Effacer le filtre',
  'Clear headers': 'Effacer les en-têtes',
  'Clear HMAC': 'Effacer le secret HMAC',
  'Clear password': 'Effacer le mot de passe',
  'Clear search (Esc)': 'Effacer la recherche (Échap)',
  'Clear selection': 'Effacer la sélection',
  'Click any path to copy to clipboard':
    'Cliquez sur un chemin pour le copier dans le presse-papiers',
  'Click to view sub DAG run (Cmd/Ctrl+Click to open in new tab)':
    'Cliquez pour voir l’exécution de sous-DAG (Cmd/Ctrl+clic pour l’ouvrir dans un nouvel onglet)',
  'Click: Inspect step details': 'Clic\u00a0: afficher les détails de l’étape',
  'Client ID': 'ID client',
  Close: 'Fermer',
  'Close (Ctrl+Shift+D)': 'Fermer (Ctrl+Maj+D)',
  'Close (Esc)': 'Fermer (Échap)',
  'Close All': 'Tout fermer',
  'Close All Tabs': 'Fermer tous les onglets',
  'Close artifact preview': 'Fermer l’aperçu de l’artefact',
  'Close Other Tabs': 'Fermer les autres onglets',
  'Close Others': 'Fermer les autres',
  'Close step details': 'Fermer les détails de l’étape',
  'Close Tab': 'Fermer l’onglet',
  Cockpit: 'Cockpit',
  'Collapse All': 'Tout réduire',
  Columns: 'Colonnes',
  'Command:': 'Commande\u00a0:',
  commands: 'commandes',
  'Commands (': 'Commandes (',
  'Commands:': 'Commandes\u00a0:',
  'Commit Message': 'Message de commit',
  community: 'community',
  'Community Edition': 'Édition Community',
  'Complete task': 'Terminer la tâche',
  completed: 'terminé',
  'Page not found': 'Page introuvable',
  'Nothing exists at {path}. Check the address or start from your workflows.':
    'Aucune page n’existe à l’adresse {path}. Vérifiez l’adresse ou repartez de vos workflows.',
  'Go to Workflows': 'Aller aux workflows',
  'Workflow not found': 'Workflow introuvable',
  'No workflow named {name} exists. It may have been renamed or deleted.':
    'Aucun workflow ne s’appelle {name}. Il a peut-être été renommé ou supprimé.',
  'Back to Workflows': 'Retour aux workflows',
  "Couldn't load this workflow": 'Impossible de charger ce workflow',
  'Run not found': 'Exécution introuvable',
  'This run may have been deleted.':
    'Cette exécution a peut-être été supprimée.',
  "Couldn't load this run": 'Impossible de charger cette exécution',
  'Open workflow': 'Ouvrir le workflow',
  'Recent runs': 'Exécutions récentes',
  "Couldn't load workflows": 'Impossible de charger les workflows',
  "Couldn't load runs": 'Impossible de charger les exécutions',
  "Couldn't load Git sync status":
    'Impossible de charger le statut de la synchronisation Git',
  "Couldn't load the base config":
    'Impossible de charger la configuration de base',
  "Couldn't load views": 'Impossible de charger les vues',
  'View not found': 'Vue introuvable',
  'This view may have been deleted.': 'Cette vue a peut-être été supprimée.',
  'Go to Overview': 'Aller à la vue d’ensemble',
  'The server did not respond.': 'Le serveur n’a pas répondu.',
  'Completed by:': 'Terminé par\u00a0:',
  'Completed:': 'Terminé\u00a0:',
  'Completing…': 'Finalisation…',
  'Compress rows': 'Réduire les lignes',
  'Compute the HMAC from the exact signature input shown below. A selected profile is prefixed to the raw request body so the header cannot be changed without invalidating the signature.':
    'Calculez le HMAC à partir de l’entrée de signature exacte affichée ci-dessous. Un profil sélectionné est ajouté en préfixe au corps brut de la requête\u00a0: l’en-tête ne peut donc pas être modifié sans invalider la signature.',
  'computed from the exact signature input shown below. Requests with':
    'calculé à partir de l’entrée de signature exacte affichée ci-dessous. Les requêtes avec',
  'Condition:': 'Condition\u00a0:',
  Conditions: 'Conditions',
  Config: 'Configuration',
  Configuration: 'Configuration',
  Configure: 'Configurer',
  'Configure a runtime profile entry.':
    'Configurez une entrée du profil d’exécution.',
  'Configure workflow override': 'Configurer une surcharge pour le workflow',
  'Configure runtime profile metadata and protection.':
    'Configurez les métadonnées et la protection du profil d’exécution.',
  'Configure the DAG run before submitting it.':
    'Configurez l’exécution avant de la soumettre.',
  Configured: 'Configuré',
  'Confirm Password': 'Confirmer le mot de passe',
  'Confirm the requested action.': 'Confirmez l’action demandée.',
  Connection: 'Connexion',
  'Connection disabled': 'Connexion désactivée',
  Connections: 'Connexions',
  'Connections are configured once, then selected by namespace or workflow incident routing.':
    'Les connexions sont configurées une seule fois, puis sélectionnées par le routage des incidents de l’espace de noms ou du workflow.',
  'Connections are configured once, then selected by Global, workspace, or workflow incident routing.':
    'Les connexions sont configurées une seule fois, puis sélectionnées par le routage des incidents global, d’espace de travail ou de workflow.',
  'console.dagu.sh': 'console.dagu.sh',
  'Continue scanning': 'Poursuivre l’analyse',
  'Coordinator Service': 'Service coordinateur',
  Copied: 'Copié',
  'Copied!': 'Copié\u00a0!',
  Copy: 'Copier',
  'Copy content': 'Copier le contenu',
  'Copy JSON': 'Copier le JSON',
  'Copy link': 'Copier le lien',
  'Copy message': 'Copier le message',
  'Copy URL': 'Copier l’URL',
  'Copy value': 'Copier la valeur',
  'Copy value for {name}': 'Copier la valeur de {name}',
  'Copy YAML': 'Copier le YAML',
  'Correlation ID': 'ID de corrélation',
  'CPU Usage': 'Utilisation du processeur',
  Create: 'Créer',
  'Create a channel before adding notification routes.':
    'Créez un canal avant d’ajouter des routes de notification.',
  'Create a workflow override only when this workflow needs different events or destinations. The effective order is workflow, then namespace.':
    'Ne créez une surcharge du workflow que si ce workflow a besoin d’autres événements ou d’autres destinations. L’ordre de priorité est\u00a0: workflow, puis espace de noms.',
  'Create a workflow override only when this workflow needs different events or destinations. The effective order is workflow, then workspace, then Global.':
    'Ne créez une surcharge du workflow que si ce workflow a besoin d’autres événements ou d’autres destinations. L’ordre de priorité est\u00a0: workflow, puis espace de travail, puis Global.',
  'Create an incoming-webhook Workflow in Teams, select its destination, save it, and copy the generated URL. Dagu sends the compatible MessageCard format automatically.':
    'Dans Teams, créez un workflow de webhook entrant, sélectionnez sa destination, enregistrez-le et copiez l’URL générée. Dagu utilise automatiquement le format MessageCard compatible.',
  'Create and test notification channels before using them in routes.':
    'Créez et testez des canaux de notification avant de les utiliser dans des routes.',
  'Create API Key': 'Créer une clé d’API',
  'Create key': 'Créer la clé',
  'Create new DAG': 'Créer un DAG',
  'Create New Wiki page': 'Créer une page du wiki',
  'Create user': 'Créer un utilisateur',
  'Create view': 'Créer une vue',
  'Create your first Wiki page': 'Créer votre première page du wiki',
  'Create your first workflow': 'Créez votre premier workflow',
  Created: 'Créé',
  'Created:': 'Créé\u00a0:',
  'Credential ID': 'ID des identifiants',
  Ctrl: 'Ctrl',
  Current: 'Actuel',
  'Current item': 'Élément en cours',
  'Current License': 'Licence actuelle',
  'Current owner:': 'Propriétaire actuel\u00a0:',
  'Current time': 'Heure actuelle',
  Custom: 'Personnalisé',
  'Custom...': 'Personnalisé…',
  'Custom Destinations': 'Destinations personnalisées',
  'Custom lines per page': 'Nombre personnalisé de lignes par page',
  'Custom range': 'Plage personnalisée',
  'Custom run IDs are disabled.':
    'Les ID d’exécution personnalisés sont désactivés.',
  'Customize events': 'Personnaliser les événements',
  D: 'D',
  DAG: 'DAG',
  'DAG default': 'Par défaut du DAG',
  'Workflow incidents': 'Incidents du workflow',
  'Workflow name': 'Nom du workflow',
  'DAG name filter': 'Filtre sur le nom du DAG',
  'DAG Name Override (optional)': 'Surcharge du nom du DAG (facultative)',
  'DAG not found in this workspace.':
    'DAG introuvable dans cet espace de travail.',
  'Workflow notifications': 'Notifications du workflow',
  'Workflow override': 'Surcharge du workflow',
  'DAG Properties': 'Propriétés du DAG',
  'DAG Runs': 'Exécutions',
  'Secret refs': 'Références de secrets',
  'DAG Tabs': 'Onglets de DAG',
  'Run ID (optional)': 'ID d’exécution (facultatif)',
  'Scheduled at (optional)': 'Heure planifiée (facultative)',
  'None (run now)': 'Aucune (exécuter maintenant)',
  'Other time': 'Autre heure',
  "The listed times follow the DAG's default profile. The run's window follows the selected profile.":
    'Les heures listées suivent le profil par défaut du DAG. La fenêtre de l’exécution suit le profil sélectionné.',
  'latest, 2026-11-09, 2026-11-09T02:00, or RFC 3339':
    'latest, 2026-11-09, 2026-11-09T02:00 ou RFC 3339',
  'The run gets the schedule time and window of this slot.':
    'L’exécution reçoit l’heure planifiée et la fenêtre de ce créneau.',
  'DAG:': 'DAG\u00a0:',
  'Run error': 'Erreur d’exécution',
  'Run precondition not met': 'Précondition de l’exécution non remplie',
  'Execution in progress': 'Exécution en cours',
  'DAGRun is queued for execution': 'L’exécution est en file d’attente',
  'Execution was aborted': 'L’exécution a été interrompue',
  'Waiting for manual action': 'En attente d’une action manuelle',
  'Waiting for a worker': 'En attente d’un worker',
  'Execution was rejected': 'L’exécution a été rejetée',
  Workflow: 'Workflow',
  DAGs: 'DAG',
  'Dagu runs workflows defined in YAML. Create one from scratch or start from the documentation examples.':
    'Dagu exécute des workflows définis en YAML. Créez-en un de zéro ou partez des exemples de la documentation.',
  'Dagu uses the most specific configured scope: workflow, then workspace, then Global.':
    'Dagu utilise la portée configurée la plus spécifique\u00a0: workflow, puis espace de travail, puis Global.',
  'Dagu v': 'Dagu v',
  'DAGU-XXXX-XXXX-XXXX-XXXX': 'DAGU-XXXX-XXXX-XXXX-XXXX',
  Data: 'Données',
  Date: 'Date',
  'Date preset': 'Période prédéfinie',
  'Date range mode': 'Mode de sélection des dates',
  'Deactivate License': 'Désactiver la licence',
  'Deactivating...': 'Désactivation…',
  Default: 'Par défaut',
  'Default for every workflow unless a workspace or workflow is configured.':
    'Valeur par défaut pour chaque workflow, sauf si un espace de travail ou un workflow est configuré.',
  'Default Layer': 'Couche par défaut',
  'Default only': 'Par défaut uniquement',
  'Default profile': 'Profil par défaut',
  'Default route for workflows without workflow overrides.':
    'Route par défaut des workflows sans surcharge de workflow.',
  'Default route for workflows without workspace or workflow overrides.':
    'Route par défaut des workflows sans surcharge d’espace de travail ni de workflow.',
  'Default sender': 'Expéditeur par défaut',
  'Define at least one step to view the graph':
    'Définissez au moins une étape pour afficher le graphe',
  Definition: 'Définition',
  Definitions: 'Définitions',
  Degraded: 'Dégradé',
  Delete: 'Supprimer',
  'Delete (': 'Supprimer (',
  'Delete all missing': 'Tout supprimer',
  'Delete all missing items': 'Supprimer tous les éléments manquants',
  'Delete destination': 'Supprimer la destination',
  'Delete entry': 'Supprimer l’entrée',
  'Delete incident connection': 'Supprimer la connexion d’incident',
  'Delete incident connection?': 'Supprimer la connexion d’incident\u00a0?',
  'Add your secrets to the new profile after copying.':
    'Ajoutez vos secrets au nouveau profil après la copie.',
  'Copy profile': 'Copier le profil',
  'Delete profile': 'Supprimer le profil',
  'Delete remote node': 'Supprimer le nœud distant',
  'Delete request accepted': 'Demande de suppression acceptée',
  'Delete secret ref': 'Supprimer la référence de secret',
  'Delete selected': 'Supprimer la sélection',
  'Delete selected items': 'Supprimer les éléments sélectionnés',
  'Delete subscription': 'Supprimer l’abonnement',
  'Delete sync item': 'Supprimer l’élément synchronisé',
  'Delete this subscription?': 'Supprimer cet abonnement\u00a0?',
  'Delete user': 'Supprimer l’utilisateur',
  'Delete Webhook': 'Supprimer le webhook',
  'Delete Wiki': 'Supprimer des éléments du wiki',
  'Delete Wiki page': 'Supprimer la page du wiki',
  'Delete workflow': 'Supprimer le workflow',
  'Delete artifact view?': 'Supprimer la vue d’artefacts\u00a0?',
  'Delete run view?': 'Supprimer la vue d’exécutions\u00a0?',
  'Delete workflow view?': 'Supprimer la vue de workflows\u00a0?',
  'Deleting...': 'Suppression…',
  Delivered: 'Envoyé',
  Denied: 'Refusé',
  'Denied audit entries': 'Entrées d’audit refusées',
  Dependencies: 'Dépendances',
  'Depends on': 'Dépendances\u00a0:',
  'Inferred from': 'Dépendances déduites\u00a0:',
  'Inferred from a step output reference':
    'Dépendance déduite d’une référence à une sortie d’étape',
  Dequeue: 'Retirer de la file d’attente',
  'Dequeue is only available on the top-level run':
    'Le retrait de la file d’attente n’est possible que pour l’exécution de premier niveau',
  'Dequeue request accepted.':
    'Demande de retrait de la file d’attente acceptée.',
  'Dequeue selected': 'Retirer la sélection de la file d’attente',
  Desc: 'Décroiss.',
  Description: 'Description',
  'Description (optional)': 'Description (facultative)',
  Details: 'Détails',
  'Developer - DAG CRUD and execution':
    'Développeur – gestion et exécution des DAG',
  disable: 'désactiver',
  Disable: 'Désactiver',
  'Disable HMAC': 'Désactiver HMAC',
  'Disable reuse for this run':
    'Désactiver la réutilisation pour cette exécution',
  Disabled: 'Désactivé',
  Discard: 'Abandonner',
  'Discard & Reload': 'Abandonner et recharger',
  'Discard & Reload:': 'Abandonner et recharger\u00a0:',
  'Discard changes': 'Abandonner les modifications',
  'Discard local changes to': 'Abandonner les modifications locales de',
  'Disk Usage': 'Utilisation du disque',
  'Dismiss license expiry notification':
    'Masquer la notification d’expiration de la licence',
  'Dismiss update notification': 'Masquer la notification de mise à jour',
  'Distributed Workers': 'Workers distribués',
  'Do you really want to delete this workflow?':
    'Voulez-vous vraiment supprimer ce workflow\u00a0?',
  'Do you want to': 'Voulez-vous',
  'Do you want to dequeue': 'Voulez-vous retirer de la file d’attente',
  Docs: 'Doc',
  Documentation: 'Documentation',
  "Documentation couldn't be loaded. The editor still works normally.":
    'Impossible de charger la documentation. L’éditeur fonctionne toujours normalement.',
  Done: 'Terminé',
  'Double-click: Navigate to sub dagRun':
    'Double-clic\u00a0: ouvrir la sous-exécution',
  Download: 'Télécharger',
  'Download full log': 'Télécharger le journal complet',
  'Could not request download': 'Impossible de demander le téléchargement',
  'Downstream steps keep their current status. If any of them is aborted, the run does not succeed.':
    'Les étapes en aval conservent leur statut actuel. Si l’une d’elles est interrompue, l’exécution ne réussit pas.',
  'Due now': 'Prévu maintenant',
  Duration: 'Durée',
  'Duration:': 'Durée\u00a0:',
  'e.g. production-server': 'p. ex. serveur-production',
  'Each row groups this many days, scrolling back in time.':
    'Chaque ligne regroupe ce nombre de jours, en remontant dans le temps.',
  'Each channel can have one route per scope. Edit its events above, or add another channel.':
    'Chaque canal peut avoir une route par portée. Modifiez ses événements ci-dessus, ou ajoutez un autre canal.',
  Edit: 'Modifier',
  'Edit API Key': 'Modifier la clé d’API',
  'Edit profile': 'Modifier le profil',
  'Edit remote node': 'Modifier le nœud distant',
  'Edit secret ref': 'Modifier la référence de secret',
  'Edit user': 'Modifier l’utilisateur',
  'Edit view': 'Modifier la vue',
  'Edit workflow': 'Modifier le workflow',
  Edited: 'Modifié',
  'Effective Inherited Routes': 'Routes héritées effectives',
  'Effective order is workflow, then namespace.':
    'Ordre appliqué\u00a0: workflow, puis espace de noms.',
  'Effective order is workflow, workspace, then Global.':
    'Ordre appliqué\u00a0: workflow, puis espace de travail, puis Global.',
  'Eligible steps execute and replace their materializations only after success.':
    'Les étapes éligibles s’exécutent et ne remplacent leurs matérialisations qu’après un succès.',
  'Email body template': 'Modèle du corps de l’e-mail',
  'Email Delivery': 'Envoi des e-mails',
  'Email subject template': 'Modèle de l’objet de l’e-mail',
  enable: 'activer',
  Enable: 'Activer',
  Enabled: 'Activé',
  'End of feed': 'Fin du flux',
  'End of queued items': 'Fin des éléments en file d’attente',
  'End of results': 'Fin des résultats',
  Endpoint: 'Point de terminaison',
  'Adds this run to the queue so it starts when capacity is available. Uncheck to start it immediately.':
    'Ajoute cette exécution à la file d’attente afin qu’elle démarre dès qu’une capacité est disponible. Décochez pour la démarrer immédiatement.',
  Enqueue: 'Mettre en file d’attente',
  'Enqueue workflow': 'Mettre le workflow en file d’attente',
  'Enqueuing...': 'Mise en file d’attente…',
  'Enter a new path for the Wiki page.':
    'Saisissez un nouveau chemin pour la page du wiki.',
  'Enter a path for the new Wiki page. Use / for directories.':
    'Saisissez un chemin pour la nouvelle page du wiki. Utilisez / pour les répertoires.',
  'Enter a search term and press Enter or click Search':
    'Saisissez un terme de recherche, puis appuyez sur Entrée ou cliquez sur «\u00a0Rechercher\u00a0»',
  'Enter {field}': 'Saisissez {field}',
  'Enter a custom run ID': 'Saisissez un ID d’exécution personnalisé',
  'Enter your license or trial key to activate Dagu features. You can obtain a key from':
    'Saisissez votre clé de licence ou d’essai pour activer les fonctionnalités de Dagu. Vous pouvez obtenir une clé sur',
  'Enter: Confirm': 'Entrée\u00a0: confirmer',
  'Enter: select': 'Entrée\u00a0: sélectionner',
  entries: 'entrées',
  Entries: 'Entrées',
  'env var.': 'variable d’environnement.',
  'Environment bundles selected when a run starts.':
    'Ensembles de variables d’environnement sélectionnés au démarrage d’une exécution.',
  Error: 'Erreur',
  'Error / Logs': 'Erreur / journaux',
  'Error Detected': 'Erreur détectée',
  'Error loading log data:': 'Erreur de chargement du journal\u00a0:',
  'Error Output Log': 'Journal de la sortie d’erreur',
  'Error:': 'Erreur\u00a0:',
  'Errors:': 'Erreurs\u00a0:',
  Esc: 'Échap',
  'ESC: Cancel': 'Échap\u00a0: annuler',
  'ESC: close': 'Échap\u00a0: fermer',
  event: 'événement',
  Event: 'Événement',
  'Event Feed': 'Flux d’événements',
  Events: 'Événements',
  'Events API v2 routing key': 'Clé de routage Events API v2',
  'Events:': 'Événements\u00a0:',
  Example: 'Exemple',
  'Example Request': 'Exemple de requête',
  'Example workflows': 'Exemples de workflows',
  Examples: 'Exemples',
  'Execute permission is required to answer or restart this session.':
    'L’autorisation d’exécution est requise pour répondre à cette session ou la redémarrer.',
  'Execute permission is required to act on this approval.':
    'L’autorisation d’exécution est requise pour traiter cette approbation.',
  'Execute permission is required to complete this task.':
    'L’autorisation d’exécution est requise pour terminer cette tâche.',
  Execution: 'Exécution',
  'Execution history was not found.': 'Historique d’exécution introuvable.',
  'Execution:': 'Exécution\u00a0:',
  Executions: 'Exécutions',
  'Existing open incidents still resolve when the workflow recovers.':
    'Les incidents déjà ouverts sont tout de même résolus quand le workflow se rétablit.',
  'exit codes:': 'codes de sortie\u00a0:',
  'Expand All': 'Tout développer',
  'Expand graph': 'Agrandir le graphe',
  'Expand rows': 'Développer les lignes',
  'Expected:': 'Attendu\u00a0:',
  'expires today': 'expire aujourd’hui',
  'Export as PNG': 'Exporter en PNG',
  'Export as SVG': 'Exporter en SVG',
  'External Changes Detected': 'Modifications externes détectées',
  'External providers are available by request.':
    'Les fournisseurs externes sont disponibles sur demande.',
  F: 'F',
  failed: 'en échec',
  Failed: 'En échec',
  'Failed audit entries': 'Entrées d’audit en échec',
  'Failed to approve step': 'Impossible d’approuver l’étape',
  'Failed to reject the run': 'Impossible de rejeter l’exécution',
  'Failed to retry step': 'Impossible de réessayer l’étape',
  'Failed to complete the human task.':
    'Impossible de terminer la tâche humaine.',
  'Failed to push back the human task.':
    'Impossible de renvoyer la tâche humaine.',
  'Failed to load DAG run details':
    'Impossible de charger les détails de l’exécution',
  'Failed to load DAG spec:':
    'Impossible de charger la spécification du DAG\u00a0:',
  'Failed to load data': 'Impossible de charger les données',
  'Failed to load queue details':
    'Impossible de charger les détails de la file d’attente',
  'Failed to load queue information':
    'Impossible de charger les informations des files d’attente',
  'Failed to load service DAGs': 'Impossible de charger les DAG de service',
  'Failed to load runs': 'Impossible de charger les exécutions',
  'Failed to load step details': 'Impossible de charger les détails de l’étape',
  'Failed to load Wiki pages': 'Impossible de charger les pages du wiki',
  'Failed to load workers': 'Impossible de charger les workers',
  fallback: 'repli',
  'Fallback when the run and DAG do not choose a profile.':
    'Utilisé quand ni l’exécution ni le DAG ne choisissent de profil.',
  false: 'false',
  Features: 'Fonctionnalités',
  field: 'champ',
  Field: 'Champ',
  fields: 'champs',
  'Files first': 'Fichiers d’abord',
  'Filter by workflow name': 'Filtrer par nom de workflow',
  'Filter by labels...': 'Filtrer par étiquettes…',
  'Filter by Run ID...': 'Filtrer par ID d’exécution…',
  'Filter by tags': 'Filtrer par tags',
  'Filter by workflow name...': 'Filtrer par nom de workflow…',
  'Filter outputs by key or value...': 'Filtrer les sorties par clé ou valeur…',
  Filters: 'Filtres',
  'Final failures open incidents. Later successful runs resolve them.':
    'Les échecs définitifs ouvrent des incidents. Les exécutions réussies suivantes les résolvent.',
  Finished: 'Terminé',
  'Finished submitting requests': 'Envoi des demandes terminé',
  'Finished:': 'Terminé\u00a0:',
  'Fit all': 'Tout ajuster',
  'Fit to screen': 'Ajuster à l’écran',
  'Folders first': 'Dossiers d’abord',
  'Force move (override conflicts)':
    'Forcer le déplacement (passer outre les conflits)',
  Forget: 'Oublier',
  Format: 'Format',
  from: 'de',
  From: 'De',
  'from sync tracking? Files remain in the remote repository.':
    'du suivi de synchronisation\u00a0? Les fichiers restent dans le dépôt distant.',
  'from sync tracking? This does not delete the file from the remote repository.':
    'du suivi de synchronisation\u00a0? Le fichier n’est pas supprimé du dépôt distant.',
  'from the remote repository and sync state. This action cannot be undone.':
    'du dépôt distant et de l’état de synchronisation. Cette action est irréversible.',
  'from the remote repository, local disk, and sync state. This action cannot be undone.':
    'du dépôt distant, du disque local et de l’état de synchronisation. Cette action est irréversible.',
  'Full JSON payload for the selected event log entry.':
    'Charge utile JSON complète de l’entrée sélectionnée du journal des événements.',
  'Full view': 'Vue complète',
  'Generate HMAC': 'Générer le HMAC',
  'Git Sync': 'Synchronisation Git',
  Global: 'Global',
  '{namespace} namespace defaults inherited by its workflows':
    'Valeurs par défaut de l’espace de noms {namespace} héritées par ses workflows',
  'Choose where the {namespace} namespace sends workflow updates, and when.':
    'Choisir où l’espace de noms {namespace} envoie les notifications des workflows, et à quel moment.',
  'Manage the environment profiles and secret references that runs in the {namespace} namespace use.':
    'Gérer les profils d’environnement et les références de secrets utilisés par les exécutions de l’espace de noms {namespace}.',
  'The secret ref belongs to namespace {namespace}.':
    'La référence de secret appartient à l’espace de noms {namespace}.',
  'Global defaults inherited by all workflows':
    'Valeurs par défaut globales héritées par tous les workflows',
  'Global rules apply by default. Workspace and workflow settings override them only when configured.':
    'Les règles globales s’appliquent par défaut. Les réglages d’espace de travail et de workflow ne les remplacent que s’ils sont configurés.',
  Go: 'Aller',
  'Google OAuth client ID': 'ID client OAuth Google',
  'Google refresh token': 'Jeton d’actualisation Google',
  'Google Workspace service account': 'Compte de service Google Workspace',
  Graph: 'Graphe',
  'Graph controls': 'Commandes du graphe',
  Grep: 'Grep',
  Grouped: 'Groupée',
  'Grouped view': 'Vue groupée',
  Harness: 'Harness',
  'has expired. Features will be disabled on':
    'a expiré. Les fonctionnalités seront désactivées le',
  'Header-based profile selection is disabled. An administrator can configure it.':
    'La sélection du profil par en-tête est désactivée. Un administrateur peut la configurer.',
  'Header-Name: value': 'Header-Name: value',
  'Header:': 'En-tête\u00a0:',
  Healthy: 'Opérationnel',
  Hidden: 'Masquées',
  'Hide events': 'Masquer les événements',
  History: 'Historique',
  'Connection: {id}': 'Connexion\u00a0: {id}',
  'N/A': 'N/D',
  '{key}: {count} item': '{key}\u00a0: {count} élément',
  '{key}: {count} items': '{key}\u00a0: éléments ({count})',
  '{key}: structured data': '{key}\u00a0: données structurées',
  Paused: 'En pause',
  Retrying: 'Nouvelle tentative',
  '{count} file': '{count} fichier',
  '{shown} of {total} queues': 'Files d’attente\u00a0: {shown} sur {total}',
  '{count} queue': '{count} file d’attente',
  '{count} queues': 'Files d’attente\u00a0: {count}',
  worker: 'worker',
  task: 'tâche',
  '{count} item': '{count} élément',
  '{count} items': '{count} éléments',
  '{count} match shown': '{count} correspondance affichée',
  '{count} matches shown': 'Correspondances affichées\u00a0: {count}',
  'Pulled {synced}, removed {deleted}':
    'Éléments récupérés\u00a0: {synced}, supprimés\u00a0: {deleted}',
  'Suspended, as renames of a suspended DAG: {names}':
    'Suspendus, car renommés à partir d’un DAG suspendu\u00a0: {names}',
  'Not suspended, since another DAG has the new name of a suspended DAG: {names}':
    'Non suspendus, car un autre DAG porte le nouveau nom d’un DAG suspendu\u00a0: {names}',
  'Webhooks still point to the old names of renamed DAGs: {names}. Create new ones and give senders their URLs.':
    'Des webhooks pointent encore vers les anciens noms de DAG renommés\u00a0: {names}. Créez-en de nouveaux et donnez leurs URL aux expéditeurs.',
  'Published {item}': '{item} publié',
  'Published {count} item': '{count} élément publié',
  'Published {count} items': 'Éléments publiés\u00a0: {count}',
  'Are you sure you want to delete {count} item? This cannot be undone.':
    'Voulez-vous vraiment supprimer {count} élément\u00a0? Cette action est irréversible.',
  'Deleted {deleted}, {failed} failed':
    'Éléments supprimés\u00a0: {deleted}, échecs\u00a0: {failed}',
  'Deleted {count} item': '{count} élément supprimé',
  'Deleted {count} items': 'Éléments supprimés\u00a0: {count}',
  'History:': 'Historique\u00a0:',
  'HMAC enforcement': 'Contrôle HMAC',
  'HMAC only': 'HMAC uniquement',
  'Horizontal layout': 'Disposition horizontale',
  'HTML artifact preview': 'Aperçu de l’artefact HTML',
  'https://dagu.example.com:8080/api/v1':
    'https://dagu.example.com:8080/api/v1',
  'Human tasks': 'Tâches humaines',
  'ID:': 'ID\u00a0:',
  Identity: 'Identité',
  'Identity & Access': 'Identité et accès',
  Ignore: 'Ignorer',
  'Ignore:': 'Ignorer\u00a0:',
  In: 'Dans',
  'in the DAG YAML. It can also be inherited from':
    'dans le YAML du DAG. Il peut aussi être hérité de',
  'in use': 'en cours d’utilisation',
  'in:': 'entrée\u00a0:',
  Inactive: 'Inactif',
  'Incident Connections': 'Connexions d’incidents',
  'Incident connections and routing require an active Dagu license or trial. Visit the':
    'Les connexions et le routage des incidents nécessitent une licence ou un essai Dagu actif. Consultez la page',
  'Incident Routing': 'Routage des incidents',
  'Incident routing mode': 'Mode de routage des incidents',
  Incidents: 'Incidents',
  'Incidents open only after automatic retries are exhausted. Recovery resolves the same incident.':
    'Un incident ne s’ouvre qu’une fois les nouvelles tentatives automatiques épuisées. Le retour à la normale résout ce même incident.',
  'Incoming webhook URL': 'URL du webhook entrant',
  'Individual secrets that DAGs reference with':
    'Secrets individuels que les DAG référencent avec',
  Inherit: 'Hérité',
  'Inherit Global': 'Hériter de Global',
  Inherited: 'Hérité',
  'Inherited rules are not used while this workflow override exists. Add a channel or reset to inherit.':
    'Les règles héritées ne s’appliquent pas tant que cette surcharge du workflow existe. Ajoutez un canal ou réinitialisez pour hériter des règles.',
  'Inline preview is truncated. Use Copy or Download for the full file.':
    'L’aperçu intégré est tronqué. Utilisez «\u00a0Copier\u00a0» ou «\u00a0Télécharger\u00a0» pour obtenir le fichier complet.',
  '{count} changed file': '{count} fichier modifié',
  '{count} changed files': '{count} fichiers modifiés',
  'New file': 'Nouveau fichier',
  'Deleted file': 'Fichier supprimé',
  'Renamed file': 'Fichier renommé',
  'Copied file': 'Fichier copié',
  'Binary file': 'Fichier binaire',
  Executable: 'Exécutable',
  'Symbolic link': 'Lien symbolique',
  Submodule: 'Sous-module',
  'Inputs:': 'Entrées\u00a0:',
  'Inspect step': 'Inspecter l’étape',
  'Interactive shell connection to local server as':
    'Connexion shell interactive au serveur local en tant que',
  'Interval (days per row)': 'Intervalle (jours par ligne)',
  'is available as': 'est disponible sous la forme',
  item: 'élément',
  'items? This cannot be undone.':
    'éléments\u00a0? Cette action est irréversible.',
  Iteration: 'Itération',
  'Jump to line:': 'Aller à la ligne\u00a0:',
  'DAG list': 'Liste des DAG',
  'Keep Token and Add HMAC': 'Conserver le jeton et ajouter HMAC',
  'Keep your changes (you may overwrite external changes when saving)':
    'Conserver vos modifications (l’enregistrement risque d’écraser les modifications externes)',
  Key: 'Clé',
  'Key Prefix': 'Préfixe de la clé',
  Labels: 'Étiquettes',
  'Last 30 days': '30 derniers jours',
  'Last 7 days': '7 derniers jours',
  'Last Run': 'Dernière exécution',
  'Last secret rotation:': 'Dernier renouvellement du secret\u00a0:',
  'Last Triggered': 'Dernier déclenchement',
  'Last triggered:': 'Dernier déclenchement\u00a0:',
  'Last updated:': 'Dernière mise à jour\u00a0:',
  'Last Used': 'Dernière utilisation',
  License: 'Licence',
  'License key': 'Clé de licence',
  'license or trial': 'licence ou essai',
  'License Required': 'Licence requise',
  lines: 'lignes',
  'Linking to this DAG': 'Pages renvoyant à ce DAG',
  List: 'Liste',
  'List view': 'Vue en liste',
  Live: 'En direct',
  'Load average': 'Charge moyenne',
  'Load into editor': 'Charger dans l’éditeur',
  'Load more': 'Charger plus',
  'Load more workflows': 'Charger plus de workflows',
  'Load older': 'Charger les plus anciennes',
  'Load older day': 'Charger le jour précédent',
  Loaded: 'Chargé',
  'Loading API keys...': 'Chargement des clés d’API…',
  'Loading artifacts...': 'Chargement des artefacts…',
  'Loading audit logs...': 'Chargement des journaux d’audit…',
  'Loading diff...': 'Chargement des différences…',
  'Loading event feed...': 'Chargement du flux d’événements…',
  'Loading image preview...': 'Chargement de l’aperçu de l’image…',
  'Loading incident connections': 'Chargement des connexions d’incidents',
  'Loading incident routing': 'Chargement du routage des incidents',
  'Loading labels...': 'Chargement des étiquettes…',
  'Loading log output...': 'Chargement de la sortie du journal…',
  'Loading logs...': 'Chargement des journaux…',
  'Loading messages...': 'Chargement des messages…',
  'Loading more runs...': 'Chargement d’autres exécutions…',
  'Loading more queued items...':
    'Chargement d’autres éléments en file d’attente…',
  'Loading more workflows...': 'Chargement d’autres workflows…',
  'Loading outputs...': 'Chargement des sorties…',
  'Loading preview...': 'Chargement de l’aperçu…',
  'Loading profiles...': 'Chargement des profils…',
  'Loading queued items...': 'Chargement des éléments en file d’attente…',
  'Loading queues...': 'Chargement des files d’attente…',
  'Loading remote nodes...': 'Chargement des nœuds distants…',
  'Loading revisions…': 'Chargement des révisions…',
  'Loading runs...': 'Chargement des exécutions…',
  'Loading schema...': 'Chargement du schéma…',
  'Loading secret refs...': 'Chargement des références de secret…',
  'Loading step details...': 'Chargement des détails de l’étape…',
  'Loading users...': 'Chargement des utilisateurs…',
  'Loading webhook...': 'Chargement du webhook…',
  'Loading webhooks...': 'Chargement des webhooks…',
  'Loading workers...': 'Chargement des workers…',
  'Loading...': 'Chargement…',
  'Loading…': 'Chargement…',
  local: 'local',
  'Local Timezone': 'Fuseau horaire local',
  log: 'journal',
  Log: 'Journal',
  LOG_LEVEL: 'LOG_LEVEL',
  Logs: 'Journaux',
  'Lose your changes and load the latest version':
    'Perdre vos modifications et charger la dernière version',
  'Mail on Error': 'E-mail en cas d’erreur',
  'Make default': 'Définir par défaut',
  'Make this the default view for everyone':
    'En faire la vue par défaut pour tous',
  'Manage API keys for programmatic access':
    'Gérer les clés d’API pour l’accès programmatique',
  'Manage channels': 'Gérer les canaux',
  'Manage connections to remote Dagu instances':
    'Gérer les connexions aux instances Dagu distantes',
  'Manage environment profiles and individual secret references used by runs.':
    'Gérer les profils d’environnement et les références de secrets individuelles utilisés par les exécutions.',
  'Manage rules': 'Gérer les règles',
  'Manage user accounts and their roles':
    'Gérer les comptes d’utilisateurs et leurs rôles',
  'Manage views…': 'Gérer les vues…',
  'Manage webhooks across all workflows':
    'Gérer les webhooks de tous les workflows',
  'Manage artifact views': 'Gérer les vues d’artefacts',
  'Manage run views': 'Gérer les vues d’exécutions',
  'Manage workflow views': 'Gérer les vues de workflows',
  'managed by': 'géré par',
  'Managed by': 'Géré par',
  'Manager - DAG CRUD, execution, and audit logs':
    'Gestionnaire – gestion et exécution des DAG, journaux d’audit',
  'Max Active Runs': 'Exécutions actives max.',
  MCP: 'MCP',
  'MCP audit entries': 'Entrées d’audit MCP',
  'MCP tool': 'Outil MCP',
  'Memory Usage': 'Utilisation de la mémoire',
  Message: 'Message',
  'Message:': 'Message\u00a0:',
  'Microsoft 365': 'Microsoft 365',
  'Microsoft tenant ID': 'ID de locataire Microsoft',
  'MIME:': 'Type MIME\u00a0:',
  'Minimum 8 characters': '8 caractères minimum',
  Missing: 'Manquant',
  'Missing connection': 'Connexion manquante',
  'missing item': 'élément manquant',
  Mixed: 'Mixte',
  'Monitor and manage Dagu services and system health':
    'Superviser et gérer les services Dagu et l’état de santé du système',
  Month: 'Mois',
  more: 'de plus',
  'More events available': 'D’autres événements sont disponibles',
  'more step': 'étape de plus',
  Move: 'Déplacer',
  'Move cursor to a property to see documentation':
    'Placez le curseur sur une propriété pour afficher sa documentation',
  'Move Item': 'Déplacer l’élément',
  'Moving...': 'Déplacement…',
  'Multiple executions:': 'Exécutions multiples\u00a0:',
  'My API Key': 'Ma clé d’API',
  'My view': 'Ma vue',
  Name: 'Nom',
  'Name A–Z': 'Nom A–Z',
  'Name Z–A': 'Nom Z–A',
  'Need a new Slack, email, webhook, or Telegram destination?':
    'Besoin d’une nouvelle destination Slack, e-mail, webhook ou Telegram\u00a0?',
  'Needs a fix': 'À corriger',
  Never: 'Jamais',
  New: 'Nouveau',
  'New connection': 'Nouvelle connexion',
  'New DAG run:': 'Nouvelle exécution\u00a0:',
  'New run ID (optional)': 'Nouvel ID d’exécution (facultatif)',
  'New Item ID': 'Nouvel ID de l’élément',
  'New Password': 'Nouveau mot de passe',
  'New Path': 'Nouveau chemin',
  'New runbook': 'Nouveau guide d’exploitation',
  'New view': 'Nouvelle vue',
  'New Wiki page': 'Nouvelle page du wiki',
  'Newest first': 'Plus récents d’abord',
  Next: 'Suivant',
  'Next match (Enter)': 'Correspondance suivante (Entrée)',
  'Next page': 'Page suivante',
  'Next run:': 'Prochaine exécution\u00a0:',
  No: 'N°',
  'No actions are defined.': 'Aucune action n’est définie.',
  'No active runtime profiles are available.':
    'Aucun profil d’exécution actif n’est disponible.',
  'No additional details.': 'Aucun détail supplémentaire.',
  'No additional step fields are defined.':
    'Aucun champ d’étape supplémentaire n’est défini.',
  'No API keys found. Create one to get started.':
    'Aucune clé d’API trouvée. Créez-en une pour commencer.',
  'No artifacts have been written for this run yet.':
    'Aucun artefact n’a encore été écrit pour cette exécution.',
  'No audit log entries found': 'Aucune entrée de journal d’audit trouvée',
  'No channels configured.': 'Aucun canal configuré.',
  'No chat steps in this DAG run': 'Aucune étape de chat dans cette exécution',
  'No configured profiles to display.': 'Aucun profil configuré à afficher.',
  'No workflow override channels selected.':
    'Aucun canal sélectionné pour la surcharge du workflow.',
  'No runs are executing in this queue.':
    'Aucune exécution en cours dans cette file d’attente.',
  'No runs found': 'Aucune exécution trouvée',
  'No runs in the selected time range. Adjust the date range or filters, or start a workflow from the Workflows page.':
    'Aucune exécution sur la période sélectionnée. Modifiez la plage de dates ou les filtres, ou démarrez un workflow depuis la page Workflows.',
  'No DAG spec available for this DAG.':
    'Aucune spécification disponible pour ce DAG.',
  'No workflows found': 'Aucun workflow trouvé',
  'No enabled route currently sends notifications.':
    'Aucune route activée n’envoie de notifications pour l’instant.',
  'No entries': 'Aucune entrée',
  'No events matched the current filters.':
    'Aucun événement ne correspond aux filtres actuels.',
  'No executor ran.': 'Aucun exécuteur n’a été lancé.',
  'No files yet': 'Aucun fichier pour l’instant',
  'No human tasks are waiting.': 'Aucune tâche humaine en attente.',
  'This DAG-run is queued or running. Open tasks become editable once it is waiting.':
    'Cette exécution est en file d’attente ou en cours. Les tâches ouvertes deviennent modifiables dès qu’elle est en attente.',
  'Request changes': 'Demander des modifications',
  'Requesting changes…': 'Demande de modifications…',
  '{step} and the steps that depend on it run again with your feedback. This task reopens afterward.':
    'L’étape {step} et celles qui en dépendent s’exécutent de nouveau avec vos commentaires. Cette tâche se rouvre ensuite.',
  'No incident connections configured.':
    'Aucune connexion d’incident configurée.',
  'No incident connections selected.':
    'Aucune connexion d’incidents sélectionnée.',
  'No inherited route is configured for this workflow.':
    'Aucune route héritée n’est configurée pour ce workflow.',
  'No instances': 'Aucune instance',
  'No labels found': 'Aucune étiquette trouvée',
  'No managed agent sessions in this run.':
    'Aucune session d’agent gérée dans cette exécution.',
  'No matches': 'Aucune correspondance',
  'No matching Wiki pages': 'Aucune page du wiki correspondante',
  'No messages recorded': 'Aucun message enregistré',
  'No named workspace grants':
    'Aucun accès accordé à un espace de travail nommé',
  'No new incidents from this scope.':
    'Aucun nouvel incident pour cette portée.',
  'No outputs available': 'Aucune sortie disponible',
  'No outputs collected': 'Aucune sortie collectée',
  'No outputs match your filter': 'Aucune sortie ne correspond à votre filtre',
  'no parameters': 'aucun paramètre',
  'No parameters': 'Aucun paramètre',
  'No path information available': 'Aucune information de chemin disponible',
  'No profile': 'Aucun profil',
  'No profiles found.': 'Aucun profil trouvé.',
  'No namespace roles': 'Aucun rôle d’espace de noms',
  'No workspace roles': 'Aucun rôle d’espace de travail',
  'No queued items in this queue.': 'Aucun élément en file d’attente.',
  'No remote nodes configured': 'Aucun nœud distant configuré',
  'No running, retrying, or failed steps at the moment.':
    'Aucune étape en cours, en nouvelle tentative ou en échec pour le moment.',
  'No runs': 'Aucune exécution',
  'Stop this run?': 'Arrêter cette exécution\u00a0?',
  'Cancel auto-retry?': 'Annuler la nouvelle tentative automatique\u00a0?',
  'Stop all running instances?': 'Arrêter toutes les instances en cours\u00a0?',
  'Running steps are canceled.': 'Les étapes en cours sont annulées.',
  'Waiting steps are canceled and the remaining steps do not run.':
    'Les étapes en attente sont annulées et les étapes restantes ne s’exécutent pas.',
  'The failed run will not be retried automatically.':
    'L’exécution en échec ne fera l’objet d’aucune nouvelle tentative automatique.',
  'Running steps in every instance of this workflow are canceled.':
    'Les étapes en cours de toutes les instances de ce workflow sont annulées.',
  'Reschedule as a new run?':
    'Replanifier en tant que nouvelle exécution\u00a0?',
  'Retry this run?': 'Réessayer cette exécution\u00a0?',
  'Remove this run from the queue?':
    'Retirer cette exécution de la file d’attente\u00a0?',
  'Stop the latest run': 'Arrêter la dernière exécution',
  'Cancel auto-retry for the latest run':
    'Annuler la nouvelle tentative automatique de la dernière exécution',
  'Stop this run': 'Arrêter cette exécution',
  'Cancel auto-retry for this run':
    'Annuler la nouvelle tentative automatique de cette exécution',
  'Stop is only available on the top-level run':
    'L’arrêt n’est possible que pour l’exécution de premier niveau',
  'No runs in the selected time range produced artifact files. Adjust the date range or filters.':
    'Aucune exécution de la période sélectionnée n’a produit d’artefacts. Modifiez la plage de dates ou les filtres.',
  'Time range': 'Plage de temps',
  Period: 'Période',
  'No webhooks yet': 'Aucun webhook pour l’instant',
  "Create a webhook from a workflow's Webhook tab to trigger it over HTTP.":
    'Pour déclencher un workflow via HTTP, créez un webhook depuis son onglet Webhook.',
  'No webhook yet': 'Aucun webhook pour l’instant',
  'Create a webhook to trigger this workflow over HTTP.':
    'Créez un webhook pour déclencher ce workflow par HTTP.',
  'Create webhook': 'Créer un webhook',
  'Queue not found': 'File d’attente introuvable',
  'No queue named {name} exists.':
    'Il n’existe aucune file d’attente nommée {name}.',
  'Terminal is turned off': 'Le terminal est désactivé',
  'Set {setting} on the server to enable it.':
    'Définissez {setting} sur le serveur pour l’activer.',
  'No active queues': 'Aucune file d’attente active',
  'Queues defined in the server configuration appear here, along with any queue that has running or waiting runs.':
    'Les files d’attente définies dans la configuration du serveur apparaissent ici, ainsi que toute file d’attente comportant des exécutions en cours ou en attente.',
  'No runs on': 'Aucune exécution le',
  'No saved artifact views yet.':
    'Aucune vue d’artefacts enregistrée pour l’instant.',
  'No saved run views yet.':
    'Aucune vue d’exécutions enregistrée pour l’instant.',
  'No saved workflow views yet.':
    'Aucune vue de workflows enregistrée pour l’instant.',
  'No schedule': 'Aucune planification',
  'No schedule defined': 'Aucune planification définie',
  'No secret refs found.': 'Aucune référence de secret trouvée.',
  'No step execution data available.':
    'Aucune donnée d’exécution d’étape disponible.',
  'No steps awaiting approval.': 'Aucune étape en attente d’approbation.',
  'No steps to render': 'Aucune étape à afficher',
  'No stored revisions yet. Revisions are captured on each save.':
    'Aucune révision stockée pour l’instant. Chaque enregistrement crée une révision.',
  'No sub DAG runs match the selected filter':
    'Aucune exécution de sous-DAG ne correspond au filtre sélectionné',
  'No tasks are defined.': 'Aucune tâche n’est définie.',
  'No upcoming run': 'Aucune exécution à venir',
  'No users found': 'Aucun utilisateur trouvé',
  'No visible queued items were returned for this queue.':
    'Aucun élément visible en file d’attente n’a été renvoyé.',
  'No Wiki pages reference this DAG yet.':
    'Aucune page du wiki ne fait encore référence à ce DAG.',
  'No Wiki pages yet.': 'Aucune page du wiki pour l’instant.',
  'No workers connected': 'Aucun worker connecté',
  'Late heartbeat': 'Heartbeat en retard',
  'Not responding': 'Ne répond pas',
  Standby: 'En veille',
  'Older version': 'Version antérieure',
  'Newer version': 'Version plus récente',
  'Default namespace only': 'Espace de noms par défaut uniquement',
  Platform: 'Plateforme',
  'Last heartbeat': 'Dernier heartbeat',
  '{running} of {total}': '{running} sur {total}',
  '{running} of {total} running': '{running} sur {total} en cours',
  '{count} not responding': '{count} sans réponse',
  'Details of {name}': 'Détails de {name}',
  'Version not reported': 'Version non communiquée',
  'older than the server': 'plus ancienne que celle du serveur',
  'gets only default-namespace runs':
    'ne reçoit que les exécutions de l’espace de noms par défaut',
  'newer than the server': 'plus récente que celle du serveur',
  '{count} worker runs an older Dagu version than the server.':
    '{count} worker exécute une version de Dagu plus ancienne que celle du serveur.',
  '{count} workers run an older Dagu version than the server.':
    '{count} workers exécutent une version de Dagu plus ancienne que celle du serveur.',
  Certificate: 'Certificat',
  'Connection not reported': 'Connexion non communiquée',
  Plaintext: 'En clair',
  '{setting} in its config': '{setting} dans sa configuration',
  'no TLS source': 'aucune source TLS',
  'TLS failed on the network path': 'échec de TLS sur le chemin réseau',
  'older version': 'version antérieure',
  'Remove {setting} to use TLS': 'Supprimez {setting} pour utiliser TLS',
  'Set {setting} to use TLS': 'Définissez {setting} pour utiliser TLS',
  'Restart it with an invite to use TLS':
    'Redémarrez-le avec une invitation pour utiliser TLS',
  'Let its network path pass TLS': 'Laissez passer TLS sur son chemin réseau',
  'Upgrade it to use TLS': 'Mettez-le à jour pour utiliser TLS',
  'Plaintext calls in the last 10 minutes':
    'Appels en clair des 10 dernières minutes',
  '{count} on an older version': '{count} avec une version antérieure',
  'No workspaces available': 'Aucun espace de travail disponible',
  'Node.js': 'Node.js',
  None: 'Aucun',
  'Not available': 'Non disponible',
  'Not configured': 'Non configuré',
  'Not set': 'Non défini',
  'Note:': 'Remarque\u00a0:',
  'Notification Channels': 'Canaux de notification',
  'Notification Rules': 'Règles de notification',
  'Notification source': 'Source des notifications',
  Notifications: 'Notifications',
  now: 'maintenant',
  'OAuth 2.0': 'OAuth 2.0',
  'OAuth provider': 'Fournisseur OAuth',
  Observe: 'Observation',
  'Observe mode': 'Mode observation',
  Occurred: 'Survenu le',
  of: 'sur',
  Off: 'Désactivé',
  OFF: 'désactivée',
  Offline: 'Hors ligne',
  OK: 'OK',
  'Oldest first': 'Plus anciens d’abord',
  ON: 'activée',
  'Concurrency limits and backlog for each queue.':
    'Limites d’exécutions simultanées et exécutions en attente de chaque file d’attente.',
  'One Of': 'Au choix',
  'Only HTTPS URLs are accepted. A saved URL remains configured unless it is replaced.':
    'Seules les URL HTTPS sont acceptées. Une URL enregistrée reste configurée tant qu’elle n’est pas remplacée.',
  open: 'ouvert',
  Open: 'Ouvrir',
  'Open connections': 'Ouvrir les connexions',
  'Open date picker': 'Ouvrir le sélecteur de date',
  'Open in full modal': 'Ouvrir dans une fenêtre agrandie',
  'Open in new tab': 'Ouvrir dans un nouvel onglet',
  'Open Microsoft setup guide': 'Ouvrir le guide de configuration de Microsoft',
  'Open run': 'Ouvrir l’exécution',
  'OpenCode has not emitted any timeline events yet.':
    'OpenCode n’a encore émis aucun événement de chronologie.',
  'OpenCode managed session': 'Session gérée par OpenCode',
  'OpenCode needs an answer': 'OpenCode attend une réponse',
  'No timeline events yet.': 'Aucun événement de chronologie pour l’instant.',
  'The browser step needs an answer':
    'L’étape de navigateur attend une réponse',
  'Answer deadline: {time}': 'Date limite de réponse\u00a0: {time}',
  'Browser session': 'Session de navigateur',
  'Start this browser step over?':
    'Recommencer cette étape de navigateur\u00a0?',
  'This closes the browser if it is still open and runs the step again from its first operation.':
    'Cette action ferme le navigateur s’il est encore ouvert et réexécute l’étape depuis sa première opération.',
  'The computer step needs an answer':
    'L’étape d’ordinateur attend une réponse',
  'Computer session': 'Session d’ordinateur',
  'Start this computer step over?':
    'Recommencer cette étape d’ordinateur\u00a0?',
  'This runs the step again from its first operation. Windows the step opened stay as they are.':
    'Cette action réexécute l’étape depuis sa première opération. Les fenêtres ouvertes par l’étape restent en l’état.',
  'Opens on final failure and resolves on recovery.':
    'Ouvre un incident en cas d’échec définitif et le résout au rétablissement.',
  'Operator - DAG execution only': 'Opérateur – exécution des DAG uniquement',
  option: 'option',
  'Optional description': 'Description facultative',
  'Optional. Replaces the default webhook payload and must render as valid JSON. Supports the message-template tokens plus':
    'Facultatif. Remplace la charge utile par défaut du webhook et doit produire un JSON valide. Prend en charge les variables du modèle de message, ainsi que',
  or: 'ou',
  'or containing a': 'ou contenant un',
  'out:': 'sortie\u00a0:',
  Outcome: 'Résultat',
  Outline: 'Plan',
  'Output:': 'Sortie\u00a0:',
  Outputs: 'Sorties',
  'Override Global with workspace-specific rules.':
    'Remplacer Global par des règles propres à l’espace de travail.',
  'Override off': 'Surcharge désactivée',
  'Override on': 'Surcharge activée',
  Overview: 'Vue d’ensemble',
  'Overview views': 'Onglets de la vue d’ensemble',
  'Owner User ID': 'ID de l’utilisateur propriétaire',
  "Limited by the owner's access": 'Limité par l’accès du propriétaire',
  Page: 'Page',
  'Page 1': 'Page 1',
  'page to activate one.': 'pour en activer une.',
  'page to activate your license.': 'pour activer votre licence.',
  'Page View': 'Vue paginée',
  'Parameter editing and custom run IDs are disabled.':
    'La modification des paramètres et les ID d’exécution personnalisés sont désactivés.',
  'Parameter editing is disabled.':
    'La modification des paramètres est désactivée.',
  Parameters: 'Paramètres',
  'Parameters:': 'Paramètres\u00a0:',
  Params: 'Paramètres',
  'Params:': 'Paramètres\u00a0:',
  'Parent routing is active.': 'Le routage parent s’applique.',
  'parent:': 'parent\u00a0:',
  'Parent:': 'Parent\u00a0:',
  Password: 'Mot de passe',
  'Password reset successfully!': 'Le mot de passe a été réinitialisé.',
  'Past run history will be kept. This action cannot be undone.':
    'L’historique des exécutions passées sera conservé. Cette action est irréversible.',
  Path: 'Chemin',
  Paths: 'Chemins',
  Pattern: 'Motif',
  'Permission requested': 'Autorisation demandée',
  'Pin to sidebar': 'Épingler dans la barre latérale',
  'Pin workflow': 'Épingler le workflow',
  'Pin workflow {name}': 'Épingler le workflow {name}',
  Pinned: 'Épinglé',
  'Unpin workflow': 'Désépingler le workflow',
  'Please check the below errors!':
    'Veuillez vérifier les erreurs ci-dessous\u00a0!',
  'Click a step for details': 'Cliquez sur une étape pour voir ses détails',
  'Show logs': 'Afficher les journaux',
  'Hide logs': 'Masquer les journaux',
  'View script': 'Voir le script',
  '+{count} line': '+{count} ligne',
  '+{count} lines': '+{count} lignes',
  'Lifecycle handlers': 'Gestionnaires de cycle de vie',
  'Copy run ID': 'Copier l’ID d’exécution',
  'Run ID copied to clipboard': 'ID d’exécution copié dans le presse-papiers',
  'Please fill in all required fields':
    'Veuillez remplir tous les champs obligatoires',
  'Please check the following errors:':
    'Veuillez vérifier les erreurs suivantes\u00a0:',
  pollers: 'scrutateurs',
  Port: 'Port',
  POST: 'POST',
  'Precondition unmet': 'Précondition non remplie',
  'Precondition Unmet:': 'Précondition non remplie\u00a0:',
  Preconditions: 'Préconditions',
  Press: 'Appuyez sur',
  Preview: 'Aperçu',
  'Preview unavailable': 'Aperçu indisponible',
  'Preview unavailable.': 'Aperçu indisponible.',
  'Previewing...': 'Génération de l’aperçu…',
  Previous: 'Précédent',
  'Previous match (Shift+Enter)': 'Correspondance précédente (Maj+Entrée)',
  'Previous page': 'Page précédente',
  'Previous Push-backs': 'Renvois précédents',
  'Primary provider': 'Fournisseur principal',
  Private: 'Privé',
  Process: 'Processus',
  processed: 'traité',
  'prod/db-password': 'prod/mot-de-passe-bdd',
  'Produced by': 'Produit par',
  'Production operations': 'Opérations de production',
  Profile: 'Profil',
  'Profile:': 'Profil\u00a0:',
  Profiles: 'Profils',
  'Profiles and secrets': 'Profils et secrets',
  Prompt: 'Prompt',
  Properties: 'Propriétés',
  Protected: 'Protégé',
  Provider: 'Fournisseur',
  'Provider Ref': 'Référence chez le fournisseur',
  Public: 'Public',
  Publish: 'Publier',
  Queue: 'File d’attente',
  'Queue name is missing.': 'Le nom de la file d’attente est manquant.',
  queued: 'en file d’attente',
  Queued: 'En file d’attente',
  'Queued ': 'Mis en file d’attente ',
  'Queued (': 'En file d’attente (',
  'Queued At': 'Mis en file d’attente',
  'Queued for execution': 'Mise en file d’attente pour exécution',
  'Queued:': 'Mis en file d’attente\u00a0:',
  'Queueing…': 'Mise en file d’attente…',
  Queues: 'Files d’attente',
  Quick: 'Rapide',
  'Quick select': 'Sélection rapide',
  Raw: 'Brut',
  'Raw Event': 'Événement brut',
  Reason: 'Motif',
  'Reason (optional)...': 'Motif (facultatif)…',
  'Reason:': 'Motif\u00a0:',
  'Recent run outcome events for the selected remote node':
    'Événements récents relatifs au résultat des exécutions du nœud distant sélectionné',
  Ref: 'Référence',
  Reference: 'Référence',
  Refresh: 'Actualiser',
  'Refresh (R)': 'Actualiser (R)',
  'Refresh failed': 'Échec de l’actualisation',
  'Refresh status': 'Actualiser le statut',
  'Refresh system status': 'Actualiser l’état du système',
  'Refreshing runs...': 'Actualisation des exécutions…',
  'Refreshing notification channels...':
    'Actualisation des canaux de notification…',
  'Refreshing notification rules...':
    'Actualisation des règles de notification…',
  'Refreshing notifications...': 'Actualisation des notifications…',
  'Refreshing queue data...': 'Actualisation des données de la file d’attente…',
  'Refreshing the DAG-run list': 'Actualisation de la liste des exécutions',
  'Refreshing the queue detail page':
    'Actualisation de la page de détails de la file d’attente',
  'Refreshing...': 'Actualisation…',
  'Regenerate HMAC Secret': 'Régénérer le secret HMAC',
  'Regenerate token': 'Régénérer le jeton',
  Reject: 'Rejeter',
  'Reject this run': 'Rejeter cette exécution',
  'Reject run': 'Rejeter l’exécution',
  rejected: 'rejeté',
  Rejected: 'Rejeté',
  'Rejected by:': 'Rejeté par\u00a0:',
  'Rejecting...': 'Rejet…',
  'Rejection reason (optional)': 'Motif du rejet (facultatif)',
  'Relative path without .md extension. Use / for directories.':
    'Chemin relatif sans l’extension .md. Utilisez / pour les répertoires.',
  Reload: 'Recharger',
  'Run step': 'Exécuter l’étape',
  'Errors: {count}': 'Erreurs\u00a0: {count}',
  'Warnings: {count}': 'Avertissements\u00a0: {count}',
  'Retries: {count}': 'Tentatives\u00a0: {count}',
  'Insert a step here': 'Insérer une étape ici',
  Handler: 'Gestionnaire',
  'Inferred from a step reference. Remove the reference to remove this edge.':
    'Déduit d’une référence à une étape. Supprimez la référence pour supprimer ce lien.',
  'Chain DAGs run steps in YAML order. Move the step in the YAML to change the order.':
    'Les DAG de type chain exécutent les étapes dans l’ordre du YAML. Déplacez l’étape dans le YAML pour changer l’ordre.',
  'Edges of this DAG type cannot be changed on the canvas.':
    'Les liens de ce type de DAG ne peuvent pas être modifiés sur le canevas.',
  'YAML has errors: the canvas shows the last valid version':
    'Le YAML contient des erreurs\u00a0: le canevas affiche la dernière version valide',
  'The editor cannot read the YAML at line {line}: the canvas shows the steps the server read':
    'L’éditeur ne peut pas lire le YAML à la ligne {line}\u00a0: le canevas affiche les étapes lues par le serveur',
  'Read-only': 'Lecture seule',
  'Add step': 'Ajouter une étape',
  'Fit view': 'Ajuster la vue',
  'Top to bottom': 'De haut en bas',
  'Left to right': 'De gauche à droite',
  'Re-align the steps': 'Réaligner les étapes',
  'Workflow canvas': 'Canevas du workflow',
  'Search actions': 'Rechercher des actions',
  'No matching actions': 'Aucune action correspondante',
  'Step palette': 'Palette d’étapes',
  'Step inspector': 'Inspecteur d’étape',
  'This step no longer exists.': 'Cette étape n’existe plus.',
  'Fix the YAML errors to edit this step.':
    'Corrigez les erreurs YAML pour modifier cette étape.',
  General: 'Général',
  'What it does': 'Ce que fait l’étape',
  Flow: 'Déroulement',
  ID: 'ID',
  'Change the action': 'Changer l’action',
  'Remove the current parameters?': 'Supprimer les paramètres actuels\u00a0?',
  Keep: 'Conserver',
  Shell: 'Shell',
  '(default)': '(par défaut)',
  'Multi-line': 'Multiligne',
  Script: 'Script',
  'Edit this field in YAML': 'Modifiez ce champ dans le YAML',
  Text: 'Texte',
  'Key/value': 'Clé/valeur',
  Fields: 'Champs',
  'Not in the inputs of {tool}': 'Absents des entrées de {tool}',
  'Remove {key}': 'Supprimer {key}',
  '{tool} lists no inputs.': '{tool} n’a aucune entrée.',
  'Choose a server': 'Choisir un serveur',
  'Search servers': 'Rechercher des serveurs',
  Servers: 'Serveurs',
  'No matching servers': 'Aucun serveur correspondant',
  'Unknown server': 'Serveur inconnu',
  'Not used by this connection': 'Non utilisé par cette connexion',
  'Tools not listed': 'Outils non listés',
  'Clear the server': 'Effacer le serveur',
  'Choose a tool': 'Choisir un outil',
  'Search tools': 'Rechercher des outils',
  'No matching tools': 'Aucun outil correspondant',
  'Unknown tool': 'Outil inconnu',
  Destructive: 'Destructif',
  "Couldn't list the tools of this connection.":
    'Impossible de lister les outils de cette connexion.',
  "Couldn't list the tools of {server}: {error}":
    'Impossible de lister les outils de {server}\u00a0: {error}',
  "Couldn't list the tools: {error}":
    'Impossible de lister les outils\u00a0: {error}',
  JSON: 'JSON',
  'Not valid JSON': 'JSON non valide',
  'Expected type: {types}': 'Type attendu\u00a0: {types}',
  'The schema of this input is too large to show as fields.':
    'Le schéma de cette entrée est trop grand pour être affiché sous forme de champs.',
  'This tool has too many inputs to show all of them as fields.':
    'Cet outil a trop d’entrées pour les afficher toutes sous forme de champs.',
  'A reference is sent as text.':
    'Une référence est envoyée sous forme de texte.',
  'Add an argument': 'Ajouter un argument',
  'Argument name': 'Nom de l’argument',
  'This connection needs a server.': 'Cette connexion nécessite un serveur.',
  'Several servers list {tool}. Choose a server.':
    'Plusieurs serveurs proposent {tool}. Choisissez un serveur.',
  'Step YAML': 'YAML de l’étape',
  'Line {line}, column {column}: {message}':
    'Ligne {line}, colonne {column}\u00a0: {message}',
  'Schema warnings': 'Avertissements du schéma',
  'The step must be a YAML mapping.': 'L’étape doit être un mapping YAML.',
  'Other keys': 'Autres clés',
  'No form for the parameters of this action. Edit them in the YAML section.':
    'Aucun formulaire pour les paramètres de cette action. Modifiez-les dans la section YAML.',
  'Choose a connection': 'Choisir une connexion',
  'Search connections': 'Rechercher des connexions',
  'No matching connections': 'Aucune connexion correspondante',
  'No connection that this field can use yet.':
    'Aucune connexion utilisable par ce champ pour l’instant.',
  'Unknown connection': 'Connexion inconnue',
  'Not for this field': 'Inutilisable dans ce champ',
  'Use the name {name}': 'Utiliser le nom {name}',
  'Clear the connection': 'Effacer la connexion',
  'Open the connection to fix it': 'Ouvrir la connexion pour la réparer',
  'Open connection': 'Ouvrir la connexion',
  'Open connection {name}': 'Ouvrir la connexion {name}',
  '{name} was added but is not listed yet.':
    '{name} a été ajoutée mais n’apparaît pas encore dans la liste.',
  '{name} was added but is not connected yet.':
    '{name} a été ajoutée mais n’est pas encore connectée.',
  'Only a manager of this workspace adds or reconnects connections.':
    'Seul un gestionnaire de cet espace de travail ajoute ou reconnecte des connexions.',
  'Only a manager of this namespace adds or reconnects connections.':
    'Seul un gestionnaire de cet espace de noms ajoute ou reconnecte des connexions.',
  "Couldn't load the connections.": 'Impossible de charger les connexions.',
  'Edit the other fields in YAML': 'Modifiez les autres champs dans le YAML',
  'Namespace default ({name})':
    'Valeur par défaut de l’espace de noms ({name})',
  "The CLI's own sign-in": 'Connexion propre à la CLI',
  "No connection: the step's provider settings":
    'Aucune connexion : paramètres de fournisseur de l’étape',
  'Namespace default model ({model})':
    'Modèle par défaut de l’espace de noms ({model})',
  'Choose a model': 'Choisir un modèle',
  'Search models': 'Rechercher des modèles',
  'No matching models': 'Aucun modèle correspondant',
  'Clear the model': 'Effacer le modèle',
  'Loading models…': 'Chargement des modèles…',
  '{connection} does not allow the model {model}.':
    '{connection} n’autorise pas le modèle {model}.',
  '{model} is not a model of {connection}. Did you mean {closest}?':
    '{model} n’est pas un modèle de {connection}. Vouliez-vous dire {closest} ?',
  '{model} has no effort level {effort} on {connection}.':
    '{model} n’a pas de niveau d’effort {effort} sur {connection}.',
  'The provider rejected the key of {connection}. A manager can rotate it on the Connections page.':
    'Le fournisseur a refusé la clé de {connection}. Un responsable peut la renouveler sur la page Connexions.',
  'Agent CLI': 'CLI de l’agent',
  Model: 'Modèle',
  Effort: 'Niveau d’effort',
  "Couldn't load the model choices.":
    'Impossible de charger les choix de modèles.',
  'Each entry of the model list names its own connection.':
    'Chaque entrée de la liste de modèles indique sa propre connexion.',
  'MCP servers': 'Serveurs MCP',
  'Add an MCP server': 'Ajouter un serveur MCP',
  'Run without a person': 'Exécuter sans personne',
  '{action} steps cannot use MCP servers in this version of Dagu.':
    'Les étapes {action} ne peuvent pas utiliser de serveurs MCP dans cette version de Dagu.',
  'Edit this in YAML': 'Modifier ceci en YAML',
  'Entry {number}': 'Entrée {number}',
  'DAG tools': 'Outils DAG',
  'Add a DAG': 'Ajouter un DAG',
  'Search DAGs': 'Rechercher des DAG',
  'No matching DAGs': 'Aucun DAG correspondant',
  'Loading DAGs…': 'Chargement des DAG…',
  "Couldn't load the DAGs.": 'Impossible de charger les DAG.',
  'Type to find more DAGs.': 'Tapez pour trouver d’autres DAG.',
  'Set by the model': 'Défini par le modèle',
  'The list form of tools is deprecated. A change here rewrites it as dags.':
    'La forme liste de tools est obsolète. Une modification ici la réécrit en dags.',
  'These DAG tools share YAML through an anchor, alias or merge key. Edit them in YAML.':
    'Ces outils DAG partagent du YAML par une ancre, un alias ou une clé de fusion. Modifiez-les en YAML.',
  'This agent CLI cannot use MCP servers.':
    'Cette CLI d’agent ne peut pas utiliser de serveurs MCP.',
  'These MCP servers share YAML through an anchor or alias. Edit them in YAML.':
    'Ces serveurs MCP partagent du YAML par une ancre ou un alias. Modifiez-les en YAML.',
  'System message': 'Message système',
  Skills: 'Compétences',
  'Add a skill': 'Ajouter une compétence',
  'Search skills': 'Rechercher des compétences',
  'Skill name': 'Nom de la compétence',
  'No matching skills': 'Aucune compétence correspondante',
  'Loading skills…': 'Chargement des compétences…',
  'A step can use at most {max} skills.':
    'Une étape peut utiliser au plus {max} compétences.',
  'These skills share YAML through an anchor or alias. Edit them in YAML.':
    'Ces compétences partagent du YAML par une ancre ou un alias. Modifiez-les en YAML.',
  Limits: 'Limites',
  Options: 'Options',
  Output: 'Sortie',
  'Built-in': 'Intégré',
  'Built-in tools': 'Outils intégrés',
  'Read files of the workspace.': 'Lire les fichiers de l’espace de travail.',
  'Write files of the workspace.':
    'Écrire les fichiers de l’espace de travail.',
  'Replace one exact text in a file.':
    'Remplacer un texte exact dans un fichier.',
  'Search files by content and by name.':
    'Rechercher des fichiers par contenu et par nom.',
  'Run the shell commands that the patterns allow.':
    'Exécuter les commandes shell que les motifs autorisent.',
  'Allowed commands': 'Commandes autorisées',
  'Denied commands': 'Commandes interdites',
  'New allowed command': 'Nouvelle commande autorisée',
  'New denied command': 'Nouvelle commande interdite',
  'Add allowed command': 'Ajouter une commande autorisée',
  'Add denied command': 'Ajouter une commande interdite',
  '* matches every command. Write a command prefix.':
    '* correspond à toutes les commandes. Écrivez un préfixe de commande.',
  'Add an allowed command before a denied one.':
    'Ajoutez une commande autorisée avant une commande interdite.',
  'Remove the denied commands before the last allowed one.':
    'Supprimez les commandes interdites avant la dernière commande autorisée.',
  'A pattern is a command prefix. A final * means any arguments. A deny pattern wins over an allow pattern.':
    'Un motif est un préfixe de commande. Un * final accepte tous les arguments. Un motif interdit l’emporte sur un motif autorisé.',
  'Choose an agent CLI to pick its built-in tools.':
    'Choisissez une CLI d’agent pour choisir ses outils intégrés.',
  'The agent CLI {provider} has no built-in tools.':
    'La CLI d’agent {provider} n’a aucun outil intégré.',
  'These built-in tools share YAML through an anchor or alias. Edit them in YAML.':
    'Ces outils intégrés partagent du YAML par une ancre ou un alias. Modifiez-les en YAML.',
  'Require a specific output format': 'Exiger un format de sortie précis',
  'The answer takes the shape of a JSON schema, written as YAML.':
    'La réponse prend la forme d’un schéma JSON, écrit en YAML.',
  'Output format': 'Format de sortie',
  'The output format must be a YAML mapping.':
    'Le format de sortie doit être un mappage YAML.',
  'Edit the anchors and aliases of the output format in YAML.':
    'Modifiez les ancres et les alias du format de sortie en YAML.',
  Routes: 'Routes',
  'Add entry': 'Ajouter une entrée',
  Targets: 'Cibles',
  'Targets of {pattern}': 'Cibles du motif {pattern}',
  'Remove route {pattern}': 'Supprimer la route {pattern}',
  'New pattern': 'Nouveau motif',
  'New targets': 'Nouvelles cibles',
  'step-a, step-b': 'step-a, step-b',
  'Continue on failure': 'Continuer en cas d’échec',
  'Continue when skipped': 'Continuer si l’étape est ignorée',
  'Mark as success': 'Marquer comme réussie',
  'Fail when the command succeeds': 'Échouer quand la commande réussit',
  'No dependencies': 'Aucune dépendance',
  'Edit dependencies on the canvas': 'Modifiez les dépendances sur le canevas',
  Environment: 'Environnement',
  'Output name': 'Nom de la sortie',
  'Remove output {name}': 'Supprimer la sortie {name}',
  'New output name': 'Nom de la nouvelle sortie',
  'Add output': 'Ajouter une sortie',
  Condition: 'Condition',
  Expected: 'Valeur attendue',
  'Remove condition {index}': 'Supprimer la condition {index}',
  'New condition': 'Nouvelle condition',
  'New expected value': 'Nouvelle valeur attendue',
  'Add condition': 'Ajouter une condition',
  'Timeout (seconds)': 'Délai d’expiration (secondes)',
  'Retry limit': 'Limite de nouvelles tentatives',
  'Retry interval (seconds)': 'Intervalle entre les tentatives (secondes)',
  'Edit the kind of this step in the YAML section.':
    'Modifiez le type de cette étape dans la section YAML.',
  'Insert reference': 'Insérer une référence',
  'Available references': 'Références disponibles',
  'Put the cursor in a field value':
    'Placez le curseur dans la valeur d’un champ',
  'Published when chosen': 'Publié si choisi',
  'Not safe in a shell': 'Risqué dans un shell',
  'Unsafe here: use env': 'Risqué ici\u00a0: utilisez env',
  'A model wrote this text, so a shell can run it as code. Pass it through env and read it from the environment instead.':
    'Ce texte a été écrit par un modèle\u00a0: un shell peut donc l’exécuter comme du code. Transmettez-le plutôt via env et lisez-le depuis l’environnement.',
  'Search references': 'Rechercher des références',
  References: 'Références',
  'No references available': 'Aucune référence disponible',
  'No matching references': 'Aucune référence correspondante',
  'Known after run': 'Connu après l’exécution',
  'Step outputs': 'Sorties des étapes',
  Constants: 'Constantes',
  Dates: 'Dates',
  'The dates of this slot cannot be resolved.':
    'Les dates de ce créneau ne peuvent pas être déterminées.',
  'Dates of this run': 'Dates de cette exécution',
  'Slot {time}, the latest fire':
    'Créneau {time}, déclenchement le plus récent',
  'window from {time}': 'fenêtre à partir du {time}',
  'Left empty, it takes {value} from the slot.':
    'Si ce champ reste vide, il prend la valeur {value} du créneau.',
  'Computed when the run starts': 'Calculé au démarrage de l’exécution',
  '{slot}, loads {date}': '{slot}, chargement\u00a0: {date}',
  'Loads {date}': 'Chargement\u00a0: {date}',
  'loads {date}': 'chargement\u00a0: {date}',
  'slot {index} of {count}': 'créneau {index} sur {count}',
  'about {left} left': 'il reste environ {left}',
  Failures: 'Échecs',
  '{count} slot': '{count} créneau',
  '{count} slots': '{count} créneaux',
  'No error recorded': 'Aucune erreur enregistrée',
  'Run of {time}': 'Exécution du {time}',
  'Backfill {id}': 'Rattrapage {id}',
  'This run belongs to namespace {namespace}':
    'Cette exécution appartient à l’espace de noms {namespace}',
  Slot: 'Créneau',
  'the latest fire': 'déclenchement le plus récent',
  'from the clock': 'd’après l’horloge',
  'Environment variables': 'Variables d’environnement',
  Secrets: 'Secrets',
  'Run context': 'Contexte d’exécution',
  'Build inputs': 'Entrées de build',
  'Build outputs': 'Sorties de build',
  'Step environment': 'Environnement de l’étape',
  'Upstream data': 'Données en amont',
  'Select a step to see the data of its upstream steps':
    'Sélectionnez une étape pour voir les données de ses étapes en amont',
  'No reference data yet': 'Aucune donnée de référence pour l’instant',
  'This step has no upstream steps': 'Cette étape n’a aucune étape en amont',
  'No run selected': 'Aucune exécution sélectionnée',
  'Run {runId}': 'Exécution {runId}',
  'Direct upstream': 'Directement en amont',
  '{count} levels up': '{count} niveaux plus haut',
  'No outputs in this run': 'Aucune sortie dans cette exécution',
  'Not in this run': 'Absent de cette exécution',
  'Truncated, original size {size}': 'Tronqué, taille d’origine {size}',
  'Copy reference': 'Copier la référence',
  Insert: 'Insérer',
  'Add an id to this step to reference its outputs':
    'Ajoutez un id à cette étape pour référencer ses sorties',
  'Show {count} more': 'Afficher {count} de plus',
  'Legacy reference form': 'Ancienne forme de référence',
  'Not available in this step': 'Non disponible dans cette étape',
  '${{name}} is shell syntax here. Use ${env.{name}} for a Dagu reference.':
    '${{name}} est une syntaxe shell ici. Utilisez ${env.{name}} pour une référence Dagu.',
  '${{name}} is shell syntax in run. Use ${env.{name}} for Dagu environment references.':
    '${{name}} est une syntaxe shell dans run. Utilisez ${env.{name}} pour les références d’environnement Dagu.',
  'Run to show': 'Exécution à afficher',
  'Latest run': 'Dernière exécution',
  'No run': 'Aucune exécution',
  'Run unsaved draft': 'Exécuter le brouillon non enregistré',
  'No unsaved changes': 'Aucune modification non enregistrée',
  'Starting run': 'Démarrage de l’exécution',
  'You do not have permission to run workflows.':
    'Vous n’avez pas l’autorisation d’exécuter des workflows.',
  'This run used a different definition than the saved one.':
    'Cette exécution a utilisé une autre définition que celle enregistrée.',
  'Could not start the run (HTTP {status}).':
    'Impossible de démarrer l’exécution (HTTP {status}).',
  'Could not start the run.': 'Impossible de démarrer l’exécution.',
  'Not run in this run': 'Étape non exécutée lors de cette exécution',
  'Reused from an earlier run': 'Réutilisé depuis une exécution précédente',
  'Output variable': 'Variable de sortie',
  'truncated ({size})': 'tronqué ({size})',
  'View logs': 'Voir les journaux',
  'View logs for {name}': 'Voir les journaux de {name}',
  'Review changes': 'Vérifier les modifications',
  'No changes': 'Aucune modification',
  '{added} added, {removed} removed':
    'Lignes ajoutées\u00a0: {added}, supprimées\u00a0: {removed}',
  'Saved version': 'Version enregistrée',
  'Your changes': 'Vos modifications',
  Unified: 'Unifié',
  Visual: 'Visuel',
  'Fix the YAML errors before you edit in the canvas.':
    'Corrigez les erreurs YAML avant de modifier le canevas.',
  'This step does not exist any more.': 'Cette étape n’existe plus.',
  'This edit needs the steps in the explicit form: a list of named steps.':
    'Cette modification exige des étapes sous forme explicite\u00a0: une liste d’étapes nommées.',
  'Steps of a chain DAG run in order. Convert the steps to the explicit form to edit dependencies.':
    'Les étapes d’un DAG de type chain s’exécutent dans l’ordre. Convertissez les étapes sous forme explicite pour modifier les dépendances.',
  'The visual editor cannot edit the steps of an agent DAG.':
    'L’éditeur visuel ne peut pas modifier les étapes d’un DAG de type agent.',
  'Another step has this name.': 'Une autre étape porte ce nom.',
  'This step name is not valid.': 'Ce nom d’étape n’est pas valide.',
  'This dependency makes a cycle.': 'Cette dépendance crée un cycle.',
  'The step YAML is not valid.': 'Le YAML de l’étape n’est pas valide.',
  'This key has an anchor. Rename it in the YAML.':
    'Cette clé a une ancre. Renommez-la dans le YAML.',
  'A handler cannot be duplicated.':
    'Un gestionnaire ne peut pas être dupliqué.',
  Undo: 'Annuler',
  Redo: 'Rétablir',
  'Undo (Ctrl+Z)': 'Annuler (Ctrl+Z)',
  'Redo (Shift+Ctrl+Z)': 'Rétablir (Maj+Ctrl+Z)',
  'Part of the YAML to show': 'Partie du YAML à afficher',
  'Show the YAML of this step': 'Afficher le YAML de cette étape',
  Step: 'Étape',
  File: 'Fichier',
  Form: 'Formulaire',
  'Add a step': 'Ajouter une étape',
  'No model': 'Aucun modèle',
  'Model: {model}': 'Modèle : {model}',
  'Add a tool to {step}': 'Ajouter un outil à {step}',
  'Add a skill to {step}': 'Ajouter une compétence à {step}',
  'Tools of {step}': 'Outils de {step}',
  'Skills of {step}': 'Compétences de {step}',
  'From the llm block of the DAG': 'Du bloc llm du DAG',
  'Search for an action': 'Rechercher une action',
  'Recently used': 'Récemment utilisées',
  Popular: 'Populaires',
  'After {name}': 'Après {name}',
  'At the end of the workflow': 'À la fin du workflow',
  'Between {from} and {to}': 'Entre {from} et {to}',
  'Add a shell command': 'Ajouter une commande shell',
  'Show all actions': 'Afficher toutes les actions',
  'Up and Down to move, Enter to add, Esc to close':
    'Haut et Bas pour se déplacer, Entrée pour ajouter, Échap pour fermer',
  Editor: 'Éditeur',
  '{count} task': '{count} tâche',
  '{count} tasks': 'Tâches\u00a0: {count}',
  'The agent chooses which step to run, so the steps have no order.':
    'L’agent choisit l’étape à exécuter\u00a0: les étapes n’ont donc pas d’ordre.',
  'Hide YAML': 'Masquer le YAML',
  Handlers: 'Gestionnaires',
  'Export graph': 'Exporter le graphe',
  'Convert steps': 'Convertir les étapes',
  'Run only the step {name} now? Its command runs for real.':
    'Exécuter uniquement l’étape {name} maintenant\u00a0? Sa commande sera réellement exécutée.',
  'The other steps keep their outputs of run {runId}.':
    'Les autres étapes conservent leurs sorties de l’exécution {runId}.',
  'The step runs from the unsaved editor text.':
    'L’étape s’exécute à partir du texte non enregistré de l’éditeur.',
  'Click a field of the step first, then insert the value.':
    'Cliquez d’abord sur un champ de l’étape, puis insérez la valeur.',
  'The file changed on disk': 'Le fichier a été modifié sur le disque',
  'A newer version was saved. Review it before you save again.':
    'Une version plus récente a été enregistrée. Examinez-la avant d’enregistrer à nouveau.',
  'Unsaved draft': 'Brouillon non enregistré',
  'Restore unsaved draft from {time}?':
    'Restaurer le brouillon non enregistré du {time}\u00a0?',
  Restore: 'Restaurer',
  'Reload artifacts': 'Recharger les artefacts',
  'Reload logs': 'Recharger les journaux',
  'Remote Nodes': 'Nœuds distants',
  Remove: 'Supprimer',
  'Remove this run from the queue':
    'Retirer cette exécution de la file d’attente',
  'Remove incident connection': 'Retirer la connexion d’incidents',
  'Remove the license from this machine and return to community mode.':
    'Retirer la licence de cette machine et repasser en mode community.',
  'Remove this workflow override and inherit the namespace notification rules?':
    'Supprimer la surcharge du workflow et hériter des règles de notification de l’espace de noms\u00a0?',
  'Remove this workflow override and inherit workspace or Global notification rules?':
    'Supprimer la surcharge du workflow et hériter des règles de notification de l’espace de travail ou de Global\u00a0?',
  Rename: 'Renommer',
  'Rename Wiki page': 'Renommer la page du wiki',
  'Rename workflow': 'Renommer le workflow',
  Repository: 'Dépôt',
  'Request access': 'Demander l’accès',
  required: 'obligatoire',
  'Reschedule request accepted': 'Demande de replanification acceptée',
  'Reschedule selected': 'Replanifier la sélection',
  'Edit the definition and choose the steps to run':
    'Modifier la définition et choisir les étapes à exécuter',
  'Edit and retry': 'Modifier et réessayer',
  'A checked step reuses its previous output; the others run again.':
    'Une étape cochée réutilise sa sortie précédente\u00a0; les autres sont réexécutées.',
  'Reschedule as a new run': 'Replanifier en tant que nouvelle exécution',
  Reset: 'Réinitialiser',
  'Reset changes': 'Annuler les modifications',
  'Reset workflow override': 'Réinitialiser la surcharge du workflow',
  'Reset password': 'Réinitialiser le mot de passe',
  'Reset Password for': 'Réinitialiser le mot de passe de',
  'Reset this step and every reachable descendant. Unrelated branches are left unchanged.':
    'Réinitialiser cette étape et tous ses descendants accessibles. Les branches sans rapport restent inchangées.',
  'Reset to inherit': 'Rétablir l’héritage',
  'Reset view': 'Réinitialiser la vue',
  'Reset zoom': 'Réinitialiser le zoom',
  'Resetting...': 'Réinitialisation…',
  'Resize step details': 'Redimensionner les détails de l’étape',
  'Maximize panel': 'Agrandir le panneau',
  'Restore panel': 'Restaurer le panneau',
  'Full screen': 'Plein écran',
  'Exit full screen': 'Quitter le plein écran',
  'Resize sub-run view': 'Redimensionner la vue de la sous-exécution',
  'Resize workflow view': 'Redimensionner la vue du workflow',
  'Cmd/Ctrl+Click for new tab':
    'Cmd/Ctrl+clic pour ouvrir dans un nouvel onglet',
  'Resolved during a run (': 'Résolu pendant une exécution (',
  'Resource & Trace': 'Ressource et traçage',
  'Resource ID': 'ID de la ressource',
  'Resource Usage': 'Utilisation des ressources',
  REST: 'REST',
  'REST API': 'API REST',
  'REST audit entries': 'Entrées d’audit REST',
  Restricted: 'Restreint',
  result: 'résultat',
  Result: 'Résultat',
  Results: 'Résultats',
  'Command palette': 'Palette de commandes',
  'Search workflows, pages, and actions':
    'Rechercher des workflows, des pages et des actions',
  'Search workflows, pages, and actions...':
    'Rechercher des workflows, des pages et des actions…',
  Pages: 'Pages',
  Navigate: 'Naviguer',
  'Use light theme': 'Utiliser le thème clair',
  'Use dark theme': 'Utiliser le thème sombre',
  'Use system theme': 'Utiliser le thème du système',
  'Search workflow contents for "{query}"':
    'Rechercher «\u00a0{query}\u00a0» dans le contenu des workflows',
  'Searching workflows...': 'Recherche dans les workflows…',
  'No results for "{query}"': 'Aucun résultat pour «\u00a0{query}\u00a0»',
  'Search...': 'Rechercher…',
  'Results follow committed log order, newest committed entries first.':
    'Les résultats suivent l’ordre d’écriture du journal\u00a0: les dernières entrées écrites apparaissent en premier.',
  'Results will appear here as each request finishes.':
    'Les résultats s’afficheront ici à mesure que les demandes seront traitées.',
  Retry: 'Réessayer',
  'Retry is only available on the top-level run':
    'Une nouvelle tentative n’est possible que pour l’exécution de premier niveau',
  'Retry as a new run': 'Réessayer dans une nouvelle exécution',
  'Retry continues the existing OpenCode conversation and sends the step prompt again. Use “Start clean session” in the Agent session tab to begin a new conversation.':
    'Une nouvelle tentative poursuit la conversation OpenCode existante et renvoie le prompt de l’étape. Pour commencer une nouvelle conversation, utilisez «\u00a0Démarrer une session vierge\u00a0» dans l’onglet Agent.',
  'Retry this run': 'Réessayer cette exécution',
  'This run cannot be retried. Start a new run by sending a new message.':
    'Cette exécution ne peut pas être réessayée. Démarrez une nouvelle exécution en envoyant un nouveau message.',
  'Retry edited run': 'Réessayer l’exécution modifiée',
  'Retry load more': 'Réessayer de charger la suite',
  'Retry loading more': 'Réessayer de charger la suite',
  'Retry queue': 'Réessayer la mise en file d’attente',
  'Retry request accepted': 'Demande de nouvelle tentative acceptée',
  'Only a failed step can be retried while its run is running.':
    'Pendant l’exécution, seule une étape en échec peut être relancée.',
  'Only a failed step can be set by hand while its run is running.':
    'Pendant l’exécution, seul le statut d’une étape en échec peut être défini manuellement.',
  'This router failed to choose its next steps, so it cannot be set by hand while its run is running.':
    'Ce routeur n’a pas pu choisir les étapes suivantes. Son statut ne peut donc pas être défini manuellement pendant l’exécution.',
  'This server runs an older version of Dagu, so the step can be retried once the run ends.':
    'Ce serveur utilise une ancienne version de Dagu : l’étape pourra être relancée une fois l’exécution terminée.',
  'The outputs of this step could not be loaded.':
    'Impossible de charger les sorties de cette étape.',
  'Success publishes these values. They are stored as plain text.':
    '« Réussi » publie ces valeurs. Elles sont enregistrées en clair.',
  'Read by {readers}': 'Lu par {readers}',
  'Read by {readers}. No value yet.':
    'Lu par {readers}. Pas encore de valeur.',
  'The stored value is kept': 'La valeur enregistrée est conservée',
  'workflow outputs': 'sorties du workflow',
  'The steps that this failure blocked run after it.':
    'Les étapes bloquées par cet échec s’exécutent ensuite.',
  'Later steps already used the result of this step. The steps after it run again too, in this run and in each ended run above it.':
    'Des étapes suivantes ont déjà utilisé le résultat de cette étape. Les étapes qui la suivent s’exécutent aussi de nouveau, dans cette exécution et dans chaque exécution terminée au-dessus d’elle.',
  'This retry is no longer available. Close this dialog and check the run.':
    'Cette nouvelle tentative n’est plus disponible. Fermez cette boîte de dialogue et vérifiez l’exécution.',
  'Retry scope': 'Portée de la nouvelle tentative',
  'Retry selected': 'Réessayer la sélection',
  'Retry step': 'Réessayer l’étape',
  'Retry: {step}': 'Réessayer\u00a0: {step}',
  'Retry this step?': 'Réessayer cette étape\u00a0?',
  'Retrying...': 'Nouvelle tentative…',
  Hold: 'Retenir',
  Release: 'Libérer',
  'On hold': 'Retenue',
  'Hold set': 'Retenue prévue',
  'On hold by {name}': 'Retenue par {name}',
  'Hold set by {name}': 'Retenue prévue par {name}',
  'The step does not start until it is released. Other steps go on.':
    'L’étape ne démarre pas tant qu’elle n’est pas libérée. Les autres étapes continuent.',
  'The step can start again.': 'L’étape peut à nouveau démarrer.',
  'Failed to change the hold': 'Impossible de modifier la retenue',
  'Reuse previous output': 'Réutiliser la sortie précédente',
  Revert: 'Restaurer',
  'Revert to last saved version': 'Restaurer la dernière version enregistrée',
  'Review the current source DAG and edited DAG specification before saving changes.':
    'Vérifiez le DAG source actuel et la spécification de DAG modifiée avant d’enregistrer les modifications.',
  'Revision history': 'Historique des révisions',
  Revoke: 'Révoquer',
  'Revoke API Key': 'Révoquer la clé d’API',
  'Right-click: Update node status':
    'Clic droit\u00a0: modifier le statut du nœud',
  Role: 'Rôle',
  'Role and workspace access are':
    'Le rôle et l’accès aux espaces de travail sont',
  root: 'racine',
  'root:': 'racine\u00a0:',
  'Root:': 'Racine\u00a0:',
  Rotate: 'Renouveler',
  'Rotate Secret': 'Renouveler le secret',
  Rotated: 'Dernier renouvellement',
  'Router:': 'Routeur\u00a0:',
  'Routes are disabled for this scope.':
    'Les routes sont désactivées pour cette portée.',
  Routing: 'Routage',
  'routing unless you set a DAG override.':
    'routage, sauf si vous définissez une surcharge pour le DAG.',
  Rules: 'Règles',
  run: 'exécution',
  Run: 'Exécuter',
  'Run again': 'Réexécuter',
  'Run ID': 'ID d’exécution',
  'Run ID:': 'ID d’exécution\u00a0:',
  'Run in': 'Exécuter dans',
  'Run link copied to clipboard':
    'Lien de l’exécution copié dans le presse-papiers',
  'Run one of the example workflows from the ':
    'Exécutez l’un des workflows d’exemple depuis ',
  'Run settings': 'Réglages de l’exécution',
  'Run status columns': 'Colonnes de statut des exécutions',
  'runbooks/deployment': 'guides/mise-en-production',
  running: 'en cours',
  Running: 'En cours',
  'Running (': 'En cours (',
  'Running now': 'En cours d’exécution',
  'Running Tasks (': 'Tâches en cours (',
  'Runtime Conditions': 'Conditions d’exécution',
  'Runtime profile selection': 'Sélection du profil d’exécution',
  'Runtime profiles could not be loaded. Editing is disabled.':
    'Impossible de charger les profils d’exécution. La modification est désactivée.',
  Save: 'Enregistrer',
  'Save changes': 'Enregistrer les modifications',
  'Save changes (Ctrl+S / Cmd+S)':
    'Enregistrer les modifications (Ctrl+S / Cmd+S)',
  'Save changes before leaving this page or sending a test.':
    'Enregistrez vos modifications avant de quitter cette page ou d’envoyer un test.',
  'Save current filters as view…': 'Enregistrer les filtres actuels comme vue…',
  'Save HMAC Settings': 'Enregistrer les réglages HMAC',
  'Save profile selection': 'Enregistrer la sélection de profils',
  'Save routing': 'Enregistrer le routage',
  'Save source DAG': 'Enregistrer le DAG source',
  'Save Source DAG:': 'Enregistrer le DAG source\u00a0:',
  'Save the current name and label filters, plus the sort order, for this remote and workspace.':
    'Enregistrez les filtres actuels de nom et d’étiquette, ainsi que l’ordre de tri, pour ce nœud et cet espace de travail.',
  'Save the current DAG name, file name, and date filters for this remote and workspace.':
    'Enregistrez les filtres actuels de nom de DAG, de nom de fichier et de date pour ce nœud et cet espace de travail.',
  'Save the current name, run ID, status, label, and date filters for this remote and workspace.':
    'Enregistrez les filtres actuels de nom, d’ID d’exécution, de statut, d’étiquette et de date pour ce nœud et cet espace de travail.',
  'Save view': 'Enregistrer la vue',
  'Save artifact view': 'Enregistrer une vue d’artefacts',
  'Save run view': 'Enregistrer une vue d’exécutions',
  'Save workflow view': 'Enregistrer une vue de workflows',
  'Saving...': 'Enregistrement…',
  'Scanning...': 'Analyse…',
  Schedule: 'Planification',
  Scheduled: 'Planifié',
  'Window start': 'Début de la fenêtre',
  'Scheduled At': 'Planifié',
  'Scheduled:': 'Planifié\u00a0:',
  'Scheduler Service': 'Service planificateur',
  'Schema Docs': 'Documentation du schéma',
  'Schema unavailable': 'Schéma indisponible',
  Scope: 'Portée',
  'Script Content': 'Contenu du script',
  Search: 'Rechercher',
  'Search by ID or labels...': 'Rechercher par ID ou par étiquettes…',
  'Search workflows...': 'Rechercher des workflows…',
  'Search in loaded lines...': 'Rechercher dans les lignes chargées…',
  'Search queues...': 'Rechercher des files d’attente…',
  'Search scope': 'Portée de la recherche',
  'Search text...': 'Rechercher du texte…',
  'Search Wiki pages...': 'Rechercher des pages du wiki…',
  Searching: 'Recherche en cours',
  'Searching...': 'Recherche…',
  Secret: 'Secret',
  'Secret not configured': 'Secret non configuré',
  'Secret scope': 'Portée des secrets',
  Select: 'Sélection',
  'Select a file to preview it.':
    'Sélectionnez un fichier pour en afficher l’aperçu.',
  'Select a revision to compare.': 'Sélectionnez une révision à comparer.',
  'Select a tab to continue editing.':
    'Sélectionnez un onglet pour reprendre la modification.',
  'Select a Wiki page to start editing.':
    'Sélectionnez une page du wiki pour commencer à la modifier.',
  'Select a workspace to configure this.':
    'Sélectionnez un espace de travail pour configurer ce réglage.',
  'Select all loaded': 'Sélectionner toutes les exécutions chargées',
  'Select all loaded queue items':
    'Sélectionner tous les éléments chargés de la file d’attente',
  'Select all loaded workflows': 'Sélectionner tous les workflows chargés',
  'Select an action to inspect its configuration.':
    'Sélectionnez une action pour examiner sa configuration.',
  'Select an artifact': 'Sélectionnez un artefact',
  'Select at least one event before saving.':
    'Sélectionnez au moins un événement avant d’enregistrer.',
  'Select channel': 'Sélectionner un canal',
  'Select connection': 'Sélectionner une connexion',
  'Select one workspace in the sidebar.':
    'Sélectionnez un espace de travail dans la barre latérale.',
  'Select period': 'Sélectionner une période',
  'Select role': 'Sélectionner un rôle',
  'Select template...': 'Sélectionner un modèle…',
  selected: 'sélectionnés',
  'selected DAG run': 'exécution sélectionnée',
  'Selected workspaces': 'Espaces de travail sélectionnés',
  'Send Incidents To': 'Destinations des incidents',
  'Send notifications when this workflow is':
    'Envoyer des notifications quand ce workflow est\u00a0:',
  'Send test': 'Envoyer un test',
  'send to': 'envoyer à',
  'Send to': 'Envoyer à',
  'Server Status': 'Statut du serveur',
  Service: 'Service',
  'Service account': 'Compte de service',
  Owner: 'Propriétaire',
  'Select a service account': 'Sélectionner un compte de service',
  'New service account': 'Nouveau compte de service',
  "The key uses the account's access:": 'La clé utilise les accès du compte :',
  Services: 'Services',
  Session: 'Session',
  'Session scope:': 'Portée de la session\u00a0:',
  'Session timeline': 'Chronologie de la session',
  Settings: 'Réglages',
  Setup: 'Configuration',
  Severity: 'Gravité',
  'Shared views': 'Vues partagées',
  'Shell (OpenSSL)': 'Shell (OpenSSL)',
  Shift: 'Maj',
  'Show all workflows': 'Afficher tous les workflows',
  'Show more matches': 'Afficher plus de correspondances',
  Showing: 'Affichage',
  'Sibling Properties (': 'Propriétés de même niveau (',
  sign: 'signer',
  'Sign the exact input shown in the HMAC examples with your secret and send the hex digest in':
    'Signez l’entrée exacte affichée dans les exemples HMAC avec votre secret et envoyez l’empreinte hexadécimale dans',
  'Since startup': 'Depuis le démarrage',
  'Size:': 'Taille\u00a0:',
  'Skip TLS verification': 'Ignorer la vérification TLS',
  'Skip precondition checks for the retried steps. Workflow-level preconditions still apply.':
    'Ignorer la vérification des préconditions pour les étapes réessayées. Les préconditions au niveau du workflow s’appliquent toujours.',
  skipped: 'ignoré',
  Skipped: 'Ignoré',
  'Slack message template': 'Modèle de message Slack',
  'SMTP authentication': 'Authentification SMTP',
  'SMTP host': 'Hôte SMTP',
  'Some items have local modifications or conflicts that will be lost.':
    'Certains éléments ont des modifications locales ou des conflits qui seront perdus.',
  'Some other tabs have unsaved changes. Discard their changes and close them?':
    'D’autres onglets contiennent des modifications non enregistrées. Abandonner leurs modifications et les fermer\u00a0?',
  'Some tabs have unsaved changes. Discard all changes and close all tabs?':
    'Certains onglets contiennent des modifications non enregistrées. Abandonner toutes les modifications et fermer tous les onglets\u00a0?',
  Sort: 'Trier',
  'Sort by': 'Trier par',
  'Sort by key': 'Trier par clé',
  'Sort by value': 'Trier par valeur',
  'Sort DAG cards': 'Trier les cartes de DAG',
  'Sorting by this column is disabled for more than {count} workflows':
    'Le tri sur cette colonne est désactivé au-delà de {count} workflows',
  Source: 'Source',
  'Source DAG-run ID': 'ID de l’exécution source',
  Spec: 'Spécification',
  Specific: 'Précis',
  'Specific date, month, or year': 'Date, mois ou année précis',
  'Specific date/month/year': 'Date, mois ou année précis',
  'Specific period': 'Période précise',
  Split: 'Côte à côte',
  'Standard Output Log': 'Journal de la sortie standard',
  'Star and add to the sidebar for everyone':
    'Marquer d’une étoile et ajouter à la barre latérale pour tous',
  'Star shared sidebar shortcuts, choose the shared default, or remove views saved for this remote and workspace.':
    'Marquez d’une étoile les raccourcis partagés de la barre latérale, choisissez la vue par défaut partagée ou supprimez les vues enregistrées pour ce nœud et cet espace de travail.',
  Start: 'Démarrer',
  'Start a clean OpenCode session?':
    'Démarrer une session OpenCode vierge\u00a0?',
  'Start a workflow from the ': 'Démarrez un workflow depuis ',
  'Start clean session': 'Démarrer une session vierge',
  'Start a new run': 'Démarrer une nouvelle exécution',
  'Start workflow': 'Démarrer le workflow',
  Started: 'Démarré',
  'Started ': 'Démarré ',
  'Started At': 'Démarré',
  'Started immediately': 'Démarrage immédiat',
  'Started:': 'Démarré\u00a0:',
  'Starting...': 'Démarrage…',
  'Starting…': 'Démarrage…',
  Status: 'Statut',
  'Status unknown': 'Statut inconnu',
  'Status:': 'Statut\u00a0:',
  stderr: 'stderr',
  'stderr:': 'stderr\u00a0:',
  stdout: 'stdout',
  'stdout:': 'stdout\u00a0:',
  'Step actions': 'Actions de l’étape',
  'Step definition': 'Définition de l’étape',
  'Step Details': 'Détails de l’étape',
  'Step details are unavailable for this DAG run.':
    'Les détails des étapes ne sont pas disponibles pour cette exécution.',
  'Step Name': 'Nom de l’étape',
  'Step Output': 'Sortie de l’étape',
  'Step review': 'Revue des étapes',
  'Step:': 'Étape\u00a0:',
  Steps: 'Étapes',
  'Stop all running instances': 'Arrêter toutes les instances en cours',
  'Stored versions of this Wiki page, newest first. Loading a revision into the editor marks it unsaved; save to restore it.':
    'Versions stockées de cette page du wiki, de la plus récente à la plus ancienne. Une révision chargée dans l’éditeur est marquée comme non enregistrée\u00a0; enregistrez-la pour la restaurer.',
  'Stored YAML snapshot will be used because the original DAG file is not available.':
    'L’instantané YAML enregistré sera utilisé, car le fichier DAG d’origine n’est pas disponible.',
  'Stored YAML snapshots will be used because one or more selected DAG runs do not have the original DAG file available.':
    'Les instantanés YAML enregistrés seront utilisés, car le fichier DAG d’origine n’est pas disponible pour au moins une des exécutions sélectionnées.',
  Strict: 'Strict',
  'Sub DAG Run:': 'Exécution de sous-DAG\u00a0:',
  'Sub-DAG:': 'Sous-DAG\u00a0:',
  'Sub-runs': 'Sous-exécutions',
  'Subject ID:': 'ID du sujet\u00a0:',
  'Subject prefix': 'Préfixe de l’objet',
  'Submit answer': 'Envoyer la réponse',
  'Submitting requests...': 'Envoi des demandes…',
  'Submitting...': 'Envoi…',
  succeeded: 'succès',
  Succeeded: 'Réussi',
  Success: 'Réussi',
  Summary: 'Résumé',
  'Supports tokens such as': 'Prend en charge des variables telles que',
  Surface: 'Interface',
  Surfaces: 'Interfaces',
  Suspend: 'Suspendre',
  Suspended: 'Suspendu',
  'Sync Dir': 'Répertoire',
  'sync item': 'élément synchronisé',
  Synced: 'Synchronisé',
  'System Overview': 'Vue d’ensemble du système',
  'System Paths': 'Chemins système',
  'System Status': 'État du système',
  target: 'cette destination',
  'Target DAG': 'DAG cible',
  "Remove this workflow's incident routing and use the inherited routing instead?":
    'Supprimer le routage des incidents de ce workflow et utiliser plutôt le routage hérité\u00a0?',
  'Callers using the current token lose access as soon as a new one is generated.':
    'Les appelants qui utilisent le jeton actuel perdent l’accès dès qu’un nouveau jeton est généré.',
  'Requests signed with the current secret are rejected as soon as a new one is generated.':
    'Les requêtes signées avec le secret actuel sont rejetées dès qu’un nouveau secret est généré.',
  'The webhook will accept requests that carry only the token.':
    'Le webhook acceptera les requêtes qui ne contiennent que le jeton.',
  'Collapse {name}': 'Réduire {name}',
  'Expand {name}': 'Développer {name}',
  'Remove {label}': 'Retirer {label}',
  'Items per page': 'Éléments par page',
  '{selected} of {loaded} selected': 'Sélection\u00a0: {selected} sur {loaded}',
  'Schedule for {name}': 'Planification de {name}',
  'Restarts for {name}': 'Redémarrages de {name}',
  'Target name': 'Nom de la destination',
  'Target:': 'Cible\u00a0:',
  'Task input is safely stored, but the DAG-run still needs to be queued for resume.':
    'La saisie de la tâche est bien enregistrée, mais l’exécution doit encore être mise en file d’attente pour reprendre.',
  tasks: 'tâches',
  Tasks: 'Tâches',
  'tasks settled': 'tâches terminées',
  'Teams message template': 'Modèle de message Teams',
  'Teams webhook URL': 'URL du webhook Teams',
  'Telegram message template': 'Modèle de message Telegram',
  'Telegram topic ID': 'ID du sujet Telegram',
  Template: 'Modèle',
  Terminal: 'Terminal',
  Test: 'Tester',
  'Test connection': 'Tester la connexion',
  'Testing...': 'Test en cours…',
  'The DAG specification has been modified externally while you were editing.':
    'La spécification du DAG a été modifiée par une source externe pendant votre édition.',
  'The DAG will run with the last saved version, not your current edits. Save your changes first if you want them to take effect.':
    'Le DAG s’exécutera avec la dernière version enregistrée, sans vos modifications en cours. Enregistrez d’abord vos modifications si vous voulez qu’elles s’appliquent.',
  'The definition file is removed; past run history is kept. This action cannot be undone.':
    'Le fichier de définition est supprimé\u00a0; l’historique des exécutions passées est conservé. Cette action est irréversible.',
  'The page may have changed since this tab was opened. Reload to use the latest version.':
    'La page a peut-être changé depuis l’ouverture de cet onglet. Rechargez-la pour utiliser la dernière version.',
  'The refresh token must have been granted with offline access and the https://mail.google.com/ scope.':
    'Le jeton d’actualisation doit avoir été accordé avec l’accès hors connexion et la portée https://mail.google.com/.',
  'The selected workflow definition files will be removed.':
    'Les fichiers de définition des workflows sélectionnés seront supprimés.',
  'The step failed without an error message.':
    'L’étape a échoué sans message d’erreur.',
  'The workflow definition file will be removed.':
    'Le fichier de définition du workflow sera supprimé.',
  'This action cannot be undone.': 'Cette action est irréversible.',
  'This artifact is too large to render inline. Download it to inspect the contents.':
    'Cet artefact est trop volumineux pour être affiché ici. Téléchargez-le pour en examiner le contenu.',
  'This workflow': 'Ce workflow',
  'This DAG has restrictions:': 'Ce DAG comporte des restrictions\u00a0:',
  'This DAG inherits': 'Ce DAG hérite de',
  'This workflow inherits rules by default. Configure a workflow override only when it needs different events or destinations.':
    'Par défaut, ce workflow hérite des règles. Ne configurez une surcharge du workflow que s’il a besoin d’autres événements ou d’autres destinations.',
  'This workflow is not in the selected workspace.':
    'Ce workflow n’est pas dans l’espace de travail sélectionné.',
  'This workflow override has no destinations. Inherited rules are not used while the override exists.':
    'Cette surcharge du workflow n’a aucune destination. Les règles héritées ne s’appliquent pas tant que la surcharge existe.',
  'This workflow override replaces the namespace rules for future runs. Send test verifies delivery now.':
    'Cette surcharge du workflow remplace les règles de l’espace de noms pour les prochaines exécutions. «\u00a0Envoyer un test\u00a0» vérifie l’envoi dès maintenant.',
  'This workflow override replaces workspace and Global rules for future runs. Send test verifies delivery now.':
    'Cette surcharge du workflow remplace les règles de l’espace de travail et de Global pour les prochaines exécutions. «\u00a0Envoyer un test\u00a0» vérifie l’envoi dès maintenant.',
  'This DAG uses': 'Ce DAG utilise',
  'This feature requires an active Dagu license or trial. Visit the':
    'Cette fonctionnalité nécessite une licence ou un essai Dagu actif. Consultez la page',
  'This file can’t be rendered inline. Download it to inspect the contents.':
    'Ce fichier ne peut pas être affiché ici. Téléchargez-le pour en examiner le contenu.',
  'This is a Slack Incoming Webhook URL. Select Slack as the provider.':
    'Il s’agit d’une URL de webhook entrant Slack. Sélectionnez Slack comme fournisseur.',
  'This license is configured via an environment variable (':
    'Cette licence est configurée par une variable d’environnement (',
  'This month': 'Ce mois-ci',
  'This permanently removes run records, logs, artifacts, and related run data.':
    'Cette action supprime définitivement les enregistrements d’exécution, les journaux, les artefacts et les données d’exécution associées.',
  'This scope uses the next configured parent route.':
    'Cette portée utilise la route parente configurée la plus proche.',
  'This starts a new conversation and retries this step with its original prompt. The previous conversation is retained until this DAG run is deleted. Files already changed in the workspace are not reverted.':
    'Cette action démarre une nouvelle conversation et réessaie l’étape avec son prompt d’origine. La conversation précédente est conservée jusqu’à la suppression de cette exécution. Les fichiers déjà modifiés dans l’espace de travail ne sont pas restaurés.',
  'Runs this step again, then waits for approval again.':
    'Exécute à nouveau cette étape, puis attend de nouveau l’approbation.',
  'Runs {step} and every step that depends on it again, then waits for approval again.':
    'Exécute à nouveau {step} et toutes les étapes qui en dépendent, puis attend de nouveau l’approbation.',
  'This step and all downstream steps':
    'Cette étape et toutes les étapes en aval',
  'This step only': 'Cette étape uniquement',
  'This webhook currently accepts the existing token only. HMAC signing is off until you enable it.':
    'Ce webhook n’accepte actuellement que le jeton existant. La signature HMAC reste désactivée tant que vous ne l’activez pas.',
  'this webhook?': 'ce webhook\u00a0?',
  'This week': 'Cette semaine',
  'this Wiki page': 'cette page du wiki',
  'This Wiki page has been modified externally, possibly by another process or user.':
    'Cette page du wiki a été modifiée de l’extérieur, peut-être par un autre processus ou un autre utilisateur.',
  'This will deactivate the license on this machine and return to community mode. Licensed features (audit, RBAC, SSO) will be disabled immediately.':
    'La licence sera désactivée sur cette machine et Dagu repassera en mode community. Les fonctionnalités sous licence (audit, RBAC, SSO) seront désactivées immédiatement.',
  'This will re-execute': 'Cette action réexécutera',
  'This will remove': 'Cette action supprimera',
  'This workspace': 'Cet espace de travail',
  'This workspace currently inherits Global rules. Workspace routes are ignored until Configure Workspace is selected.':
    'Cet espace de travail hérite actuellement des règles globales. Ses routes sont ignorées tant que «\u00a0Configurer l’espace de travail\u00a0» n’est pas sélectionné.',
  Timeline: 'Chronologie',
  Timestamp: 'Horodatage',
  Timing: 'Horodatage',
  'Timing:': 'Horaires\u00a0:',
  To: 'À',
  'to a new path.': 'vers un nouveau chemin.',
  'to avoid disruption': 'pour éviter toute interruption',
  'to expose selected request headers as':
    'pour exposer les en-têtes de requête sélectionnés sous la forme',
  'to keep licensed features.':
    'pour conserver les fonctionnalités sous licence.',
  'to navigate DAGs': 'pour naviguer dans les DAG',
  'to navigate runs': 'pour naviguer dans les exécutions',
  'to see activity here.': 'pour voir l’activité ici.',
  'to toggle': 'pour afficher ou masquer',
  'to update': 'pour mettre à jour',
  Today: 'Aujourd’hui',
  'Toggle notifications': 'Activer ou désactiver les notifications',
  'Toggle Schema Documentation (Ctrl+Shift+D)':
    'Afficher ou masquer la documentation du schéma (Ctrl+Maj+D)',
  Token: 'Jeton',
  'Token + HMAC': 'Jeton + HMAC',
  'Token Regenerated': 'Jeton régénéré',
  tokens: 'jetons',
  'Tool Calls:': 'Appels d’outils\u00a0:',
  'Topic ID (optional, for forum groups)':
    'ID du sujet (facultatif, pour les groupes de type forum)',
  'Total workflows': 'Total des workflows',
  Trigger: 'Déclencheur',
  true: 'true',
  'Try again': 'Réessayer',
  'Tunnel is not enabled. Start the server with --tunnel flag to enable.':
    'Le tunnel n’est pas activé. Démarrez le serveur avec l’option --tunnel pour l’activer.',
  'Tunnel Service': 'Service de tunnel',
  'Tunnel status unavailable': 'Statut du tunnel indisponible',
  Type: 'Type',
  'Type a custom answer': 'Saisissez une réponse personnalisée',
  'Unable to load this page': 'Impossible de charger cette page',
  Unavailable: 'Indisponible',
  Unknown: 'Inconnu',
  'Unknown error': 'Erreur inconnue',
  Unsaved: 'Non enregistré',
  'Unsaved changes': 'Modifications non enregistrées',
  'Unsaved Changes': 'Modifications non enregistrées',
  Unset: 'Effacer',
  Untitled: 'Sans titre',
  Update: 'Mettre à jour',
  'Update “': 'Mettre à jour «\u00a0',
  'Update available: v': 'Mise à jour disponible\u00a0: v',
  'Update status': 'Modifier le statut',
  Updated: 'Mis à jour',
  'updated by': 'mis à jour par',
  Uptime: 'Durée de fonctionnement',
  Usage: 'Utilisation',
  Use: 'Utiliser',
  'Use workflow events': 'Utiliser les événements du workflow',
  'Use HMAC Only': 'Utiliser HMAC uniquement',
  'Use operational events': 'Utiliser les événements opérationnels',
  'Use original DAG file': 'Utiliser le fichier DAG d’origine',
  'Use the current spec from the original DAG file for every selected DAG run.':
    'Utiliser la spécification actuelle du fichier DAG d’origine pour chaque exécution sélectionnée.',
  'Use the current spec from the original DAG file instead of the stored YAML snapshot.':
    'Utiliser la spécification actuelle du fichier DAG d’origine au lieu de l’instantané YAML enregistré.',
  'Use the Global rules for this workspace.':
    'Utiliser les règles globales pour cet espace de travail.',
  'Use your webhook HMAC secret as':
    'Utilisez le secret HMAC de votre webhook comme',
  'Used for CI/CD pipeline': 'Pour le pipeline CI/CD',
  User: 'Utilisateur',
  'User ID': 'ID de l’utilisateur',
  'User owned': 'Utilisateur propriétaire',
  Username: 'Nom d’utilisateur',
  Users: 'Utilisateurs',
  'Uses Global until configured.':
    'Utilise Global tant que rien n’est configuré.',
  util: 'd’utilisation',
  Valid: 'Valide',
  'Validating...': 'Validation…',
  Value: 'Valeur',
  'Value Reference Notices': 'Avis sur les références de valeurs',
  'Value-reference notices produced while loading this spec.':
    'Avis sur les références de valeurs émis pendant le chargement de cette spécification.',
  Variable: 'Variable',
  Version: 'Version',
  'Vertical layout': 'Disposition verticale',
  View: 'Vue',
  'View artifacts': 'Voir les artefacts',
  'View DAG': 'Voir le DAG',
  'View workflow definition': 'Voir la définition du workflow',
  'View license status and activate a Dagu license or trial key.':
    'Consulter le statut de la licence et activer une clé de licence ou d’essai Dagu.',
  'View mode': 'Mode d’affichage',
  'View raw': 'Voir les données brutes',
  'Upgrade guide': 'Guide de mise à niveau',
  'View run →': 'Voir l’exécution →',
  'View scheduler log': 'Voir le journal du planificateur',
  'View stderr': 'Voir stderr',
  'View stderr log (Cmd/Ctrl+Click for new tab)':
    'Voir le journal stderr (Cmd/Ctrl+clic pour ouvrir dans un nouvel onglet)',
  'View stdout': 'Voir stdout',
  'View stdout log (Cmd/Ctrl+Click for new tab)':
    'Voir le journal stdout (Cmd/Ctrl+clic pour ouvrir dans un nouvel onglet)',
  'View Sub DAG Run:': 'Voir l’exécution de sous-DAG\u00a0:',
  'View system activity and security events':
    'Consulter l’activité du système et les événements de sécurité',
  'Viewer - Read-only access': 'Lecteur – accès en lecture seule',
  Visible: 'Visibles',
  'Visual Graph': 'Graphe visuel',
  waiting: 'en attente',
  'Waiting for the first response': 'En attente de la première réponse',
  Warning: 'Avertissement',
  'Warnings:': 'Avertissements\u00a0:',
  Webhook: 'Webhook',
  'Webhook endpoint URL': 'URL du point de terminaison du webhook',
  'Webhook JSON body template': 'Modèle du corps JSON du webhook',
  'Webhook message template': 'Modèle de message du webhook',
  Webhooks: 'Webhooks',
  'What would you like to do?': 'Que voulez-vous faire\u00a0?',
  'When any selected event happens':
    'Quand un événement sélectionné se produit',
  Wiki: 'Wiki',
  'Wiki page Tabs': 'Onglets des pages du wiki',
  'Wiki pages under': 'Pages du wiki sous',
  'wikilink appear here.': 'lien wiki apparaissent ici.',
  Worker: 'Worker',
  'Worker Status': 'Statut des workers',
  'Worker:': 'Worker\u00a0:',
  workers: 'workers',
  Workers: 'Workers',
  workflow: 'workflow',
  'Workflow graph': 'Graphe du workflow',
  Workflows: 'Workflows',
  'Workflows page': 'page Workflows',
  Workspace: 'Espace de travail',
  'Workspace access': 'Accès aux espaces de travail',
  'Workspace Access': 'Accès aux espaces de travail',
  'Workspace access is': 'L’accès aux espaces de travail est',
  'Workspace default profile': 'Profil par défaut de l’espace de travail',
  'Workspace not currently available':
    'Espace de travail actuellement indisponible',
  'Workspace:': 'Espace de travail\u00a0:',
  Wrap: 'Retour à la ligne',
  YAML: 'YAML',
  Year: 'Année',
  Yesterday: 'Hier',
  'You do not have permission to access this page.':
    'Vous n’avez pas l’autorisation d’accéder à cette page.',
  'You do not have permission to access this secret scope.':
    'Vous n’avez pas l’autorisation d’accéder à cette portée de secrets.',
  'You do not have permission to manage profiles.':
    'Vous n’avez pas l’autorisation de gérer les profils.',
  'You have unsaved changes in':
    'Vous avez des modifications non enregistrées dans',
  'You have unsaved changes in the DAG definition.':
    'Vous avez des modifications non enregistrées dans la définition du DAG.',
  'Your Dagu': 'Votre Dagu',
  'YYYY-MM-DD HH:mm:ss': 'AAAA-MM-JJ HH:mm:ss',
  Zoom: 'Zoom',
  'Overview of the workflow': 'Vue d’ensemble du workflow',
  'Zoom in': 'Zoom avant',
  'Zoom out': 'Zoom arrière',
  Aborted: 'Interrompu',
  'All Results': 'Tous les résultats',
  'All Sources': 'Toutes les sources',
  'All Surfaces': 'Toutes les interfaces',
  "Allow callers to select an approved profile with {header}. Without the header, the DAG's default profile resolution is used.":
    'Permettre aux appelants de choisir un profil approuvé avec {header}. Sans cet en-tête, le profil est résolu selon la règle par défaut du DAG.',
  'Are you sure you want to {action} the schedule for "{name}"?':
    'Voulez-vous vraiment {action} la planification de «\u00a0{name}\u00a0»\u00a0?',
  'Resume the restarts of "{name}"? The scheduler starts a run when one is due.':
    'Reprendre les redémarrages de «\u00a0{name}\u00a0»\u00a0? Le planificateur démarrera une exécution dès qu’elle sera due.',
  'Suspend the restarts of "{name}"? A running run keeps running.':
    'Suspendre les redémarrages de «\u00a0{name}\u00a0»\u00a0? Une exécution en cours se poursuit.',
  'Stop this run. It restarts after {seconds} s. Suspend the restarts to stop it for good.':
    'Arrêter cette exécution. Elle redémarre au bout de {seconds}\u00a0s. Suspendez les redémarrages pour l’arrêter définitivement.',
  Auto: 'Auto',
  'Restart {when}': 'Redémarrage {when}',
  'Are you sure you want to {action} the webhook for "{name}"?':
    'Voulez-vous vraiment {action} le webhook de «\u00a0{name}\u00a0»\u00a0?',
  'Are you sure you want to delete remote node "{name}"? This action cannot be undone.':
    'Voulez-vous vraiment supprimer le nœud distant «\u00a0{name}\u00a0»\u00a0? Cette action est irréversible.',
  'Are you sure you want to delete user "{username}"? This action cannot be undone.':
    'Voulez-vous vraiment supprimer l’utilisateur «\u00a0{username}\u00a0»\u00a0? Cette action est irréversible.',
  'Back one level': 'Remonter d’un niveau',
  'Back to {name}': 'Retour à {name}',
  Critical: 'Critique',
  'Create workflow': 'Créer un workflow',
  'Creating...': 'Création…',
  Deactivate: 'Désactiver',
  'Delete "{id}" from the remote repository and local disk? This will remove the file from both locations.':
    'Supprimer «\u00a0{id}\u00a0» du dépôt distant et du disque local\u00a0? Le fichier sera supprimé aux deux emplacements.',
  'Delete "{id}" from the remote repository? The file is already missing locally.':
    'Supprimer «\u00a0{id}\u00a0» du dépôt distant\u00a0? Le fichier est déjà absent en local.',
  'Delete "{id}"? The file has local modifications that will be lost. This removes it from both remote and local.':
    'Supprimer «\u00a0{id}\u00a0»\u00a0? Le fichier a des modifications locales qui seront perdues. Il sera supprimé du dépôt distant et en local.',
  'Delete "{id}"? The file has unresolved conflicts. This removes it from both remote and local.':
    'Supprimer «\u00a0{id}\u00a0»\u00a0? Le fichier a des conflits non résolus. Il sera supprimé du dépôt distant et en local.',
  'Delete "{id}"? This cannot be undone.':
    'Supprimer «\u00a0{id}\u00a0»\u00a0? Cette action est irréversible.',
  'Discard & Close All': 'Abandonner et tout fermer',
  'Discard & Close Others': 'Abandonner et fermer les autres',
  'Do you want to {action} {count} selected DAG run?':
    'Voulez-vous {action} {count} exécution sélectionnée\u00a0?',
  'Do you want to {action} {count} selected DAG runs?':
    'Voulez-vous {action} les {count} exécutions sélectionnées\u00a0?',
  'Do you want to dequeue {count} selected DAG run?':
    'Voulez-vous retirer de la file d’attente {count} exécution sélectionnée\u00a0?',
  'Do you want to dequeue {count} selected DAG runs?':
    'Voulez-vous retirer de la file d’attente les {count} exécutions sélectionnées\u00a0?',
  'Enter a name for your new workflow. Only letters, numbers, underscores, dots, and hyphens are allowed.':
    'Saisissez un nom pour votre nouveau workflow. Seuls les lettres, les chiffres, les traits de soulignement, les points et les tirets sont autorisés.',
  'Enter a new name for your workflow. Only letters, numbers, underscores, dots, and hyphens are allowed.':
    'Saisissez un nouveau nom pour votre workflow. Seuls les lettres, les chiffres, les traits de soulignement, les points et les tirets sont autorisés.',
  'Failed at {step}': 'Échec à l’étape {step}',
  Info: 'Information',
  'Loaded {count} event': '{count} événement chargé',
  'Loaded {count} events': 'Événements chargés\u00a0: {count}',
  'Managed by {provider}': 'Géré par {provider}',
  'No activity': 'Aucune activité',
  'No runs on {date}': 'Aucune exécution le {date}',
  'Page {page}': 'Page {page}',
  'Page {page} of {total}': 'Page {page} sur {total}',
  'of {total}': 'sur {total}',
  'Partially succeeded': 'Partiellement réussi',
  'Connection needs attention': 'Connexion à vérifier',
  'Connection restored': 'Connexion rétablie',
  'Processing {count} request using the existing DAG-run API.':
    'Traitement de {count} demande via l’API existante des exécutions.',
  'Processing {count} requests using the existing DAG-run API.':
    'Traitement des demandes ({count}) via l’API existante des exécutions.',
  Received: 'Reçu',
  Regenerate: 'Régénérer',
  'Regenerate the token for "{name}"? The old token will immediately stop working.':
    'Régénérer le jeton de «\u00a0{name}\u00a0»\u00a0? L’ancien jeton cessera immédiatement de fonctionner.',
  'Rejected at {step}': 'Rejet à l’étape {step}',
  'Remove {count} missing item from sync tracking? Files remain in the remote repository.':
    'Retirer {count} élément manquant du suivi de synchronisation\u00a0? Le fichier reste dans le dépôt distant.',
  'Remove {count} missing items from sync tracking? Files remain in the remote repository.':
    'Retirer les éléments manquants ({count}) du suivi de synchronisation\u00a0? Les fichiers restent dans le dépôt distant.',
  'Renaming...': 'Renommage…',
  Reschedule: 'Replanifier',
  'Run anyway': 'Exécuter quand même',
  'Save & Run': 'Enregistrer et exécuter',
  'Save & Run saves your edits and runs them. Run anyway runs the last saved version, without your edits.':
    '«\u00a0Enregistrer et exécuter\u00a0» enregistre vos modifications et les exécute. «\u00a0Exécuter quand même\u00a0» exécute la dernière version enregistrée, sans vos modifications.',
  'Run one of the example workflows from the {link} to see activity here.':
    'Exécutez l’un des workflows d’exemple depuis la {link} pour voir l’activité ici.',
  'Send incidents': 'Envoi des incidents',
  'Showing {visible} of {total} lines':
    'Lignes affichées\u00a0: {visible} sur {total}',
  'Start a workflow from the {link} to see activity here.':
    'Démarrez un workflow depuis la {link} pour voir l’activité ici.',
  Stop: 'Arrêter',
  'Submit {count} {action} request using the existing DAG-run API.':
    'Envoyer {count} demande via l’API existante des exécutions pour {action} l’exécution.',
  'Submit {count} {action} requests using the existing DAG-run API.':
    'Envoyer {count} demandes via l’API existante des exécutions pour {action} les exécutions.',
  'Submit {count} dequeue request using the existing DAG-run API.':
    'Envoyer {count} demande de retrait de la file d’attente via l’API existante des exécutions.',
  'Submit {count} dequeue requests using the existing DAG-run API.':
    'Envoyer {count} demandes de retrait de la file d’attente via l’API existante des exécutions.',
  'This will remove {count} missing item from the remote repository and sync state. This action cannot be undone.':
    '{count} élément manquant sera supprimé du dépôt distant et de l’état de synchronisation. Cette action est irréversible.',
  'This will remove {count} missing items from the remote repository and sync state. This action cannot be undone.':
    'Les éléments manquants ({count}) seront supprimés du dépôt distant et de l’état de synchronisation. Cette action est irréversible.',
  Waiting: 'En attente',
  '{count} fallback': '{count} solution de repli',
  '{count} fallbacks': '{count} solutions de repli',
  '{count} line': '{count} ligne',
  '{count} lines': 'Lignes\u00a0: {count}',
  '{count} option': '{count} option',
  '{count} options': '{count} options',
  '{count} queued': '{count} en file d’attente',
  '{count} result': '{count} résultat',
  '{count} results': 'Résultats\u00a0: {count}',
  '{count} running': '{count} en cours',
  '{queued} queued, {running} running':
    '{queued} en file d’attente, {running} en cours',
  '{scope} managed by {provider}': '{scope} géré par {provider}',
  'expires in {count} day': 'expire dans {count} jour',
  'expires in {count} days': 'expire dans {count} jours',
  my_new_dag: 'mon_nouveau_dag',
  my_renamed_dag: 'mon_dag_renomme',
  not_started: 'non démarré',
  partially_succeeded: 'partiellement réussi',
  'Raw JSON': 'JSON brut',
  'Add "{label}"': 'Ajouter «\u00a0{label}\u00a0»',
  'Are you sure you want to delete {count} items? This cannot be undone.':
    'Voulez-vous vraiment supprimer les éléments sélectionnés ({count})\u00a0? Cette action est irréversible.',
  'Are you sure you want to delete {name}? This action cannot be undone.':
    'Voulez-vous vraiment supprimer {name}\u00a0? Cette action est irréversible.',
  'Are you sure you want to delete the webhook for "{name}"? Any applications using this token will immediately lose access.':
    'Voulez-vous vraiment supprimer le webhook de «\u00a0{name}\u00a0»\u00a0? Les applications qui utilisent ce jeton perdront immédiatement l’accès.',
  delete: 'supprimer',
  retry: 'réessayer',
  reschedule: 'replanifier',
  'Disable schedule': 'Désactiver la planification',
  'Suspend restarts': 'Suspendre les redémarrages',
  'Disable Webhook': 'Désactiver le webhook',
  'Enable schedule': 'Activer la planification',
  'Resume restarts': 'Reprendre les redémarrages',
  'Enable Webhook': 'Activer le webhook',
  '+{count} more': '+{count} de plus',
  '+{count} more step': '+{count} autre étape',
  '+{count} more steps': '+{count} autres étapes',
  '{count} active': '{count} en service',
  '{count} files': 'Fichiers\u00a0: {count}',
  '{count} issue': '{count} problème',
  '{count} issues': 'Problèmes\u00a0: {count}',
  '{count} run': '{count} exécution',
  '{count} runs': 'Exécutions\u00a0: {count}',
  '{count} route': '{count} route',
  '{count} routes': 'Routes\u00a0: {count}',
  '{count} selectable': '{count} au choix',
  '{count} workflow': '{count} workflow',
  '{count} workflows': 'Workflows\u00a0: {count}',
  '{count} {type}': '{count} {type}',
  '{settled} of {total} tasks settled':
    'Tâches terminées\u00a0: {settled} sur {total}',
  '{title} column': 'Colonne {title}',
  '{workspace} overrides layered on top of global defaults':
    'Surcharges de l’espace de travail {workspace} appliquées par-dessus les valeurs par défaut globales',
  '{namespace} namespace': 'Espace de noms {namespace}',
  '{workspace} workspace': 'Espace de travail {workspace}',
  '{workspace} override': 'Surcharge de l’espace de travail {workspace}',
  'Actions for {name}': 'Actions pour {name}',
  'after {steps}': 'après {steps}',
  Attachments: 'Pièces jointes',
  'Auto-refresh {state}': 'Actualisation automatique {state}',
  'Close {name}': 'Fermer {name}',
  Conflict: 'Conflit',
  conflict: 'en conflit',
  'Const is not declared': 'La constante n’est pas déclarée',
  'Date is not declared': 'La date n’est pas déclarée',
  Developer: 'Développeur',
  developer: 'développeur',
  disabled: 'désactivée',
  enabled: 'activée',
  'DAG create/edit/delete and execution':
    'Création, modification, suppression et exécution des DAG',
  'DAG create/edit/delete, execution, and audit logs':
    'Création, modification, suppression et exécution des DAG, journaux d’audit',
  'DAG execution only': 'Exécution des DAG uniquement',
  'Delete {channel}?': 'Supprimer {channel}\u00a0?',
  'Delete {count} Run': 'Supprimer {count} exécution',
  'Delete {count} Runs': 'Supprimer {count} exécutions',
  'Delete {count} item': 'Supprimer {count} élément',
  'Delete {count} items': 'Supprimer les éléments ({count})',
  'Delete {name}?': 'Supprimer {name}\u00a0?',
  'Delete view': 'Supprimer la vue',
  'Dequeue {count} Run': 'Retirer {count} exécution de la file d’attente',
  'Dequeue {count} Runs': 'Retirer {count} exécutions de la file d’attente',
  'Environment variable is supplied by a run':
    'La variable d’environnement est fournie par une exécution',
  executable: 'exécutable',
  'Full access including user management':
    'Accès complet, y compris la gestion des utilisateurs',
  'Individual secrets that workflows reference with {reference}.':
    'Secrets individuels que les workflows référencent avec {reference}.',
  'Inspect {name}': 'Inspecter {name}',
  'Interactive shell connection to local server as {username}':
    'Connexion shell interactive au serveur local en tant que {username}',
  'Last updated {time}': 'Dernière mise à jour\u00a0: {time}',
  Manager: 'Gestionnaire',
  manager: 'gestionnaire',
  modified: 'modifié',
  Modified: 'Modifié',
  'Mode: remote {remoteMode}, local {localMode}':
    'Mode\u00a0: {remoteMode} (distant), {localMode} (local)',
  'Multiple executions: {count} sub DAG runs':
    'Exécutions multiples\u00a0: {count} exécutions de sous-DAG',
  'Multiple executions: {visible} of {total} sub DAG runs':
    'Exécutions multiples\u00a0: {visible} sur {total} exécutions de sous-DAG',
  'No Wiki pages found': 'Aucune page du wiki trouvée',
  Operator: 'Opérateur',
  operator: 'opérateur',
  'Output name is not declared': 'Le nom de sortie n’est pas déclaré',
  'Overrides Global for {workspace}.': 'Remplace Global pour {workspace}.',
  'Producing step is not a dependency':
    'L’étape productrice n’est pas une dépendance',
  'Read-only access': 'Accès en lecture seule',
  regular: 'normal',
  'Remove {item} from sync tracking? This does not delete the file from the remote repository.':
    'Retirer {item} du suivi de synchronisation\u00a0? Le fichier n’est pas supprimé du dépôt distant.',
  'Rename {item} to a new path.': 'Donnez un nouveau chemin à {item}.',
  'Reschedule {count} Run': 'Replanifier {count} exécution',
  'Reschedule {count} Runs': 'Replanifier {count} exécutions',
  'Reset Password for {username}':
    'Réinitialiser le mot de passe de {username}',
  'May resolve during a run ({count})': 'Peut être résolu pendant une exécution ({count})',
  'Retry {count} Run': 'Réessayer {count} exécution',
  'Retry {count} Runs': 'Réessayer {count} exécutions',
  'Reuse previous output for {step}':
    'Réutiliser la sortie précédente de l’étape {step}',
  'Role managed by {provider}': 'Rôle géré par {provider}',
  'Running Tasks ({count})': 'Tâches en cours ({count})',
  'Script: {name}': 'Script\u00a0: {name}',
  'Secret configured': 'Secret configuré',
  'Secret configured ({preview})': 'Secret configuré ({preview})',
  'Select {name} {runId}': 'Sélectionner {name} {runId}',
  'Step references its own output': 'L’étape fait référence à sa propre sortie',
  'Sibling Properties ({count})': 'Propriétés de même niveau ({count})',
  'Step id does not exist': 'L’ID d’étape n’existe pas',
  'Step property does not exist': 'La propriété d’étape n’existe pas',
  'Param is not declared': 'Le paramètre n’est pas déclaré',
  'Step does not depend on the referenced step':
    'L’étape ne dépend pas de l’étape référencée',
  'Supporting files': 'Fichiers annexes',
  'A2A publishing file': 'fichier de publication A2A',
  'A2A publishing files': 'fichiers de publication A2A',
  synced: 'synchronisé',
  viewer: 'lecteur',
  'This will remove {count} sync item from the remote repository, local disk, and sync state. This action cannot be undone.':
    '{count} élément synchronisé sera supprimé du dépôt distant, du disque local et de l’état de synchronisation. Cette action est irréversible.',
  'This will remove {count} sync items from the remote repository, local disk, and sync state. This action cannot be undone.':
    'Les éléments synchronisés ({count}) seront supprimés du dépôt distant, du disque local et de l’état de synchronisation. Cette action est irréversible.',
  'Toggle auto-refresh (currently {state})':
    'Activer ou désactiver l’actualisation automatique (actuellement {state})',
  'Toggle {title}': 'Activer ou désactiver {title}',
  untracked: 'non suivi',
  Untracked: 'Non suivi',
  'Context field is not defined': 'Le champ de contexte n’est pas défini',
  'Update “{name}”': 'Mettre à jour «\u00a0{name}\u00a0»',
  'Update available: v{current} → {latest} {guideLink} · Run {command} to update':
    'Mise à jour disponible\u00a0: v{current} → {latest} {guideLink} · Exécutez {command} pour mettre à jour',
  'Value is unavailable in this context':
    'La valeur n’est pas disponible dans ce contexte',
  Viewer: 'Lecteur',
  'View artifacts for {name} {runId}': 'Voir les artefacts de {name} {runId}',
  'View {label}': 'Voir les {label}',
  'Wiki pages': 'Pages du wiki',
  'Workspace access managed by {provider}':
    'Accès aux espaces de travail géré par {provider}',
  'You have unsaved changes in {page}. Discard changes?':
    'Vous avez des modifications non enregistrées dans {page}. Abandonner les modifications\u00a0?',
  '“{name}” will be removed for everyone with access to this workspace scope. Workflows are not affected.':
    'La vue «\u00a0{name}\u00a0» sera supprimée pour toutes les personnes ayant accès à la portée de cet espace de travail. Les workflows ne sont pas affectés.',
  '“{name}” will be removed for everyone with access to this workspace scope. Artifacts are not affected.':
    'La vue «\u00a0{name}\u00a0» sera supprimée pour toutes les personnes ayant accès à la portée de cet espace de travail. Les artefacts ne sont pas affectés.',
  '“{name}” will be removed for everyone with access to this workspace scope. Runs are not affected.':
    'La vue «\u00a0{name}\u00a0» sera supprimée pour toutes les personnes ayant accès à la portée de cet espace de travail. Les exécutions ne sont pas affectées.',
  attachment: 'pièce jointe',
  calendar: 'calendrier',
  calendars: 'calendriers',
  'Audit ID': 'ID d’audit',
  'Credential type': 'Type d’identifiants',
  dag: 'DAG',
  file: 'fichier',
  High: 'Élevé',
  'IP address': 'Adresse IP',
  Low: 'Faible',
  Medium: 'Moyen',
  missing: 'manquant',
  'Resource type': 'Type de ressource',
  Review: 'À examiner',
  wiki: 'wiki',
  'Wiki page': 'page du wiki',
  'Wiki page management is not available on this server.':
    'La gestion des pages du wiki n’est pas disponible sur ce serveur.',
  'Graph interactions': 'Interactions avec le graphe',
  'Drag: Pan the graph': 'Glisser\u00a0: déplacer le graphe',
  'Resize graph': 'Redimensionner le graphe',
  'Ctrl/Cmd + scroll or pinch: Zoom':
    'Ctrl/Cmd + molette ou pincement\u00a0: zoomer',
  '<No log output>': '<Aucune sortie de journal>',
  LIVE: 'EN DIRECT',
  'More actions': 'Plus d’actions',
  'Profiles & Secrets': 'Profils et secrets',
  "Copy this key now. You won't be able to see it again!":
    'Copiez cette clé maintenant. Vous ne pourrez plus la voir\u00a0!',
  "Copy this token now. You won't be able to see it again!":
    'Copiez ce jeton maintenant. Vous ne pourrez plus le revoir\u00a0!',
  'Are you sure you want to revoke the API key "{name}"? Any applications using this key will immediately lose access.':
    'Voulez-vous vraiment révoquer la clé d’API «\u00a0{name}\u00a0»\u00a0? Les applications qui utilisent cette clé perdront immédiatement l’accès.',
  "{header} is accepted only for profiles approved in this webhook's profile-selection policy.":
    '{header} n’est accepté que pour les profils approuvés dans la politique de sélection des profils de ce webhook.',
  'DAG not found: {name}': 'DAG introuvable\u00a0: {name}',
  'Requires operator access in this workspace':
    'Nécessite un accès opérateur dans cet espace de travail',
  'Name copied': 'Nom copié',
  'Copy name: {name}': 'Copier le nom\u00a0: {name}',
  'URL configured ({preview})': 'URL configurée ({preview})',
  saved: 'valeur enregistrée',
  'HMAC secret configured': 'Secret HMAC configuré',
  'HMAC secret': 'Secret HMAC',
  'A new URL drops the saved headers and HMAC secret. Enter them again to keep them.':
    'Une nouvelle URL supprime les en-têtes et le secret HMAC enregistrés. Saisissez-les à nouveau pour les conserver.',
  'A new host or port drops the saved password. Enter it again to keep it.':
    'Un nouvel hôte ou port supprime le mot de passe enregistré. Saisissez-le à nouveau pour le conserver.',
  'Webhook URL configured ({preview})': 'URL du webhook configurée ({preview})',
  'Slack webhook URL': 'URL du webhook Slack',
  'Bot token configured ({preview})': 'Jeton du bot configuré ({preview})',
  'Bot token': 'Jeton du bot',
  'Delete workflow?': 'Supprimer le workflow\u00a0?',
  'Delete {count} workflows?': 'Supprimer les workflows ({count})\u00a0?',
  'Auto-refresh is disabled after loading older events':
    'L’actualisation automatique est désactivée après le chargement d’événements plus anciens',
  'Write permission required': 'Autorisation d’écriture requise',
  'Your Dagu {license} has expired. Features will be disabled on {date}. Please {action}.':
    'Votre {license} Dagu a expiré. Désactivation des fonctionnalités\u00a0: {date}. Veuillez {action}.',
  'Your Dagu {license} {expiry}! Please {action} to keep licensed features.':
    'Votre {license} Dagu {expiry}\u00a0! Veuillez {action} pour conserver les fonctionnalités sous licence.',
  'Your Dagu {license} {expiry}. Please {action}.':
    'Votre {license} Dagu {expiry}. Veuillez {action}.',
  trial: 'essai',
  license: 'licence',
  upgrade: 'mettre à niveau votre offre',
  renew: 'la renouveler',
  'upgrade now': 'mettre à niveau maintenant',
  'renew now': 'renouveler maintenant',
  'upgrade to avoid disruption':
    'mettre à niveau pour éviter toute interruption',
  'renew to avoid disruption': 'renouveler pour éviter toute interruption',
  soon: 'prochainement',
  'This license is active on more machines than allowed. Deactivate extra machines or contact your administrator.':
    'Cette licence est active sur plus de machines que le nombre autorisé. Désactivez les machines en trop ou contactez votre administrateur.',
  'There is an issue with your license. Contact your administrator.':
    'Votre licence présente un problème. Contactez votre administrateur.',
  'Open {dag} →': 'Ouvrir {dag} →',
  'Wiki pages under {folder} or containing a {link} wikilink appear here.':
    'Les pages du wiki situées sous {folder} ou contenant un lien wiki {link} apparaissent ici.',
  'its folder': 'son dossier',
  'This workflow uses {source} routing unless you set a workflow override.':
    'Ce workflow utilise le routage {source}, sauf si vous définissez une surcharge pour le workflow.',
  'workspace {name}': 'de l’espace de travail {name}',
  'This will re-execute {step}. Are you sure?':
    'Cette action réexécutera {step}. Voulez-vous vraiment continuer\u00a0?',
  'Supports tokens such as {dag}, {status}, {error}, and {link}.':
    'Prend en charge des variables telles que {dag}, {status}, {error} et {link}.',
  'This workflow inherits {source}.':
    'Règles héritées par ce workflow\u00a0: {source}.',
  'Showing {start} - {end} of {total} entries':
    'Entrées {start} à {end} sur {total}',
  'Page {current} of {total}': 'Page {current} sur {total}',
  'Discard local changes to {item}? This cannot be undone.':
    'Abandonner les modifications locales de {item}\u00a0? Cette action est irréversible.',
  'Enter your license or trial key to activate Dagu features. You can obtain a key from {console}.':
    'Saisissez votre clé de licence ou d’essai pour activer les fonctionnalités de Dagu. Vous pouvez obtenir une clé sur {console}.',
  'from {scope}': 'de {scope}',
  'send to {channel}': 'envoyer à {channel}',
  'Searching {type}...': 'Recherche dans «\u00a0{type}\u00a0»…',
  '({visible} of {total})': '({visible} sur {total})',
  'Commands ({count}):': 'Commandes ({count})\u00a0:',
  'Available Tools ({count})': 'Outils disponibles ({count})',
  'Choose how requests authenticate to this webhook. If you enable HMAC, callers must send {signature} computed from the exact signature input shown below. Requests with {profile} sign {input}.':
    'Choisissez comment les requêtes s’authentifient auprès de ce webhook. Si vous activez HMAC, les appelants doivent envoyer {signature} calculé à partir de l’entrée de signature exacte affichée ci-dessous. Les requêtes avec {profile} signent {input}.',
  'Use your webhook HMAC secret as {variable}.':
    'Utilisez le secret HMAC de votre webhook comme {variable}.',
  'Configure {setting} in the DAG YAML. It can also be inherited from {base} to expose selected request headers as {variable}.':
    'Configurez {setting} dans le YAML du DAG. Il peut aussi être hérité de {base} pour exposer les en-têtes de requête sélectionnés sous la forme {variable}.',
  'Sign the exact input shown in the HMAC examples with your secret and send the hex digest in {header}.':
    'Signez l’entrée exacte affichée dans les exemples HMAC avec votre secret et envoyez l’empreinte hexadécimale dans {header}.',
  'API Docs': 'Documentation de l’API',
  'Authenticated reference': 'Référence authentifiée',
  'REST API Docs': 'Documentation de l’API REST',
  'The reference is loaded from the live authenticated OpenAPI document served by this Dagu instance.':
    'La référence provient du document OpenAPI authentifié que sert en direct cette instance de Dagu.',
  'Loading API reference': 'Chargement de la référence de l’API',
  'Fetching {path} with the current auth context.':
    'Récupération de {path} avec le contexte d’authentification actuel.',
  'Unable to load the API reference':
    'Impossible de charger la référence de l’API',
  'Try Again': 'Réessayer',
  'Failed to load the API reference.':
    'Impossible de charger la référence de l’API.',
  'Switch to descending sort': 'Passer au tri décroissant',
  'Switch to ascending sort': 'Passer au tri croissant',
  Notices: 'Avis',
  'Running steps': 'Étapes en cours',
  'Retrying steps': 'Étapes en nouvelle tentative',
  'Failed steps': 'Étapes en échec',
  'Partial Success': 'Succès partiel',
  '{namespace} namespace rules': 'Règles de l’espace de noms {namespace}',
  'Global rules': 'Règles globales',
  '{workspace} workspace rules': 'Règles de l’espace de travail {workspace}',
  'No events': 'Aucun événement',
  'Same as workflow events': 'Identiques à ceux du workflow',
  'Custom events': 'Événements personnalisés',
  'Copy name': 'Copier le nom',
  'Link copied': 'Lien copié',
  'Copy link to this workflow': 'Copier le lien vers ce workflow',
  'Show description': 'Afficher la description',
  'Last run': 'Dernière exécution',
  '{time} ago': 'il y a {time}',
  'in {time}': 'dans {time}',
  'Open run {dagRunId}': 'Ouvrir l’exécution {dagRunId}',
  'Copy link to this run': 'Copier le lien de cette exécution',
  'Show in workflow': 'Afficher dans le workflow',
  'This workspace currently inherits Global rules.':
    'Cet espace de travail hérite actuellement des règles globales.',
  'Overrides Global for workflows in this workspace.':
    'Remplace Global pour les workflows de cet espace de travail.',
  'Default for every workflow unless workspace or workflow settings are configured.':
    'Valeur par défaut pour chaque workflow, sauf si des réglages d’espace de travail ou de workflow sont configurés.',
  'Failed to stop DAG run': 'Impossible d’arrêter l’exécution',
  'Failed to cancel DAG run': 'Impossible d’annuler l’exécution',
  'The DAG run may have already completed or the worker is unavailable.':
    'L’exécution est peut-être déjà terminée, ou le worker est indisponible.',
  'The DAG run may have already changed state. Refresh and try again.':
    'L’état de l’exécution a peut-être déjà changé. Actualisez, puis réessayez.',
  'Stop signal sent': 'Signal d’arrêt envoyé',
  'Run stopped': 'Exécution arrêtée',
  'Restore dialog': 'Restaurer la boîte de dialogue',
  'Maximize dialog': 'Agrandir la boîte de dialogue',
  'Approved by': 'Approuvé par',
  'Rejected by': 'Rejeté par',
  'Completed by': 'Terminé par',
  Retries: 'Tentatives',
  Completions: 'Exécutions terminées',
  'API Key': 'Clé d’API',
  Notification: 'Notification',
  System: 'Système',
  'Filters ({count})': 'Filtres ({count})',
  'Refreshing audit logs': 'Actualisation des journaux d’audit',
  'Refresh audit logs': 'Actualiser les journaux d’audit',
  Group: 'Groupe',
  Minimize: 'Réduire',
  Expand: 'Agrandir',
  'Delete {count} sync item': 'Suppression de {count} élément synchronisé',
  'Delete {count} sync items': 'Suppression d’éléments synchronisés ({count})',
  'Update {item}': 'Mise à jour de {item}',
  'Publish {item}': 'Publier {item}',
  'Leave blank to keep existing routing key':
    'Laissez vide pour conserver la clé de routage actuelle',
  'Paste routing key': 'Collez la clé de routage',
  'Leave blank to keep existing webhook URL':
    'Laissez vide pour conserver l’URL actuelle du webhook',
  'Paste SolarWinds incoming webhook URL':
    'Collez l’URL du webhook entrant SolarWinds',
  'Click to update status': 'Cliquez pour modifier le statut',
  '(unchanged)': '(inchangé)',
  'Next run': 'Prochaine exécution',
  'Copy MCP setup prompt': 'Copier le prompt de configuration MCP',
  'Profile tokens': 'Jetons de profil',
  "Give each caller its own token. Requests with a profile token always run with that token's profile, and an {header} header naming another profile is rejected.":
    'Attribuer à chaque appelant son propre jeton. Les requêtes munies d’un jeton de profil s’exécutent toujours avec le profil de ce jeton, et un en-tête {header} qui désigne un autre profil est rejeté.',
  'No profile tokens.': 'Aucun jeton de profil.',
  'Token name': 'Nom du jeton',
  'Runtime profile': 'Profil d’exécution',
  'Create token': 'Créer un jeton',
  'Last used:': 'Dernière utilisation\u00a0:',
  'Profile tokens are ignored while authentication is HMAC only.':
    'Les jetons de profil sont ignorés tant que l’authentification se fait uniquement par HMAC.',
  'Revoke profile token': 'Révoquer le jeton de profil',
  'Applications using this token will immediately lose access.':
    'Les applications qui utilisent ce jeton perdront immédiatement l’accès.',
  Items: 'Éléments',
  'Not started': 'Non démarré',
  'Loading items…': 'Chargement des éléments…',
  'Waiting for items…': 'En attente des éléments…',
  'No item records for this run.':
    'Aucun enregistrement d’élément pour cette exécution.',
  'No items match this filter.': 'Aucun élément ne correspond à ce filtre.',
  'Loading item…': 'Chargement de l’élément…',
  'No record for this item.': 'Aucun enregistrement pour cet élément.',
  'Open in log viewer': 'Ouvrir dans la visionneuse de journaux',
  '{done} of {total} done': 'Avancement\u00a0: {done} sur {total}',
  'Item {index}': 'Élément {index}',
  'Open {step} in log viewer': 'Ouvrir {step} dans la visionneuse de journaux',
  'Connected via Dagu Console': 'Connecté via Dagu Console',
  'Activated with a license key': 'Activé avec une clé de licence',
  'Set by an environment variable': 'Défini par une variable d’environnement',
  'Set by license.key in the config file':
    'Défini par license.key dans le fichier de configuration',
  'Loaded from a license file': 'Chargé depuis un fichier de licence',
  'license.key in the config file activates this license again when Dagu restarts. Remove it to stop using the license.':
    'Le réglage license.key du fichier de configuration réactivera cette licence au redémarrage de Dagu. Supprimez-le pour cesser d’utiliser la licence.',
  'The license file is loaded again when Dagu restarts. Remove it to stop using the license.':
    'Le fichier de licence sera rechargé au redémarrage de Dagu. Supprimez-le pour cesser d’utiliser la licence.',
  'Dagu Console could not be reached. Try again later.':
    'Dagu Console est injoignable. Réessayez plus tard.',
  'Last check-in': 'Dernière vérification',
  'Not yet': 'Pas encore',
  'Checking…': 'Vérification…',
  'Check now': 'Vérifier maintenant',
  'Server ID': 'ID du serveur',
  'Copy server ID': 'Copier l’ID du serveur',
  'License ID': 'ID de licence',
  'Server name': 'Nom du serveur',
  'Reports as {name}': 'Nom transmis\u00a0: {name}',
  'Leave empty to use the name the server reports.':
    'Laissez vide pour utiliser le nom transmis par le serveur.',
  'Disconnecting frees this server’s slot in Dagu Console and returns it to community mode.':
    'La déconnexion libère la place de ce serveur dans Dagu Console et le fait repasser en mode community.',
  'Manage in Dagu Console': 'Gérer dans Dagu Console',
  'Disconnecting...': 'Déconnexion…',
  Disconnect: 'Déconnecter',
  'Disconnected here, but Dagu Console could not be reached. Disconnect this server in Dagu Console to free its slot.':
    'Déconnecté ici, mais Dagu Console est injoignable. Déconnectez ce serveur dans Dagu Console pour libérer sa place.',
  'Disconnected. Running in community mode.':
    'Déconnecté. Fonctionnement en mode community.',
  'Disconnect this server': 'Déconnecter ce serveur',
  'Paid features become unavailable on this server and its slot in Dagu Console is freed for another server. Existing API keys remain active.':
    'Les fonctionnalités payantes deviennent indisponibles sur ce serveur, et sa place dans Dagu Console est libérée pour un autre serveur. Les clés d’API existantes restent actives.',
  'Could not start connecting to Dagu Cloud.':
    'Impossible de lancer la connexion à Dagu Cloud.',
  'Could not cancel the request. Try again.':
    'Impossible d’annuler la demande. Réessayez.',
  'Expires in {time}': 'Expire dans {time}',
  'Waiting for approval': 'En attente d’approbation',
  'This server’s license is set by DAGU_LICENSE or DAGU_LICENSE_KEY. Fix or remove it to connect from Dagu Console.':
    'La licence de ce serveur est définie par DAGU_LICENSE ou DAGU_LICENSE_KEY. Corrigez ou supprimez cette variable pour connecter le serveur depuis Dagu Console.',
  'Approve this server in Dagu Console. Check that the console shows this code:':
    'Approuvez ce serveur dans Dagu Console. Vérifiez que la console affiche bien ce code\u00a0:',
  'Your browser blocked the new tab. Open Dagu Console to continue.':
    'Votre navigateur a bloqué le nouvel onglet. Ouvrez Dagu Console pour continuer.',
  'Open Dagu Console': 'Ouvrir Dagu Console',
  'Enter a server key or license key from Dagu Console.':
    'Saisissez une clé de serveur ou une clé de licence fournie par Dagu Console.',
  Monitoring: 'Supervision',
  'Set in configuration': 'Défini dans la configuration',
  Sends: 'Envoi',
  'Every entry but successful reads':
    'Toutes les entrées sauf les lectures réussies',
  'Every entry': 'Toutes les entrées',
  "Dagu Console keeps a copy of this server's audit entries, so the record of who did what outlives the server.":
    'Dagu Console conserve une copie des entrées d’audit de ce serveur, afin que la trace de qui a fait quoi survive au serveur.',
  'Each entry sent carries its time, category, action, and result; the user ID and name; the IP address; the resource, workspace, credential, and MCP tool involved; and its details. Secret values and tokens are masked when an entry is written and again before it is sent.':
    'Chaque entrée envoyée indique son heure, sa catégorie, son action et son résultat\u00a0; l’ID et le nom de l’utilisateur\u00a0; l’adresse IP\u00a0; la ressource, l’espace de travail, les identifiants et l’outil MCP concernés\u00a0; ainsi que ses détails. Les valeurs des secrets et les jetons sont masqués à l’écriture de l’entrée, puis de nouveau avant son envoi.',
  "Dagu Console stores them in the United States, for the workspace's audit retention.":
    'Dagu Console les stocke aux États-Unis, pour la durée de conservation des audits de l’espace de travail.',
  'cloud.audit in the server configuration sets this. It takes effect with local audit on and a plan that includes audit logs. Change it there and restart Dagu.':
    'Ce réglage est défini par cloud.audit dans la configuration du serveur. Il ne s’applique que si l’audit local est activé et que l’offre inclut les journaux d’audit. Modifiez-le à cet endroit, puis redémarrez Dagu.',
  'Monitoring status unavailable': 'Statut de la supervision indisponible',
  Reports: 'Données transmises',
  'Last report': 'Dernier rapport',
  'Health only': 'État de santé uniquement',
  'Health and run status': 'État de santé et statut des exécutions',
  'cloud.report in the server configuration sets this. Change it there and restart Dagu.':
    'Ce réglage est défini par cloud.report dans la configuration du serveur. Modifiez-le à cet endroit, puis redémarrez Dagu.',
  Change: 'Modifier',
  'Turn on': 'Activer',
  'Turn off': 'Désactiver',
  'Turning off…': 'Désactivation…',
  'View last report': 'Voir le dernier rapport',
  'The last report this server sent to Dagu Console. The heartbeat secret is hidden.':
    'Dernier rapport envoyé par ce serveur à Dagu Console. Le secret de heartbeat est masqué.',
  'Could not change what this server reports.':
    'Impossible de modifier ce que ce serveur transmet.',
  'Could not dismiss the notice.': 'Impossible de masquer l’avis.',
  'Monitor this server from Dagu Console':
    'Superviser ce serveur depuis Dagu Console',
  'Choose what this server reports': 'Choisir ce que ce serveur transmet',
  'Choose what to report': 'Choisir les données à transmettre',
  'Dismiss monitoring notice': 'Masquer l’avis de supervision',
  "Dagu Console shows this server's health on its Servers page and alerts when the server goes down. With run status, it also alerts when a workflow fails.":
    'Dagu Console affiche l’état de santé de ce serveur sur sa page Serveurs et alerte quand le serveur tombe. Avec le statut des exécutions, elle alerte aussi quand un workflow échoue.',
  'What to report': 'Données à transmettre',
  Health: 'État de santé',
  'Run status': 'Statut des exécutions',
  'Error messages': 'Messages d’erreur',
  'Dagu sends no telemetry.': 'Dagu n’envoie aucune télémétrie.',
  'Get an email when a workflow fails or this server goes down. Free for up to 3 servers.':
    'Recevez un e-mail quand un workflow échoue ou que ce serveur tombe. Gratuit jusqu’à 3 serveurs.',
  'Remote MCP through Dagu Cloud': 'MCP distant via Dagu Cloud',
  'Remote MCP': 'MCP distant',
  'Remote MCP role': 'Rôle du MCP distant',
  'Off: MCP calls are refused': 'Désactivé : les appels MCP sont refusés',
  'MCP clients connect to Dagu Cloud with OAuth. Dagu Cloud relays their calls over an outbound connection from this server, so it needs no public IP or open port.':
    'Les clients MCP se connectent à Dagu Cloud avec OAuth. Dagu Cloud relaie leurs appels par une connexion sortante de ce serveur, qui n’a donc besoin ni d’IP publique ni de port ouvert.',
  'Required for remote MCP. 14 days, no card needed. Also includes SSO, RBAC, audit logs, incident routing, and CPU, memory, and disk monitoring.':
    'Requis pour le MCP distant. 14 jours, sans carte bancaire. Inclut aussi le SSO, le RBAC, les journaux d’audit, le routage des incidents et la surveillance du CPU, de la mémoire et du disque.',
  '14 days, no card needed. Includes remote MCP, SSO, RBAC, audit logs, incident routing, and CPU, memory, and disk monitoring.':
    '14 jours, sans carte bancaire. Inclut le MCP distant, le SSO, le RBAC, les journaux d’audit, le routage des incidents et la surveillance du CPU, de la mémoire et du disque.',
  'Dagu version, OS, uptime, and service status':
    'Version de Dagu, OS, durée de fonctionnement et état des services',
  'CPU, memory, and disk use, on a paid plan or trial':
    'Utilisation du CPU, de la mémoire et du disque, avec une offre payante ou un essai',
  'DAG and step names, run IDs, status, triggers, and times':
    'Noms des DAG et des étapes, ID d’exécution, statut, déclencheurs et heures',
  'Queues, next scheduled runs, and workers':
    'Files d’attente, prochaines exécutions planifiées et workers',
  'Error messages of failed steps, up to 2 KB each, with secrets masked':
    'Messages d’erreur des étapes en échec, jusqu’à 2 Ko chacun, secrets masqués',
  'Never sent': 'Jamais envoyé',
  'Logs, outputs, parameters, environment, commands, DAG YAML, and secret values':
    'Journaux, sorties, paramètres, environnement, commandes, YAML des DAG et valeurs des secrets',
  'Viewer: read DAGs, runs, and logs':
    'Lecteur : lire les DAG, les exécutions et les journaux',
  'Operator: also run DAGs': 'Opérateur : exécuter aussi les DAG',
  'Developer: also edit DAGs and run any command':
    'Développeur : modifier aussi les DAG et exécuter n’importe quelle commande',
  'What is sent?': 'Qu’est-ce qui est envoyé\u00a0?',
  "Dagu Cloud emails alerts to the workspace's owners and admins.":
    'Dagu Cloud envoie les alertes par e-mail aux propriétaires et aux administrateurs de l’espace de travail.',
  'Dagu Cloud alerts': 'Alertes Dagu Cloud',
  'Watches this server from outside and alerts you when it goes down or a workflow fails. Free for up to 3 servers.':
    'Surveille ce serveur de l’extérieur et vous alerte quand il tombe ou qu’un workflow échoue. Gratuit jusqu’à 3 serveurs.',
  'This server reports nothing to Dagu Cloud, so Dagu Cloud sends no alerts.':
    'Ce serveur ne signale rien à Dagu Cloud, donc Dagu Cloud n’envoie aucune alerte.',
  'Alerts when this server goes down. Report run status to also get failed workflows.':
    'Alerte quand ce serveur tombe. Signalez le statut des exécutions pour être aussi alerté des workflows en échec.',
  "Emails the workspace's owners and admins when a workflow fails or this server goes down.":
    'Envoie un e-mail aux propriétaires et aux administrateurs de l’espace de travail quand un workflow échoue ou que ce serveur tombe.',
  Alerts: 'Alertes',
  'Manage alerts': 'Gérer les alertes',
  "Email to the workspace's owners and admins":
    'E-mail aux propriétaires et aux administrateurs de l’espace de travail',
  'Email, Slack, Teams, PagerDuty, and webhooks':
    'E-mail, Slack, Teams, PagerDuty et webhooks',
  "Alerts the emails and channels set in Dagu Console, such as Slack, Teams, PagerDuty, and webhooks, when this server goes down, a workflow fails, or a scheduled run doesn't start.":
    'Envoie une alerte aux e-mails et aux canaux définis dans Dagu Console, comme Slack, Teams, PagerDuty et les webhooks, quand ce serveur tombe, qu’un workflow échoue ou qu’une exécution planifiée ne démarre pas.',
  "A paid plan or a trial adds alerts when a scheduled run doesn't start or runs too long, and shows all your servers in one place.":
    'Une offre payante ou un essai ajoute des alertes quand une exécution planifiée ne démarre pas ou dure trop longtemps, et affiche tous vos serveurs au même endroit.',
  'Health, run status, and error messages':
    'État de santé, statut des exécutions et messages d’erreur',
  'Not now': 'Pas maintenant',
  '{plan} plan': 'Offre\u00a0: {plan}',
  'License error': 'Erreur de licence',
  'Needs attention': 'Attention requise',
  'Grace period': 'Période de grâce',
  Expired: 'Expiré',
  'Expires in {count} day': 'Expire dans {count} jour',
  'Expires in {count} days': 'Expire dans {count} jours',
  'Not reporting': 'Rapports interrompus',
  'Not reporting since {time}': 'Rapports interrompus depuis le {time}',
  'Run history paused until {time}':
    'Historique des exécutions en pause jusqu’au {time}',
  'Dagu Console refused the report sent at {time}: {reason}':
    'Dagu Console a refusé le rapport envoyé le {time} : {reason}',
  '{level}, last report {time}': '{level}, dernier rapport {time}',
  Server: 'Serveur',
  'License, Dagu Cloud connection, monitoring, and remote MCP for this server.':
    'Licence, connexion à Dagu Cloud, supervision et MCP distant de ce serveur.',
  'Connected to {workspace}.': 'Connecté à {workspace}.',
  'Connected to Dagu Cloud.': 'Connecté à Dagu Cloud.',
  'License activated.': 'Licence activée.',
  Disconnected: 'Déconnecté',
  'Not connected': 'Non connecté',
  'Copy license ID': 'Copier l’ID de licence',
  'Could not connect to Dagu Cloud':
    'Impossible de connecter ce serveur à Dagu Cloud',
  'Danger zone': 'Zone de danger',
  'Use a license key': 'Utiliser une clé de licence',
  'Use a different license key': 'Utiliser une autre clé de licence',
  'Not included': 'Non inclus',
  'License needs attention': 'La licence requiert votre attention',
  'This license is active on more machines than allowed. Deactivate extra machines in Dagu Console.':
    'Cette licence est active sur plus de machines que le nombre autorisé. Désactivez les machines en trop dans Dagu Console.',
  'Dagu Console reported {code} for this license.':
    'Dagu Console a signalé {code} pour cette licence.',
  'Licensed features keep working until {date}.':
    'Les fonctionnalités sous licence restent disponibles jusqu’au {date}.',
  'Licensed features keep working for a short grace period.':
    'Les fonctionnalités sous licence restent disponibles pendant une courte période de grâce.',
  'Licensed features are unavailable.':
    'Les fonctionnalités sous licence sont indisponibles.',
  'License expires today': 'La licence expire aujourd’hui',
  'License expires in {count} day': 'La licence expire dans {count} jour',
  'License expires in {count} days': 'La licence expire dans {count} jours',
  'Licensed features stop working when it expires.':
    'Les fonctionnalités sous licence cesseront de fonctionner à son expiration.',
  'License expired': 'Licence expirée',
  'Activation failed': 'Échec de l’activation',
  'Deactivation failed': 'Échec de la désactivation',
  Plan: 'Offre',
  Expires: 'Expire le',
  'License deactivated. Running in community mode.':
    'Licence désactivée. Fonctionnement en mode community.',
  'Monitoring only': 'Supervision uniquement',
  Free: 'Gratuit',
  'Included in Team and Pro': 'Inclus dans Team et Pro',
  'Connect to Dagu Cloud': 'Connecter ce serveur à Dagu Cloud',
  'cloud.remote_access in the server configuration sets this. Change it there and restart Dagu.':
    'Ce réglage est défini par cloud.remote_access dans la configuration du serveur. Modifiez-le à cet endroit, puis redémarrez Dagu.',
  'Connect for free': 'Connecter gratuitement',
  'Connect and start trial': 'Connecter et démarrer l’essai',
  'Dagu Console stops monitoring this server, and its free slot becomes available to another server.':
    'Dagu Console cesse de superviser ce serveur, et sa place gratuite devient disponible pour un autre serveur.',
  'Public URL': 'URL publique',
  'Receive webhooks from services on the internet, such as GitHub or Stripe, through Dagu Cloud. Deliveries wait there for up to 7 days while this server is offline.':
    'Recevoir via Dagu Cloud des webhooks de services sur Internet, comme GitHub ou Stripe. Les livraisons y restent en attente jusqu’à 7 jours tant que ce serveur est hors ligne.',
  'Only administrators can turn on a public URL.':
    'Seuls les administrateurs peuvent activer une URL publique.',
  URL: 'URL',
  'The URL appears once this server connects to Dagu Cloud.':
    'L’URL s’affiche une fois ce serveur connecté à Dagu Cloud.',
  Sender: 'Expéditeur',
  'Anyone with the URL': 'Toute personne disposant de l’URL',
  'Signing secret': 'Secret de signature',
  'Leave empty to keep the current secret':
    'Laissez vide pour conserver le secret actuel',
  'Leave empty to have Dagu make one':
    'Laissez vide pour que Dagu en génère un',
  "Paste the sender's signing secret":
    'Collez le secret de signature de l’expéditeur',
  'All events': 'Tous les événements',
  'Separate events with commas, such as {example}. A name also takes the events under it.':
    'Séparez les événements par des virgules, par exemple {example}. Un nom inclut aussi les événements qu’il regroupe.',
  "In GitHub's webhook settings, set Content type to {type}.":
    'Dans les réglages du webhook sur GitHub, définissez «\u00a0Content type\u00a0» sur {type}.',
  'Save sender': 'Enregistrer l’expéditeur',
  'New secret': 'Nouveau secret',
  'Dagu Cloud dropped deliveries for this URL: {expired} waited more than 7 days, and {refused} arrived while 1,000 were waiting.':
    'Dagu Cloud a abandonné des livraisons pour cette URL\u00a0: {expired} (attente de plus de 7 jours) et {refused} (arrivée alors que 1\u00a0000 livraisons étaient déjà en attente).',
  Dismiss: 'Masquer',
  'New URL': 'Nouvelle URL',
  'Turn off public URL': 'Désactiver l’URL publique',
  'Replace public URL': 'Remplacer l’URL publique',
  Replace: 'Remplacer',
  'Dagu Cloud drops this URL and any deliveries waiting for it.':
    'Dagu Cloud supprime cette URL ainsi que toutes les livraisons en attente qui lui sont destinées.',
  'Your plan allows {count} public URLs, and this one is not among them. Turn another off, or change the plan.':
    'Votre offre autorise un nombre limité d’URL publiques ({count}), et celle-ci n’en fait pas partie. Désactivez-en une autre ou changez d’offre.',
  'Connecting to Dagu Cloud…': 'Connexion à Dagu Cloud…',
  'Recent deliveries': 'Livraisons récentes',
  'No deliveries yet.': 'Aucune livraison pour l’instant.',
  Size: 'Taille',
  Ignored: 'Écarté',
  'This server is not connected to Dagu Cloud.':
    'Ce serveur n’est pas connecté à Dagu Cloud.',
  'The webhooks could not be read.': 'Impossible de lire les webhooks.',
  'Dagu Cloud refused more public URLs than the plan allows.':
    'Dagu Cloud a refusé les URL publiques au-delà de ce que permet l’offre.',
  'Webhook Token': 'Jeton du webhook',
  'Webhook HMAC Secret': 'Secret HMAC du webhook',
  'Signing Secret': 'Secret de signature',
  "Copy this secret into GitHub's webhook settings now. You won't be able to see it again!":
    'Copiez maintenant ce secret dans les réglages du webhook sur GitHub. Vous ne pourrez plus le revoir\u00a0!',
  "Copy this HMAC secret now. You won't be able to see it again!":
    'Copiez ce secret HMAC maintenant. Vous ne pourrez plus le revoir\u00a0!',
  'The current URL stops working. Requests Dagu Cloud already took through it are still delivered. Give every sender the new URL.':
    'L’URL actuelle cesse de fonctionner. Les requêtes que Dagu Cloud a déjà reçues par cette URL sont tout de même livrées. Communiquez la nouvelle URL à chaque expéditeur.',
  '{payload} is in the file named by {file}, and in the {variable} environment variable when it fits in one.':
    '{payload} se trouve dans le fichier désigné par {file}, ainsi que dans la variable d’environnement {variable} quand sa taille le permet.',
  'The public URL could not be loaded.':
    'Impossible de charger l’URL publique.',
  'The plan allows no public URLs.': 'L’offre ne permet aucune URL publique.',
  runs: 'exécutions',
  'In progress': 'En cours',
  'Up next': 'Prochaines exécutions',
  Fit: 'Ajuster',
  '24h': '24\u00a0h',
  'Open Executions': 'Ouvrir les exécutions',
  'Filter workflows...': 'Filtrer les workflows…',
  'Filter workflows': 'Filtrer les workflows',
  'Runs over time': 'Exécutions au fil du temps',
  'Waiting for input': 'En attente d’une saisie',
  'No scheduled runs.': 'Aucune exécution planifiée.',
  'Nothing is running.': 'Aucune exécution en cours.',
  'Runs by workflow': 'Exécutions par workflow',
  '{failed} of {count} failed': '{failed} sur {count} en échec',
  '{name}: {count} runs. Use the arrow keys to move between runs.':
    'Exécutions de {name}\u00a0: {count}. Utilisez les touches fléchées pour passer de l’une à l’autre.',
  'All clear. No failing workflows or runs waiting for input.':
    'Tout va bien. Aucun workflow en échec ni aucune exécution en attente d’une saisie.',
  'Running {elapsed}, usually {usual}':
    'En cours depuis {elapsed}, habituellement {usual}',
  'No runs in the last 24 hours':
    'Aucune exécution au cours des 24 dernières heures',
  'No runs in this range': 'Aucune exécution sur cette période',
  'Activity is not available from this node':
    'L’activité n’est pas disponible depuis ce nœud',
  'The node may run an older Dagu version. Its runs are still listed on the Executions page.':
    'Ce nœud exécute peut-être une version plus ancienne de Dagu. Ses exécutions restent affichées sur la page Exécutions.',
  'No workflows match the filter.': 'Aucun workflow ne correspond au filtre.',
  'Showing the latest {count} runs. Drag across a lane to zoom in, or click a mark for one run.':
    'Affichage des dernières exécutions ({count}). Faites glisser sur une ligne pour zoomer, ou cliquez sur un repère pour afficher l’exécution correspondante.',
  'Drag across a lane to zoom in, or click a mark for one run.':
    'Faites glisser sur une ligne pour zoomer, ou cliquez sur un repère pour afficher l’exécution correspondante.',
  'latest runs': 'dernières exécutions',
  'Live, last 24 hours': 'En direct, 24 dernières heures',
  '{running} running': '{running} en cours',
  '{running} of {max} running': '{running} sur {max} en cours',
  '{count}+ queued': '{count}+ en file d’attente',
  'next waiting {elapsed}': 'prochaine en attente depuis {elapsed}',
  'The scheduler is not running, so scheduled and queued runs will not start.':
    'Le planificateur n’est pas actif, les exécutions planifiées et en file d’attente ne démarreront donc pas.',
  'Queued runs in {queue} cannot start: no healthy worker matches their selector.':
    'Les exécutions en file d’attente dans {queue} ne peuvent pas démarrer\u00a0: aucun worker opérationnel ne correspond à leur sélecteur.',
  'Queued runs in {queue} cannot start: no healthy worker is available.':
    'Les exécutions en file d’attente dans {queue} ne peuvent pas démarrer\u00a0: aucun worker opérationnel n’est disponible.',
  'Queued runs in {queue} cannot start: they cannot be handed to a worker right now.':
    'Les exécutions en file d’attente dans {queue} ne peuvent pas démarrer\u00a0: elles ne peuvent pas être confiées à un worker pour le moment.',
  'The data disk is {percent}% full. Runs fail once it fills up.':
    'Le disque de données est plein à {percent}\u00a0%. Une fois le disque plein, les exécutions échouent.',
  'no matching worker': 'aucun worker correspondant',
  'no worker available': 'aucun worker disponible',
  'worker unreachable': 'worker injoignable',
  'A sub-run of this step is waiting for an action.':
    'Une sous-exécution de cette étape attend une action.',
  'A sub-run of {step} is waiting for an action.':
    'Une sous-exécution de {step} attend une action.',
  '{count} more sub-runs are waiting':
    'Autres sous-exécutions en attente\u00a0: {count}',
  'Action required': 'Action requise',
  'An agent is waiting for an answer.': 'Un agent attend une réponse.',
  Send: 'Envoyer',
  'Message to {step}': 'Message à {step}',
  'The chat has ended.': 'La conversation est terminée.',
  'Continue to {step}': 'Continuer vers {step}',
  Continue: 'Continuer',
  'Finish chat': 'Terminer la conversation',
  'Ask for a change': 'Demander une modification',
  'Back to chat': 'Revenir à la conversation',
  'Back to approval': 'Revenir à l’approbation',
  'You cannot come back to the chat after this.': 'Vous ne pourrez plus revenir à la conversation ensuite.',
  'The chat goes on with your message.': 'La conversation reprend avec votre message.',
  'Finish without answering': 'Terminer sans répondre',
  'The last reply is the result of this step.': 'La dernière réponse est le résultat de cette étape.',
  'The last reply becomes {output}.': 'La dernière réponse devient {output}.',
  'You can send the next message after the reply.': 'Vous pourrez envoyer le prochain message après la réponse.',
  'The agent continues after your answer.': 'L’agent continue après votre réponse.',
  'Answer the question': 'Répondre à la question',
  'Or ask for a change': 'Ou demander une modification',
  'Working on the reply': 'Réponse en cours',
  'Message saved. Waits for a worker':
    'Message enregistré. En attente d’un worker',
  'Message saved. Waits for a worker with {selector}':
    'Message enregistré. En attente d’un worker avec {selector}',
  'Step prompt': 'Prompt de l’étape',
  'System prompt': 'Prompt système',
  'Tool result': 'Résultat de l’outil',
  '{count} tokens': '{count} jetons',
  '{step} continues the conversation': '{step} poursuit la conversation',
  '{step} is waiting for your reply.': '{step} attend votre réponse.',
  'Chat: {step}': 'Conversation : {step}',
  Reply: 'Répondre',
  'Failed to send the message': 'Échec de l’envoi du message',
  'Failed to end the chat': 'Échec de la fin de la conversation',
  'Execute permission is required to chat with this step.':
    'L’autorisation d’exécution est requise pour converser avec cette étape.',
  'Queue wait': 'Temps en file d’attente',
  Manual: 'Manuel',
  'Sub-DAG': 'Sous-DAG',
  'Catch-up': 'Récupération',
  Restart: 'Redémarrage',
  Backfill: 'Rattrapage',
  'Run log': 'Journal de l’exécution',
  Stream: 'Flux',
  'Lines shown': 'Lignes affichées',
  'Log display': 'Affichage du journal',
  'No workflows yet': 'Aucun workflow pour l’instant',
  'Create your first workflow to get started.':
    'Créez votre premier workflow pour commencer.',
  'No workflows match the “{view}” view. Try adjusting its filters or show all workflows.':
    'Aucun workflow ne correspond à la vue «\u00a0{view}\u00a0». Modifiez ses filtres ou affichez tous les workflows.',
  'There are no workflows matching your current filters. Try adjusting your search criteria or labels.':
    'Aucun workflow ne correspond aux filtres actuels. Modifiez vos critères de recherche ou vos étiquettes.',
  'Invalid DAG name': 'Nom de DAG non valide',
  'DAG name cannot be empty': 'Le nom du DAG ne peut pas être vide',
  'DAG name must be {max} characters or less':
    'Le nom du DAG ne doit pas dépasser {max} caractères',
  'DAG name can only contain letters, numbers, underscores, dots, and hyphens':
    'Le nom du DAG ne peut contenir que des lettres, des chiffres, des traits de soulignement, des points et des tirets',
  'DAG name cannot contain spaces':
    'Le nom du DAG ne peut pas contenir d’espaces',
  'Retried {count}×': 'Réessayé {count} fois',
  'Get an email if this server stops':
    'Recevoir un e-mail si ce serveur s’arrête',
  'Set up for free': 'Configurer gratuitement',
  'Getting started': 'Prise en main',
  'Run a workflow': 'Lancer un workflow',
  'Create your own workflow': 'Créer votre propre workflow',
  'Put a workflow on a schedule': 'Planifier un workflow',
  'Get alerted when something fails': 'Être alerté en cas d’échec',
  'Start a workflow from the Workflows page.':
    'Lancez un workflow depuis la page Workflows.',
  'Define steps in YAML. Each step runs a command.':
    'Définissez des étapes en YAML. Chaque étape exécute une commande.',
  'Open Workflows': 'Ouvrir les workflows',
  'Scheduling guide': 'Guide de planification',
  'Sync workflows with Git': 'Synchroniser les workflows avec Git',
  'Keep DAGs and Wiki pages in a Git repository, such as one on GitHub: pull changes from it, and publish edits made here as commits.':
    'Gardez les DAG et les pages Wiki dans un dépôt Git, par exemple sur GitHub\u00a0: récupérez-en les changements, et publiez les modifications faites ici sous forme de commits.',
  'Set up Git sync': 'Configurer la synchronisation Git',
  'Connect an account': 'Connecter un compte',
  'Sign in to an OAuth account once, and let workflows call its APIs and MCP tools by name.':
    'Connectez-vous une fois à un compte OAuth pour que les workflows appellent ses API et ses outils MCP par son nom.',
  'Open Connections': 'Ouvrir les connexions',
  'The bundled sample simulates a flaky API call: it fails once, then succeeds on its automatic retry.':
    'L’exemple fourni simule un appel d’API instable : il échoue une fois, puis réussit grâce à la nouvelle tentative automatique.',
  'Open the sample': 'Ouvrir l’exemple',
  'Dagu Cloud': 'Dagu Cloud',
  'Notification channel': 'Canal de notification',
  'Local MCP': 'MCP local',
  'Free for up to 3 servers': 'Gratuit jusqu’à 3 serveurs',
  'Paid plan or trial': 'Offre payante ou essai',
  'Watches this server from outside: alerts when it goes down or a workflow fails.':
    'Surveille ce serveur de l’extérieur : alerte quand il tombe ou qu’un workflow échoue.',
  'This server posts failures to Slack, Teams, Telegram, email, or a webhook.':
    'Ce serveur envoie lui-même les échecs vers Slack, Teams, Telegram, un e-mail ou un webhook.',
  'Clients anywhere, such as ChatGPT, connect through Dagu Cloud with OAuth. No open port or public IP.':
    'Des clients n’importe où, comme ChatGPT, se connectent via Dagu Cloud avec OAuth. Aucun port ouvert ni IP publique.',
  'Set up remote MCP': 'Configurer le MCP distant',
  'Create a workflow': 'Créer un workflow',
  "Add a cron schedule to the workflow's YAML. The scheduler starts it on time.":
    'Ajoutez un planning cron au YAML du workflow. Le planificateur le lance à l’heure.',
  'Could not change remote MCP.': 'Impossible de modifier le MCP distant.',
  'Remote MCP status unavailable': 'État du MCP distant indisponible',
  Access: 'Accès',
  Approvals: 'Approbations',
  'Let MCP calls complete human tasks, release held steps, and set step status. Needs the Operator or Developer role.':
    'Permettre aux appels MCP d’accomplir les tâches humaines, de libérer les étapes retenues et de modifier le statut des étapes. Nécessite le rôle Opérateur ou Développeur.',
  On: 'Activé',
  'cloud.remote_access and cloud.remote_approvals in the server configuration set these. Change them there and restart Dagu.':
    'Ces réglages sont définis par cloud.remote_access et cloud.remote_approvals dans la configuration du serveur. Modifiez-les à cet endroit, puis redémarrez Dagu.',
  Connected: 'Connecté',
  'Connecting…': 'Connexion en cours…',
  'Recent MCP calls': 'Appels MCP récents',
  'No calls from Dagu Cloud yet.': 'Aucun appel de Dagu Cloud pour l’instant.',
  'MCP URL': 'URL MCP',
  'Copy MCP URL': 'Copier l’URL MCP',
  'MCP URL copied': 'URL MCP copiée',
  'Last call': 'Dernier appel',
  'No calls yet': 'Aucun appel pour l’instant',
  'Connect a client': 'Connecter un client',
  'In Claude, open Customize, then Connectors. Select + Add, then Add custom connector. Paste the URL, select Continue, and sign in.':
    'Dans Claude, ouvrez «\u00a0Personnaliser\u00a0», puis «\u00a0Connecteurs\u00a0». Sélectionnez «\u00a0+ Ajouter\u00a0», puis «\u00a0Ajouter un connecteur personnalisé\u00a0». Collez l’URL, sélectionnez «\u00a0Continuer\u00a0» et connectez-vous.',
  'On Team and Enterprise, an owner adds it first under Organization settings, then Connectors.':
    'Avec les offres Team et Enterprise, un propriétaire doit d’abord l’ajouter dans «\u00a0Paramètres de l’organisation\u00a0», puis «\u00a0Connecteurs\u00a0».',
  'Select +, then Add custom MCP server. Paste the URL as the Server URL, choose OAuth, confirm, and select Create as a plugin. Install the plugin, then sign in.':
    'Sélectionnez «\u00a0+\u00a0», puis «\u00a0Ajouter un serveur MCP personnalisé\u00a0». Collez l’URL dans «\u00a0URL du serveur\u00a0», choisissez OAuth, confirmez, puis sélectionnez «\u00a0Créer en tant que plugin\u00a0». Installez le plugin, puis connectez-vous.',
  'Copy command': 'Copier la commande',
  'Command copied': 'Commande copiée',
  'Then run /mcp in Claude Code to sign in.':
    'Exécutez ensuite /mcp dans Claude Code pour vous connecter.',
  'Other clients and connections in Dagu Cloud':
    'Autres clients et connexions dans Dagu Cloud',
  'Included in your trial until {date}. Choose a plan to keep MCP clients working.':
    'Inclus dans votre essai jusqu’au {date}. Choisissez une offre pour que vos clients MCP continuent de fonctionner.',
  'Use this server from Claude, ChatGPT, and other MCP clients':
    'Utiliser ce serveur depuis Claude, ChatGPT et d’autres clients MCP',
  'Included in your trial. Turn on remote MCP, then add the MCP URL to your client.':
    'Inclus dans votre essai. Activez le MCP distant, puis ajoutez l’URL MCP à votre client.',
  'Included in your plan. Turn on remote MCP, then add the MCP URL to your client.':
    'Inclus dans votre offre. Activez le MCP distant, puis ajoutez l’URL MCP à votre client.',
  'Needs a paid plan or a trial. No card needed for the 14-day free trial.':
    'Nécessite une offre payante ou un essai. L’essai gratuit de 14 jours ne demande pas de carte bancaire.',
  'Turn on remote MCP, then add the MCP URL to your client.':
    'Activez le MCP distant, puis ajoutez l’URL MCP à votre client.',
  'MCP calls need a paid plan or a trial':
    'Les appels MCP nécessitent une offre payante ou un essai',
  'Dagu Cloud refuses calls to this server until its workspace has one. No card needed for the 14-day free trial.':
    'Dagu Cloud refuse les appels vers ce serveur tant que son espace de travail n’en a pas. L’essai gratuit de 14 jours ne demande pas de carte bancaire.',
  'Choose the remote MCP role': 'Choisir le rôle du MCP distant',
  'The highest role a Dagu Cloud user gets on this server. Dagu Cloud may grant less, never more.':
    'Rôle le plus élevé qu’un utilisateur de Dagu Cloud obtient sur ce serveur. Dagu Cloud peut accorder moins, jamais plus.',
  'Calls never reach the terminal, users, API keys, the license, or these settings. Each carries a short-lived assertion that Dagu Cloud signs for that call alone. Turning remote MCP off closes the connection and ends the calls in flight.':
    'Les appels n’atteignent jamais le terminal, les utilisateurs, les clés d’API, la licence ni ces réglages. Chacun porte une assertion de courte durée que Dagu Cloud signe pour ce seul appel. Désactiver le MCP distant ferme la connexion et met fin aux appels en cours.',
  'Workspaces are removed in v3.0':
    'Les espaces de travail sont supprimés dans la v3.0',
  'These workspace settings will stop applying, and users and API keys limited to workspaces will become viewers.':
    'Ces réglages d’espace de travail cesseront de s’appliquer, et les utilisateurs et les clés d’API limités à des espaces de travail deviendront des lecteurs.',
  'Have feedback? Comment on the GitHub issue.':
    'Un avis\u00a0? Commentez le ticket GitHub.',
  'Remote nodes are under review.':
    'Les nœuds distants sont en cours de réexamen.',
  'Tell us how you use them.': 'Dites-nous comment vous les utilisez.',
  'Base config': 'Configuration de base',
  'Profile entry': 'Entrée de profil',
  'Notification route': 'Route de notification',
  'Incident policy': 'Politique d’incident',
  'Config key': 'Clé de configuration',
  'API key': 'Clé d’API',
  'Wiki directory': 'Répertoire du wiki',
  'Update available: v{current} → {latest} {guideLink}':
    'Mise à jour disponible\u00a0: v{current} → {latest} {guideLink}',
  'Update available: v{current} → {latest} {guideLink} · Update the container image to {latest}':
    'Mise à jour disponible\u00a0: v{current} → {latest} {guideLink} · Mettez à jour l’image du conteneur vers {latest}',
  'Update available: v{current} → {latest} {guideLink} · Update from Dagu Desktop':
    'Mise à jour disponible\u00a0: v{current} → {latest} {guideLink} · Mettez à jour depuis Dagu Desktop',
  'Update available: v{current} → {latest} {guideLink} · Update with apt':
    'Mise à jour disponible\u00a0: v{current} → {latest} {guideLink} · Mettez à jour avec apt',
  'Update available: v{current} → {latest} {guideLink} · Update with dnf':
    'Mise à jour disponible\u00a0: v{current} → {latest} {guideLink} · Mettez à jour avec dnf',
  'Update available: v{current} → {latest} {guideLink} · {updateNow}':
    'Mise à jour disponible\u00a0: v{current} → {latest} {guideLink} · {updateNow}',
  'Update now': 'Mettre à jour maintenant',
  'Checking for updates…': 'Recherche de mises à jour…',
  'Downloading Dagu Desktop {version}':
    'Téléchargement de Dagu Desktop {version}',
  'Download progress': 'Progression du téléchargement',
  'Dagu Desktop {version} is ready': 'Dagu Desktop {version} est prêt',
  'Restart to update. Runs in progress keep running.':
    'Redémarrez pour installer la mise à jour. Les exécutions en cours continuent.',
  'Restart to update': 'Redémarrer et mettre à jour',
  Later: 'Plus tard',
  "What's new": 'Nouveautés',
  'Discard and restart': 'Abandonner et redémarrer',
  'This page has unsaved changes. The restart discards them.':
    'Cette page contient des modifications non enregistrées. Le redémarrage les abandonne.',
  'Installing Dagu Desktop {version}…':
    'Installation de Dagu Desktop {version}…',
  'Dagu Desktop restarts by itself when it is done.':
    'Dagu Desktop redémarre ensuite automatiquement.',
  'Dagu Desktop is up to date': 'Dagu Desktop est à jour',
  'Version {version}': 'Version {version}',
  'Dagu Desktop was not updated': 'Dagu Desktop n’a pas été mis à jour',
  'Dagu Desktop was updated to {version}':
    'Dagu Desktop a été mis à jour vers la version {version}',
  Hide: 'Masquer',
  'The update did not start: {error}':
    'La mise à jour n’a pas démarré\u00a0: {error}',
  'Update Dagu': 'Mettre à jour Dagu',
  'Dagu downloads {latest}, verifies its checksum, replaces its binary, and restarts. The restart also ends runs in progress.':
    'Dagu télécharge {latest}, vérifie sa somme de contrôle, remplace son binaire et redémarre. Le redémarrage met aussi fin aux exécutions en cours.',
  'Dagu downloads {latest}, verifies its checksum, replaces its binary, and restarts. Runs in progress keep running.':
    'Dagu télécharge {latest}, vérifie sa somme de contrôle, remplace son binaire et redémarre. Les exécutions en cours se poursuivent.',
  'Update failed: {error}': 'Échec de la mise à jour\u00a0: {error}',
  'Dagu has not come back yet. Check the Dagu service on the server.':
    'Dagu n’a pas encore redémarré. Vérifiez le service Dagu sur le serveur.',
  'Restarting Dagu…': 'Redémarrage de Dagu…',
  'Installing {version}…': 'Installation de {version}…',
  'Downloading {version}… {percent}%':
    'Téléchargement de {version}… {percent}\u00a0%',
  'Downloading {version}…': 'Téléchargement de {version}…',
  'A new Dagu binary is installed. Run {command} to restart and use it.':
    'Un nouveau binaire Dagu est installé. Exécutez {command} pour redémarrer et l’utiliser.',
  'A new Dagu binary is installed. Restart Dagu to use it.':
    'Un nouveau binaire Dagu est installé. Redémarrez Dagu pour l’utiliser.',
  'The restart also ends runs in progress.':
    'Le redémarrage met aussi fin aux exécutions en cours.',
  'The restart also ends runs in progress. {keepRunsLink}':
    'Le redémarrage met aussi fin aux exécutions en cours. {keepRunsLink}',
  'Keep them running': 'Les laisser continuer',
  'Upcoming runs': 'Prochaines exécutions',
  'last business day of the month': 'dernier jour ouvré du mois',
  "business day {n} from the month's end":
    'jour ouvré n° {n} en partant de la fin du mois',
  'business day {n} of the month': 'jour ouvré n° {n} du mois',
  'extra business day': 'jour ouvré supplémentaire',
  'skips {day}': 'évite {day}',
  'This DAG is disabled, so it gets no new run.':
    'Ce DAG est désactivé et ne reçoit aucune nouvelle exécution.',
  'This DAG is disabled. None of these runs will start.':
    'Ce DAG est désactivé. Aucune de ces exécutions ne démarrera.',
  'This DAG is suspended. None of these runs will start until it is resumed.':
    'Ce DAG est suspendu. Aucune de ces exécutions ne démarrera avant sa reprise.',
  'A calendar named {name} already exists.':
    'Un calendrier nommé {name} existe déjà.',
  'Back to calendars': 'Retour aux calendriers',
  'Built in': 'Intégré',
  'Business day {ordinal} of {total}': 'Jour ouvré {ordinal} sur {total}',
  'Business days that start schedules fire on. A schedule names a calendar with {key}.':
    'Jours ouvrés auxquels se déclenchent les planifications de démarrage. Une planification désigne un calendrier avec {key}.',
  'Calendar not found': 'Calendrier introuvable',
  'Calendar saved': 'Calendrier enregistré',
  'Calendar {name} deleted': 'Calendrier {name} supprimé',
  'Calendar:': 'Calendrier\u00a0:',
  Calendars: 'Calendriers',
  'Checking...': 'Vérification…',
  "Couldn't load the calendar": 'Impossible de charger le calendrier',
  'Delete calendar': 'Supprimer le calendrier',
  'Delete this calendar': 'Supprimer ce calendrier',
  'Extra business day, {ordinal} of {total}':
    'Jour ouvré supplémentaire, {ordinal} sur {total}',
  'Failed to create the calendar.': 'Impossible de créer le calendrier.',
  'Failed to delete the calendar.': 'Impossible de supprimer le calendrier.',
  'Failed to save the calendar.': 'Impossible d’enregistrer le calendrier.',
  'Fix the problems in the file to see its business days.':
    'Corrigez les problèmes du fichier pour voir ses jours ouvrés.',
  'Hide dates': 'Masquer les dates',
  Holiday: 'Jour férié',
  'Holiday: {name}': 'Jour férié\u00a0: {name}',
  'Holidays run out': 'Jours fériés à compléter',
  'Holidays through': 'Jours fériés jusqu’au',
  'Holidays through {date}': 'Jours fériés jusqu’au {date}',
  'Included by': 'Inclus par',
  Includes: 'Inclut',
  Invalid: 'Non valide',
  'Keep my edits': 'Conserver mes modifications',
  'Load the server version': 'Charger la version du serveur',
  'Loading calendars...': 'Chargement des calendriers…',
  'New calendar': 'Nouveau calendrier',
  'Next year': 'Année suivante',
  'No DAG schedules use this calendar.':
    'Aucune planification de DAG n’utilise ce calendrier.',
  'No calendar files yet. Create one here, or add {file} to paths.calendars_dir.':
    'Aucun fichier de calendrier pour l’instant. Créez-en un ici ou ajoutez {file} dans paths.calendars_dir.',
  'No calendar is named {name}. It may have been deleted.':
    'Aucun calendrier ne s’appelle {name}. Il a peut-être été supprimé.',
  'Not a business day': 'Jour non ouvré',
  'Previous year': 'Année précédente',
  Problems: 'Problèmes',
  'Remove the schedules and includes that use this calendar first':
    'Retirez d’abord les planifications et les inclusions qui utilisent ce calendrier',
  'Schedules name it with calendar. It starts as Monday to Friday with no holidays.':
    'Les planifications le désignent par la clé calendar. Au départ, il couvre du lundi au vendredi, sans jours fériés.',
  'Select a date to see its business day.':
    'Sélectionnez une date pour voir s’il s’agit d’un jour ouvré.',
  'Show dates': 'Afficher les dates',
  'The calendar file changed on the server while you were editing.':
    'Le fichier du calendrier a changé sur le serveur pendant que vous le modifiiez.',
  'The calendar was not saved': 'Le calendrier n’a pas été enregistré',
  'This calendar is built in: Monday to Friday, with no holidays. It cannot be changed. Create a calendar file to list holidays.':
    'Ce calendrier est intégré\u00a0: du lundi au vendredi, sans jours fériés. Il ne peut pas être modifié. Créez un fichier de calendrier pour lister des jours fériés.',
  'Use letters, digits, - and _ only.':
    'Utilisez uniquement des lettres, des chiffres, - et _.',
  'Used by': 'Utilisé par',
  'after {through}, when the holidays end':
    'après le {through}, fin de la liste des jours fériés',
  'business day': 'jour ouvré',
  holiday: 'jour férié',
  'not a business day': 'jour non ouvré',
  'unsaved change': 'modification non enregistrée',
  'used by {count} DAG': 'utilisé par {count} DAG',
  'used by {count} DAGs': 'utilisé par {count} DAG',
  'via {calendar}': 'via {calendar}',
  'weekdays {changes}': 'jours de la semaine {changes}',
  '{count} date changes': '{count} date modifiée',
  '{count} dates change': '{count} dates modifiées',
  '{count} problem': '{count} problème',
  '{count} problems': '{count} problèmes',
  '{name} is reserved.': 'Le nom {name} est réservé.',
  "Couldn't preview the calendar.":
    'Impossible de prévisualiser le calendrier.',
  'Loading {year}...': 'Chargement de {year}…',
  "Couldn't check": 'Impossible de vérifier',
  'Service DAG': 'DAG de service',
  'Service DAGs': 'DAG de service',
  'DAGs that Dagu restarts when their run ends.':
    'DAG que Dagu redémarre à la fin de leur exécution.',
  Pending: 'À venir',
  Restarting: 'Redémarrage',
  Failing: 'Défaillant',
  'Up for {duration}': 'En service depuis {duration}',
  'Restarting…': 'Redémarrage…',
  'Restart in {duration}': 'Redémarrage dans {duration}',
  'Next restart unknown': 'Prochain redémarrage inconnu',
  'Only service DAGs are running.':
    'Seuls des DAG de service sont en cours d’exécution.',
  'Restart on hold: the scheduler is paused':
    'Redémarrage en attente\u00a0: le planificateur est en pause',
  'Restart on hold: no scheduler is running':
    'Redémarrage en attente\u00a0: aucun planificateur n’est actif',
  'Stopped by an operator': 'Arrêté par un opérateur',
  'No new run': 'Aucune nouvelle exécution',
  'Waiting for a run': 'En attente d’une exécution',
  'Restarts {seconds}s after a run ends':
    'Redémarre {seconds}\u00a0s après la fin d’une exécution',
  'Show runs of {name}': 'Afficher les exécutions du DAG {name}',
  'Hide runs of {name}': 'Masquer les exécutions du DAG {name}',
  'Last {count} runs': 'Dernières exécutions ({count})',
  '{count} succeeded': '{count} succès',
  'No run in the last {days} days':
    'Aucune exécution au cours des {days} derniers jours',
  'Last run failed': 'La dernière exécution a échoué',
  '{count} failures in a row': '{count} échecs consécutifs',
  'Multi-line or file': 'Multiligne ou fichier',
  'Value source': 'Source de la valeur',
  '{name} loaded ({size} bytes)': '{name} chargé ({size} o)',
  'Failed to read the selected file':
    'Impossible de lire le fichier sélectionné',
  Nodes: 'Nœuds',
  'Nodes are kept on each server': 'Les nœuds sont propres à chaque serveur',
  'Remote nodes do not serve their inventories. Select the local server to see its nodes.':
    'Les nœuds distants ne fournissent pas leurs inventaires. Sélectionnez le serveur local pour voir ses nœuds.',
  'No nodes yet': 'Aucun nœud pour l’instant',
  'Import an inventory of SSH hosts with {command}.':
    'Importez un inventaire d’hôtes SSH avec {command}.',
  Inventory: 'Inventaire',
  'All inventories': 'Tous les inventaires',
  'Search by name...': 'Rechercher par nom…',
  '{matched} of {total} nodes': 'Nœuds\u00a0: {matched} sur {total}',
  '{count} nodes': 'Nœuds\u00a0: {count}',
  '1 node': '1 nœud',
  Node: 'Nœud',
  'Narrowed to': 'Cible',
  'This workflow runs bound to one node.':
    'Chaque exécution de ce workflow est liée à un seul nœud.',
  '{succeeded} succeeded, {failed} failed, {active} running of {total} nodes':
    'Nœuds ({total})\u00a0: {succeeded} succès, {failed} en échec, {active} en cours',
  Kind: 'Type',
  Host: 'Hôte',
  'Loading nodes...': 'Chargement des nœuds…',
  'No nodes match these filters.': 'Aucun nœud ne correspond à ces filtres.',
  'Any host key': 'Toute clé d’hôte acceptée',
  Bastion: 'Bastion',
  'Connect timeout': 'Délai d’expiration de la connexion',
  Credentials: 'Identifiants',
  'Key file': 'Fichier de clé',
  'Key secret': 'Secret de clé',
  'Password secret': 'Secret de mot de passe',
  'Passphrase secret': 'Secret de phrase secrète',
  'Signs in with': 'Connexion avec',
  'Default keys in ~/.ssh, then the keys in ssh-agent, of the host that connects':
    'Clés par défaut de ~/.ssh, puis clés de ssh-agent, de l’hôte qui se connecte',
  'Host key': 'Clé d’hôte',
  'Strict checking': 'Vérification stricte',
  'Off: any key is accepted': 'Désactivé\u00a0: toute clé est acceptée',
  'Pinned key': 'Clé épinglée',
  "Couldn't load inventories.": 'Impossible de charger les inventaires.',
  "Couldn't load node labels.":
    'Impossible de charger les étiquettes des nœuds.',
  'Dagu restarted. Reload to continue.':
    'Dagu a redémarré. Rechargez pour continuer.',
  'The service account or key no longer exists, or you no longer manage it.':
    'Le compte de service ou la clé n’existe plus, ou vous ne le gérez plus.',
  'A service account with this name already exists.':
    'Un compte de service portant ce nom existe déjà.',
  'A service account holds at most 10 keys. Delete one of its keys to create another.':
    'Un compte de service a au plus 10 clés. Supprimez l’une de ses clés pour en créer une autre.',
  'An API key with this name already exists.':
    'Une clé d’API portant ce nom existe déjà.',
  'Only an admin can give a service account a server-wide role, a workspace grant, or a grant on a namespace you do not manage.':
    'Seul un administrateur peut donner à un compte de service un rôle sur tout le serveur, un accès à un espace de travail ou un accès à un espace de noms que vous ne gérez pas.',
  'The request failed.': 'La requête a échoué.',
  'Edit service account': 'Modifier le compte de service',
  'Create service account': 'Créer un compte de service',
  'Create account': 'Créer le compte',
  'Service Accounts': 'Comptes de service',
  'Identities for automation. An account holds the access; its keys prove the caller is the account.':
    'Des identités pour l’automatisation. Un compte porte les accès ; ses clés prouvent que l’appelant est ce compte.',
  'Loading service accounts...': 'Chargement des comptes de service…',
  'No service accounts found. Create one to get started.':
    'Aucun compte de service. Créez-en un pour commencer.',
  'Failed to load service accounts':
    'Impossible de charger les comptes de service',
  'Failed to load the service account':
    'Impossible de charger le compte de service',
  'This account has no keys.': 'Ce compte n’a aucune clé.',
  'Disable service account': 'Désactiver le compte de service',
  'Delete service account': 'Supprimer le compte de service',
  'Delete API key': 'Supprimer la clé d’API',
  'Disable "{name}"? Its keys stop working until the account is enabled again.':
    'Désactiver « {name} » ? Ses clés ne fonctionnent plus tant que le compte n’est pas réactivé.',
  'Delete "{name}" and its keys? Anything using its keys loses access at once.':
    'Supprimer « {name} » et ses clés ? Tout ce qui utilise ses clés perd l’accès immédiatement.',
  'Delete the key "{name}"? Anything using it loses access at once. The account and its other keys stay.':
    'Supprimer la clé « {name} » ? Tout ce qui l’utilise perd l’accès immédiatement. Le compte et ses autres clés restent.',
  'Select at least one accepted surface':
    'Sélectionnez au moins une interface acceptée',
  'Select at least one workspace': 'Sélectionnez au moins un espace de travail',
  'Rotate API Key': 'Renouveler la clé API',
  'Creates a key with the surfaces of "{name}": {surfaces}. Both keys work until the old one expires.':
    'Crée une clé avec les interfaces de « {name} » : {surfaces}. Les deux clés fonctionnent jusqu’à l’expiration de l’ancienne.',
  'Old key expires': 'Expiration de l’ancienne clé',
  'Pick a time in the future for the old key to expire.':
    'Choisissez une date future pour l’expiration de l’ancienne clé.',
  'The old key cannot expire later than it already does.':
    'L’ancienne clé ne peut pas expirer plus tard que prévu.',
  'The old key has expired. Create a new key instead.':
    'L’ancienne clé a expiré. Créez plutôt une nouvelle clé.',
  'The old key was not set to expire. It keeps its previous expiry. Delete it once the new key is in use.':
    'L’expiration de l’ancienne clé n’a pas été définie. Elle garde son expiration précédente. Supprimez-la quand la nouvelle clé est en service.',
  'No expiry': 'Sans expiration',
  "No answer came when setting the old key's expiry, so it may or may not expire. Check the old key, and delete it once the new key is in use.":
    'Aucune réponse n’est arrivée lors du réglage de l’expiration de l’ancienne clé, elle peut donc expirer ou non. Vérifiez l’ancienne clé et supprimez-la dès que la nouvelle est utilisée.',
  'auth.builtin.service_accounts in the server configuration decides this account and its key. Here it can only be disabled and enabled.':
    'auth.builtin.service_accounts dans la configuration du serveur définit ce compte et sa clé. Ici, il peut seulement être désactivé et activé.',
} as const satisfies Record<BaseStaticMessage, string>;

// Base entries are listed last: an existing translation always wins over a
// workspace module entry with the same key.
export const french = {
  ...workspaceMessages.fr,
  ...backfillMessages.fr,
  ...addWorkerMessages.fr,
  ...workerScreenMessages.fr,
  ...mcpClientMessages.fr,
  ...nodeTestMessages.fr,
  ...workerNodeMessages.fr,
  ...workerAdminMessages.fr,
  ...inventoryMessages.fr,
  ...connectionMessages.fr,
  ...identityMessages.fr,
  ...namespaceMessages.fr,
  ...libraryMessages.fr,
  ...skillMessages.fr,
  ...sandboxMessages.fr,
  ...terminalMessages.fr,
  ...gitSyncMessages.fr,
  ...baseFrench,
} as const satisfies Record<StaticMessage, string>;
