// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/dagucloud/dagu/v3/internal/cloudconn"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/connection"
	"github.com/dagucloud/dagu/v3/internal/connection/broker"
	"github.com/dagucloud/dagu/v3/internal/eventstore"
	"github.com/dagucloud/dagu/v3/internal/gitsync"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis/file"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	"github.com/spf13/cobra"
)

// Sync returns the sync command with subcommands for Git sync operations.
func Sync() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "sync",
		Short: "Git sync operations",
		Long: `Manage Git synchronization for workflows, Wiki content, calendars, and supporting files.

Git sync synchronizes workflows, Wiki content, calendars, and supporting files with a remote Git repository.
This enables version control, collaboration, and backup of your workflow definitions.

Available Commands:
  status    Show the current sync status
  pull      Pull changes from remote repository
  publish   Publish local changes to remote repository
  discard   Discard local changes for a sync item`,
	}

	cmd.AddCommand(syncStatus())
	cmd.AddCommand(syncPull())
	cmd.AddCommand(syncPublish())
	cmd.AddCommand(syncDiscard())
	cmd.AddCommand(syncForget())
	cmd.AddCommand(syncCleanup())
	cmd.AddCommand(syncDelete())
	cmd.AddCommand(syncMove())

	return cmd
}

// syncStatus shows the current Git sync status.
func syncStatus() *cobra.Command {
	return NewCommand(
		&cobra.Command{
			Use:   "status",
			Short: "Show Git sync status",
			Long: `Display the current status of Git synchronization.

Shows overall sync status including:
- Whether sync is enabled
- Repository and branch information
- Last sync time and status
- Per-item status (synced, modified, untracked, conflict)

Example:
  dagu sync status`,
			Args: cobra.NoArgs,
		},
		nil,
		runSyncStatus,
	)
}

func runSyncStatus(ctx *Context, _ []string) error {
	syncSvc, err := newSyncService(ctx)
	if err != nil {
		return err
	}

	status, err := syncSvc.GetStatus(ctx)
	if err != nil {
		return fmt.Errorf("failed to get sync status: %w", err)
	}

	if !status.Enabled {
		fmt.Println("Git sync is not enabled")
		fmt.Println("\nTo enable Git sync, configure the gitSync section in your config file")
		return nil
	}

	// Print overall status
	fmt.Printf("Repository:  %s\n", gitsync.DisplayURL(status.Repository))
	fmt.Printf("Branch:      %s\n", status.Branch)
	fmt.Printf("Status:      %s\n", status.Summary)

	if status.LastSyncAt != nil {
		fmt.Printf("Last Sync:   %s\n", status.LastSyncAt.Format("2006-01-02 15:04:05"))
	}
	if status.LastSyncCommit != "" {
		fmt.Printf("Last Commit: %s\n", status.LastSyncCommit[:min(8, len(status.LastSyncCommit))])
	}
	if status.LastError != nil {
		fmt.Printf("Last Error:  %s\n", *status.LastError)
	}

	// Print counts
	fmt.Printf("\nSync Item Status Counts:\n")
	fmt.Printf("  Synced:    %d\n", status.Counts.Synced)
	fmt.Printf("  Modified:  %d\n", status.Counts.Modified)
	fmt.Printf("  Untracked: %d\n", status.Counts.Untracked)
	fmt.Printf("  Conflict:  %d\n", status.Counts.Conflict)
	fmt.Printf("  Missing:   %d\n", status.Counts.Missing)

	// Print items that require attention.
	if status.Counts.Modified > 0 || status.Counts.Untracked > 0 || status.Counts.Conflict > 0 || status.Counts.Missing > 0 {
		fmt.Printf("\nSync items with pending changes:\n")
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(w, "  NAME\tSTATUS\tMODIFIED AT")

		// Collect and sort sync item names
		var names []string
		for name, itemState := range status.Items {
			if itemState.Status != gitsync.StatusSynced {
				names = append(names, name)
			}
		}
		slices.Sort(names)

		for _, name := range names {
			itemState := status.Items[name]
			modifiedAt := "-"
			if itemState.ModifiedAt != nil {
				modifiedAt = itemState.ModifiedAt.Format("2006-01-02 15:04:05")
			}
			_, _ = fmt.Fprintf(w, "  %s\t%s\t%s\n", name, itemState.Status, modifiedAt)
		}
		_ = w.Flush()
	}
	printNewFilesLeftOut(status.NewFiles)

	return nil
}

