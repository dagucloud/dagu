// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v3/internal/runtime/sandboxstep"
	"github.com/dagucloud/dagu/v3/internal/sandbox"
	"github.com/dagucloud/dagu/v3/internal/sandbox/storage"
)

var (
	sandboxCacheJSONFlag = commandLineFlag{
		name:   "json",
		usage:  "Print the images and agent CLIs as JSON",
		isBool: true,
	}
	sandboxCacheUnusedFlag = commandLineFlag{
		name:   "unused",
		usage:  "Delete each image that no sandbox needs and each agent CLI that no step or shell uses",
		isBool: true,
	}
)

// cacheIDDigits is how many digits of the digest of an item of the cache ls
// shows as its ID.
const cacheIDDigits = 12

// sandboxCacheCommand returns the command group that lists and deletes the
// images and agent CLIs that this host keeps for its sandboxes (Spec 117,
// "Commands"). They belong to the host, so its commands take no namespace.
func sandboxCacheCommand() *cobra.Command {
	cmd := newCommandGroup(&cobra.Command{
		Use:   "cache",
		Short: "List and delete the images and agent CLIs that this host keeps for sandboxes",
		Long: `List and delete the images and agent CLIs that Dagu downloaded on this host for
its sandboxes. They belong to the host, not to a namespace. Dagu downloads one
again when a sandbox needs it, and a tag can then give a newer image.`,
	})
	for _, sub := range []*cobra.Command{sandboxCacheLsCommand(), sandboxCacheRmCommand()} {
		// The help leaves out --namespace, which checkNamespaceFlag refuses.
		_ = sub.Flags().MarkHidden(namespaceFlag.name)
		cmd.AddCommand(sub)
	}
	return cmd
}

// actsOnSandboxCache reports whether commandName names a command of the
// cache of sandboxes, which takes no --namespace.
func actsOnSandboxCache(commandName string) bool {
	return strings.HasPrefix(commandName, "sandbox cache ")
}

func sandboxCacheLsCommand() *cobra.Command {
	return NewCommand(&cobra.Command{
		Use:   "ls",
		Short: "List the images and agent CLIs of this host",
		Long: `List the images and agent CLIs that Dagu keeps on this host for sandboxes, with
the start of the ID of each, its kind, names, size, and last use, and the
sandboxes that need an image. An agent CLI without a version came with another
release of Dagu.

--json prints a list, empty when there is none, with the whole IDs.`,
		Args: cobra.NoArgs,
	}, []commandLineFlag{sandboxCacheJSONFlag}, runSandboxCacheLs)
}

func runSandboxCacheLs(ctx *Context, _ []string) error {
	asJSON, err := ctx.Command.Flags().GetBool(sandboxCacheJSONFlag.name)
	if err != nil {
		return err
	}
	items, err := storage.ListCache(ctx, sandboxstep.HostOf(ctx.Config))
	if err != nil {
		return err
	}
	out := ctx.Command.OutOrStdout()
	if asJSON {
		return writeCacheJSON(out, items)
	}
	if len(items) == 0 {
		if ctx.Quiet {
			return nil
		}
		_, err := fmt.Fprintln(out, "No images or agent CLIs")
		return err
	}
	exists, err := namespaceIDs(ctx, namespaceregistry.New(ctx.Config.Paths.DataDir))
	if err != nil {
		return err
	}
	return writeCacheTable(out, items, exists)
}

// writeCacheJSON writes items as a list, with the fields of the REST API.
func writeCacheJSON(out io.Writer, items []storage.CacheItem) error {
	type need struct {
		Namespace string `json:"namespace"`
		// Name is left out for the sandbox of a run or of a sign-in.
		Name string `json:"name,omitempty"`
	}
	type item struct {
		ID       string   `json:"id"`
		Kind     string   `json:"kind"`
		Names    []string `json:"names"`
		Size     int64    `json:"size"`
		LastUsed string   `json:"lastUsed"`
		NeededBy []need   `json:"neededBy"`
	}
	list := make([]item, 0, len(items))
	for _, it := range items {
		entry := item{
			ID:       it.ID,
			Kind:     string(it.Kind),
			Names:    append([]string{}, it.Names...),
			Size:     it.Size,
			LastUsed: it.LastUsed.UTC().Format(time.RFC3339),
			NeededBy: make([]need, 0, len(it.NeededBy)),
		}
		for _, n := range it.NeededBy {
			entry.NeededBy = append(entry.NeededBy, need{Namespace: n.Namespace.Name, Name: n.Name})
		}
		list = append(list, entry)
	}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(list)
}

