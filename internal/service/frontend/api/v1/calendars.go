// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/pagination"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/service/namespaceaccess"
	"github.com/dagucloud/dagu/v2/internal/spec"
	openapitypes "github.com/oapi-codegen/runtime/types"
)

const (
	// calendarInUseListLimit bounds the DAGs a refused delete names.
	calendarInUseListLimit = 5
	// minCalendarYear and maxCalendarYear bound a previewed year to dates
	// written with four digits.
	minCalendarYear = 1
	maxCalendarYear = 9999
)

var (
	errCalendarsNotAvailable = &Error{
		HTTPStatus: http.StatusForbidden,
		Code:       api.ErrorCodeForbidden,
		Message:    "Calendar files are not available: paths.calendars_dir is not set",
	}
	errBuiltinCalendar = &Error{
		HTTPStatus: http.StatusBadRequest,
		Code:       api.ErrorCodeBadRequest,
		Message:    "Built-in calendars cannot be changed",
	}
)

// ListCalendars lists the built-in calendars and the calendar files that
// start schedules can name.
func (a *API) ListCalendars(ctx context.Context, request api.ListCalendarsRequestObject) (api.ListCalendarsResponseObject, error) {
	summaries, err := a.calendarSource().List()
	if err != nil {
		return nil, err
	}
	var usage calendarUsage
	if request.Params.IncludeUsage != nil && *request.Params.IncludeUsage {
		if usage, err = a.calendarUsage(ctx, summaries, false); err != nil {
			return nil, err
		}
	}
	today := a.calendarToday()
	calendars := make([]api.CalendarSummary, 0, len(summaries))
	for _, summary := range summaries {
		calendar := api.CalendarSummary{
			Name:     summary.Name,
			Builtin:  summary.Builtin,
			Includes: ptrOf(nonNil(summary.Includes)),
		}
		if summary.Description != "" {
			calendar.Description = ptrOf(summary.Description)
		}
		if !summary.Through.IsZero() {
			calendar.Through = ptrOf(toAPIDate(summary.Through))
		}
		if warning := spec.CalendarExpiryWarning(summary.Name, summary.Through, today); warning != "" {
			calendar.Warning = ptrOf(warning)
		}
		if summary.Err != nil {
			calendar.Error = ptrOf(summary.Err.Error())
		}
		// A file named after a built-in calendar is never used; the name
		// reaches the built-in one.
		if _, shadowed := ir.BuiltinCalendar(summary.Name); usage != nil && (summary.Builtin || !shadowed) {
			calendar.DagCount = new(len(usage.users(summary.Name)))
		}
		calendars = append(calendars, calendar)
	}
	return api.ListCalendars200JSONResponse{Calendars: calendars}, nil
}

// GetCalendar returns a calendar's file content, its problems, and what
// depends on it.
func (a *API) GetCalendar(ctx context.Context, request api.GetCalendarRequestObject) (api.GetCalendarResponseObject, error) {
	source := a.calendarSource()
	summaries, err := source.List()
	if err != nil {
		return nil, err
	}
	usage, err := a.calendarUsage(ctx, summaries, false)
	if err != nil {
		return nil, err
	}
	details := api.GetCalendar200JSONResponse{
		Name:       request.Name,
		Errors:     []string{},
		Warnings:   []string{},
		Includes:   []string{},
		IncludedBy: nonNil(usage.dependents(request.Name)),
		UsedBy:     toAPICalendarUsers(usage.users(request.Name)),
	}

	if builtin, ok := ir.BuiltinCalendar(request.Name); ok {
		details.Builtin = true
		details.Description = ptrOf(builtin.Description)
		return details, nil
	}
	data, err := a.getCalendarFile(ctx, request.Name)
	if err != nil {
		return nil, err
	}
	cal, errs := source.Check(request.Name, data)
	details.Spec = string(data)
	details.Errors = nonNil(spec.ErrorMessages(data, errs))
	if cal != nil {
		if cal.Description != "" {
			details.Description = ptrOf(cal.Description)
		}
		if !cal.Through.IsZero() {
			details.Through = ptrOf(toAPIDate(cal.Through))
		}
		details.Includes = nonNil(cal.Includes)
		details.Warnings = calendarWarnings(cal, a.calendarToday())
	}
	return details, nil
}