// printNewFilesLeftOut prints the new files of the DAG directory that the
// status leaves out, and what brings them in.
func printNewFilesLeftOut(files *gitsync.NewFiles) {
	if files == nil {
		return
	}
	fmt.Printf("\nNew files not listed:\n")
	switch files.Limit {
	case gitsync.NewFilesLimitFiles, gitsync.NewFilesLimitFolders:
		fmt.Printf("  The look for new files stopped at too many %s: add the folders that do not belong in Git to .gitignore\n", files.Limit)
	}
	for _, group := range files.SameName {
		fmt.Printf("  Same name, so a pull would fail; rename one: %s\n", strings.Join(group, ", "))
	}
	if len(files.Unreadable) > 0 {
		fmt.Printf("  Cannot be read: %s\n", strings.Join(files.Unreadable, ", "))
	}
}

// syncPull pulls changes from the remote repository.
func syncPull() *cobra.Command {
	return NewCommand(
		&cobra.Command{
			Use:   "pull",
			Short: "Pull changes from remote",
			Long: `Pull changes from the remote Git repository.

This command applies remote workflows, Wiki content, calendars, and supporting files locally.

Example:
  dagu sync pull`,
			Args: cobra.NoArgs,
		},
		nil,
		runSyncPull,
	)
}

func runSyncPull(ctx *Context, _ []string) error {
	syncSvc, err := newSyncService(ctx)
	if err != nil {
		return err
	}

	fmt.Println("Pulling changes from remote...")

	result, err := syncSvc.Pull(ctx)
	if err != nil {
		return fmt.Errorf("failed to pull: %w", err)
	}

	if result.Success {
		fmt.Println("Pull completed successfully")
		if len(result.Synced) > 0 {
			fmt.Printf("  Synced: %d sync items\n", len(result.Synced))
		}
		if len(result.Deleted) > 0 {
			fmt.Printf("  Deleted: %d sync items\n", len(result.Deleted))
		}
		if len(result.Modified) > 0 {
			fmt.Printf("  Modified: %d sync items (local changes preserved)\n", len(result.Modified))
		}
		if len(result.Conflicts) > 0 {
			fmt.Printf("  Conflicts: %d sync items (require resolution)\n", len(result.Conflicts))
		}
		if result.InventoriesUpdated {
			fmt.Println("  Node inventories updated")
		}
		if len(result.Suspended) > 0 {
			fmt.Printf("  Suspended, as renames of a suspended DAG: %s\n", strings.Join(result.Suspended, ", "))
		}
		if len(result.NotSuspended) > 0 {
			fmt.Printf("  Not suspended, since another DAG has the new name of a suspended DAG: %s\n", strings.Join(result.NotSuspended, ", "))
		}
		for _, webhook := range result.LeftWebhooks {
			fmt.Printf("  Note: %s\n", webhook)
		}
	} else {
		fmt.Printf("Pull completed with issues: %s\n", result.Message)
	}

	if len(result.Errors) > 0 {
		fmt.Println("\nErrors:")
		for _, e := range result.Errors {
			fmt.Printf("  - %s: %s\n", e.ItemID, e.Message)
		}
	}

	return nil
}

// syncPublish publishes local changes to the remote repository.
func syncPublish() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "publish [item-id]",
		Short: "Publish changes to remote",
		Long: `Publish local changes to the remote Git repository.

When a sync item ID is provided, only that item's changes are published.
With --all, all modified and new sync items are published. A new item is
any file in the DAG directory that Git does not have and no .gitignore
ignores, also one that was there before an upgrade. Run "dagu sync status"
to see them, and add what does not belong in Git to .gitignore first.

Examples:
  dagu sync publish my_dag -m "Updated schedule"
  dagu sync publish --all -m "Batch update"`,
		Args: cobra.MaximumNArgs(1),
	}

	cmd.Flags().StringP("message", "m", "", "Commit message")
	cmd.Flags().Bool("all", false, "Publish all modified and new sync items")
	cmd.Flags().BoolP("force", "f", false, "Force publish even with conflicts")

	return NewCommand(cmd, nil, runSyncPublish)
}

