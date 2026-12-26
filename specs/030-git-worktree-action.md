# Spec 030: Git Worktree Action

A Git worktree is an additional folder of a repository, with a branch of its own checked out. The action
`git.worktree.add` creates one, and `git.worktree.remove` deletes it again.

A workflow needs a worktree when it works on a branch and must not touch the folder in which a person or another step
works. With several worktrees, steps can work on several branches of one repository at the same time.

This workflow creates a worktree, runs the tests in it and removes it:

```yaml
working_dir: /srv/shop
steps:
  - id: tree
    action: git.worktree.add
  - id: test
    working_dir: ${steps.tree.outputs.path}
    run: make test
  - id: remove
    depends: test
    action: git.worktree.remove
    with:
      path: ${steps.tree.outputs.path}
      branch: ${steps.tree.outputs.branch}
      delete_branch: true
```

`/srv/shop` is a Git repository.

1. `tree` creates a branch at the commit that is checked out in `/srv/shop`. Dagu chooses its name, such as
   `dagu/3f2a`. The worktree is the folder `/srv/shop.worktrees/dagu/3f2a`.
2. `test` starts in this folder. `/srv/shop` stays as it is.
3. `remove` deletes the folder and the branch. It needs `depends: test`, because its references only make it wait for
   `tree`.

## Scope

This spec defines:

- the actions `git.worktree.add` and `git.worktree.remove`, with their keys and outputs
- which repository, branch, commit and folder a worktree gets
- what happens when the branch or the folder exists
- what a removal deletes, and when it refuses
- what stays after a failed run, and what a retry does

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| `git.checkout`, which clones a repository or fetches new commits | [Spec 055](055-git-checkout.md) |
| Where a step starts | [Spec 013](013-step-run.md#working-directory) |
| References such as `${params.name}` | [Spec 003](003-value-resolution.md) |
| References to outputs | [Spec 007](007-value-resolution-steps.md) |
| Worktrees in a sandbox | [Spec 117](117-sandbox.md#worktrees) |

The actions do not lock, move, repair or prune worktrees.

## Terms

- **DAG**: a workflow, written in a YAML file.
- **Run**: one execution of a DAG.
- **Main checkout**: the folder of the repository that `git clone` or `git init` made.
- **Worktree**: an additional folder of the repository. In this spec, the main checkout is not a worktree.
- **Repository root**: the top folder of the main checkout or the worktree in which the step starts.
- **`HEAD`**: the commit that is checked out in the repository root.

## Which repository the actions use

The working directory of the step selects the repository. It can be the main checkout, a worktree, or any folder in
them. A bare repository, which has no main checkout, works too. Its own folder is then the repository root.

- **Host.** The repository and the program `git` must be on the host that runs the step. When this is a worker, which
  is a Dagu process on another host, the key `dependencies`
  [cannot bring the repository along](035-file-dependencies.md#refused-files).
- **No network.** The actions never contact a remote. To work on new commits, fetch them in an earlier step.

## Creating a worktree

`git.worktree.add` takes these keys in `with`. All of them are optional:

| Key | Type | Meaning |
| --- | --- | --- |
| `branch` | string | The branch to check out. Without it, Dagu creates a branch and chooses its name. |
| `create_branch` | boolean | Create `branch` when it does not exist. The default is `false`. |
| `base` | string | Where a new branch starts. The default is the commit that is checked out. |
| `path` | string | The folder of the worktree. The default is `<repository root>.worktrees/<branch>`. |

`branch`, `base` and `path` can hold references.

### Which branch it has

| `branch` | Result |
| --- | --- |
| Not set | A new branch, whose name begins with `dagu/`. Each run and each step gets another name. |
| A local branch that exists | The worktree has this branch as it is. `base` has no effect. |
| A branch that does not exist, with `create_branch: true` | A new branch that starts at `base` |
| A branch that does not exist, without `create_branch: true` | The step fails. |

**A branch of the remote.** Only local branches count. When `release` exists only on the remote, set `base` too. The new
branch then starts at the last fetched commit of the remote one:

```yaml
steps:
  - id: tree
    working_dir: /srv/shop
    action: git.worktree.add
    with:
      branch: release
      create_branch: true
      base: release
```

**Worktrees in a `foreach`.** Name the branch after the item. Without `branch`, all items get the same name, and so the
same worktree:

```yaml
working_dir: /srv/shop
steps:
  - id: fixes
    foreach:
      items: [login, search]
      steps:
        - id: tree
          action: git.worktree.add
          with:
            branch: fix-${foreach.item}
            create_branch: true
        - id: fix
          depends: tree
          working_dir: ${steps.tree.outputs.path}
          run: ./fix.sh "${foreach.item}"
```

### Which commit it starts from

Dagu looks for `base` in this order, and takes the first match:

1. a commit hash with at least 7 characters
2. a local branch
3. a branch of the remote `origin`, written without `origin/`
4. a tag

Other forms, such as `HEAD`, `HEAD~1` or `origin/main`, do not work. The step fails when it finds no commit.

### Which folder it gets

- **Default.** In `/srv/shop`, the branch `feature/auth` gets the folder `/srv/shop.worktrees/feature/auth`.
- **Relative `path`.** It starts from the repository root, also when the step starts in a folder below. Dagu does not
  replace `~`.
- **Files.** A new worktree has only the files of its commit. Files that Git does not track, such as `.env` or
  `node_modules`, are missing.

## When the worktree, the branch or the folder exists

The step checks this before it changes anything:

| What exists | Result |
| --- | --- |
| A worktree with this branch in this folder | The step succeeds, and leaves all commits and files as they are. |
| The branch is checked out elsewhere, in the main checkout or in another worktree | The step fails. |
| A worktree with another branch in this folder | The step fails. |
| The folder is not empty, or the path is a file | The step fails. |
| Git has a record of the worktree, but its folder was deleted | The step fails. Run `git.worktree.remove` first. |

So a DAG with a fixed `branch` can run again and again. Each run finds the worktree as the last one left it. For a fresh
worktree in each run, leave out `branch`.

## Working in the worktree

A later step starts in the worktree when its `working_dir` is the output `path`. Git commands in this folder work on the
branch of the worktree:

```yaml
working_dir: /srv/shop
steps:
  - id: tree
    action: git.worktree.add
    with:
      branch: translations
      create_branch: true
  - id: update
    working_dir: ${steps.tree.outputs.path}
    run: |
      ./update-translations.sh
      git add --all
      git commit -m "Update the translations"
```

**Uncommitted changes.** Dagu commits nothing by itself. A commit is a part of the repository, so it stays when the
worktree is removed. Changes that no step commits exist only in the folder of the worktree. They stay there until the
worktree is [removed](#when-it-refuses).

## Outputs

Later steps read the outputs with `${steps.<id>.outputs.<name>}`. The outputs are fixed: `output`, `outputs` and
`stdout.outputs` are validation errors on these steps.

`git.worktree.add` publishes:

| Output | Type | Value |
| --- | --- | --- |
| `path` | string | The absolute path of the worktree |
| `branch` | string | The branch, also when Dagu chose its name |
| `commit` | string | The hash of the commit that is checked out in the worktree |
| `worktree_created` | boolean | `false` when the worktree existed before |
| `branch_created` | boolean | `false` when the branch existed before |

`git.worktree.remove` publishes:

| Output | Type | Value |
| --- | --- | --- |
| `path` | string | The path of the worktree. It is empty when the step had only `branch` and found no worktree. |
| `branch` | string | The branch of the worktree. When the step found no worktree, it is `branch` from `with`, or empty. |
| `worktree_removed` | boolean | `true` when the step removed a worktree, or the record of a deleted one |
| `branch_deleted` | boolean | `true` when the step deleted the branch |

## Removing a worktree

`git.worktree.remove` takes these keys in `with`:

| Key | Type | Meaning |
| --- | --- | --- |
| `path` | string | The folder of the worktree. A relative path starts from the repository root. |
| `branch` | string | The branch of the worktree |
| `force` | boolean | Remove the worktree although it has uncommitted changes. The default is `false`. |
| `delete_branch` | boolean | Also delete the local branch. It needs `branch`. The default is `false`. |
| `force_delete_branch` | boolean | Delete the branch although it is not merged. It needs `delete_branch: true`. The default is `false`. |

The step needs `path`, `branch` or both. Both can hold references. With both, the step fails when they belong to
different worktrees, or when only one of them has a worktree.

**Nothing to remove.** When Git knows no such worktree, the step succeeds and deletes no folder. So the step can run
twice, and it never deletes a folder that is not a worktree. With `delete_branch: true`, it still deletes the branch if
it exists.

### What it deletes

- **The folder** of the worktree with everything in it, and the record that Git has of it. When the folder is already
  gone, the step deletes the record.
- **The branch**, only with `delete_branch: true`. Otherwise the branch stays with all its commits.

It never deletes a branch on a remote.

**Ignored files are deleted without a warning.** Files that Git ignores, such as `.env`, do not count as uncommitted
changes. So the step deletes them also without `force`. Copy a file that you still need in an earlier step.

### When it refuses

In these cases, the step fails and deletes nothing:

| Reason | What allows it |
| --- | --- |
| The worktree has uncommitted changes: changed, deleted or new files that `git status` lists. | `force: true`. The changes are lost. |
| The worktree contains a Git submodule. | `force: true` |
| `delete_branch` is set, and the branch is not merged: it has commits that `HEAD` does not contain. | `force_delete_branch: true`. The commits can be lost. |
| `delete_branch` is set, and the branch is also checked out in the main checkout or in another worktree. | Nothing |
| `path` is the main checkout. | Nothing |
| Someone locked the worktree with `git worktree lock`. | Nothing, until it is unlocked |

`force` and `force_delete_branch` protect different work. `force` never deletes an unmerged
branch, and `force_delete_branch` never discards uncommitted changes.

## After a failed run

Dagu never removes a worktree by itself. When a step fails, a later `git.worktree.remove` step that depends on it does
not run. The worktree then stays, and a person can look at the files.

To remove the worktree also when a step fails, use the [handler](013-step-run.md#handler-for-each-status) `exit`, which runs at
the end of the run:

```yaml
working_dir: /srv/shop
handler_on:
  exit:
    action: git.worktree.remove
    with:
      path: ${tree.outputs.path}
      force: true
steps:
  - id: tree
    action: git.worktree.add
  - id: test
    working_dir: ${steps.tree.outputs.path}
    run: make test
```

A handler reads outputs in the [short form](007-value-resolution-steps.md#the-short-form), without `steps.`. Here, the
branch stays with its commits, and `force` discards everything that was not committed.

A step of these actions can also fail halfway:

- **`git.worktree.add`** can leave the new branch and the worktree behind. The next try uses them. The step then has no
  outputs, so the handler above cannot find the worktree. It can when both actions have the same fixed `path`.
- **`git.worktree.remove`** deletes the folder first. When it then cannot delete the branch, the step fails, and the
  folder is gone.

## Retries

- **Retry of the step.** In the same run, the step gets the same branch and the same folder, also when Dagu chose the
  name.
- **Retry of the run.** Steps that succeeded do not run again, so later steps get the same worktree. When it was removed
  in the meantime, such as by the handler above, they start in a new, empty folder. Retry from the step that creates the
  worktree instead:

```sh
dagu retry --run-id 20260101_120000 --step tree --downstream shop.yaml
```

This creates the worktree again on the same branch, with the commits of the earlier attempt.
[Spec 013](013-step-run.md#retrying-from-a-step) defines the command.

## Several steps or runs at once

On one host, the worktree actions of a repository run one after the other, also when they belong to different runs. The
wait counts toward `timeout_sec` of the step. A step that is stopped while it waits changes nothing.

Dagu does not coordinate the actions with Git commands that a script or a person runs.

## Errors

`dagu validate` reports these mistakes:

- another action name that begins with `git.worktree.`
- a key that the action does not have
- a `branch`, `path` or `base` that is empty or not a text
- a boolean key with another value than `true` or `false`. A reference such as `${params.force}` is an error too.
- `branch` and `base` without `create_branch: true`
- `git.worktree.remove` without `branch` and `path`
- `delete_branch: true` without `branch`
- `force_delete_branch: true` without `delete_branch: true`

Validation does not look at the repository. So these errors show up only when the step runs, besides those in the
sections above:

- The working directory is not in a Git repository.
- A reference gives an empty text.
- The name of the branch is not valid in Git.

The error names the repository, the branch or the folder, and the reason.