// CreateCalendar creates a calendar file, from a template when no content
// is given.
func (a *API) CreateCalendar(ctx context.Context, request api.CreateCalendarRequestObject) (api.CreateCalendarResponseObject, error) {
	if err := a.requireCalendarWrite(ctx); err != nil {
		return nil, err
	}
	name := request.Body.Name
	data := spec.CalendarTemplate(a.calendarToday().Year)
	if request.Body.Spec != nil {
		data = []byte(*request.Body.Spec)
	}
	if _, errs := a.calendarSource().Check(name, data); len(errs) > 0 {
		return nil, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    strings.Join(spec.ErrorMessages(data, errs), "; "),
		}
	}
	if err := a.calendarStore.Create(ctx, name, data); err != nil {
		if errors.Is(err, persis.ErrCalendarAlreadyExists) {
			return nil, &Error{
				HTTPStatus: http.StatusConflict,
				Code:       api.ErrorCodeAlreadyExists,
				Message:    fmt.Sprintf("calendar %q already exists", name),
			}
		}
		return nil, err
	}
	a.logCalendarAudit(ctx, "calendar_create", name)
	return api.CreateCalendar201JSONResponse{Name: name}, nil
}

// UpdateCalendar replaces a calendar file's content, unless the content has
// problems, which are returned instead.
func (a *API) UpdateCalendar(ctx context.Context, request api.UpdateCalendarRequestObject) (api.UpdateCalendarResponseObject, error) {
	if err := a.requireCalendarWrite(ctx); err != nil {
		return nil, err
	}
	if _, ok := ir.BuiltinCalendar(request.Name); ok {
		return nil, errBuiltinCalendar
	}
	if _, err := a.getCalendarFile(ctx, request.Name); err != nil {
		return nil, err
	}
	data := []byte(request.Body.Spec)
	cal, errs := a.calendarSource().Check(request.Name, data)
	if len(errs) > 0 {
		return api.UpdateCalendar200JSONResponse{Errors: spec.ErrorMessages(data, errs), Warnings: []string{}}, nil
	}
	if err := a.calendarStore.Update(ctx, request.Name, data); err != nil {
		return nil, a.calendarStoreError(request.Name, err)
	}
	a.logCalendarAudit(ctx, "calendar_update", request.Name)
	return api.UpdateCalendar200JSONResponse{Errors: []string{}, Warnings: calendarWarnings(cal, a.calendarToday())}, nil
}

// DeleteCalendar deletes a calendar file that nothing uses.
func (a *API) DeleteCalendar(ctx context.Context, request api.DeleteCalendarRequestObject) (api.DeleteCalendarResponseObject, error) {
	if err := a.requireCalendarWrite(ctx); err != nil {
		return nil, err
	}
	if _, ok := ir.BuiltinCalendar(request.Name); ok {
		return nil, errBuiltinCalendar
	}
	if _, err := a.getCalendarFile(ctx, request.Name); err != nil {
		return nil, err
	}
	summaries, err := a.calendarSource().List()
	if err != nil {
		return nil, err
	}
	// Every DAG counts, so a calendar is not deleted from under DAGs the
	// caller cannot see; only the visible ones are named.
	usage, err := a.calendarUsage(ctx, summaries, true)
	if err != nil {
		return nil, err
	}
	if reason := usage.inUse(request.Name); reason != "" {
		return nil, &Error{
			HTTPStatus: http.StatusConflict,
			Code:       api.ErrorCodeConflict,
			Message:    fmt.Sprintf("calendar %q is in use: %s", request.Name, reason),
		}
	}
	if err := a.calendarStore.Delete(ctx, request.Name); err != nil {
		return nil, a.calendarStoreError(request.Name, err)
	}
	a.logCalendarAudit(ctx, "calendar_delete", request.Name)
	return api.DeleteCalendar204Response{}, nil
}