func runSyncPublish(ctx *Context, args []string) error {
	syncSvc, err := newSyncService(ctx)
	if err != nil {
		return err
	}

	message, _ := ctx.Command.Flags().GetString("message")
	publishAll, _ := ctx.Command.Flags().GetBool("all")
	force, _ := ctx.Command.Flags().GetBool("force")

	if len(args) == 0 && !publishAll {
		return fmt.Errorf("either provide a sync item ID or use --all")
	}

	if len(args) > 0 && publishAll {
		return fmt.Errorf("cannot specify both a sync item ID and --all")
	}

	var result *gitsync.SyncResult

	if publishAll {
		status, statusErr := readSyncStatus(ctx, syncSvc)
		if statusErr != nil {
			return statusErr
		}
		var itemIDs []string
		for id, itemState := range status.Items {
			if itemState.Status == gitsync.StatusModified || itemState.Status == gitsync.StatusUntracked {
				itemIDs = append(itemIDs, id)
			}
		}
		slices.Sort(itemIDs)
		if len(itemIDs) == 0 {
			fmt.Println("No modified or untracked sync items to publish")
			printNewFilesLeftOut(status.NewFiles)
			return nil
		}
		fmt.Printf("Publishing %d sync items:\n", len(itemIDs))
		for _, id := range itemIDs {
			fmt.Printf("  %s (%s)\n", id, status.Items[id].Status)
		}
		printNewFilesLeftOut(status.NewFiles)
		result, err = syncSvc.PublishAll(ctx, message, itemIDs, nil)
	} else {
		fmt.Printf("Publishing sync item: %s...\n", args[0])
		result, err = syncSvc.Publish(ctx, args[0], message, force)
	}

	if err != nil {
		if gitsync.IsConflict(err) {
			fmt.Println("Conflict detected!")
			fmt.Println("The sync item has been modified on the remote since your last sync.")
			fmt.Println("Use --force to overwrite remote changes, or pull first to resolve.")
			return err
		}
		return fmt.Errorf("failed to publish: %w", err)
	}

	if result.Success {
		fmt.Println("Publish completed successfully")
		if len(result.Synced) > 0 {
			fmt.Printf("  Published: %d sync items\n", len(result.Synced))
		}
	} else {
		fmt.Printf("Publish completed with issues: %s\n", result.Message)
	}

	if len(result.Errors) > 0 {
		fmt.Println("\nErrors:")
		for _, e := range result.Errors {
			fmt.Printf("  - %s: %s\n", e.ItemID, e.Message)
		}
	}

	return nil
}

// syncDiscard discards local changes for a sync item.
func syncDiscard() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "discard <item-id>",
		Short: "Discard local changes",
		Long: `Discard local changes for a sync item and restore the remote version.

This command reverts local modifications to a sync item, restoring it to
the version from the remote repository.

WARNING: This will permanently discard your local changes!

Example:
  dagu sync discard my_dag
  dagu sync discard my_dag --yes`,
		Args: cobra.ExactArgs(1),
	}

	cmd.Flags().BoolP("yes", "y", false, "Skip confirmation prompt")

	return NewCommand(cmd, nil, runSyncDiscard)
}

func runSyncDiscard(ctx *Context, args []string) error {
	syncSvc, err := newSyncService(ctx)
	if err != nil {
		return err
	}

	itemID := args[0]
	skipConfirm, _ := ctx.Command.Flags().GetBool("yes")

	fmt.Printf("Discarding local changes for sync item: %s\n", itemID)
	fmt.Println("WARNING: This will permanently discard your local changes!")

	if !skipConfirm && !confirmAction("Are you sure?") {
		fmt.Println("Aborted")
		return nil
	}

	if err := syncSvc.Discard(ctx, itemID); err != nil {
		if gitsync.IsDAGNotFound(err) {
			return fmt.Errorf("sync item not found: %s", itemID)
		}
		return fmt.Errorf("failed to discard changes: %w", err)
	}

	fmt.Println("Changes discarded successfully")
	return nil
}

// syncForget removes state entries for missing, untracked, or conflicting sync items.
func syncForget() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "forget <item-id> [item-id...]",
		Short: "Forget sync item state",
		Long: `Remove state entries for missing, untracked, or conflicting sync items.

This command removes sync items from the sync state without deleting them from the
remote repository. Only missing, untracked, and conflicting sync items can be forgotten.

Example:
  dagu sync forget my_dag
  dagu sync forget my_dag other_dag --yes`,
		Args: cobra.MinimumNArgs(1),
	}

	cmd.Flags().BoolP("yes", "y", false, "Skip confirmation prompt")

	return NewCommand(cmd, nil, runSyncForget)
}