// writeCacheTable writes items as a table. The column NEEDED BY names the
// named sandboxes as the other commands of sandboxes take them, with the ID
// of a namespace that exists no longer, of those whose IDs exist holds.
func writeCacheTable(out io.Writer, items []storage.CacheItem, exists map[string]bool) error {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(w, "ID\tKIND\tNAMES\tSIZE\tLAST USED\tNEEDED BY"); err != nil {
		return err
	}
	for _, it := range items {
		names, needs := "-", "-"
		if len(it.Names) > 0 {
			names = strings.Join(it.Names, ", ")
		}
		if len(it.NeededBy) > 0 {
			needs = neededByLabel(it.NeededBy, exists)
		}
		row := strings.Join([]string{shortCacheID(it.ID), cacheKindLabel(it.Kind), names,
			sandbox.FormatSize(it.Size), it.LastUsed.Local().Format(time.DateTime), needs}, "\t")
		if _, err := fmt.Fprintln(w, row); err != nil {
			return err
		}
	}
	return w.Flush()
}

// neededByLabel names the sandboxes of needs: each named one, and the
// number of those of runs and sign-ins.
func neededByLabel(needs []storage.CacheNeed, exists map[string]bool) string {
	var labels []string
	runs := 0
	for _, n := range needs {
		if n.Name == "" {
			runs++
			continue
		}
		labels = append(labels, sandboxLabel(n.Namespace, deletedNamespace(n.Namespace, exists), n.Name))
	}
	switch runs {
	case 0:
	case 1:
		labels = append(labels, "1 run or sign-in")
	default:
		labels = append(labels, fmt.Sprintf("%d runs or sign-ins", runs))
	}
	return strings.Join(labels, ", ")
}

func sandboxCacheRmCommand() *cobra.Command {
	return NewCommand(&cobra.Command{
		Use:   "rm <id>...",
		Short: "Delete images and agent CLIs that nothing needs",
		Long: `Delete the images and agent CLIs of the IDs, or with --unused each that nothing
needs, and print the space freed. An ID can be the start that ls shows, or any
start that no other ID has. --unused also removes what downloads and deletions
that were stopped before they finished left on the disk.

An image that a sandbox needs is never deleted, also while the sandbox is
stopped, nor is an agent CLI that a step or a shell uses. Dagu downloads a
deleted one again when a sandbox needs it, and a tag can then give a newer
image.

One that cannot be deleted keeps none of the others from going. The command
then prints why, and exits with 1.`,
		Args: sandboxCacheRmArgs,
	}, []commandLineFlag{sandboxCacheUnusedFlag}, runSandboxCacheRm)
}

// sandboxCacheRmArgs requires IDs, or --unused without one.
func sandboxCacheRmArgs(cmd *cobra.Command, args []string) error {
	unused, err := cmd.Flags().GetBool(sandboxCacheUnusedFlag.name)
	switch {
	case err != nil:
		return err
	case unused && len(args) > 0:
		return errors.New("--unused takes no ID")
	case !unused && len(args) == 0:
		return errors.New("requires an ID, or --unused")
	}
	return nil
}

