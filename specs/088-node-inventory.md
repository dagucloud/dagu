# Spec 088: Node Inventory

A node is a host on which a workflow step can run. Dagu reaches most nodes over SSH. An inventory is a named list
of such hosts, with their addresses, their credentials and the labels by which workflows select them.

## Scope

This spec defines:

- what a node is, and which settings an SSH host has
- how an inventory groups hosts and gives them common settings
- how a selector chooses nodes by their labels
- how to list, add, change, remove, import and export nodes
- how to keep the inventories in a Git repository
- how to test the connection to a node, and which host keys Dagu accepts
- which workers are nodes
- the commands of `dagu nodes`, and the REST API for nodes

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| How a step runs on its nodes | [Spec 089](089-node-targeting.md) |
| The terms of a selector | [Spec 087](087-label-filters.md#behavior) |
| How Dagu signs in over SSH with a key, a password or `ssh-agent` | [Spec 042](042-ssh-run.md#credentials) |
| Secrets that Dagu stores | [Spec 069](069-secrets-providers.md#stored-secrets) |
| Connecting a worker to Dagu, and keeping it out | [Spec 108](108-peer-transport.md) |
| Namespaces, and the settings of a git sync | [Spec 102](102-namespaces.md) |
| Reading nodes with the MCP tool `dagu_read` | [Spec 021](021-mcp-read-tool.md#nodes) |

## Goal

An operator describes each host once, and workflows find it by its labels.

- **The inventories are always valid.** Dagu refuses a change that breaks a rule, and then stores nothing of it.
- **An inventory holds no value of a secret.** So its file can be shared, kept in Git or moved to another server.
- **Dagu sends no credential to the wrong host.** A person decides which host keys Dagu accepts.

Each kind of reader finds their part here:

| You want to | Section |
| --- | --- |
| Choose the nodes of a step | [Selecting nodes](#selecting-nodes) |
| See which nodes exist | [Listing nodes](#listing-nodes) |
| Create an inventory, or move one to another server | [Importing and exporting](#importing-and-exporting) |
| Add, change or remove a host | [Adding a node](#adding-a-node), [Changing nodes](#changing-nodes), [Removing nodes](#removing-nodes) |
| See whether Dagu can reach a host | [Testing connections](#testing-connections) |
| Use a worker as a node | [Worker nodes](#worker-nodes) |
| Manage nodes from a program | [REST API](#rest-api) |

## Terms

- **DAG**: a workflow, written in a YAML file.
- **SSH node**: a host that Dagu reaches over SSH. It belongs to one inventory.
- **Worker** and **coordinator**: a worker is a Dagu process that runs steps on another host. The coordinator is
  the Dagu process that sends runs to the workers.
- **Worker node**: a worker with a fixed name.
- **Label**: a word that describes a node, such as `web`, or a key with a value, such as `env=prod`.
- **Bastion**: a node through which Dagu connects to another node.
- **Host key**: the public key with which an SSH host proves its identity.
- **Fingerprint**: a short text that stands for a host key, such as `SHA256:Jx3v...`.
- **Stored secret**: a secret that Dagu itself keeps, under a name.
- **Namespace**: a part of a Dagu server with its own DAGs, settings and inventories. A server without namespaces
  has one set of inventories.
- **Remote context**: a Dagu server on which the CLI works instead of the local installation.

## Nodes

There are two kinds of nodes:

| Kind | What it is | How it becomes a node |
| --- | --- | --- |
| `ssh` | A host that Dagu reaches over SSH | Someone adds it to an [inventory](#inventories). |
| `worker` | A worker with a fixed name | The worker connects to Dagu. |

A worker brings its name and its labels from its own configuration, as [Worker nodes](#worker-nodes) defines. The
settings below are those of an SSH node.

### Settings of an SSH node

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `name` | string | Required | The [name](#names-and-labels) of the node |
| `host` | string | Required | A DNS name, an IPv4 address or an IPv6 address, or [`vsock/<CID>`](#virtual-machines-over-vsock) |
| `port` | integer | `22` | The SSH port, from 1 to 65535 |
| `user` | string | | The SSH user |
| `key` | string or object | | The SSH key. See [Credentials](#credentials). |
| `password` | object | | The password. See [Credentials](#credentials). |
| `passphrase` | object | | The passphrase of an encrypted key. See [Credentials](#credentials). |
| `bastion` | string | | The node through which Dagu connects. See [Bastions](#bastions). |
| `host_key` | string | | A host key that Dagu accepts, such as `ssh-ed25519 AAAA...`. See [Host keys](#host-keys). |
| `strict_host_key` | boolean | `true` | Whether Dagu checks the host key. See [Host keys](#host-keys). |
| `shell` | string | | The shell that runs commands on the host |
| `timeout` | duration | `30s` | How long Dagu tries to connect, such as `10s` or `1m30s` |
| `labels` | list of strings | | The [labels](#names-and-labels) of the node |
| `description` | string | | Any text |
| `disabled` | boolean | `false` | Whether runs [keep off the node](#disabled-nodes) |

- Any other setting is an error.
- An IPv6 address has no zone, such as the `%eth0` in `fe80::1%eth0`.
- `user` starts with a letter, a digit or `_`. After that, `.` and `-` are allowed too.

### Names and labels

**The name** starts with a letter or a digit. After that, `-`, `_` and `.` are allowed too. It has at most 200
characters.

A name is unique among all inventories of the namespace. Upper and lower case make no difference: `web01` and
`Web01` are the same name.

**A label** is a key, or a key and a value, such as `web` or `env=prod`. It follows the same rules as a label of a
DAG:

- The key has letters, digits, `-`, `_` and `.`. The value can also have `/`.
- Each starts with a letter or a digit.
- Dagu turns both into lower case.

### Credentials

`key` names the SSH key in one of these forms:

| Form | Where the key is |
| --- | --- |
| `"~/.ssh/id_ed25519"` or `{ "file": "~/.ssh/id_ed25519" }` | In a file on the host that opens the connection |
| `{ "secret": "ssh/tokyo" }` | In the stored secret `ssh/tokyo` |

The key is a private key, or the public key of a key that `ssh-agent` holds.

`password` and `passphrase` take only the form `{ "secret": "<name>" }`. A password as plain text is an error, so an
inventory never holds the value of a secret. The CLI and the API show the path of a key or the name of a secret, and
never a value.

Dagu signs in to a node as an `ssh.run` step signs in to its host ([Spec 042](042-ssh-run.md#credentials)). That spec
also defines what happens when a node has no `key` and no `password`.

### Bastions

`bastion` is the name of another node of the same inventory. Write it exactly as that node has it, since upper and
lower case count here.

Dagu connects to the bastion directly. So a node that has a bastion cannot be the bastion of another node.

### Disabled nodes

A disabled node runs no step. It stays in the list, [selectors](#selecting-nodes) still match it, and you can still
[test](#testing-connections) it. [Spec 089](089-node-targeting.md#which-nodes-match) defines what a step does when its
selector matches a disabled node.

### Virtual machines over VSOCK

A Linux host can reach its virtual machines without a network, through a VSOCK connection. The `host` of such a node
is `vsock/<CID>`, for example `vsock/3`.

- `<CID>` is the context ID of the machine, a number from 0 to 4294967294.
- `port` can be from 1 to 4294967294. The default is still `22`.
- Only a Dagu process on a Linux host can connect to the node.
- The node cannot have a bastion, also not one from the defaults of its inventory. It can be the bastion of other
  nodes.

## Inventories

An inventory groups SSH nodes that have settings in common, such as the hosts of one site. This file holds one
inventory with four nodes:

```json
[
  {
    "name": "Tokyo production",
    "description": "Racks A and B",
    "defaults": {
      "user": "deploy",
      "key": { "secret": "ssh/tokyo" },
      "labels": ["site=tokyo", "env=prod"]
    },
    "nodes": [
      { "name": "tokyo-web01", "host": "10.0.1.11", "labels": ["web"] },
      { "name": "tokyo-web02", "host": "10.0.1.12", "labels": ["web", "canary"] },
      { "name": "tokyo-db01", "host": "db01.internal", "port": 2222, "bastion": "tokyo-jump", "labels": ["db"] },
      { "name": "tokyo-jump", "host": "jump.tokyo.example.com" }
    ]
  }
]
```

| Field | Meaning |
| --- | --- |
| `name` | Required. Any text of 1 to 200 characters that is not blank. It is unique in the namespace. Upper and lower case make no difference. |
| `description` | Any text |
| `defaults` | Settings for all nodes of the inventory. See [Defaults](#defaults). |
| `nodes` | The nodes, each with the [settings](#settings-of-an-ssh-node) above |

Any other field is an error. Dagu also gives each inventory an ID, such as `inv_7f3k2awqxm`. The ID stays the same
when the name changes.

### Defaults

`defaults` can hold `labels` and all settings from `port` to `timeout` in the table above. In the example, every node
gets the user, the key and two labels.

- A node that has a setting of its own does not use the default.
- `labels` add up. A label of the node replaces a default label with the same key.
- A node with a `key` of its own does not use the default `passphrase`, since that belongs to the other key.
- The default `bastion` does not apply to the bastion itself.

## Selecting nodes

A workflow never names an inventory or a host. It has a selector, which chooses nodes by their labels:

```yaml
steps:
  - id: load
    run: uptime
    nodes: site=tokyo,web,!canary
```

With the inventory above, this step runs on `tokyo-web01`.

A selector is a list of terms with commas between them. A node must match all of them:

| Term | Matches a node that |
| --- | --- |
| `web` | has a label with the key `web` |
| `env=prod` | has the label `env=prod` |
| `site=tok*` | has a label `site` whose value starts with `tok` |
| `!canary` | does not match the term `canary` |

[Spec 087](087-label-filters.md#behavior) defines all terms.

- A selector looks at the SSH nodes of all inventories of the namespace, and at the [worker nodes](#worker-nodes).
- The labels of an SSH node include the default labels of its inventory.
- The matched nodes are in the order of their names, with upper case before lower case.
- A selector without a term is an error.

To see what a selector matches before a workflow uses it, list the nodes with it:

```sh
dagu nodes list --labels 'site=tokyo,web,!canary'
```

[Spec 089](089-node-targeting.md#selecting-nodes) defines the key `nodes` and which steps can have it.

## Listing nodes

`dagu nodes show <name>` prints one node with its settings. `dagu nodes list` prints all nodes in the order of their
names:

```text
NAME         INVENTORY         KIND    HOST                    LABELS                                  STATUS
tokyo-db01   Tokyo production  ssh     db01.internal           db,env=prod,site=tokyo                  enabled
tokyo-gw     -                 worker  gw.tokyo.example.com    arch=amd64,gateway,os=linux,site=tokyo  online
tokyo-jump   Tokyo production  ssh     jump.tokyo.example.com  env=prod,site=tokyo                     enabled
tokyo-web01  Tokyo production  ssh     10.0.1.11               env=prod,site=tokyo,web                 enabled
tokyo-web02  Tokyo production  ssh     10.0.1.12               canary,env=prod,site=tokyo,web          enabled
```

`STATUS` is `enabled` or `disabled` for an SSH node, and `online` or `offline` for a worker node. It does not tell
whether Dagu can reach an SSH node. To find out, [test the connection](#testing-connections).

| Option | Command | Effect |
| --- | --- | --- |
| `--labels <selector>` | `list` | Lists only the nodes that the selector matches |
| `--inventory <name or ID>` | `list` | Lists only the nodes of this inventory, so no worker nodes |
| `--format json` | `list`, `show` | Prints JSON instead of a table |

Upper and lower case make no difference in the names that the commands take. Only `--bastion` needs the
[exact name](#bastions).

### JSON output

`list` prints a JSON list, and `show` prints one object.

**An SSH node** has its settings under the names of the [table above](#settings-of-an-ssh-node), with the defaults of
its inventory filled in.

- It also has `kind`, which is `ssh`, and `inventory`, with the `id` and the `name` of its inventory.
- `port`, `strict_host_key`, `timeout`, `labels` and `disabled` are always there. Any other setting is there only
  when it is set.
- A key file is always in the form `{ "file": "<path>" }`.

**A worker node** has only these fields:

| Field | Meaning |
| --- | --- |
| `name`, `host` | The name of the worker, and the host that it reports |
| `labels` | Its labels, as a list |
| `kind` | `worker` |
| `online` | Whether the worker is online |
| `last_seen_at` | For an offline worker, when it sent its last sign of life. For an online worker, when it connected or last changed its host or labels. |

## Importing and exporting

### Import

`dagu nodes import <file>` stores the inventories of a JSON file, which holds a list as in the
[example](#inventories). This is also how the CLI creates the first inventory.

| Inventory in the file | Result |
| --- | --- |
| Its name is new | Dagu creates it. |
| Its name exists, without `--replace` | Dagu refuses the import. |
| Its name exists, with `--replace` | Dagu replaces the whole inventory. Nodes that are not in the file are gone. The ID stays. |

Inventories that the file does not name stay as they are.

**Dagu checks the whole file first.** When any inventory breaks a rule, Dagu stores nothing and lists every broken
rule. `--dry-run` makes only this check.

The command prints one line for each inventory. With `--dry-run`, the lines say `would create` and `would replace`:

```text
created   Osaka
replaced  Tokyo production
```

After the check, Dagu stores one inventory after the other. An import that is interrupted keeps what it has stored so
far. Run it again with `--replace` to finish it.

An inventory in the file cannot have an `id`, since Dagu assigns the IDs.

### Export

`dagu nodes export` prints all inventories as a JSON list, in the order of their names. `--inventory` limits it to
one.

The output is a file for `dagu nodes import`, on the same server or on another one. It has no IDs and no
[trusted host keys](#trusted-keys). It names the stored secrets but does not hold them, so the other server needs
secrets with the same names.

## Adding a node

`dagu nodes add` adds one SSH node to an inventory that exists:

```sh
dagu nodes add tokyo-web03 --inventory "Tokyo production" --host 10.0.1.13 --labels web
```

| Option | Meaning |
| --- | --- |
| `--host` | Required. The host. |
| `--inventory` | The name or the ID of the inventory. You can leave it out when there is only one. |
| `--port`, `--user`, `--bastion`, `--description` | The setting of the same name |
| `--labels` | The labels, with commas between them |
| `--key` | The path of a key file. Dagu stores a relative path as an absolute one. |
| `--key-secret`, `--password-secret`, `--passphrase-secret` | The name of a stored secret |
| `--no-test` | Adds the node without a test |

A name that the inventory already has is refused. To change that node, see [Changing nodes](#changing-nodes).

**The command tests the node first**, as in [Testing connections](#testing-connections). It adds the node only when
the test passes. When the key of the node or of its bastion is unknown, the command asks:

```text
The host key of node "tokyo-web03" is unknown: SHA256:Jx3v...
Trust this key and add the node? [y/N]:
```

After `y`, it tests again with this key. When that test passes, it adds the node and trusts the key. In every other
case, it adds nothing and trusts nothing.

## Changing nodes

No command changes a single node that is already stored. Use one of these ways:

- the page **Nodes** of the web UI, which can also add, test and remove nodes
- an [export](#export), an edit of the file, and an import with `--replace`
- the [REST API](#rest-api)
- the file in the repository, when [git sync](#git-sync) brings the inventories

Dagu checks each change against all rules and against the other inventories of the namespace.

Two people can change the same inventory at the same time. Dagu then refuses the second change, because it was made
from an older version of the inventory. Read the inventory again and repeat the change. Only an import with
`--replace` does not check this: it overwrites what someone else has changed since your export.

## Removing nodes

`dagu nodes remove <name>` removes an SSH node from its inventory. Dagu refuses this while the node is the bastion of
another node.

You can delete a whole inventory in the web UI or through the API. A worker node is not removed but
[forgotten](#forgetting-a-worker).

## Git sync

Git sync can bring the inventories from a repository. `git_sync.inventory_path` in `config.yaml`, or
`DAGU_GITSYNC_INVENTORY_PATH`, names the file:

```yaml
git_sync:
  inventory_path: inventories/production.json
```

The path starts at the top of the repository, also when `git_sync.path` names a folder. The file has the same format
as for an [import](#import).

**Every pull makes the inventories equal to the file.** It creates and replaces inventories as an import with
`--replace` does. **It also deletes every inventory that is not in the file.**

- This holds for a pull with `dagu sync pull`, from the web UI or by auto sync, also when the repository has not
  changed. So a change that someone makes in Dagu lasts only until the next pull.
- Dagu never writes the file, and does not copy it to the DAG directory.
- When a pull changes the inventories, `dagu sync pull` prints `Node inventories updated`.

**When the file is missing or breaks a rule**, the pull fails and changes no inventory. The error lists every broken
rule. The DAG files of the pull are already updated then.

When a pull is interrupted, the next one finishes the work. Without `inventory_path`, a pull leaves the inventories
alone.

## Testing connections

`dagu nodes test` shows whether Dagu can reach a node:

```sh
dagu nodes test tokyo-web01 tokyo-db01   # these nodes
dagu nodes test --labels web             # the nodes that a selector matches
dagu nodes test                          # every SSH node
```

A test connects to the node, through its bastion if it has one. It checks the [host keys](#host-keys), signs in with
the credentials of the node, and runs the command `true`.

The command prints a line for each node when its test ends, and the totals at the end:

```text
tokyo-web01  passed  SHA256:Jx3v...  142ms
tokyo-db01   failed  <error>
1 passed, 1 failed
```

- The exit code is not 0 when a node failed its last test.
- When a host key is unknown or has changed, the command [asks](#trusting-a-key) whether to trust it.
- The test runs from the host of the command. In the web UI and the API, it runs from the server. It does not show
  whether a worker can reach the node.
- At most 16 nodes are tested at the same time.
- `test` knows only SSH nodes. For a worker node, see its status in the [list](#listing-nodes).

## Host keys

A host key shows that Dagu talks to the right host. Dagu checks it before it sends any credential.

### Which keys a node accepts

| `strict_host_key` | Accepted host keys |
| --- | --- |
| `true`, the default | The key in `host_key`, and the key that a person has trusted for the node |
| `false` | Any key |

When a node does not accept the key, the connection ends and the host gets no credential.

- A key is **unknown** when the node has no accepted key at all.
- A key has **changed** when the node has an accepted key, but the host presents another one.

A bastion is a node too, so Dagu checks its key in the same way. Files such as `~/.ssh/known_hosts` do not count.

Runs and tests use the same check. Neither of them ever trusts a key by itself.

### Trusted keys

A namespace trusts at most one key for each node, and keeps it under the name of the node.

- **A node that keeps its name keeps its key.** When it gets another host, connections fail with a changed key until
  someone replaces the key.
- **Removing or renaming a node forgets its key.** A new node starts without one, so it never inherits the trust in
  an earlier host.
- **Trusted keys are not part of an inventory.** An export does not have them. To keep a key in the file, use
  `host_key`.

This holds for every way to change an inventory: the commands, the web UI, the API, an import and git sync.

### Trusting a key

A person can trust a key with `dagu nodes add`, with `dagu nodes test`, on the page **Nodes** of the web UI or through
the API.

`dagu nodes test` asks once for all unknown keys, and once for all changed ones:

```text
Unknown host keys:
  tokyo-web02  SHA256:9fKd...
Trust these host keys? [y/N]:
Changed host keys:
  tokyo-db01  trusted SHA256:b7Tq..., presents SHA256:u2Lm...
A changed key may mean the host was reinstalled, or that the connection is intercepted.
Replace the trusted host keys? [y/N]:
```

After `y`, it trusts the keys and tests the nodes again that these keys had stopped. Any other answer trusts nothing.

- For a node behind a bastion, the command can ask twice: first for the bastion, then for the node.
- When the host presents another key than `host_key`, and no key is trusted for the node, the command does not ask.
  Correct `host_key` in the inventory.
- Dagu reads the key from the host again before it trusts it. When the key is not the one that the person saw, Dagu
  does not trust it.

## Worker nodes

A worker is a node when its configuration sets `worker.id` to a valid [node name](#names-and-labels):

```yaml
worker:
  id: tokyo-gw
  labels:
    site: tokyo
    gateway: ""
```

| Property | Value |
| --- | --- |
| Name | `worker.id` |
| Host | The host name that the worker reports |
| Labels | `worker.labels`, and the labels `os` and `arch` that every worker has, such as `os=linux` and `arch=amd64` |

These workers are not nodes. They still take runs as workers do:

| Worker | Reason |
| --- | --- |
| It has no `worker.id`. | It gets a new name at every start. |
| Its `worker.id` is not a valid node name, or is `local`. | No node can have this name. The worker logs a warning when it starts. |
| Its `worker.id` is the name of an SSH node. | The SSH node keeps the name. `dagu nodes list` prints a warning on stderr. |

The warning about a taken name is:

```text
worker "<id>" is not a node: inventory "<inventory>" has a node of that name
```

A worker node cannot be disabled. To keep a selector from matching it, change its labels.

### Offline workers

A worker is offline when it has sent no sign of life for 30 seconds. The coordinator looks for such workers every 45
seconds by default, so the list can show a lost worker as `online` for a little over a minute.
`scheduler.zombie_detection_interval` changes this interval.

An offline worker stays in the list, and `dagu nodes show` prints when it was last seen. Selectors still match it, and
a step then [fails on this node](089-node-targeting.md#host-of-a-child-run). So a workflow never skips a lost worker
silently.

The worker is online again when it sends its next sign of life.

### Forgetting a worker

`dagu nodes forget <name>` takes an offline worker out of the list. When the worker connects again, it is back in the
list. To keep it out, [remove the worker](108-peer-transport.md#removal).

An online worker cannot be forgotten. What counts is the last sign of life: after 30 seconds without one, you can
forget a worker that the list still shows as `online`, for example when no coordinator runs any more.

## Commands on a remote server

With a remote context, chosen with `--context` or `dagu context use`, all commands work on the nodes of that server.
The output and the errors are the same.

- `add` and `test` connect to the nodes from the server.
- `--key` of `add` names a file on the server. The path must be absolute, or start with `~` or `$`.
- The API key of the context needs the role that the [request to the API](#rest-api) needs.

## Namespaces

On a server with [namespaces](102-namespaces.md), each namespace has its own inventories and trusted host keys. Worker
nodes belong to the server, so every namespace lists them beside its own SSH nodes.

- Two namespaces can each have a node `web01`, with its own settings and its own trusted key.
- A worker with the name of an SSH node is not a node in the namespace of that SSH node. In the other namespaces, it
  is one.
- The commands work on the namespace that [Spec 102](102-namespaces.md#cli) defines, such as the one in
  `--namespace`. A remote context refuses `--namespace` and works on the default namespace.
- The git sync of a namespace has [settings of its own](102-namespaces.md#settings-of-a-git-sync), and so its own
  inventory file.

## REST API

The routes are under `/api/v1`. All of them take the query parameter `namespace`
([Spec 102](102-namespaces.md#api)).

### Reading nodes

Everyone with a role in the namespace can use these requests:

| Request | Answer |
| --- | --- |
| `GET /nodes` | The nodes in the order of their names. `labels` takes a selector, `inventory` a name or an ID, and `name` a part of the name. `page` and `perPage` choose a page. |
| `GET /nodes/{name}` | One node |
| `GET /node-labels` | All labels that the nodes have |
| `GET /inventories` | The inventories, without their nodes |
| `GET /inventories/{id}` | One inventory with its nodes and its `version` |

A node has the fields that [Spec 021](021-mcp-read-tool.md#node-one-node) lists. The answer of `GET /nodes` also has
two fields that ignore the filters:

- `nodeCount` is the number of all nodes.
- `workerConflicts` lists each worker that is not a node because an SSH node has its name. An entry has `worker` and
  the `inventory` of the SSH node.

### Changing nodes through the API

These requests need the role `developer` in the namespace:

| Request | Effect |
| --- | --- |
| `POST /inventories` | Creates an inventory |
| `PUT /inventories/{id}?version=` | Replaces an inventory |
| `DELETE /inventories/{id}?version=` | Deletes an inventory |
| `POST /inventories/{id}/nodes?version=` | [Adds a node](#adding-a-node-through-the-api). It refuses a name that the inventory has. |
| `PUT /inventories/{id}/nodes/{name}?version=` | Adds a node, or replaces the node of that name |
| `DELETE /inventories/{id}/nodes/{name}?version=` | Removes a node |
| `POST /inventory-imports` | Imports a list of inventories. `replace=true` and `dryRun=true` work as the options of the command. |

`DELETE /nodes/{name}` forgets an offline worker node. Workers belong to the server, so this request needs the
server-wide role `admin`, whatever its `namespace`.

**The body** is an inventory, a node or a list of inventories, with the same names of fields as in an inventory file.
An unknown field is an error. Only the request that [adds a node](#adding-a-node-through-the-api) has a body of its
own.

**`version`** is the version of the inventory that the client read before. When the inventory has changed since then,
Dagu refuses the change.

| Status | Case |
| --- | --- |
| `400` | The change breaks a rule. `errors` lists every broken rule with `inventory`, `node`, `field` and `message`. |
| `400` | The node to forget is an SSH node. |
| `404` | The inventory or the node does not exist. |
| `409` | `version` is not the latest one. `inventory` has the inventory as it is now. |
| `409` | The worker to forget is online. |

The audit log records each change, each test, each key that someone trusts, and each forgotten worker.

### Testing nodes through the API

`POST /node-connection-tests` tests nodes from the server. It needs the role `operator`. The body has either `nodes`,
a list of up to 1,000 names, or `labels`, a selector.

The answer is a stream of server-sent events: a `result` event for each node when its test ends, then a `done` event
with the counts `passed` and `failed`. A result has these fields:

| Field | Meaning |
| --- | --- |
| `node` | The name of the node |
| `ok` | Whether the test passed |
| `durationMs` | How long the test took, in milliseconds |
| `fingerprint`, `bastionFingerprint` | The fingerprints of the host keys that the node and its bastion presented, as far as the test got |
| `error` | Why the test failed |
| `hostKey` | The host key that stopped the test, when one did |

`hostKey` has these fields:

| Field | Meaning |
| --- | --- |
| `hop` | Whose key it is: `node` or `bastion` |
| `node` | The name of that node |
| `status` | `unknown` or `changed` |
| `presented` | The fingerprint of the key that the host presented |
| `expected` | The fingerprints of the keys that the node accepts |
| `trusted` | The fingerprint of the trusted key, when there is one |

### Trusting keys through the API

`POST /node-host-keys` trusts host keys, usually those that a test has reported. It needs the role `developer`. The
body has `keys`, a list of up to 1,000 entries, with at most one entry for each node:

| Field | Meaning |
| --- | --- |
| `node` | The name of the node |
| `fingerprint` | The fingerprint of the key that the person saw |
| `replace` | Only to replace a trusted key: the fingerprint of that key |

Dagu reads the key of the node again and sends the node no credential. When the node has a bastion, Dagu must already
accept the key of the bastion.

The answer is a stream with a `result` event for each entry, then a `done` event with the counts `trusted` and
`failed`. A result has an `outcome` or an `error`:

| Case | Result |
| --- | --- |
| The host presents the key, and no key was trusted | `trusted` |
| The host presents the key, and `replace` names the trusted key | `replaced` |
| The key is already trusted | `unchanged` |
| The host presents another key | An error with the fingerprints that the host presents |
| Another key is trusted, and the entry has no `replace` | An error with both fingerprints |
| `replace` names a key that is no longer trusted | An error that names the trusted key, if there is one |

An entry with an error changes nothing.

### Adding a node through the API

A client can test a node before it adds the node:

1. `POST /inventories/{id}/node-tests` tests the node in the field `node` of the body. The node gets the defaults of
   the inventory. The answer is a stream as for other tests, and Dagu stores nothing.
2. When a host key is unknown, the person accepts it. The client sends the test again, with the key in `accept`.
3. `POST /inventories/{id}/nodes?version=` with the same `node` adds the node, and trusts the keys in `trust`.

`accept` and `trust` are lists of entries with `node` and `fingerprint`. They can name only the node and its bastion,
each once.

- A key in `accept` counts only for that test.
- Dagu reads each key from its host again. When a host presents another key, the test fails or Dagu does not add the
  node.
- Neither list replaces a trusted key. When another key is already trusted for the bastion, the test fails and the
  node is not added.

Such a test needs the role `developer`, because the body decides which host gets the credentials of the inventory.

## Errors

A command that fails with one of these errors exits with a code other than 0, and changes no node and no inventory:

| Case | Message |
| --- | --- |
| The selector has a wrong term. | `invalid label filter "<term>"`, and the allowed forms |
| The selector has no term. | `node selector is empty` |
| The selector of `test` matches no SSH node. | `selector matched no nodes` |
| `test` gets names and `--labels`. | `give node names or --labels, not both` |
| `--inventory` names no inventory. | `inventory "<name or ID>" not found` |
| The name is not that of a node. | `node "<name>" not found` |
| `add` gets a name that the inventory has. | `node "<name>" not added: inventory "<inventory>" already has a node "<name>"` |
| `forget` gets a worker that is online. | `worker "<name>" is online; a worker is forgotten once it is offline` |
| `forget` gets an SSH node. | `node "<name>" is a node of inventory "<inventory>"; remove it from its inventory` |
| `--format` has another value than `table` or `json`. | `invalid --format "<format>": use table or json` |
| The file of an import is not JSON or has an unknown field. | `invalid inventory JSON: <reason>` |
| A pull does not find the inventory file. | `inventory file <path> is not in the repository` |

An import that breaks rules names the inventory, the node and the setting of each:

```text
nothing imported:
inventory "Tokyo production": name: already exists
inventory "Osaka": node "osaka-web01": password: takes only {"secret": <ref>}
inventory "Osaka": node "tokyo-web01": name: is also a node of inventory "Tokyo production"
```