// PreviewCalendar checks unsaved calendar content and describes each date
// of a year under it.
func (a *API) PreviewCalendar(_ context.Context, request api.PreviewCalendarRequestObject) (api.PreviewCalendarResponseObject, error) {
	if year := request.Body.Year; year < minCalendarYear || year > maxCalendarYear {
		return nil, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    fmt.Sprintf("year must be from %d to %d", minCalendarYear, maxCalendarYear),
		}
	}
	today := a.calendarToday()
	preview := api.PreviewCalendar200JSONResponse{
		Year:     request.Body.Year,
		Today:    toAPIDate(today),
		Errors:   []string{},
		Warnings: []string{},
		Days:     []api.CalendarDay{},
		Changes: api.CalendarChanges{
			WeekdaysAdded:   []api.CalendarWeekday{},
			WeekdaysRemoved: []api.CalendarWeekday{},
			Dates:           []api.CalendarDateChange{},
		},
	}

	source := a.calendarSource()
	draft, saved := (*ir.Calendar)(nil), (*ir.Calendar)(nil)
	if builtin, ok := ir.BuiltinCalendar(request.Name); ok {
		draft, saved = builtin, builtin
	} else {
		data := []byte(request.Body.Spec)
		var errs []error
		draft, errs = source.Check(request.Name, data)
		preview.Errors = nonNil(spec.ErrorMessages(data, errs))
		// A saved calendar that does not load has nothing to compare with.
		saved, _ = source.CalendarFile(request.Name)
	}
	if draft == nil {
		return preview, nil
	}
	if !draft.Through.IsZero() {
		preview.Through = ptrOf(toAPIDate(draft.Through))
	}
	preview.Warnings = calendarWarnings(draft, today)
	for month := time.January; month <= time.December; month++ {
		days := draft.Month(request.Body.Year, month)
		var before []ir.CalendarDay
		if saved != nil {
			before = saved.Month(request.Body.Year, month)
		}
		for i, day := range days {
			changed := before != nil && !sameCalendarDay(before[i], day)
			preview.Days = append(preview.Days, toAPICalendarDay(day, changed))
		}
	}
	if saved != nil {
		preview.Changes = toAPICalendarChanges(ir.DiffCalendars(saved, draft))
	}
	return preview, nil
}

// calendarSource returns the repository's calendar source, which caches
// parsed calendars for every request, or a source for the configured
// directory when the repository has none.
func (a *API) calendarSource() *spec.CalendarSource {
	if source := a.dagRepository.Calendars(); source != nil {
		return source
	}
	return spec.NewCalendarSource(a.config.Paths.CalendarsDir)
}

// requireCalendarWrite checks that the caller may change calendar files,
// which change the business days of DAGs in every workspace. Git Sync in
// read-only mode owns the files, so they cannot change then.
func (a *API) requireCalendarWrite(ctx context.Context) error {
	if err := a.isAllowed(config.PermissionWriteDAGs); err != nil {
		return err
	}
	if err := a.requireDeveloperOrAbove(ctx); err != nil {
		return err
	}
	if a.dagWritesDisabled.Load() {
		return errCalendarWritesDisabled
	}
	if a.calendarStore == nil {
		return errCalendarsNotAvailable
	}
	return nil
}

// getCalendarFile returns the content of a calendar file, or a not-found
// error.
func (a *API) getCalendarFile(ctx context.Context, name string) ([]byte, error) {
	if err := ir.ValidateCalendarName(name); err != nil {
		return nil, NewAPIError(http.StatusBadRequest, api.ErrorCodeBadRequest, err)
	}
	if a.calendarStore == nil {
		return nil, a.calendarStoreError(name, persis.ErrCalendarNotFound)
	}
	data, err := a.calendarStore.Get(ctx, name)
	if err != nil {
		return nil, a.calendarStoreError(name, err)
	}
	return data, nil
}

