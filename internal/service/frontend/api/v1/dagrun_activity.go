// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/pagination"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

const (
	// activityWindowSteps is how many equal steps a live window is aligned to.
	activityWindowSteps  = 96
	activityDefaultHours = 24
	// activityMaxLiveHours bounds a window that ends now, which live
	// updates recompute on every run status change.
	activityMaxLiveHours = 48
	// activityMaxRange bounds a fixed window read on request.
	activityMaxRange = 7 * 24 * time.Hour
	// activityPageSize is the number of runs on one page.
	activityPageSize = 100
	// activityAttentionLimit bounds the DAGs listed as needing attention.
	activityAttentionLimit = 20
	// activityLiveRunReads bounds the status files read for live runs that
	// started before the window.
	activityLiveRunReads = 50
	// activityActiveLimit bounds the runs listed as in progress.
	activityActiveLimit   = 100
	activityUpcomingLimit = 5
	activityErrorMaxBytes = 200
	// activityQueueLimit bounds the queues listed with work.
	activityQueueLimit = 20
	// activityDiskFullPercent is the data disk usage, in percent, from which
	// the activity warns that runs may soon fail to persist.
	activityDiskFullPercent = 90
)

// activityBlockedReasons maps the worker reasons a queued run records for
// not starting to the reasons the activity reports.
var activityBlockedReasons = map[string]api.DAGRunActivityQueueBlockedReason{
	ir.DAGRunReasonNoMatchingWorker:          api.DAGRunActivityQueueBlockedReasonNoMatchingWorker,
	ir.DAGRunReasonNoAvailableWorker:         api.DAGRunActivityQueueBlockedReasonNoAvailableWorker,
	ir.DAGRunReasonWorkerDispatchUnavailable: api.DAGRunActivityQueueBlockedReasonWorkerDispatchUnavailable,
}

// activityQueueScan bounds the runs read to describe queues: a few queued
// entries per queue, so the budget reaches many queues, and a fixed number of
// running runs. Deeper backlogs and busier queues are reported as lower
// bounds.
var activityQueueScan = queueScan{total: 200, perQueue: 5, running: 200}

// GetDAGRunActivity returns one page of the DAG-runs of a time window.
func (a *API) GetDAGRunActivity(ctx context.Context, request api.GetDAGRunActivityRequestObject) (api.GetDAGRunActivityResponseObject, error) {
	params := request.Params
	query, err := a.newActivityQuery(ctx, activityParams{
		hours:     params.Hours,
		fromDate:  params.FromDate,
		toDate:    params.ToDate,
		labels:    params.Labels,
		workspace: params.Workspace,
		cursor:    params.Cursor,

		excludeServiceDAGRuns: params.ExcludeServiceDAGRuns != nil && *params.ExcludeServiceDAGRuns,
	}, time.Now())
	if err != nil {
		return nil, err
	}
	activity, err := a.dagRunActivity(ctx, query)
	if err != nil {
		return nil, err
	}
	return api.GetDAGRunActivity200JSONResponse(activity), nil
}

// GetDAGRunActivityData returns the first page of a window that ends now for
// SSE. The identifier is the REST query string without fromDate, toDate and
// cursor. While the run events are followed, it reuses the runs it read
// until one is read, for at most runListingMaxAge.
func (a *API) GetDAGRunActivityData(ctx context.Context, queryString string) (any, error) {
	query, err := a.activityQueryFromString(ctx, queryString)
	if err != nil {
		return nil, err
	}
	return a.dagRunActivity(ctx, query)
}

// ValidateDAGRunActivityQuery returns a 400 *Error when GetDAGRunActivityData
// would reject the query string.
func (a *API) ValidateDAGRunActivityQuery(ctx context.Context, queryString string) error {
	_, err := a.activityQueryFromString(ctx, queryString)
	return err
}