func runSyncForget(ctx *Context, args []string) error {
	syncSvc, err := newSyncService(ctx)
	if err != nil {
		return err
	}

	skipConfirm, _ := ctx.Command.Flags().GetBool("yes")

	fmt.Printf("Forgetting %d sync item(s): %s\n", len(args), strings.Join(args, ", "))

	if !skipConfirm && !confirmAction("Are you sure?") {
		fmt.Println("Aborted")
		return nil
	}

	forgotten, err := syncSvc.Forget(ctx, args)
	if err != nil {
		return fmt.Errorf("failed to forget: %w", err)
	}

	fmt.Printf("Forgotten %d sync item(s)\n", len(forgotten))
	return nil
}

// syncCleanup removes all missing sync items from state.
func syncCleanup() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "cleanup",
		Short: "Cleanup missing sync items",
		Long: `Remove all missing entries from the sync state.

This command removes all sync items with "missing" status from the sync state.
These are sync items that were previously tracked but whose files have been deleted.

Example:
  dagu sync cleanup
  dagu sync cleanup --yes
  dagu sync cleanup --dry-run`,
		Args: cobra.NoArgs,
	}

	cmd.Flags().BoolP("yes", "y", false, "Skip confirmation prompt")
	cmd.Flags().Bool("dry-run", false, "Show what would be cleaned up without making changes")

	return NewCommand(cmd, nil, runSyncCleanup)
}

func runSyncCleanup(ctx *Context, _ []string) error {
	syncSvc, err := newSyncService(ctx)
	if err != nil {
		return err
	}

	dryRun, _ := ctx.Command.Flags().GetBool("dry-run")
	skipConfirm, _ := ctx.Command.Flags().GetBool("yes")

	if dryRun {
		// Get status to show what would be cleaned up
		items, err := syncStatusItems(ctx, syncSvc)
		if err != nil {
			return err
		}

		missing := settledMissingItems(items)
		if len(missing) == 0 {
			fmt.Println("No missing sync items to clean up")
			return nil
		}

		fmt.Printf("Would clean up %d missing sync item(s):\n", len(missing))
		for _, id := range missing {
			fmt.Printf("  - %s\n", id)
		}
		return nil
	}

	fmt.Println("This will remove all missing sync items from sync state.")
	if !skipConfirm && !confirmAction("Are you sure?") {
		fmt.Println("Aborted")
		return nil
	}

	forgotten, err := syncSvc.Cleanup(ctx)
	if err != nil {
		return fmt.Errorf("failed to cleanup: %w", err)
	}

	if len(forgotten) == 0 {
		fmt.Println("No missing sync items to clean up")
	} else {
		fmt.Printf("Cleaned up %d missing sync item(s)\n", len(forgotten))
		for _, id := range forgotten {
			fmt.Printf("  - %s\n", id)
		}
	}
	return nil
}

// syncDelete deletes sync items from remote, local disk, and state.
func syncDelete() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "delete <item-id>",
		Short: "Delete a sync item from remote",
		Long: `Delete a sync item from the remote repository, local disk, and sync state.

This command performs a git rm + commit + push to remove the sync item from remote.
Untracked sync items cannot be deleted (use 'forget' instead).
Modified sync items require --force.

Use --all-missing to delete all missing sync items at once.

Examples:
  dagu sync delete my_dag -m "Remove old workflow"
  dagu sync delete my_dag --force -y
  dagu sync delete --all-missing -m "Clean up deleted items"
  dagu sync delete --all-missing --dry-run`,
		Args: cobra.MaximumNArgs(1),
	}

	cmd.Flags().BoolP("yes", "y", false, "Skip confirmation prompt")
	cmd.Flags().StringP("message", "m", "", "Commit message")
	cmd.Flags().Bool("force", false, "Force delete even with local modifications")
	cmd.Flags().Bool("all-missing", false, "Delete all missing sync items")
	cmd.Flags().Bool("dry-run", false, "Show what would be deleted without making changes")

	return NewCommand(cmd, nil, runSyncDelete)
}