func (a *API) calendarStoreError(name string, err error) error {
	if errors.Is(err, persis.ErrCalendarNotFound) {
		return &Error{
			HTTPStatus: http.StatusNotFound,
			Code:       api.ErrorCodeNotFound,
			Message:    fmt.Sprintf("calendar %q not found", name),
		}
	}
	return err
}

func (a *API) logCalendarAudit(ctx context.Context, action, name string) {
	a.logAudit(ctx, audit.CategorySystem, action, map[string]any{
		"resource_type": "calendar",
		"resource_id":   name,
	})
}

// calendarToday returns today's date in the server's time zone, which
// calendar expiry is measured from.
func (a *API) calendarToday() ir.CivilDate {
	location := time.Local
	if a.config != nil && a.config.Core.Location != nil {
		location = a.config.Core.Location
	}
	return ir.DateOf(time.Now().In(location))
}

func calendarWarnings(cal *ir.Calendar, today ir.CivilDate) []string {
	if warning := spec.CalendarExpiryWarning(cal.Name, cal.Through, today); warning != "" {
		return []string{warning}
	}
	return []string{}
}

// calendarUsage records which DAGs use which calendars, and which calendars
// include which.
type calendarUsage map[string]*calendarUse

type calendarUse struct {
	// includes are the calendars whose holidays this one adds.
	includes []string
	// dags name the calendar in a start schedule.
	dags []calendarDAG
}

// calendarDAG is a DAG that calendar usage counts.
type calendarDAG struct {
	persis.DAGListItem
	// namespace names the DAG's namespace while namespaces are on.
	namespace string
	// visible reports whether the caller can see the DAG.
	visible bool
}

// calendarUser is a DAG that uses a calendar, through the including
// calendar via when via is set.
type calendarUser struct {
	calendarDAG
	via string
}

// calendarUsage reads which DAGs use which calendars, and the include lists
// of summaries. It counts the DAGs the caller can see, or every DAG when
// every is set.
func (a *API) calendarUsage(ctx context.Context, summaries []spec.CalendarSummary, every bool) (calendarUsage, error) {
	usage := calendarUsage{}
	use := func(name string) *calendarUse {
		if usage[name] == nil {
			usage[name] = &calendarUse{}
		}
		return usage[name]
	}
	for _, summary := range summaries {
		use(summary.Name).includes = summary.Includes
	}
	dags, err := a.calendarDAGs(ctx, every)
	if err != nil {
		return nil, err
	}
	for _, dag := range dags {
		var named []string
		for _, schedule := range dag.Schedule {
			if schedule.HasCalendar() && !slices.Contains(named, schedule.Calendar) {
				named = append(named, schedule.Calendar)
				use(schedule.Calendar).dags = append(use(schedule.Calendar).dags, dag)
			}
		}
	}
	return usage, nil
}