func (a *API) activityQueryFromString(ctx context.Context, queryString string) (activityQuery, error) {
	values, err := url.ParseQuery(queryString)
	if err != nil {
		return activityQuery{}, activityBadRequest(fmt.Sprintf("invalid query parameters: %s", err))
	}
	if values.Has("fromDate") || values.Has("toDate") || values.Has("cursor") {
		return activityQuery{}, activityBadRequest("live activity takes hours, not fromDate, toDate or cursor")
	}
	var params activityParams
	if raw := values.Get("hours"); raw != "" {
		hours, convErr := strconv.Atoi(raw)
		if convErr != nil {
			return activityQuery{}, activityBadRequest(fmt.Sprintf("invalid hours: %q", raw))
		}
		params.hours = &hours
	}
	if raw := values.Get("labels"); raw != "" {
		params.labels = &raw
	}
	if raw := values.Get(excludeServiceDAGRunsParam); raw != "" {
		exclude, convErr := strconv.ParseBool(raw)
		if convErr != nil {
			return activityQuery{}, activityBadRequest(fmt.Sprintf("invalid %s: %q", excludeServiceDAGRunsParam, raw))
		}
		params.excludeServiceDAGRuns = exclude
	}
	params.workspace = workspaceParamFromValues(values)
	query, err := a.newActivityQuery(ctx, params, time.Now())
	if err != nil {
		return activityQuery{}, err
	}
	query.live = true
	return query, nil
}

type activityParams struct {
	hours     *int
	fromDate  *int64
	toDate    *int64
	labels    *string
	workspace *api.Workspace
	cursor    *string
	// excludeServiceDAGRuns leaves out the runs of the service DAGs.
	excludeServiceDAGRuns bool
}

// activityQuery is a validated activity window, its filters, and the page
// to read.
type activityQuery struct {
	from            time.Time
	to              time.Time
	labels          []string
	labelFilters    []ir.LabelFilter
	workspaceFilter *workspace.WorkspaceFilter
	cursor          string
	// excludeServiceDAGRuns leaves out the runs of the service DAGs.
	excludeServiceDAGRuns bool
	// excludedDAGs holds the DAGs whose runs a read leaves out.
	excludedDAGs map[string]struct{}
	// live marks the query of a live topic, which reuses the runs it read
	// while no run changed.
	live bool
}

// skips reports whether the query leaves out the runs of a DAG.
func (q activityQuery) skips(name string) bool {
	_, ok := q.excludedDAGs[name]
	return ok
}

func (a *API) newActivityQuery(ctx context.Context, params activityParams, now time.Time) (activityQuery, error) {
	var query activityQuery
	if params.fromDate != nil {
		query.from = time.Unix(*params.fromDate, 0)
		query.to = now
		if params.toDate != nil {
			query.to = time.Unix(*params.toDate, 0)
		}
		span := query.to.Sub(query.from)
		if span <= 0 || span > activityMaxRange {
			return activityQuery{}, activityBadRequest("the window must end after it starts and span at most 7 days")
		}
	} else {
		hours := activityDefaultHours
		if params.hours != nil {
			hours = *params.hours
		}
		if hours < 1 || hours > activityMaxLiveHours {
			return activityQuery{}, activityBadRequest(fmt.Sprintf("hours must be between 1 and %d", activityMaxLiveHours))
		}
		// Aligning to a step keeps the window, and so the payload, unchanged
		// until the next step.
		window := time.Duration(hours) * time.Hour
		step := window / activityWindowSteps
		query.to = now.Truncate(step).Add(step)
		query.from = query.to.Add(-window)
	}
	labels, err := parseCommaSeparatedLabels(params.labels)
	if err != nil {
		return activityQuery{}, err
	}
	labelFilters, err := ir.ParseLabelFilters(labels)
	if err != nil {
		return activityQuery{}, err
	}
	query.labels, query.labelFilters = labels, labelFilters
	if params.cursor != nil {
		query.cursor = *params.cursor
	}
	filter, err := a.workspaceFilterForParams(ctx, params.workspace)
	if err != nil {
		return activityQuery{}, err
	}
	query.workspaceFilter = filter
	query.excludeServiceDAGRuns = params.excludeServiceDAGRuns
	return query, nil
}

func activityBadRequest(message string) *Error {
	return &Error{
		HTTPStatus: http.StatusBadRequest,
		Code:       api.ErrorCodeBadRequest,
		Message:    message,
	}
}

func (a *API) dagRunActivity(ctx context.Context, query activityQuery) (api.DAGRunActivity, error) {
	return withDAGRunReadTimeout(ctx, dagRunReadRequestInfo{
		endpoint: "/dag-run-activity",
	}, func(readCtx context.Context) (api.DAGRunActivity, error) {
		return a.readDAGRunActivity(readCtx, query)
	})
}