func runSyncDelete(ctx *Context, args []string) error {
	syncSvc, err := newSyncService(ctx)
	if err != nil {
		return err
	}

	allMissing, _ := ctx.Command.Flags().GetBool("all-missing")
	dryRun, _ := ctx.Command.Flags().GetBool("dry-run")
	message, _ := ctx.Command.Flags().GetString("message")
	force, _ := ctx.Command.Flags().GetBool("force")
	skipConfirm, _ := ctx.Command.Flags().GetBool("yes")

	if allMissing {
		if len(args) > 0 {
			return fmt.Errorf("cannot specify both a sync item ID and --all-missing")
		}

		if dryRun {
			items, err := syncStatusItems(ctx, syncSvc)
			if err != nil {
				return err
			}
			missing := settledMissingItems(items)
			if len(missing) == 0 {
				fmt.Println("No missing sync items to delete")
				return nil
			}
			fmt.Printf("Would delete %d missing sync item(s) from remote:\n", len(missing))
			for _, id := range missing {
				fmt.Printf("  - %s\n", id)
			}
			return nil
		}

		fmt.Println("This will delete all missing sync items from the remote repository.")
		if !skipConfirm && !confirmAction("Are you sure?") {
			fmt.Println("Aborted")
			return nil
		}

		deleted, err := syncSvc.DeleteAllMissing(ctx, message)
		if err != nil {
			return fmt.Errorf("failed to delete missing sync items: %w", err)
		}
		if len(deleted) == 0 {
			fmt.Println("No missing sync items to delete")
		} else {
			fmt.Printf("Deleted %d missing sync item(s) from remote\n", len(deleted))
			for _, id := range deleted {
				fmt.Printf("  - %s\n", id)
			}
		}
		return nil
	}

	if len(args) == 0 {
		return fmt.Errorf("provide a sync item ID or use --all-missing")
	}

	itemID := args[0]

	if dryRun {
		fmt.Printf("Would delete:\n")
		fmt.Printf("  - %s\n", itemID)
		return nil
	}

	fmt.Printf("Deleting sync item: %s\n", itemID)
	fmt.Println("WARNING: This will delete the sync item from the remote repository!")

	if !skipConfirm && !confirmAction("Are you sure?") {
		fmt.Println("Aborted")
		return nil
	}

	if err := syncSvc.Delete(ctx, itemID, message, force); err != nil {
		return fmt.Errorf("failed to delete: %w", err)
	}

	fmt.Println("Sync item deleted successfully")
	return nil
}

// syncMove atomically renames a sync item across local, remote, and state.
func syncMove() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "mv <old-id> <new-id>",
		Short: "Move/rename a sync item",
		Long: `Atomically rename a sync item across local filesystem, remote repository, and sync state.

Supports two modes:
  - Preemptive: source file exists on disk → reads it, writes to new location,
    stages removal+addition in repo, commits and pushes.
  - Retroactive: source is missing but new file already exists at destination →
    reads new file, stages old removal + new addition, commits and pushes.

Examples:
  dagu sync mv old_dag new_dag -m "Rename workflow"
  dagu sync mv old_dag new_dag --force -y`,
		Args: cobra.ExactArgs(2),
	}

	cmd.Flags().BoolP("yes", "y", false, "Skip confirmation prompt")
	cmd.Flags().StringP("message", "m", "", "Commit message")
	cmd.Flags().Bool("force", false, "Force move even with conflicts")
	cmd.Flags().Bool("dry-run", false, "Show what would be moved without making changes")

	return NewCommand(cmd, nil, runSyncMove)
}

func runSyncMove(ctx *Context, args []string) error {
	syncSvc, err := newSyncService(ctx)
	if err != nil {
		return err
	}

	oldID := args[0]
	newID := args[1]
	message, _ := ctx.Command.Flags().GetString("message")
	force, _ := ctx.Command.Flags().GetBool("force")
	dryRun, _ := ctx.Command.Flags().GetBool("dry-run")
	skipConfirm, _ := ctx.Command.Flags().GetBool("yes")

	if dryRun {
		items, err := syncStatusItems(ctx, syncSvc)
		if err != nil {
			return err
		}
		oldState, exists := items[oldID]
		if !exists {
			return fmt.Errorf("sync item not found: %s", oldID)
		}
		mode := "preemptive"
		if oldState.Status == gitsync.StatusMissing {
			mode = "retroactive"
		}
		fmt.Printf("Would move:\n")
		fmt.Printf("  - %s → %s (%s, currently %s)\n", oldID, newID, mode, oldState.Status)
		if !force && inSyncConflict(oldState) {
			fmt.Println("\nNote: source has conflict status; use --force to allow move")
		}
		return nil
	}

	fmt.Printf("Moving %s → %s\n", oldID, newID)

	if !skipConfirm && !confirmAction("Are you sure?") {
		fmt.Println("Aborted")
		return nil
	}

	result, err := syncSvc.Move(ctx, oldID, newID, message, force)
	if err != nil {
		return fmt.Errorf("failed to move: %w", err)
	}

	fmt.Println(result.Message)
	return nil
}