// calendarDAGs returns the DAGs the caller can see, or every DAG when every
// is set, each marked whether the caller can see it. The default namespace's
// DAGs include those of the extra search directories. While namespaces are
// on, calendars are server-wide, so the DAGs of every namespace count, read
// through each namespace's DAG index.
func (a *API) calendarDAGs(ctx context.Context, every bool) ([]calendarDAG, error) {
	if a.namespaceRequests == nil || a.namespaceDAGs == nil {
		filter := a.workspaceFilterForContext(ctx)
		items, err := listCalendarDAGs(ctx, a.dagRepository, true)
		if err != nil {
			return nil, err
		}
		var dags []calendarDAG
		for _, item := range items {
			visible := filter.MatchesLabels(item.Labels)
			if every || visible {
				dags = append(dags, calendarDAG{DAGListItem: item, visible: visible})
			}
		}
		return dags, nil
	}

	user, err := a.namespaceCaller(ctx)
	if err != nil {
		return nil, err
	}
	visible, err := a.namespaceRequests.List(ctx, user)
	if err != nil {
		return nil, err
	}
	namespaces := visible
	if every {
		if namespaces, err = a.namespaceRequests.List(ctx, &auth.User{Role: auth.RoleAdmin}); err != nil {
			return nil, err
		}
	}
	var dags []calendarDAG
	for _, access := range namespaces {
		p := access.Namespace
		repo, ok := a.namespaceDAGs(p)
		if !ok {
			// A count for display leaves out a namespace whose stores are
			// not open, but a delete cannot tell that its DAGs do not use
			// the calendar.
			if !every {
				continue
			}
			return nil, &Error{
				HTTPStatus: http.StatusServiceUnavailable,
				Code:       api.ErrorCodeInternalError,
				Message:    fmt.Sprintf("namespace %s: its DAGs cannot be read yet; retry in a few seconds", p.Name),
			}
		}
		isDefault := strings.EqualFold(p.Name, namespace.DefaultName)
		items, err := listCalendarDAGs(ctx, repo, isDefault)
		// A missing namespace, whose DAG directory is gone, has no DAGs.
		if err != nil && (isDefault || !errors.Is(err, fs.ErrNotExist)) {
			return nil, fmt.Errorf("namespace %s: %w", p.Name, err)
		}
		seen := slices.ContainsFunc(visible, func(v namespaceaccess.Access) bool { return v.Namespace.ID == p.ID })
		for _, item := range items {
			dags = append(dags, calendarDAG{DAGListItem: item, namespace: p.Name, visible: seen})
		}
	}
	return dags, nil
}

// listCalendarDAGs returns every DAG of repo, with the DAGs of its extra
// search directories when includeSearchPaths is set.
func listCalendarDAGs(ctx context.Context, repo *persis.DAGRepository, includeSearchPaths bool) ([]persis.DAGListItem, error) {
	paginator := pagination.NewPaginator(1, math.MaxInt)
	list := repo.List
	if includeSearchPaths {
		list = repo.ListIncludingSearchPaths
	}
	result, _, err := list(ctx, persis.DAGListOptions{Paginator: &paginator})
	return result.Items, err
}

// dependents returns, sorted, the calendars that add name's holidays,
// directly or through other calendars.
func (u calendarUsage) dependents(name string) []string {
	seen := map[string]bool{name: true}
	var dependents []string
	for queue := []string{name}; len(queue) > 0; queue = queue[1:] {
		for other, use := range u {
			if !seen[other] && slices.Contains(use.includes, queue[0]) {
				seen[other] = true
				dependents = append(dependents, other)
				queue = append(queue, other)
			}
		}
	}
	slices.Sort(dependents)
	return dependents
}

// users returns the DAGs that use calendar name, sorted by namespace and file
// name. A DAG that uses it only through an including calendar names that
// calendar as via.
func (u calendarUsage) users(name string) []calendarUser {
	type dagKey struct{ namespace, id string }
	seen := map[dagKey]bool{}
	var users []calendarUser
	add := func(calendar, via string) {
		use := u[calendar]
		if use == nil {
			return
		}
		for _, dag := range use.dags {
			key := dagKey{dag.namespace, dag.ID}
			if seen[key] {
				continue
			}
			seen[key] = true
			users = append(users, calendarUser{calendarDAG: dag, via: via})
		}
	}
	add(name, "")
	for _, dependent := range u.dependents(name) {
		add(dependent, dependent)
	}
	slices.SortFunc(users, func(a, b calendarUser) int {
		return cmp.Or(strings.Compare(a.namespace, b.namespace), strings.Compare(a.ID, b.ID))
	})
	return users
}

func toAPICalendarUsers(users []calendarUser) []api.CalendarUser {
	out := make([]api.CalendarUser, 0, len(users))
	for _, user := range users {
		item := api.CalendarUser{FileName: user.ID, Name: user.Name}
		if user.namespace != "" {
			item.Namespace = ptrOf(user.namespace)
		} else if ws := dagWorkspaceName(user.DAG); ws != "" {
			item.Workspace = ptrOf(ws)
		}
		if user.via != "" {
			item.Via = ptrOf(user.via)
		}
		out = append(out, item)
	}
	return out
}