func (a *API) readDAGRunActivity(ctx context.Context, query activityQuery) (api.DAGRunActivity, error) {
	excluded := a.excludedDAGNames(ctx, query.excludeServiceDAGRuns)
	query.excludedDAGs = make(map[string]struct{}, len(excluded))
	for _, name := range excluded {
		query.excludedDAGs[name] = struct{}{}
	}
	pageLimit := a.activityPageLimit
	if pageLimit <= 0 {
		pageLimit = activityPageSize
	}
	options := persis.DAGRunListOptions{
		From:            persis.NewUTC(query.from),
		To:              persis.NewUTC(query.to),
		Labels:          query.labels,
		WorkspaceFilter: query.workspaceFilter,
		Limit:           pageLimit,
		Cursor:          query.cursor,
		ExcludeDAGNames: excluded,
	}
	listing, err := reuseRunListing(ctx, a, query.live, "activity", options, func() (activityListing, int, error) {
		listing, err := a.readActivityListing(ctx, options)
		return listing, activityRunsBytes(listing.runs, listing.attention, listing.active), err
	})
	if err != nil {
		return api.DAGRunActivity{}, err
	}

	result := api.DAGRunActivity{
		From:       query.from.Unix(),
		To:         query.to.Unix(),
		Runs:       listing.runs,
		NextCursor: listing.nextCursor,
		Attention:  []api.DAGRunActivityRun{},
		Active:     []api.DAGRunActivityRun{},
		Upcoming:   []api.DAGRunActivityUpcoming{},
		Queues:     []api.DAGRunActivityQueue{},
	}
	if query.cursor != "" {
		return result, nil
	}

	result.Attention = listing.attention
	result.Active = a.activeRuns(ctx, query, listing.active)
	result.Upcoming = a.upcomingRuns(ctx, query)
	result.Queues = a.activityQueues(ctx, query)
	result.DiskUsedPercent = a.activityDiskUsedPercent(ctx)
	return result, nil
}

// activityListing is what an activity reads of the runs, as its response
// shows them: a page of the runs of its window and, for the first page, the
// latest runs that need attention and the runs in progress on the page and
// among the latest runs.
type activityListing struct {
	runs       []api.DAGRunActivityRun
	nextCursor *string
	attention  []api.DAGRunActivityRun
	active     []api.DAGRunActivityRun
}

// readActivityListing reads the runs of an activity that options select.
func (a *API) readActivityListing(ctx context.Context, options persis.DAGRunListOptions) (activityListing, error) {
	page, err := a.dagRunRepository.ListStatusesPage(ctx, options)
	if err != nil {
		if badRequest := dagRunListBadRequest(err); badRequest != nil {
			return activityListing{}, badRequest
		}
		return activityListing{}, fmt.Errorf("error reading dag-run activity: %w", err)
	}
	listing := activityListing{runs: make([]api.DAGRunActivityRun, 0, len(page.Items))}
	for _, status := range page.Items {
		listing.runs = append(listing.runs, toActivityRun(status))
	}
	if page.NextCursor != "" {
		cursor := page.NextCursor
		listing.nextCursor = &cursor
	}
	if options.Cursor != "" {
		return listing, nil
	}

	latest, err := a.dagRunRepository.LatestStatuses(ctx, persis.DAGRunLatestStatusesQuery{
		NotBefore:       options.From,
		Labels:          options.Labels,
		WorkspaceFilter: options.WorkspaceFilter,
		ExcludeDAGNames: options.ExcludeDAGNames,
	})
	if err != nil {
		return activityListing{}, fmt.Errorf("error reading latest dag-runs: %w", err)
	}
	listing.attention = attentionRuns(latest)
	listing.active = make([]api.DAGRunActivityRun, 0)
	seen := make(map[ir.DAGRunRef]struct{})
	for _, status := range page.Items {
		listing.active = appendActiveRun(listing.active, seen, status)
	}
	for _, status := range latest {
		listing.active = appendActiveRun(listing.active, seen, status)
	}
	return listing, nil
}