// namespaceSyncExclusions returns the paths that git_sync, whose settings are
// global, leaves out by the git sync settings each namespace has stored.
func namespaceSyncExclusions(ctx *Context, global *gitsync.Config) ([]string, error) {
	namespaces, err := namespaceregistry.New(ctx.Config.Paths.DataDir).List(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the namespace registry: %w", err)
	}
	var syncs []*gitsync.Config
	for _, p := range namespaces {
		// A namespace marked deleting keeps its path out until it is gone.
		if strings.EqualFold(p.Name, namespace.DefaultName) {
			continue
		}
		settings, err := file.NewNamespaceSettings(ctx.Config, ctx.serverStores, p.Name)
		if err != nil {
			return nil, err
		}
		store, err := settings.GitSyncStore()
		if err != nil {
			return nil, err
		}
		// Settings whose credentials do not decrypt still name the
		// namespace's repository and path.
		namespaceSync, err := store.Get(ctx)
		if err != nil && namespaceSync == nil {
			return nil, fmt.Errorf("namespace %q: %w", p.Name, err)
		}
		// A delete removes the settings before the registry entry, so a
		// deleting namespace without them may still own files.
		if p.Deleting && namespaceSync == nil {
			return nil, fmt.Errorf("namespace %q is being deleted; run the command again once the delete has ended", p.Name)
		}
		syncs = append(syncs, namespaceSync)
	}
	return gitsync.ExcludedPaths(ctx.Config, global, syncs), nil
}

// gitSyncSettings returns git_sync's settings: those of config.yaml, or
// those the default namespace keeps when config.yaml does not set them.
func gitSyncSettings(ctx *Context) (*gitsync.Config, error) {
	if ctx.Config.GitSync.IsSet() {
		return gitsync.NewConfigFromGlobal(ctx.Config.GitSync), nil
	}
	settings, err := file.NewNamespaceSettings(ctx.Config, ctx.serverStores, namespace.DefaultName)
	if err != nil {
		return nil, err
	}
	store, err := settings.GitSyncStore()
	if err != nil {
		return nil, fmt.Errorf("read the git sync settings of the default namespace: %w", err)
	}
	stored, err := store.Get(ctx)
	if stored == nil {
		if err != nil {
			return nil, fmt.Errorf("read the git sync settings of the default namespace: %w", err)
		}
		return &gitsync.Config{}, nil
	}
	if err != nil {
		// The settings stand without the credentials, as on the server; a
		// command that needs them fails at the repository.
		logger.Warn(ctx, "Failed to decrypt the git sync credentials of the default namespace; an admin sets them again in its git sync settings",
			tag.Error(err))
	}
	return stored, nil
}

// syncConnectionTokens returns the tokens of the default namespace's GitHub
// connections, which Dagu Cloud hands out with the server's license. It
// fails while experimental_connections is off, as the server's sync does.
func syncConnectionTokens(ctx *Context) (gitsync.TokenSource, error) {
	if !ctx.Config.ConnectionsEnabled {
		return nil, connection.ErrDisabled
	}
	conns, err := ctx.serverStores.ConnectionStore()
	if err != nil {
		return nil, fmt.Errorf("read the connections of the default namespace: %w", err)
	}
	cloud, err := cloudconn.ForServer(ctx.serverStores.LicenseStore(ctx), ctx.Config.License.CloudURL)
	if err != nil {
		return nil, err
	}
	tokens, err := broker.New(broker.Config{
		Store:          conns,
		Locks:          ctx.serverStores.ConnectionLocks(),
		OnStatusChange: ctx.connectionStatusRecorder(eventstore.SourceServiceCLI).Record,
		Cloud:          cloud,
	})
	if err != nil {
		return nil, err
	}
	return gitsync.ConnectionTokens(conns, tokens, namespace.DefaultName), nil
}