// inUse explains why calendar name cannot be deleted, naming only the DAGs
// the caller can see, or returns "".
func (u calendarUsage) inUse(name string) string {
	var reasons []string
	if dependents := u.dependents(name); len(dependents) > 0 {
		reasons = append(reasons, "included by calendar "+strings.Join(dependents, ", "))
	}
	users := u.users(name)
	if len(users) > 0 {
		var names []string
		hidden := 0
		for _, user := range users {
			if !user.visible || len(names) == calendarInUseListLimit {
				hidden++
				continue
			}
			if user.namespace != "" {
				names = append(names, fmt.Sprintf("%s (namespace %s)", user.ID, user.namespace))
			} else {
				names = append(names, user.ID)
			}
		}
		reason := "used by DAG " + strings.Join(names, ", ")
		switch {
		case len(names) == 0:
			reason = fmt.Sprintf("used by %d DAGs", hidden)
		case hidden > 0:
			reason += fmt.Sprintf(" and %d more", hidden)
		}
		reasons = append(reasons, reason)
	}
	return strings.Join(reasons, "; ")
}

func sameCalendarDay(a, b ir.CalendarDay) bool {
	return a.Status == b.Status && a.HolidayName == b.HolidayName
}

func toAPICalendarDay(day ir.CalendarDay, changed bool) api.CalendarDay {
	result := api.CalendarDay{
		Date:    toAPIDate(day.Date),
		Status:  toAPICalendarDayStatus(day.Status),
		Changed: changed,
	}
	if day.HolidayName != "" {
		result.HolidayName = ptrOf(day.HolidayName)
	}
	if day.FromStart != 0 {
		result.Ordinal = ptrOf(day.FromStart)
		result.OrdinalFromEnd = ptrOf(day.FromEnd)
	}
	return result
}

func toAPICalendarDayStatus(status ir.DayStatus) api.CalendarDayStatus {
	switch status {
	case ir.DayBusiness:
		return api.CalendarDayStatusBusiness
	case ir.DayNonBusiness:
		return api.CalendarDayStatusNonBusiness
	case ir.DayHoliday:
		return api.CalendarDayStatusHoliday
	case ir.DayExtraBusiness:
		return api.CalendarDayStatusExtraBusinessDay
	default:
		return api.CalendarDayStatusNonBusiness
	}
}

func toAPICalendarChanges(changes ir.CalendarChanges) api.CalendarChanges {
	result := api.CalendarChanges{
		WeekdaysAdded:   toAPICalendarWeekdays(changes.WeekdaysAdded),
		WeekdaysRemoved: toAPICalendarWeekdays(changes.WeekdaysRemoved),
		Dates:           make([]api.CalendarDateChange, 0, len(changes.Dates)),
	}
	for _, change := range changes.Dates {
		dateChange := api.CalendarDateChange{
			Date:   toAPIDate(change.After.Date),
			Before: toAPICalendarDayStatus(change.Before.Status),
			After:  toAPICalendarDayStatus(change.After.Status),
		}
		if change.Before.HolidayName != "" {
			dateChange.BeforeHolidayName = ptrOf(change.Before.HolidayName)
		}
		if change.After.HolidayName != "" {
			dateChange.AfterHolidayName = ptrOf(change.After.HolidayName)
		}
		result.Dates = append(result.Dates, dateChange)
	}
	return result
}

func toAPICalendarWeekdays(weekdays []time.Weekday) []api.CalendarWeekday {
	result := make([]api.CalendarWeekday, 0, len(weekdays))
	for _, weekday := range weekdays {
		result = append(result, api.CalendarWeekday(strings.ToUpper(weekday.String()[:3])))
	}
	return result
}

func toAPIDate(date ir.CivilDate) openapitypes.Date {
	return openapitypes.Date{Time: time.Date(date.Year, date.Month, date.Day, 0, 0, 0, 0, time.UTC)}
}

// nonNil returns items, or an empty slice for nil, so required lists encode
// as [] rather than null.
func nonNil[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}