// activityQueues lists the queues with runs running or waiting that match the
// query's filters, the longest wait first. A queue read failure leaves the
// list empty rather than failing the whole summary.
func (a *API) activityQueues(ctx context.Context, query activityQuery) []api.DAGRunActivityQueue {
	queues := []api.DAGRunActivityQueue{}
	scan := a.activityQueueBounds
	if scan.total == 0 {
		scan = activityQueueScan
	}
	labelFilters := query.labelFilters
	serviceRun := a.serviceDAGRunCheck(ctx, query)
	scan.matches = func(summary api.DAGRunSummary) bool {
		// A service DAG restarts all the time, so its queue would flip
		// between a run and a wait. Its lane shows it instead.
		if serviceRun(summary) {
			return false
		}
		labels := ir.NewLabels(valueOf(summary.Labels))
		return query.workspaceFilter.MatchesLabels(labels) && labels.MatchesFilters(labelFilters)
	}
	queueMap, err := a.collectQueues(ctx, "", scan)
	if err != nil {
		logger.Warn(ctx, "Failed to read queues for activity", tag.Error(err))
		return queues
	}
	for _, info := range queueMap {
		// Only measured work earns a line. A queue the budget did not reach,
		// or whose runs the filters left out, has none.
		if len(info.running) == 0 && info.queuedCount == 0 {
			continue
		}
		item := api.DAGRunActivityQueue{
			Name:    info.name,
			Running: len(info.running),
			Queued:  info.queuedCount,
		}
		if info.maxConcurrency > 0 {
			item.MaxConcurrency = new(info.maxConcurrency)
		}
		if info.queuedCountCapped {
			item.QueuedCapped = new(true)
		}
		if info.runningCapped {
			item.RunningCapped = new(true)
		}
		if !info.nextQueuedAt.IsZero() {
			item.NextQueuedAt = new(info.nextQueuedAt.Unix())
		}
		if reason, ok := activityBlockedReasons[info.workerBlockReason]; ok {
			item.BlockedReason = &reason
		}
		queues = append(queues, item)
	}
	slices.SortFunc(queues, func(left, right api.DAGRunActivityQueue) int {
		// A queue with a waiting run sorts by how long it has waited.
		leftWait, rightWait := left.NextQueuedAt != nil, right.NextQueuedAt != nil
		if leftWait != rightWait {
			if leftWait {
				return -1
			}
			return 1
		}
		return cmp.Or(
			cmp.Compare(valueOf(left.NextQueuedAt), valueOf(right.NextQueuedAt)),
			cmp.Compare(right.Running, left.Running),
			cmp.Compare(left.Name, right.Name),
		)
	})
	return queues[:min(len(queues), activityQueueLimit)]
}

// serviceDAGRunCheck returns a check of whether the query leaves a run out
// as a run of a service DAG. A queue that every namespace shares lists runs of
// other namespaces, each a service DAG's run by the service DAGs of its own
// namespace, which the check reads on first use.
func (a *API) serviceDAGRunCheck(ctx context.Context, query activityQuery) func(api.DAGRunSummary) bool {
	if !query.excludeServiceDAGRuns {
		return func(api.DAGRunSummary) bool { return false }
	}
	own := namespace.DefaultName
	if access, ok := namespaceScopeFrom(ctx); ok {
		own = access.Namespace.Name
	}
	excluded := map[string]map[string]struct{}{own: query.excludedDAGs}
	return func(summary api.DAGRunSummary) bool {
		name := own
		if summary.Namespace != nil {
			name = *summary.Namespace
		}
		dags, ok := excluded[name]
		if !ok {
			dags = a.namespaceServiceDAGs(ctx, name)
			excluded[name] = dags
		}
		_, ok = dags[summary.Name]
		return ok
	}
}

// namespaceServiceDAGs returns the service DAGs of the namespace called name, or
// none when the namespace cannot be read or has saved no DAG listing: building
// one would read every DAG file of another namespace for one activity read.
func (a *API) namespaceServiceDAGs(ctx context.Context, name string) map[string]struct{} {
	access, err := a.namespaceAccessFor(ctx, name)
	if err != nil {
		return nil
	}
	target, ok := a.namespaceAPIs(access.Namespace)
	if !ok {
		return nil
	}
	names, _ := target.dagRepository.SavedServiceDAGNames()
	dags := make(map[string]struct{}, len(names))
	for _, dag := range names {
		dags[dag] = struct{}{}
	}
	return dags
}