// newSyncService creates a new GitSync service from the context configuration.
// It serves the default namespace only, and refuses a command that addresses
// another one.
func newSyncService(ctx *Context) (gitsync.Service, error) {
	if !strings.EqualFold(ctx.namespace.Name, namespace.DefaultName) {
		return nil, fmt.Errorf("dagu sync works on the default namespace only, and this command addresses %q: use that namespace's Git sync page, or pass --%s %s",
			ctx.namespace.Name, namespaceFlag.name, namespace.DefaultName)
	}
	syncCfg, err := gitSyncSettings(ctx)
	if err != nil {
		return nil, err
	}
	if !syncCfg.Enabled {
		if !syncCfg.FromConfigFile {
			return nil, errors.New("git sync is off for the default namespace: set it up on its Git sync page, or in git_sync of config.yaml")
		}
		return nil, fmt.Errorf("git sync is not enabled, set gitSync.enabled=true in your config")
	}
	opts := []gitsync.ServiceOption{
		gitsync.WithA2ADir(ctx.Config.Paths.A2ADir),
		// The locks of DAG files are the same in every namespace's store.
		gitsync.WithDAGFileLocks(ctx.Persistence.DAGRepository.WithFileLocks),
		gitsync.WithDAGData(ctx.Persistence.DAGRepository),
	}
	if syncCfg.InventoryPath != "" {
		settings, err := file.NewNamespaceSettings(ctx.Config, ctx.serverStores, namespace.DefaultName)
		if err != nil {
			return nil, err
		}
		inventories, err := settings.InventoryStore()
		if err != nil {
			return nil, err
		}
		opts = append(opts, gitsync.WithInventories(inventories))
	}
	if syncCfg.Auth.Type == gitsync.AuthTypeConnection {
		tokens, err := syncConnectionTokens(ctx)
		if err != nil {
			return nil, err
		}
		opts = append(opts, gitsync.WithTokenSource(tokens))
	}
	excluded, err := namespaceSyncExclusions(ctx, syncCfg)
	if err != nil {
		return nil, err
	}
	opts = append(opts, gitsync.WithExcludedPaths(func(*gitsync.Config) ([]string, error) { return excluded, nil }))
	return gitsync.NewService(syncCfg, ctx.Config.Paths.DAGsDir, ctx.Config.Paths.WikiDir, ctx.Config.Paths.CalendarsDir, ctx.Config.Paths.DataDir, opts...), nil
}

// syncStatusItems returns the items of the sync status, as readSyncStatus
// reads it.
func syncStatusItems(ctx *Context, syncSvc gitsync.Service) (map[string]*gitsync.SyncItemState, error) {
	status, err := readSyncStatus(ctx, syncSvc)
	if err != nil {
		return nil, err
	}
	return status.Items, nil
}

// readSyncStatus returns the sync status. A status that could not be read
// has nil items and its cause in LastError; one that was read has non-nil
// items, even with none tracked, and its LastError may be that of an earlier
// sync.
func readSyncStatus(ctx *Context, syncSvc gitsync.Service) (*gitsync.OverallStatus, error) {
	status, err := syncSvc.GetStatus(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get sync status: %w", err)
	}
	if status.Items == nil && status.LastError != nil {
		return nil, fmt.Errorf("failed to get sync status: %s", *status.LastError)
	}
	return status, nil
}

// inSyncConflict reports whether itemState is a conflict, also one whose
// file was deleted here, which keeps the status missing.
func inSyncConflict(itemState *gitsync.SyncItemState) bool {
	return itemState.Status == gitsync.StatusConflict ||
		(itemState.Status == gitsync.StatusMissing && itemState.PreviousStatus == string(gitsync.StatusConflict))
}

// settledMissingItems returns the sorted IDs of the missing items that a
// cleanup or a delete of every missing item takes. A deletion in conflict
// waits for a decision of its own.
func settledMissingItems(items map[string]*gitsync.SyncItemState) []string {
	var ids []string
	for id, itemState := range items {
		if itemState.Status == gitsync.StatusMissing && !inSyncConflict(itemState) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}