func runSandboxCacheRm(ctx *Context, args []string) error {
	unused, err := ctx.Command.Flags().GetBool(sandboxCacheUnusedFlag.name)
	if err != nil {
		return err
	}
	host := sandboxstep.HostOf(ctx.Config)
	out := ctx.Command.OutOrStdout()
	if unused {
		deleted, err := storage.DeleteUnusedCache(ctx, host)
		if len(deleted) == 0 && err == nil {
			_, err := fmt.Fprintln(out, "No image or agent CLI is unused.")
			return err
		}
		for _, it := range deleted {
			if err := writeDeleted(out, it); err != nil {
				return err
			}
		}
		return errors.Join(writeFreed(out, deleted), err)
	}
	items, err := storage.ListCache(ctx, host)
	if err != nil {
		return err
	}
	var deleted []storage.CacheItem
	var errs []error
	for _, start := range args {
		it, err := deleteCacheItem(ctx, host, items, start)
		if err != nil {
			// Each failure is told at once, among the deletions.
			_, _ = fmt.Fprintf(ctx.Command.ErrOrStderr(), "Error: %s\n", err)
			errs = append(errs, err)
			continue
		}
		if err := writeDeleted(out, it); err != nil {
			return err
		}
		deleted = append(deleted, it)
	}
	if err := writeFreed(out, deleted); err != nil {
		return err
	}
	if len(errs) == 0 {
		return nil
	}
	ctx.Command.SilenceErrors = true
	return errors.Join(errs...)
}

// deleteCacheItem deletes the item of items whose ID starts with start
// from the cache of host, and returns it.
func deleteCacheItem(ctx context.Context, host storage.Host, items []storage.CacheItem, start string) (storage.CacheItem, error) {
	it, err := findCacheItem(items, start)
	if err != nil {
		return storage.CacheItem{}, err
	}
	deleted, err := storage.DeleteCache(ctx, host, it.ID)
	if err != nil {
		return storage.CacheItem{}, fmt.Errorf("delete %s: %w", cacheLabel(it), err)
	}
	return deleted, nil
}

// writeDeleted writes that it was deleted.
func writeDeleted(out io.Writer, it storage.CacheItem) error {
	_, err := fmt.Fprintf(out, "Deleted %s.\n", cacheLabel(it))
	return err
}

// writeFreed writes the space that the items of deleted took, if any.
func writeFreed(out io.Writer, deleted []storage.CacheItem) error {
	if len(deleted) == 0 {
		return nil
	}
	var freed int64
	for _, it := range deleted {
		freed += it.Size
	}
	_, err := fmt.Fprintf(out, "Freed %s.\n", sandbox.FormatSize(freed))
	return err
}

// findCacheItem returns the item of items whose ID, or whose digits, start
// with start, which may be no other.
func findCacheItem(items []storage.CacheItem, start string) (storage.CacheItem, error) {
	var found []storage.CacheItem
	for _, it := range items {
		_, digits, _ := strings.Cut(it.ID, ":")
		if start != "" && (strings.HasPrefix(it.ID, start) || strings.HasPrefix(digits, start)) {
			found = append(found, it)
		}
	}
	switch len(found) {
	case 0:
		return storage.CacheItem{}, fmt.Errorf("no image or agent CLI has an ID that starts with %s", start)
	case 1:
		return found[0], nil
	}
	labels := make([]string, len(found))
	for i, it := range found {
		labels[i] = cacheLabel(it)
	}
	return storage.CacheItem{}, fmt.Errorf("more than one ID starts with %s: %s", start, strings.Join(labels, ", "))
}

// cacheLabel names it by its kind, its names, and the start of its ID.
func cacheLabel(it storage.CacheItem) string {
	label := cacheKindLabel(it.Kind) + " "
	if len(it.Names) == 0 {
		return label + shortCacheID(it.ID)
	}
	return label + strings.Join(it.Names, ", ") + " (" + shortCacheID(it.ID) + ")"
}

// cacheKindLabel names the kind of an item of the cache.
func cacheKindLabel(kind storage.CacheKind) string {
	if kind == storage.CacheCLI {
		return "agent CLI"
	}
	return string(kind)
}

// shortCacheID returns the start of id that ls shows.
func shortCacheID(id string) string {
	_, digits, _ := strings.Cut(id, ":")
	return digits[:min(len(digits), cacheIDDigits)]
}