// activityDiskUsedPercent returns how full the data directory's disk is when
// it is nearly full and the caller may view system status. Whole percents
// keep the live payload unchanged while usage creeps.
func (a *API) activityDiskUsedPercent(ctx context.Context) *int {
	if a.resourceService == nil || a.requireDeveloperInScope(ctx) != nil {
		return nil
	}
	used, ok := a.resourceService.DiskUsedPercent()
	if !ok || used < activityDiskFullPercent {
		return nil
	}
	return new(int(used))
}

// toActivityRun summarizes a run. A run that has not started reports its
// queue time, or its creation time, as startedAt. A waiting run names the
// step that waits.
func toActivityRun(status *ir.DAGRunStatus) api.DAGRunActivityRun {
	result := api.DAGRunActivityRun{
		Name:     status.Name,
		DagRunId: status.DAGRunID,
		Status:   api.Status(status.Status),
	}
	if started, err := stringutil.ParseTime(status.StartedAt); err == nil && !started.IsZero() {
		result.StartedAt = new(started.Unix())
	} else if queued, err := stringutil.ParseTime(status.QueuedAt); err == nil && !queued.IsZero() {
		result.StartedAt = new(queued.Unix())
	} else if status.CreatedAt > 0 {
		result.StartedAt = new(time.UnixMilli(status.CreatedAt).Unix())
	}
	if finished, err := stringutil.ParseTime(status.FinishedAt); err == nil && !finished.IsZero() {
		result.FinishedAt = new(finished.Unix())
	}
	if status.Status == ir.Waiting {
		if step := firstWaitingStep(status); step != "" {
			result.WaitingStep = &step
		}
	}
	return result
}

func compareActivityRunsNewestFirst(left, right api.DAGRunActivityRun) int {
	if c := cmp.Compare(valueOf(right.StartedAt), valueOf(left.StartedAt)); c != 0 {
		return c
	}
	if c := cmp.Compare(left.Name, right.Name); c != 0 {
		return c
	}
	return cmp.Compare(left.DagRunId, right.DagRunId)
}

func isUnsuccessfulStatus(status ir.Status) bool {
	switch status {
	case ir.Failed, ir.Aborted, ir.Rejected, ir.PartiallySucceeded:
		return true
	case ir.NotStarted, ir.Running, ir.Succeeded, ir.Queued, ir.Waiting:
		return false
	}
	return false
}

// attentionRuns returns the latest runs that did not succeed, newest first,
// with the step that failed.
func attentionRuns(latest []*ir.DAGRunStatus) []api.DAGRunActivityRun {
	runs := make([]api.DAGRunActivityRun, 0)
	for _, status := range latest {
		if !isUnsuccessfulStatus(status.Status) {
			continue
		}
		run := toActivityRun(status)
		step, message := firstFailure(status)
		if step != "" {
			run.FailedStep = &step
		}
		if message != "" {
			run.Error = &message
		}
		runs = append(runs, run)
	}
	slices.SortFunc(runs, compareActivityRunsNewestFirst)
	if len(runs) > activityAttentionLimit {
		// A copy, so that the result does not hold the runs it leaves out.
		runs = slices.Clone(runs[:activityAttentionLimit])
	}
	return runs
}

// firstFailure returns the first failed step in run order and its error, or
// the run-level error when no step failed.
func firstFailure(status *ir.DAGRunStatus) (string, string) {
	for _, node := range status.NodesInRunOrder() {
		if node != nil && node.Status == ir.NodeFailed {
			return node.Step.Name, shortError(node.Error)
		}
	}
	return "", shortError(status.Error)
}

// firstWaitingStep returns the first step in run order that waits, or "".
func firstWaitingStep(status *ir.DAGRunStatus) string {
	for _, node := range status.NodesInRunOrder() {
		if node != nil && node.Status == ir.NodeWaiting {
			return node.Step.Name
		}
	}
	return ""
}

func shortError(message string) string {
	message = strings.TrimSpace(stringutil.StripANSI(message))
	if first, _, found := strings.Cut(message, "\n"); found {
		message = first
	}
	// A copy, so that the result does not hold the whole message.
	return strings.Clone(stringutil.TruncUTF8Bytes(message, activityErrorMaxBytes))
}

// appendActiveRun appends status to active when it is in progress and seen
// does not hold it yet.
func appendActiveRun(active []api.DAGRunActivityRun, seen map[ir.DAGRunRef]struct{}, status *ir.DAGRunStatus) []api.DAGRunActivityRun {
	ref := ir.NewDAGRunRef(status.Name, status.DAGRunID)
	if _, ok := seen[ref]; ok || !isActiveRunStatus(status.Status) {
		return active
	}
	seen[ref] = struct{}{}
	run := toActivityRun(status)
	if status.ProcGroup != "" {
		// A copy, so that the run does not hold the status.
		queue := status.ProcGroup
		run.Queue = &queue
	}
	return append(active, run)
}

// activeRuns lists runs that are still in progress, oldest first: listed, the
// runs in progress on the first page and among the latest run of each DAG,
// and live processes of runs created before the window. Waiting runs have no
// process, so the latest runs are what keep them listed. It does not modify
// listed.
func (a *API) activeRuns(ctx context.Context, query activityQuery, listed []api.DAGRunActivityRun) []api.DAGRunActivityRun {
	active := append(make([]api.DAGRunActivityRun, 0, len(listed)), listed...)
	seen := make(map[ir.DAGRunRef]struct{}, len(listed))
	for _, run := range listed {
		seen[ir.NewDAGRunRef(run.Name, run.DagRunId)] = struct{}{}
	}

	if a.procRepository != nil {
		alive, err := a.procRepository.ListAllAlive(ctx)
		if err == nil {
			labelFilters := query.labelFilters
			readLimit := a.activityLiveReads
			if readLimit <= 0 {
				readLimit = activityLiveRunReads
			}
			reads := 0
		groups:
			for _, group := range slices.Sorted(maps.Keys(alive)) {
				for _, ref := range alive[group] {
					// A left-out DAG costs no read of the bounded budget.
					if _, ok := seen[ref]; ok || query.skips(ref.Name) {
						continue
					}
					if reads == readLimit {
						break groups
					}
					reads++
					status, err := a.readLiveRunStatus(ctx, ref)
					if err != nil {
						continue
					}
					labels := ir.NewLabels(status.Labels)
					if !query.workspaceFilter.MatchesLabels(labels) || !labels.MatchesFilters(labelFilters) {
						continue
					}
					active = appendActiveRun(active, seen, status)
				}
			}
		}
	}

	slices.SortFunc(active, func(left, right api.DAGRunActivityRun) int {
		return compareActivityRunsNewestFirst(right, left)
	})
	return active[:min(len(active), activityActiveLimit)]
}

// readLiveRunStatus reads the saved status of a run whose process heartbeat
// is fresh, without querying the process itself.
func (a *API) readLiveRunStatus(ctx context.Context, ref ir.DAGRunRef) (*ir.DAGRunStatus, error) {
	attempt, err := a.dagRunRepository.FindAttempt(ctx, ref)
	if err != nil {
		return nil, err
	}
	return attempt.ReadStatus(ctx)
}

func isActiveRunStatus(status ir.Status) bool {
	switch status {
	case ir.Running, ir.Queued, ir.Waiting:
		return true
	case ir.NotStarted, ir.Failed, ir.Aborted, ir.Succeeded, ir.PartiallySucceeded, ir.Rejected:
		return false
	}
	return false
}

// upcomingRuns returns the next scheduled runs of unsuspended DAGs.
func (a *API) upcomingRuns(ctx context.Context, query activityQuery) []api.DAGRunActivityUpcoming {
	upcoming := make([]api.DAGRunActivityUpcoming, 0, activityUpcomingLimit)
	if a.dagRepository == nil {
		return upcoming
	}
	now := time.Now()
	projection := a.nextRunProjection(ctx)
	page := pagination.NewPaginator(1, activityUpcomingLimit)
	result, _, err := a.dagRepository.List(ctx, persis.DAGListOptions{
		Paginator:         &page,
		Labels:            query.labels,
		ActiveOnly:        true,
		Sort:              "nextRun",
		Order:             "asc",
		Time:              &now,
		NextRunProjection: projection,
		WorkspaceFilter:   query.workspaceFilter,
	})
	if err != nil {
		return upcoming
	}
	for _, item := range result.Items {
		nextRun := projection(item.DAG, now)
		if nextRun.IsZero() {
			continue
		}
		upcoming = append(upcoming, api.DAGRunActivityUpcoming{
			Name:     item.Name,
			FileName: item.ID,
			NextRun:  nextRun.Unix(),
		})
	}
	return upcoming
}
