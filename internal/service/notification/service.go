// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package notification

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/textproto"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v2/internal/cmn/mailer"
	"github.com/dagucloud/dagu/v2/internal/cmn/netutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	notificationmodel "github.com/dagucloud/dagu/v2/internal/notification"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/service/chatbridge"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

type Service struct {
	store                      notificationmodel.Store
	dagRepository              *persis.DAGRepository
	http                       *http.Client
	logger                     *slog.Logger
	retry                      DeliveryRetryConfig
	reusableChannelsEnabled    func() bool
	publicURL                  func() string
	notificationCommandTimeout time.Duration
	notificationLogLimit       int
	commandChannelsEnabled     bool
	commandBaseEnv             []string
	commandLogs                LogOpener
	// namespacesEnabled keeps a DAG's workspace label from choosing its
	// route set.
	namespacesEnabled bool
	// namespace names the namespace whose runs the service reports.
	namespace string
	// namespaceDisplayName returns the display name of namespace as it is
	// now, or is nil.
	namespaceDisplayName func() string
	// connections hands out the notification connection, or nil.
	connections broker.Connections
}

type TestResult struct {
	TargetID   string
	TargetName string
	Provider   notificationmodel.ProviderType
	Delivered  bool
	Error      string
}

type DeliveryRetryConfig struct {
	MaxAttempts    int
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
}

type Option func(*Service)

func WithHTTPClient(client *http.Client) Option {
	return func(s *Service) {
		if client != nil {
			s.http = client
		}
	}
}

func WithLogger(logger *slog.Logger) Option {
	return func(s *Service) {
		if logger != nil {
			s.logger = logger
		}
	}
}

func WithDeliveryRetry(cfg DeliveryRetryConfig) Option {
	return func(s *Service) {
		if cfg.MaxAttempts > 0 {
			s.retry.MaxAttempts = cfg.MaxAttempts
		}
		if cfg.InitialBackoff >= 0 {
			s.retry.InitialBackoff = cfg.InitialBackoff
		}
		if cfg.MaxBackoff >= 0 {
			s.retry.MaxBackoff = cfg.MaxBackoff
		}
	}
}

func WithReusableChannelsEnabled(enabled func() bool) Option {
	return func(s *Service) {
		if enabled != nil {
			s.reusableChannelsEnabled = enabled
		}
	}
}

func WithPublicURL(publicURL string) Option {
	return WithPublicURLResolver(func() string { return publicURL })
}

func WithPublicURLResolver(resolver func() string) Option {
	return func(s *Service) {
		s.SetPublicURLResolver(resolver)
	}
}

// WithNamespacesEnabled resolves a run's notification routes in its namespace
// alone while enabled: the workspace its DAG's label names adds no route
// set.
func WithNamespacesEnabled(enabled bool) Option {
	return func(s *Service) {
		s.namespacesEnabled = enabled
	}
}

// WithNamespace names the namespace whose runs the service reports. While
// namespaces are on, links to a run's page name it, so that they open there.
func WithNamespace(name string) Option {
	return func(s *Service) {
		s.namespace = name
	}
}

// WithNamespaceDisplayName sets how the service reads the display name of
// the namespace that WithNamespace names, when it renders a notification.
// While namespaces are on, a notification of a namespace other than the
// default one names that display name in its title and its default text;
// the namespace.displayName template value is it for every namespace. Without
// it, the display name is the namespace's name.
func WithNamespaceDisplayName(displayName func() string) Option {
	return func(s *Service) {
		s.namespaceDisplayName = displayName
	}
}

// LogOpener opens a run's log file for reading. It refuses files that are not
// regular files, since opening a pipe or device can block.
type LogOpener interface {
	OpenLog(ctx context.Context, path string) (io.ReadCloser, error)
}

// WithCommandChannels enables delivery to command channels. Each command
// starts from baseEnv plus the run values, and its execution log is read
// through logs. Without this option, command channels fail delivery.
func WithCommandChannels(baseEnv []string, logs LogOpener) Option {
	return func(s *Service) {
		s.commandChannelsEnabled = true
		s.commandBaseEnv = slices.Clone(baseEnv)
		s.commandLogs = logs
	}
}

// CommandChannelsEnabled reports whether this service delivers to command
// channels.
func (s *Service) CommandChannelsEnabled() bool {
	return s.commandChannelsEnabled
}

func (s *Service) SetPublicURLResolver(resolver func() string) {
	if resolver != nil {
		s.publicURL = resolver
	}
}

func New(store notificationmodel.Store, dagRepository *persis.DAGRepository, opts ...Option) *Service {
	svc := &Service{
		store:                   store,
		dagRepository:           dagRepository,
		http:                    &http.Client{Timeout: 30 * time.Second, Transport: newDeliveryTransport()},
		logger:                  slog.Default(),
		reusableChannelsEnabled: func() bool { return true },
		publicURL:               func() string { return "" },
		retry: DeliveryRetryConfig{
			MaxAttempts:    3,
			InitialBackoff: 250 * time.Millisecond,
			MaxBackoff:     2 * time.Second,
		},
	}
	for _, opt := range opts {
		opt(svc)
	}
	return svc
}

// newDeliveryTransport keeps deliveries off http.DefaultTransport, whose idle
// connections other code in the process may close. Closing one can fail a
// request whose response already arrived, and the retry then delivers the
// event twice.
func newDeliveryTransport() http.RoundTripper {
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		return base.Clone()
	}
	return http.DefaultTransport
}

func (s *Service) reusableChannelsAllowed() bool {
	return s.reusableChannelsEnabled == nil || s.reusableChannelsEnabled()
}

func (s *Service) GetByDAGName(ctx context.Context, dagName string) (*notificationmodel.Settings, error) {
	if s.store == nil {
		return nil, notificationmodel.ErrSettingsNotFound
	}
	return s.store.GetByDAGName(ctx, dagName)
}

func (s *Service) ListChannels(ctx context.Context) ([]*notificationmodel.Channel, error) {
	if s.store == nil {
		return nil, notificationmodel.ErrChannelNotFound
	}
	channels, err := s.store.ListChannels(ctx)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(channels, func(a, b *notificationmodel.Channel) int {
		if a == nil || b == nil {
			switch {
			case a == nil && b == nil:
				return 0
			case a == nil:
				return -1
			default:
				return 1
			}
		}
		if cmp := strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.ID, b.ID)
	})
	return channels, nil
}

func (s *Service) GetChannel(ctx context.Context, channelID string) (*notificationmodel.Channel, error) {
	if s.store == nil {
		return nil, notificationmodel.ErrChannelNotFound
	}
	return s.store.GetChannel(ctx, channelID)
}

func (s *Service) GetRouteSet(ctx context.Context, scope notificationmodel.RouteScope, workspace string) (*notificationmodel.RouteSet, error) {
	routeSet, err := s.loadRouteSet(ctx, scope, workspace)
	if err != nil {
		if errors.Is(err, notificationmodel.ErrRouteSetNotFound) {
			return defaultRouteSet(scope, workspace), nil
		}
		return nil, err
	}
	return routeSet, nil
}

func (s *Service) ListRouteSets(ctx context.Context) ([]*notificationmodel.RouteSet, error) {
	if s.store == nil {
		return nil, nil
	}
	routeSets, err := s.store.ListRouteSets(ctx)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(routeSets, func(a, b *notificationmodel.RouteSet) int {
		if a == nil || b == nil {
			switch {
			case a == nil && b == nil:
				return 0
			case a == nil:
				return -1
			default:
				return 1
			}
		}
		if cmp := strings.Compare(string(a.Scope), string(b.Scope)); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.Workspace, b.Workspace)
	})
	return routeSets, nil
}

func (s *Service) SaveRouteSet(ctx context.Context, routeSet *notificationmodel.RouteSet, updatedBy string) (*notificationmodel.RouteSet, error) {
	if s.store == nil {
		return nil, notificationmodel.ErrRouteSetNotFound
	}
	if routeSet == nil {
		return nil, notificationmodel.ErrInvalidSettings
	}
	existing, err := s.loadRouteSet(ctx, routeSet.Scope, routeSet.Workspace)
	if err != nil && !errors.Is(err, notificationmodel.ErrRouteSetNotFound) {
		return nil, err
	}
	if existing != nil {
		routeSet.ID = existing.ID
		routeSet.CreatedAt = existing.CreatedAt
	}
	normalized, err := notificationmodel.NormalizeRouteSet(routeSet, updatedBy)
	if err != nil {
		return nil, err
	}
	if err := s.validateRoutes(ctx, normalized); err != nil {
		return nil, err
	}
	if err := s.store.SaveRouteSet(ctx, normalized); err != nil {
		return nil, err
	}
	return normalized, nil
}

func (s *Service) GetWorkspaceSettings(ctx context.Context) (*notificationmodel.WorkspaceSettings, error) {
	if s.store == nil {
		return &notificationmodel.WorkspaceSettings{}, nil
	}
	return s.store.GetWorkspaceSettings(ctx)
}

func (s *Service) SaveWorkspaceSettings(ctx context.Context, settings *notificationmodel.WorkspaceSettings, updatedBy string) (*notificationmodel.WorkspaceSettings, error) {
	if s.store == nil {
		return nil, notificationmodel.ErrSettingsNotFound
	}
	if settings == nil {
		settings = &notificationmodel.WorkspaceSettings{}
	}
	existing, err := s.store.GetWorkspaceSettings(ctx)
	if err != nil {
		return nil, err
	}
	if existing != nil && !existing.CreatedAt.IsZero() {
		settings.CreatedAt = existing.CreatedAt
	}
	notificationmodel.PreserveWorkspaceSecrets(settings, existing)
	normalized, err := notificationmodel.NormalizeWorkspaceSettings(settings, updatedBy)
	if err != nil {
		return nil, err
	}
	if err := s.store.SaveWorkspaceSettings(ctx, normalized); err != nil {
		return nil, err
	}
	return normalized, nil
}

func (s *Service) SaveChannel(ctx context.Context, channel *notificationmodel.Channel, updatedBy string) (*notificationmodel.Channel, error) {
	if s.store == nil {
		return nil, notificationmodel.ErrChannelNotFound
	}
	if channel == nil {
		return nil, notificationmodel.ErrInvalidSettings
	}
	existing, err := s.store.GetChannel(ctx, channel.ID)
	if err != nil && !errors.Is(err, notificationmodel.ErrChannelNotFound) {
		return nil, err
	}
	if existing != nil {
		channel.ID = existing.ID
		channel.CreatedAt = existing.CreatedAt
		notificationmodel.PreserveChannelSecrets(channel, existing)
	}
	normalized, err := notificationmodel.NormalizeChannel(channel, updatedBy)
	if err != nil {
		return nil, err
	}
	if err := s.store.SaveChannel(ctx, normalized); err != nil {
		return nil, err
	}
	return normalized, nil
}

func (s *Service) DeleteChannel(ctx context.Context, channelID string) error {
	if s.store == nil {
		return notificationmodel.ErrChannelNotFound
	}
	if err := s.CheckChannelUnused(ctx, channelID); err != nil {
		return err
	}
	return s.store.DeleteChannel(ctx, channelID)
}

// CheckChannelUnused returns an error wrapping ErrChannelInUse when a DAG's
// notification settings or a route set of the service's store names the
// channel.
func (s *Service) CheckChannelUnused(ctx context.Context, channelID string) error {
	if s.store == nil {
		return nil
	}
	settings, err := s.listSettings(ctx)
	if err != nil {
		return err
	}
	for _, setting := range settings {
		for _, subscription := range setting.Subscriptions {
			if subscription.ChannelID == channelID {
				return fmt.Errorf("%w: %s is used by DAG %s", notificationmodel.ErrChannelInUse, channelID, setting.DAGName)
			}
		}
	}
	routeSets, err := s.store.ListRouteSets(ctx)
	if err != nil {
		return err
	}
	for _, routeSet := range routeSets {
		for _, route := range routeSet.Routes {
			if route.ChannelID == channelID {
				return fmt.Errorf("%w: %s is used by notification route set %s", notificationmodel.ErrChannelInUse, channelID, routeSetID(routeSet))
			}
		}
	}
	return nil
}

func (s *Service) Save(ctx context.Context, settings *notificationmodel.Settings, updatedBy string) (*notificationmodel.Settings, error) {
	if s.store == nil {
		return nil, notificationmodel.ErrSettingsNotFound
	}
	if settings == nil {
		return nil, notificationmodel.ErrInvalidSettings
	}
	existing, err := s.store.GetByDAGName(ctx, settings.DAGName)
	if err != nil && !errors.Is(err, notificationmodel.ErrSettingsNotFound) {
		return nil, err
	}
	if existing != nil {
		settings.ID = existing.ID
		settings.CreatedAt = existing.CreatedAt
		notificationmodel.PreserveSecrets(settings, existing)
	}
	normalized, err := notificationmodel.Normalize(settings, updatedBy)
	if err != nil {
		return nil, err
	}
	if err := s.validateSubscriptions(ctx, normalized); err != nil {
		return nil, err
	}
	if err := s.store.Save(ctx, normalized); err != nil {
		return nil, err
	}
	return normalized, nil
}

func (s *Service) validateSubscriptions(ctx context.Context, settings *notificationmodel.Settings) error {
	for _, subscription := range settings.Subscriptions {
		if _, err := s.store.GetChannel(ctx, subscription.ChannelID); err != nil {
			if errors.Is(err, notificationmodel.ErrChannelNotFound) {
				return fmt.Errorf("%w: %s", notificationmodel.ErrChannelNotFound, subscription.ChannelID)
			}
			return err
		}
	}
	return nil
}

func (s *Service) validateRoutes(ctx context.Context, routeSet *notificationmodel.RouteSet) error {
	for _, route := range routeSet.Routes {
		if _, err := s.store.GetChannel(ctx, route.ChannelID); err != nil {
			if errors.Is(err, notificationmodel.ErrChannelNotFound) {
				return fmt.Errorf("%w: %s", notificationmodel.ErrChannelNotFound, route.ChannelID)
			}
			return err
		}
	}
	return nil
}

func (s *Service) DeleteByDAGName(ctx context.Context, dagName string) error {
	if s.store == nil {
		return notificationmodel.ErrSettingsNotFound
	}
	return s.store.DeleteByDAGName(ctx, dagName)
}

func (s *Service) NotificationDestinations() []string {
	settings, err := s.listSettings(context.Background())
	if err != nil {
		s.logger.Warn("Failed to list notification destinations", slog.String("error", err.Error()))
		return nil
	}
	channels := make(map[string]*notificationmodel.Channel)
	loadChannel := func(channelID string) (*notificationmodel.Channel, bool) {
		if channelID == "" {
			return nil, false
		}
		if channel, ok := channels[channelID]; ok {
			return channel, channel != nil
		}
		channel, err := s.GetChannel(context.Background(), channelID)
		if err != nil {
			channels[channelID] = nil
			return nil, false
		}
		channels[channelID] = channel
		return channel, true
	}

	var destinations []string
	if s.reusableChannelsAllowed() {
		routeSets, err := s.ListRouteSets(context.Background())
		if err != nil {
			s.logger.Warn("Failed to list notification route sets", slog.String("error", err.Error()))
		}
		for _, routeSet := range routeSets {
			if routeSet == nil || !routeSet.Enabled {
				continue
			}
			for _, route := range routeSet.Routes {
				if !route.Enabled {
					continue
				}
				channel, ok := loadChannel(route.ChannelID)
				if !ok || !channel.Enabled {
					continue
				}
				if destination := routeDestinationID(routeSet.Scope, routeSet.Workspace, route.ID); destination != "" {
					destinations = append(destinations, destination)
				}
			}
		}
	}
	for _, setting := range settings {
		for _, target := range setting.Targets {
			if destination := inlineDestinationID(setting.DAGName, target.ID); setting.Enabled && target.Enabled && destination != "" {
				destinations = append(destinations, destination)
			}
		}
		if s.reusableChannelsAllowed() {
			for _, subscription := range setting.Subscriptions {
				if !setting.Enabled || !subscription.Enabled {
					continue
				}
				channel, ok := loadChannel(subscription.ChannelID)
				if !ok {
					continue
				}
				if destination := channelDestinationID(setting.DAGName, subscription.ID); channel.Enabled && destination != "" {
					destinations = append(destinations, destination)
				}
			}
		}
	}
	slices.Sort(destinations)
	return destinations
}

func (s *Service) NotificationDestinationsForEvent(event chatbridge.NotificationEvent) []string {
	if event.Connection != nil {
		destinations := s.connectionDestinations(event)
		slices.Sort(destinations)
		return destinations
	}
	routeKey := event.DAGRouteKey()
	if event.Status == nil || routeKey == "" {
		return nil
	}
	// A backfill run sends no notice, so a backfill does not notify once
	// per slot; a run waiting for a person is still announced.
	if event.Status.BackfillID != "" && event.Type != eventstore.TypeDAGRunWaiting {
		return nil
	}
	// While namespaces are on, a workspace label is an ordinary label, so a
	// malformed one stops nothing.
	if _, state := eventWorkspace(event); state == workspace.WorkspaceLabelInvalid && !s.namespacesEnabled {
		return nil
	}
	ctx := context.Background()
	setting, err := s.GetByDAGName(ctx, routeKey)
	if err != nil {
		if !errors.Is(err, notificationmodel.ErrSettingsNotFound) {
			s.logger.Warn("Failed to load notification settings",
				slog.String("dag", routeKey),
				slog.String("error", err.Error()),
			)
			return nil
		}
		destinations := s.routeDestinationsForEvent(event, s.connectionCauseChannels(ctx, event))
		slices.Sort(destinations)
		return destinations
	}
	destinations := s.dagDestinationsForEvent(ctx, setting, event, s.connectionCauseChannels(ctx, event))
	slices.Sort(destinations)
	return destinations
}

// dagDestinationsForEvent returns the destinations of the DAG's own settings
// for event. A channel in seenChannelIDs is not one of them.
func (s *Service) dagDestinationsForEvent(ctx context.Context, setting *notificationmodel.Settings, event chatbridge.NotificationEvent, seenChannelIDs map[string]struct{}) []string {
	if !notificationmodel.IsEventEnabled(setting, event.Type) {
		return nil
	}
	destinations := make([]string, 0, len(setting.Targets)+len(setting.Subscriptions))
	for _, target := range setting.Targets {
		if !notificationmodel.IsTargetEventEnabled(setting, target, event.Type) {
			continue
		}
		if destination := inlineDestinationID(setting.DAGName, target.ID); destination != "" {
			destinations = append(destinations, destination)
		}
	}
	if s.reusableChannelsAllowed() {
		for _, subscription := range setting.Subscriptions {
			if !notificationmodel.IsSubscriptionEventEnabled(setting, subscription, event.Type) {
				continue
			}
			if _, ok := seenChannelIDs[subscription.ChannelID]; ok {
				continue
			}
			channel, err := s.GetChannel(ctx, subscription.ChannelID)
			if err != nil {
				if !errors.Is(err, notificationmodel.ErrChannelNotFound) {
					s.logger.Warn("Failed to load notification channel",
						slog.String("dag", event.Status.Name),
						slog.String("channel", subscription.ChannelID),
						slog.String("error", err.Error()),
					)
				}
				continue
			}
			if !channel.Enabled {
				continue
			}
			if destination := channelDestinationID(setting.DAGName, subscription.ID); destination != "" {
				destinations = append(destinations, destination)
				seenChannelIDs[subscription.ChannelID] = struct{}{}
			}
		}
	}
	return destinations
}

func (s *Service) FlushNotificationBatch(ctx context.Context, destination string, batch chatbridge.NotificationBatch, allowLLM bool) bool {
	return s.FlushNotificationBatchWithProgress(ctx, destination, batch, allowLLM, func(chatbridge.NotificationEvent) {})
}

// FlushNotificationBatchWithProgress delivers batch to destination. For a
// command channel, each event is passed to delivered once its command
// succeeds, so a later failure does not repeat it.
func (s *Service) FlushNotificationBatchWithProgress(
	ctx context.Context,
	destination string,
	batch chatbridge.NotificationBatch,
	_ bool,
	delivered func(chatbridge.NotificationEvent),
) bool {
	if route := parseRouteDestinationID(destination); route.OK {
		return s.flushRouteNotificationBatch(ctx, destination, route.Scope, route.Workspace, route.RouteID, batch, delivered)
	}
	parsed := parseDestinationID(destination)
	if !parsed.OK {
		return false
	}
	setting, err := s.GetByDAGName(ctx, parsed.DAGName)
	if err != nil {
		s.logger.Warn("Failed to load notification settings for delivery",
			slog.String("destination", destination),
			slog.String("error", err.Error()),
		)
		return false
	}
	if parsed.Kind == destinationKindChannel {
		if !s.reusableChannelsAllowed() {
			return true
		}
		subscription, ok := findSubscription(setting, parsed.TargetID)
		if !ok || !subscription.Enabled {
			return true
		}
		channel, err := s.GetChannel(ctx, subscription.ChannelID)
		if err != nil {
			if errors.Is(err, notificationmodel.ErrChannelNotFound) {
				return true
			}
			s.logger.Warn("Failed to load notification channel for delivery",
				slog.String("destination", destination),
				slog.String("error", err.Error()),
			)
			return false
		}
		if !channel.Enabled {
			return true
		}
		events := matchingSubscriptionEvents(setting, subscription, batch.Events)
		if len(events) == 0 {
			return true
		}
		target := channel.ToTarget()
		if err := s.deliverChannelEvents(ctx, target, events, delivered); err != nil {
			s.logger.Warn("Failed to deliver DAG notification",
				slog.String("destination", destination),
				slog.String("provider", string(target.Type)),
				slog.String("error", err.Error()),
			)
			return false
		}
		return true
	}
	target, ok := findTarget(setting, parsed.TargetID)
	if !ok || !target.Enabled {
		return true
	}
	events := matchingEvents(setting, target, batch.Events)
	if len(events) == 0 {
		return true
	}

	if target.Type != notificationmodel.ProviderEmail &&
		target.Type != notificationmodel.ProviderWebhook &&
		target.Type != notificationmodel.ProviderSlack &&
		target.Type != notificationmodel.ProviderTelegram &&
		target.Type != notificationmodel.ProviderTeams {
		s.logger.Warn("Unsupported notification target provider",
			slog.String("destination", destination),
			slog.String("provider", string(target.Type)),
		)
		return false
	}
	if err := s.deliverTarget(ctx, target, events); err != nil {
		s.logger.Warn("Failed to deliver DAG notification",
			slog.String("destination", destination),
			slog.String("provider", string(target.Type)),
			slog.String("error", err.Error()),
		)
		return false
	}
	return true
}

func (s *Service) flushRouteNotificationBatch(
	ctx context.Context,
	destination string,
	scope notificationmodel.RouteScope,
	workspace string,
	routeID string,
	batch chatbridge.NotificationBatch,
	delivered func(chatbridge.NotificationEvent),
) bool {
	if !s.reusableChannelsAllowed() {
		return true
	}
	routeSet, err := s.loadRouteSet(ctx, scope, workspace)
	if err != nil {
		if errors.Is(err, notificationmodel.ErrRouteSetNotFound) {
			return true
		}
		s.logger.Warn("Failed to load notification route set for delivery",
			slog.String("destination", destination),
			slog.String("error", err.Error()),
		)
		return false
	}
	route, ok := findRoute(routeSet, routeID)
	if !ok || !route.Enabled || !routeSet.Enabled {
		return true
	}
	channel, err := s.GetChannel(ctx, route.ChannelID)
	if err != nil {
		if errors.Is(err, notificationmodel.ErrChannelNotFound) {
			return true
		}
		s.logger.Warn("Failed to load notification channel for route delivery",
			slog.String("destination", destination),
			slog.String("error", err.Error()),
		)
		return false
	}
	if !channel.Enabled {
		return true
	}
	events := s.matchingRouteEvents(ctx, routeSet, route, batch.Events)
	if len(events) == 0 {
		return true
	}
	target := channel.ToTarget()
	if err := s.deliverChannelEvents(ctx, target, events, delivered); err != nil {
		s.logger.Warn("Failed to deliver notification route",
			slog.String("destination", destination),
			slog.String("provider", string(target.Type)),
			slog.String("error", err.Error()),
		)
		return false
	}
	return true
}

func (s *Service) ShouldDeliverNotificationBatch(chatbridge.NotificationBatch) bool {
	return true
}

// SendChannelTest sends a sample failure notification to a saved channel,
// regardless of its enabled state or configured routes. Of opts, only
// HideChannelErrors applies.
func (s *Service) SendChannelTest(ctx context.Context, channelID string, opts ...TestOption) ([]TestResult, error) {
	var options testOptions
	for _, opt := range opts {
		opt(&options)
	}
	channel, err := s.GetChannel(ctx, channelID)
	if err != nil {
		return nil, err
	}
	event := chatbridge.NotificationEvent{
		Type:       eventstore.TypeDAGRunFailed,
		Status:     testStatus("channel-test", eventstore.TypeDAGRunFailed),
		ObservedAt: time.Now().UTC(),
	}
	targets := []resolvedTarget{{
		ResultID:   channel.ID,
		ResultName: channel.Name,
		Provider:   channel.Type,
		Target:     channel.ToTarget(),
	}}
	return s.deliverTestTargets(ctx, "", targets, event, options), nil
}

// ErrCommandTestDenied is returned by SendTest, before anything is sent, when
// DenyCommandChannels is set and the test would run a command channel.
var ErrCommandTestDenied = errors.New("test send would run a command channel")

// TestOption configures SendTest and SendChannelTest.
type TestOption func(*testOptions)

type testOptions struct {
	denyCommand       bool
	hideChannelErrors bool
}

// DenyCommandChannels refuses a test send that would run a command channel.
func DenyCommandChannels() TestOption {
	return func(o *testOptions) { o.denyCommand = true }
}

// HideChannelErrors logs the error of each failed delivery, which can name
// the destination's URL or the SMTP host, and reports the delivery by the
// channel's or target's type and name instead. The report keeps the parts
// of the cause that hold no secret, except while namespaces are on.
func HideChannelErrors() TestOption {
	return func(o *testOptions) { o.hideChannelErrors = true }
}

func (s *Service) SendTest(ctx context.Context, dagName, targetID string, eventType eventstore.EventType, opts ...TestOption) ([]TestResult, error) {
	var options testOptions
	for _, opt := range opts {
		opt(&options)
	}
	if eventType == "" {
		eventType = eventstore.TypeDAGRunFailed
	}
	if !s.isSupportedEvent(eventType) {
		return nil, notificationmodel.ErrUnsupportedEvent
	}
	event := s.testEvent(ctx, dagName, eventType)

	targets, err := s.testTargetsForDAGSettings(ctx, dagName, targetID, eventType)
	if err != nil {
		if !errors.Is(err, notificationmodel.ErrSettingsNotFound) || targetID != "" {
			return nil, err
		}
		targets, err = s.testTargetsForRoutes(ctx, event, targetID)
		if err != nil {
			return nil, err
		}
	}
	if len(targets) == 0 {
		if targetID != "" {
			return nil, notificationmodel.ErrTargetNotFound
		}
		return []TestResult{}, nil
	}
	if options.denyCommand && slices.ContainsFunc(targets, func(target resolvedTarget) bool {
		return target.Target.Type == notificationmodel.ProviderCommand
	}) {
		return nil, ErrCommandTestDenied
	}

	return s.deliverTestTargets(ctx, dagName, targets, event, options), nil
}

// hiddenTestError logs err, the failed test delivery to target, and returns
// the error reported in its place. dagName is empty for a test of a channel
// itself.
func (s *Service) hiddenTestError(dagName string, target resolvedTarget, provider notificationmodel.ProviderType, err error) string {
	s.logger.Warn("Notification test delivery failed",
		slog.String("dag", dagName),
		slog.String("target", target.ResultName),
		slog.String("error", err.Error()),
	)
	// Only a saved channel's target carries the channel's provider.
	kind := "target"
	if target.Provider != "" {
		kind = "channel"
	}
	name := target.ResultName
	if name == "" {
		name = target.ResultID
	}
	cause := ""
	// While namespaces are on, users see no channel's URL or the SMTP host,
	// so no part of the cause is kept.
	if !s.namespacesEnabled {
		if c := safeDeliveryCause(err); c != "" {
			cause = ": " + c
		}
	}
	return fmt.Sprintf("delivery to %s %s %q failed%s; see the server log", provider, kind, name, cause)
}

// safeDeliveryCause describes err by its parts that hold no secret of the
// destination: the status of a failed response; the operation, a URL
// preview, and the cause of a failed request; the code of an SMTP reply; or
// the whole of a safeError. It returns "" for other errors.
func safeDeliveryCause(err error) string {
	if status, ok := errors.AsType[httpStatusError](err); ok {
		return fmt.Sprintf("notification endpoint returned HTTP %d", status.code)
	}
	if urlErr, ok := errors.AsType[*url.Error](err); ok {
		return fmt.Sprintf("%s %q: %v", urlErr.Op, notificationmodel.PreviewSecret(urlErr.URL), urlErr.Err)
	}
	if safe, ok := errors.AsType[safeError](err); ok {
		return safe.Error()
	}
	// The text of an SMTP reply is the server's own and can echo the AUTH
	// payload, so only its code is kept.
	if reply, ok := errors.AsType[*textproto.Error](err); ok {
		return fmt.Sprintf("SMTP server replied %d", reply.Code)
	}
	return ""
}

// safeError marks an error whose message holds no secret of the
// destination, so a hidden test error can keep it.
type safeError struct {
	err error
}

func (e safeError) Error() string { return e.err.Error() }

func (e safeError) Unwrap() error { return e.err }

// safeErrorf formats an error as fmt.Errorf does and marks it safeError.
// Arguments must hold no secret.
func safeErrorf(format string, args ...any) error {
	return safeError{err: fmt.Errorf(format, args...)}
}

func (s *Service) testTargetsForDAGSettings(ctx context.Context, dagName, targetID string, eventType eventstore.EventType) ([]resolvedTarget, error) {
	setting, err := s.GetByDAGName(ctx, dagName)
	if err != nil {
		return nil, err
	}
	targets := make([]resolvedTarget, 0, len(setting.Targets)+len(setting.Subscriptions))
	for _, target := range setting.Targets {
		if targetID != "" {
			if target.ID == targetID {
				targets = append(targets, resolvedTarget{
					ResultID:   target.ID,
					ResultName: target.Name,
					Target:     target,
				})
				break
			}
			continue
		}
		if notificationmodel.IsTargetEventEnabled(setting, target, eventType) {
			targets = append(targets, resolvedTarget{
				ResultID:   target.ID,
				ResultName: target.Name,
				Target:     target,
			})
		}
	}
	if s.reusableChannelsAllowed() {
		for _, subscription := range setting.Subscriptions {
			if targetID != "" && subscription.ID != targetID && subscription.ChannelID != targetID {
				continue
			}
			if targetID == "" && !notificationmodel.IsSubscriptionEventEnabled(setting, subscription, eventType) {
				continue
			}
			channel, err := s.GetChannel(ctx, subscription.ChannelID)
			if err != nil {
				if targetID != "" && errors.Is(err, notificationmodel.ErrChannelNotFound) {
					return nil, err
				}
				continue
			}
			if !channel.Enabled {
				continue
			}
			targets = append(targets, resolvedTarget{
				ResultID:   subscription.ID,
				ResultName: channel.Name,
				Provider:   channel.Type,
				Target:     channel.ToTarget(),
			})
		}
	} else if targetID != "" {
		for _, subscription := range setting.Subscriptions {
			if subscription.ID == targetID || subscription.ChannelID == targetID {
				return nil, notificationmodel.ErrTargetNotFound
			}
		}
	}
	return targets, nil
}

func (s *Service) testTargetsForRoutes(ctx context.Context, event chatbridge.NotificationEvent, targetID string) ([]resolvedTarget, error) {
	if !s.reusableChannelsAllowed() {
		return nil, nil
	}
	routeSet := s.effectiveRouteSetForEvent(ctx, event)
	if routeSet == nil || !routeSet.Enabled {
		return nil, nil
	}
	targets := make([]resolvedTarget, 0, len(routeSet.Routes))
	for _, route := range routeSet.Routes {
		if targetID != "" && route.ID != targetID && route.ChannelID != targetID {
			continue
		}
		if targetID == "" && !notificationmodel.IsRouteEventEnabled(routeSet, route, event.Type) {
			continue
		}
		channel, err := s.GetChannel(ctx, route.ChannelID)
		if err != nil {
			if targetID != "" && errors.Is(err, notificationmodel.ErrChannelNotFound) {
				return nil, err
			}
			continue
		}
		if !channel.Enabled {
			continue
		}
		targets = append(targets, resolvedTarget{
			ResultID:   route.ID,
			ResultName: channel.Name,
			Provider:   channel.Type,
			Target:     channel.ToTarget(),
		})
	}
	return targets, nil
}

func (s *Service) deliverTestTargets(ctx context.Context, dagName string, targets []resolvedTarget, event chatbridge.NotificationEvent, options testOptions) []TestResult {
	results := make([]TestResult, 0, len(targets))
	for _, target := range targets {
		err := s.deliverTarget(ctx, target.Target, []chatbridge.NotificationEvent{event})
		provider := target.Provider
		if provider == "" {
			provider = target.Target.Type
		}
		result := TestResult{
			TargetID:   target.ResultID,
			TargetName: target.ResultName,
			Provider:   provider,
			Delivered:  err == nil,
		}
		switch {
		case err != nil && options.hideChannelErrors:
			result.Error = s.hiddenTestError(dagName, target, provider, err)
		case err != nil:
			result.Error = err.Error()
		}
		results = append(results, result)
	}
	return results
}

func (s *Service) testEvent(ctx context.Context, dagName string, eventType eventstore.EventType) chatbridge.NotificationEvent {
	status := testStatus(dagName, eventType)
	if s.dagRepository != nil {
		if dag, err := s.dagRepository.GetDetails(ctx, dagName, persis.DAGLoadOptions{}); err == nil && dag != nil {
			if dag.Name != "" {
				status.Name = dag.Name
			}
			status.Labels = dag.Labels.Strings()
		}
	}
	return chatbridge.NotificationEvent{
		Key:        "notification-test:" + dagName,
		Type:       eventType,
		Status:     status,
		DAGFile:    dagName,
		ObservedAt: time.Now().UTC(),
	}
}

type resolvedTarget struct {
	ResultID   string
	ResultName string
	Provider   notificationmodel.ProviderType
	Target     notificationmodel.Target
}

func (s *Service) isSupportedEvent(eventType eventstore.EventType) bool {
	switch eventType {
	case eventstore.TypeDAGRunWaiting,
		eventstore.TypeDAGRunSucceeded,
		eventstore.TypeDAGRunPartiallySucceeded,
		eventstore.TypeDAGRunFailed,
		eventstore.TypeDAGRunAborted,
		eventstore.TypeDAGRunRejected:
		return true
	case eventstore.TypeDAGRunQueued,
		eventstore.TypeDAGRunRunning,
		eventstore.TypeDAGRunUpdated,
		eventstore.TypeLLMUsageRecorded,
		eventstore.TypeConnectionNeedsAttention,
		eventstore.TypeConnectionRestored:
		return false
	}
	return false
}

func testStatus(dagName string, eventType eventstore.EventType) *ir.DAGRunStatus {
	now := time.Now().UTC()
	status := ir.Failed
	message := "This is a test notification from Dagu."
	switch eventType {
	case eventstore.TypeDAGRunWaiting:
		status = ir.Waiting
		message = "This is a test waiting notification from Dagu."
	case eventstore.TypeDAGRunSucceeded:
		status = ir.Succeeded
		message = ""
	case eventstore.TypeDAGRunPartiallySucceeded:
		status = ir.PartiallySucceeded
		message = "This is a test partially succeeded notification from Dagu."
	case eventstore.TypeDAGRunFailed:
	case eventstore.TypeDAGRunAborted:
		status = ir.Aborted
		message = "This is a test aborted notification from Dagu."
	case eventstore.TypeDAGRunRejected:
		status = ir.Rejected
		message = "This is a test rejected notification from Dagu."
	case eventstore.TypeDAGRunQueued,
		eventstore.TypeDAGRunRunning,
		eventstore.TypeDAGRunUpdated,
		eventstore.TypeLLMUsageRecorded,
		eventstore.TypeConnectionNeedsAttention,
		eventstore.TypeConnectionRestored:
	}
	return &ir.DAGRunStatus{
		Name:       dagName,
		DAGRunID:   "notification-test",
		AttemptID:  "notification-test",
		Status:     status,
		Error:      message,
		StartedAt:  stringutil.FormatTime(now.Add(-time.Minute)),
		FinishedAt: stringutil.FormatTime(now),
	}
}

func (s *Service) deliverTarget(ctx context.Context, target notificationmodel.Target, events []chatbridge.NotificationEvent) error {
	switch target.Type {
	case notificationmodel.ProviderEmail:
		return s.sendEmail(ctx, target, events)
	case notificationmodel.ProviderWebhook:
		return s.sendWebhook(ctx, target, events)
	case notificationmodel.ProviderSlack:
		return s.withRetry(ctx, func() error { return s.sendSlack(ctx, target, events) })
	case notificationmodel.ProviderTelegram:
		return s.withRetry(ctx, func() error { return s.sendTelegram(ctx, target, events) })
	case notificationmodel.ProviderTeams:
		return s.withRetry(ctx, func() error { return s.sendTeams(ctx, target, events) })
	case notificationmodel.ProviderCommand:
		return s.sendCommand(ctx, target, events)
	default:
		return notificationmodel.ErrUnsupportedTarget
	}
}

// deliverChannelEvents delivers events to a channel target. A command runs once
// per event and can take most of the flush deadline, so each event is passed
// to delivered as its command succeeds. Each connection event is sent as a
// message of its own, in plain text.
func (s *Service) deliverChannelEvents(
	ctx context.Context,
	target notificationmodel.Target,
	events []chatbridge.NotificationEvent,
	delivered func(chatbridge.NotificationEvent),
) error {
	var runEvents, connectionEvents []chatbridge.NotificationEvent
	for _, event := range events {
		if event.Connection == nil {
			runEvents = append(runEvents, event)
		} else {
			connectionEvents = append(connectionEvents, event)
		}
	}
	sortOldestFirst(connectionEvents)
	for _, event := range connectionEvents {
		if err := s.deliverTarget(ctx, plainTextTarget(target), []chatbridge.NotificationEvent{event}); err != nil {
			return err
		}
		delivered(event)
	}
	if len(runEvents) == 0 {
		return nil
	}
	if target.Type != notificationmodel.ProviderCommand {
		return s.deliverTarget(ctx, target, runEvents)
	}
	for _, event := range runEvents {
		if err := s.deliverTarget(ctx, target, []chatbridge.NotificationEvent{event}); err != nil {
			return err
		}
		delivered(event)
	}
	return nil
}

func (s *Service) listSettings(ctx context.Context) ([]*notificationmodel.Settings, error) {
	if s.store == nil {
		return nil, nil
	}
	return s.store.List(ctx)
}

func (s *Service) loadRouteSet(ctx context.Context, scope notificationmodel.RouteScope, workspace string) (*notificationmodel.RouteSet, error) {
	if s.store == nil {
		return nil, notificationmodel.ErrRouteSetNotFound
	}
	return s.store.GetRouteSet(ctx, scope, workspace)
}

func defaultRouteSet(scope notificationmodel.RouteScope, workspace string) *notificationmodel.RouteSet {
	routeSet := &notificationmodel.RouteSet{
		Scope:         scope,
		Workspace:     workspace,
		Enabled:       true,
		InheritGlobal: true,
		Routes:        []notificationmodel.Route{},
	}
	if scope == notificationmodel.RouteScopeGlobal {
		routeSet.Workspace = ""
	}
	return routeSet
}

func routeSetID(routeSet *notificationmodel.RouteSet) string {
	if routeSet == nil {
		return ""
	}
	if routeSet.Scope == notificationmodel.RouteScopeWorkspace {
		return string(routeSet.Scope) + ":" + routeSet.Workspace
	}
	return string(routeSet.Scope)
}

const (
	destinationKindInline  = "target"
	destinationKindChannel = "channel"
	destinationKindRoute   = "route"
)

func inlineDestinationID(dagName, targetID string) string {
	if dagName == "" || targetID == "" {
		return ""
	}
	return dagName + "\x00" + targetID
}

func channelDestinationID(dagName, subscriptionID string) string {
	if dagName == "" || subscriptionID == "" {
		return ""
	}
	return destinationKindChannel + "\x00" + dagName + "\x00" + subscriptionID
}

func routeDestinationID(scope notificationmodel.RouteScope, workspace, routeID string) string {
	if scope == "" || routeID == "" {
		return ""
	}
	return destinationKindRoute + "\x00" + string(scope) + "\x00" + workspace + "\x00" + routeID
}

type parsedDestination struct {
	Kind     string
	DAGName  string
	TargetID string
	OK       bool
}

func parseDestinationID(destination string) parsedDestination {
	if rest, ok := strings.CutPrefix(destination, destinationKindChannel+"\x00"); ok {
		dagName, subscriptionID, ok := strings.Cut(rest, "\x00")
		return parsedDestination{
			Kind:     destinationKindChannel,
			DAGName:  dagName,
			TargetID: subscriptionID,
			OK:       ok && dagName != "" && subscriptionID != "",
		}
	}
	dagName, targetID, ok := strings.Cut(destination, "\x00")
	return parsedDestination{
		Kind:     destinationKindInline,
		DAGName:  dagName,
		TargetID: targetID,
		OK:       ok && dagName != "" && targetID != "",
	}
}

type parsedRouteDestination struct {
	Scope     notificationmodel.RouteScope
	Workspace string
	RouteID   string
	OK        bool
}

func parseRouteDestinationID(destination string) parsedRouteDestination {
	rest, ok := strings.CutPrefix(destination, destinationKindRoute+"\x00")
	if !ok {
		return parsedRouteDestination{}
	}
	parts := strings.SplitN(rest, "\x00", 3)
	if len(parts) != 3 || parts[0] == "" || parts[2] == "" {
		return parsedRouteDestination{}
	}
	return parsedRouteDestination{
		Scope:     notificationmodel.RouteScope(parts[0]),
		Workspace: parts[1],
		RouteID:   parts[2],
		OK:        true,
	}
}

func findTarget(setting *notificationmodel.Settings, targetID string) (notificationmodel.Target, bool) {
	if setting == nil || targetID == "" {
		return notificationmodel.Target{}, false
	}
	for _, target := range setting.Targets {
		if target.ID == targetID {
			return target, true
		}
	}
	return notificationmodel.Target{}, false
}

func findRoute(routeSet *notificationmodel.RouteSet, routeID string) (notificationmodel.Route, bool) {
	if routeSet == nil || routeID == "" {
		return notificationmodel.Route{}, false
	}
	for _, route := range routeSet.Routes {
		if route.ID == routeID {
			return route, true
		}
	}
	return notificationmodel.Route{}, false
}

func findSubscription(setting *notificationmodel.Settings, subscriptionID string) (notificationmodel.Subscription, bool) {
	if setting == nil || subscriptionID == "" {
		return notificationmodel.Subscription{}, false
	}
	for _, subscription := range setting.Subscriptions {
		if subscription.ID == subscriptionID {
			return subscription, true
		}
	}
	return notificationmodel.Subscription{}, false
}

func (s *Service) routeDestinationsForEvent(event chatbridge.NotificationEvent, seenChannelIDs map[string]struct{}) []string {
	if !s.reusableChannelsAllowed() {
		return nil
	}
	ctx := context.Background()
	routeSet := s.effectiveRouteSetForEvent(ctx, event)
	return s.routeSetDestinationsForEvent(routeSet, event, seenChannelIDs)
}

func (s *Service) routeSetDestinationsForEvent(
	routeSet *notificationmodel.RouteSet,
	event chatbridge.NotificationEvent,
	seenChannelIDs map[string]struct{},
) []string {
	if routeSet == nil || !routeSet.Enabled {
		return nil
	}
	destinations := make([]string, 0, len(routeSet.Routes))
	for _, route := range routeSet.Routes {
		if !notificationmodel.IsRouteEventEnabled(routeSet, route, event.Type) {
			continue
		}
		if _, ok := seenChannelIDs[route.ChannelID]; ok {
			continue
		}
		channel, err := s.GetChannel(context.Background(), route.ChannelID)
		if err != nil {
			if !errors.Is(err, notificationmodel.ErrChannelNotFound) {
				s.logger.Warn("Failed to load notification route channel",
					slog.String("routeSet", routeSetID(routeSet)),
					slog.String("channel", route.ChannelID),
					slog.String("error", err.Error()),
				)
			}
			continue
		}
		if !channel.Enabled {
			continue
		}
		if destination := routeDestinationID(routeSet.Scope, routeSet.Workspace, route.ID); destination != "" {
			destinations = append(destinations, destination)
			seenChannelIDs[route.ChannelID] = struct{}{}
		}
	}
	return destinations
}

func (s *Service) effectiveRouteSetForEvent(ctx context.Context, event chatbridge.NotificationEvent) *notificationmodel.RouteSet {
	workspaceName, state := eventWorkspace(event)
	if state == workspace.WorkspaceLabelInvalid && !s.namespacesEnabled {
		return nil
	}
	return s.effectiveRouteSet(ctx, workspaceName)
}

// effectiveRouteSet returns the route set that serves workspaceName: its
// own unless it inherits the global one. An empty name, or namespaces being
// on, selects the global route set.
func (s *Service) effectiveRouteSet(ctx context.Context, workspaceName string) *notificationmodel.RouteSet {
	if workspaceName != "" && !s.namespacesEnabled {
		workspaceRouteSet, err := s.loadRouteSet(ctx, notificationmodel.RouteScopeWorkspace, workspaceName)
		if err == nil {
			if !workspaceRouteSet.InheritGlobal {
				return workspaceRouteSet
			}
		} else if !errors.Is(err, notificationmodel.ErrRouteSetNotFound) {
			s.logger.Warn("Failed to load workspace notification route set",
				slog.String("workspace", workspaceName),
				slog.String("error", err.Error()),
			)
			return nil
		}
	}
	globalRouteSet, err := s.loadRouteSet(ctx, notificationmodel.RouteScopeGlobal, "")
	if err == nil {
		return globalRouteSet
	}
	if !errors.Is(err, notificationmodel.ErrRouteSetNotFound) {
		s.logger.Warn("Failed to load global notification route set",
			slog.String("error", err.Error()),
		)
	}
	return nil
}

func matchingEvents(setting *notificationmodel.Settings, target notificationmodel.Target, events []chatbridge.NotificationEvent) []chatbridge.NotificationEvent {
	result := make([]chatbridge.NotificationEvent, 0, len(events))
	for _, event := range events {
		if event.Status == nil || event.DAGRouteKey() != setting.DAGName {
			continue
		}
		if !notificationmodel.IsTargetEventEnabled(setting, target, event.Type) {
			continue
		}
		result = append(result, event)
	}
	return result
}

func matchingSubscriptionEvents(setting *notificationmodel.Settings, subscription notificationmodel.Subscription, events []chatbridge.NotificationEvent) []chatbridge.NotificationEvent {
	result := make([]chatbridge.NotificationEvent, 0, len(events))
	for _, event := range events {
		if event.Status == nil || event.DAGRouteKey() != setting.DAGName {
			continue
		}
		if !notificationmodel.IsSubscriptionEventEnabled(setting, subscription, event.Type) {
			continue
		}
		result = append(result, event)
	}
	return result
}

func (s *Service) matchingRouteEvents(ctx context.Context, routeSet *notificationmodel.RouteSet, route notificationmodel.Route, events []chatbridge.NotificationEvent) []chatbridge.NotificationEvent {
	result := make([]chatbridge.NotificationEvent, 0, len(events))
	destination := routeDestinationID(routeSet.Scope, routeSet.Workspace, route.ID)
	for _, event := range events {
		if event.Connection != nil {
			if scoped, ok := s.connectionEventFor(event, destination, route.ChannelID); ok {
				result = append(result, scoped)
			}
			continue
		}
		routeKey := event.DAGRouteKey()
		if event.Status == nil || routeKey == "" {
			continue
		}
		if !notificationmodel.IsRouteEventEnabled(routeSet, route, event.Type) {
			continue
		}
		if _, err := s.GetByDAGName(ctx, routeKey); err == nil {
			continue
		} else if !errors.Is(err, notificationmodel.ErrSettingsNotFound) {
			s.logger.Warn("Failed to load notification settings",
				slog.String("dag", routeKey),
				slog.String("error", err.Error()),
			)
			continue
		}
		effectiveRouteSet := s.effectiveRouteSetForEvent(ctx, event)
		if routeSetID(effectiveRouteSet) != routeSetID(routeSet) {
			continue
		}
		result = append(result, event)
	}
	return result
}

func eventWorkspace(event chatbridge.NotificationEvent) (string, workspace.WorkspaceLabelState) {
	if event.Status == nil {
		return "", workspace.WorkspaceLabelMissing
	}
	return workspace.WorkspaceLabelFromLabels(ir.NewLabels(event.Status.Labels))
}

func eventWorkspaceName(event chatbridge.NotificationEvent) string {
	workspaceName, state := eventWorkspace(event)
	if state == workspace.WorkspaceLabelValid {
		return workspaceName
	}
	return ""
}

func (s *Service) sendEmail(ctx context.Context, target notificationmodel.Target, events []chatbridge.NotificationEvent) error {
	if target.Email == nil || len(events) == 0 {
		return nil
	}
	workspaceSettings, err := s.GetWorkspaceSettings(ctx)
	if err != nil {
		s.logger.Warn("Failed to load notification workspace settings",
			slog.String("error", err.Error()),
		)
		return err
	}
	if workspaceSettings == nil || workspaceSettings.SMTP == nil {
		return safeErrorf("SMTP is not configured for notification email")
	}
	from := target.Email.From
	if from == "" {
		from = workspaceSettings.SMTP.From
	}
	if from == "" {
		return safeErrorf("email sender is not configured")
	}
	links := s.runLinks()
	subject := emailSubjectForEvents(target.Email, events, links)
	attachments := []string{}
	if target.Email.AttachLogs {
		attachments = logAttachments(events)
	}
	body := emailBodyForEvents(target.Email.BodyTemplate, events, links)
	return s.sendSMTP(ctx, workspaceSettings.SMTP, func(client *mailer.Client) error {
		return client.SendWithRecipients(ctx, from, target.Email.To, target.Email.Cc, target.Email.Bcc, subject, body, attachments)
	})
}

func logAttachments(events []chatbridge.NotificationEvent) []string {
	seen := map[string]struct{}{}
	var files []string
	for _, event := range events {
		if event.Status == nil {
			continue
		}
		if event.Status.Log != "" {
			if _, ok := seen[event.Status.Log]; !ok {
				seen[event.Status.Log] = struct{}{}
				files = append(files, event.Status.Log)
			}
		}
		for _, node := range event.Status.Nodes {
			if node == nil {
				continue
			}
			for _, file := range []string{node.Stdout, node.Stderr} {
				if file == "" {
					continue
				}
				if _, ok := seen[file]; ok {
					continue
				}
				seen[file] = struct{}{}
				files = append(files, file)
			}
		}
	}
	return files
}

func (s *Service) sendWebhook(ctx context.Context, target notificationmodel.Target, events []chatbridge.NotificationEvent) error {
	if target.Webhook == nil || target.Webhook.URL == "" {
		return errors.New("webhook url is not configured")
	}
	if notificationmodel.IsSlackIncomingWebhookURL(target.Webhook.URL) {
		return errors.New("slack incoming webhook URL is configured as generic webhook; use the slack provider")
	}
	if err := validateWebhookDestination(ctx, target.Webhook); err != nil {
		return err
	}
	links := s.runLinks()
	if target.Webhook.BodyTemplate != "" {
		return s.sendWebhookBodyTemplate(ctx, target, events, links)
	}
	payload := webhookPayloadForEvents(events, links)
	payload["message"] = messageForEvents(target.Webhook.MessageTemplate, events, links, nil)
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return s.postWebhookBody(ctx, target, body)
}

// sendWebhookBodyTemplate posts one custom-rendered request per event, so that
// every request carries a payload the receiving service can parse on its own.
// Each request is retried on its own, so a transient failure part-way through
// does not re-deliver the events that already succeeded.
func (s *Service) sendWebhookBodyTemplate(
	ctx context.Context,
	target notificationmodel.Target,
	events []chatbridge.NotificationEvent,
	links runLinks,
) error {
	bodies := make([][]byte, 0, len(events))
	for _, event := range events {
		if event.Status == nil {
			continue
		}
		single := []chatbridge.NotificationEvent{event}
		message := messageForEvents(target.Webhook.MessageTemplate, single, links, nil)
		body := []byte(renderWebhookBodyTemplate(target.Webhook.BodyTemplate, event, message, links))
		if !json.Valid(body) {
			return safeErrorf("webhook body template did not render valid JSON")
		}
		bodies = append(bodies, body)
	}
	for _, body := range bodies {
		if err := s.postWebhookBody(ctx, target, body); err != nil {
			return err
		}
	}
	return nil
}

// postWebhookBody delivers a single request body, retrying transient failures.
func (s *Service) postWebhookBody(ctx context.Context, target notificationmodel.Target, body []byte) error {
	return s.withRetry(ctx, func() error {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.Webhook.URL, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		netutil.SetRequestHeaders(req, target.Webhook.Headers)
		if target.Webhook.HMACSecret != "" {
			req.Header.Set("X-Dagu-Signature", "sha256="+signWebhookBody(body, target.Webhook.HMACSecret))
		}
		return s.doWebhookRequest(req)
	})
}

func (s *Service) sendSlack(ctx context.Context, target notificationmodel.Target, events []chatbridge.NotificationEvent) error {
	if target.Slack == nil || target.Slack.WebhookURL == "" {
		return errors.New("slack webhook url is not configured")
	}
	if err := validateOutboundURL(ctx, target.Slack.WebhookURL, false, false); err != nil {
		return err
	}
	body, err := json.Marshal(map[string]string{
		"text": slackTextForEvents(target.Slack.MessageTemplate, events, s.runLinks()),
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.Slack.WebhookURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return s.doWebhookRequest(req)
}

func (s *Service) sendTeams(ctx context.Context, target notificationmodel.Target, events []chatbridge.NotificationEvent) error {
	if target.Teams == nil || target.Teams.WebhookURL == "" {
		return errors.New("teams webhook url is not configured")
	}
	if err := validateOutboundURL(ctx, target.Teams.WebhookURL, false, false); err != nil {
		return err
	}
	body, err := marshalTeamsPayload(teamsPayloadForEvents(target.Teams.MessageTemplate, events, s.runLinks()))
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.Teams.WebhookURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return s.deliverRequest(req, teamsThrottleError)
}

// teamsThrottleError reports rate limiting for Microsoft Teams incoming
// webhooks, which report it in the body of a 200 response instead of with
// HTTP 429.
func teamsThrottleError(body string) error {
	if strings.Contains(body, "Microsoft Teams endpoint returned HTTP error 429") {
		return temporaryDeliveryError{err: errors.New("teams webhook is rate limited")}
	}
	return nil
}

func (s *Service) sendTelegram(ctx context.Context, target notificationmodel.Target, events []chatbridge.NotificationEvent) error {
	if target.Telegram == nil || target.Telegram.BotToken == "" || target.Telegram.ChatID == "" {
		return safeErrorf("telegram bot token or chat id is not configured")
	}
	payload := map[string]any{
		"chat_id": target.Telegram.ChatID,
		"text":    truncateTelegramText(messageForEvents(target.Telegram.MessageTemplate, events, s.runLinks(), nil)),
	}
	if target.Telegram.TopicID != "" {
		if topicID, err := strconv.Atoi(target.Telegram.TopicID); err == nil {
			payload["message_thread_id"] = topicID
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	endpoint := "https://api.telegram.org/bot" + target.Telegram.BotToken + "/sendMessage"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return s.doWebhookRequest(req)
}

// telegramMaxMessageLength is the Bot API limit for message text, counted in
// UTF-16 code units. Longer messages are rejected, not truncated.
const telegramMaxMessageLength = 4096

// truncateTelegramText shortens text to telegramMaxMessageLength, marking the
// cut with an ellipsis.
func truncateTelegramText(text string) string {
	units, cut := 0, -1
	for i, r := range text {
		units += utf16.RuneLen(r)
		if cut < 0 && units > telegramMaxMessageLength-1 {
			cut = i
		}
		if units > telegramMaxMessageLength {
			return text[:cut] + "…"
		}
	}
	return text
}

func (s *Service) doWebhookRequest(req *http.Request) error {
	return s.deliverRequest(req, nil)
}

// deliverRequest sends req and maps the response to a delivery error. checkBody,
// when set, inspects the body of an otherwise successful response.
func (s *Service) deliverRequest(req *http.Request, checkBody func(body string) error) error {
	resp, err := s.http.Do(req)
	if err != nil {
		return temporaryDeliveryError{err: err}
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		err := httpStatusError{code: resp.StatusCode, body: limitedResponseBody(resp.Body)}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			return temporaryDeliveryError{err: err}
		}
		return err
	}
	if checkBody != nil {
		return checkBody(readLimitedBody(resp.Body))
	}
	return nil
}

// httpStatusError reports a response outside 2xx. Its body can echo the
// request, so safeDeliveryCause keeps only the status.
type httpStatusError struct {
	code int
	body string
}

func (e httpStatusError) Error() string {
	return fmt.Sprintf("notification endpoint returned HTTP %d%s", e.code, e.body)
}

type temporaryDeliveryError struct {
	err error
}

func (e temporaryDeliveryError) Error() string {
	if e.err == nil {
		return "temporary notification delivery error"
	}
	return e.err.Error()
}

func (e temporaryDeliveryError) Unwrap() error {
	return e.err
}

func isTemporaryDeliveryError(err error) bool {
	var temporary temporaryDeliveryError
	return errors.As(err, &temporary)
}

func (s *Service) withRetry(ctx context.Context, send func() error) error {
	attempts := s.retry.MaxAttempts
	if attempts <= 0 {
		attempts = 1
	}
	backoff := s.retry.InitialBackoff
	maxBackoff := s.retry.MaxBackoff
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		if err := send(); err != nil {
			lastErr = err
			if attempt == attempts || !isTemporaryDeliveryError(err) {
				return err
			}
			if backoff > 0 {
				timer := time.NewTimer(backoff)
				select {
				case <-ctx.Done():
					timer.Stop()
					return ctx.Err()
				case <-timer.C:
				}
				backoff *= 2
				if maxBackoff > 0 && backoff > maxBackoff {
					backoff = maxBackoff
				}
			}
			continue
		}
		return nil
	}
	return lastErr
}

func limitedResponseBody(body io.Reader) string {
	text := readLimitedBody(body)
	if text == "" {
		return ""
	}
	return ": " + text
}

func readLimitedBody(body io.Reader) string {
	if body == nil {
		return ""
	}
	data, _ := io.ReadAll(io.LimitReader(body, 512))
	return strings.TrimSpace(string(data))
}

func validateOutboundURL(ctx context.Context, rawURL string, allowInsecureHTTP, allowPrivateNetwork bool) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	if req.URL.Scheme == "http" && !allowInsecureHTTP {
		return safeErrorf("webhook url must use https unless allowInsecureHttp is enabled")
	}
	if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
		return safeErrorf("webhook url must use http or https")
	}
	host := req.URL.Hostname()
	if host == "" {
		return safeErrorf("webhook url host is required")
	}
	if allowPrivateNetwork {
		return nil
	}
	return validatePublicHost(ctx, host, "webhook url")
}

// validateWebhookDestination applies the webhook's network policy to its URL
// and, over plain HTTP, to the host that its Host header names. An HTTP proxy
// forwards a plain HTTP request to that host in place of the URL's, but it
// tunnels HTTPS to the URL's host.
func validateWebhookDestination(ctx context.Context, webhook *notificationmodel.WebhookTarget) error {
	if err := validateOutboundURL(ctx, webhook.URL, webhook.AllowInsecureHTTP, webhook.AllowPrivateNetwork); err != nil {
		return err
	}
	target, err := url.Parse(webhook.URL)
	if err != nil {
		return err
	}
	host := netutil.HostHeader(webhook.Headers)
	if host == "" || target.Scheme != "http" || webhook.AllowPrivateNetwork {
		return nil
	}
	return validatePublicHost(ctx, (&url.URL{Host: host}).Hostname(), "webhook Host header")
}

// validatePublicHost fails when host is, or resolves to, a loopback or
// private address. subject names host in the error.
func validatePublicHost(ctx context.Context, host, subject string) error {
	if isPrivateHostLiteral(host) {
		return safeErrorf("%s targets loopback or private network", subject)
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		return rejectPrivateAddress(addr, subject)
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return safeErrorf("resolve webhook host: %w", err)
	}
	for _, addr := range addrs {
		if parsed, ok := netip.AddrFromSlice(addr.IP); ok {
			if err := rejectPrivateAddress(parsed, subject); err != nil {
				return err
			}
		}
	}
	return nil
}

func isPrivateHostLiteral(host string) bool {
	host = strings.TrimSpace(strings.TrimSuffix(strings.ToLower(host), "."))
	return host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost")
}

func rejectPrivateAddress(addr netip.Addr, subject string) error {
	if netutil.IsPrivateAddr(addr) {
		return safeErrorf("%s resolves to loopback or private network", subject)
	}
	return nil
}

func signWebhookBody(body []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func titleForEvents(events []chatbridge.NotificationEvent, links runLinks) string {
	if len(events) == 1 && events[0].Connection != nil {
		return connectionTitle(events[0])
	}
	if len(events) == 0 || events[0].Status == nil {
		return "DAG notification"
	}
	if len(events) == 1 {
		return links.withNamespace(fmt.Sprintf("%s %s", events[0].Status.Name, events[0].Status.Status.String()))
	}
	return links.withNamespace(fmt.Sprintf("%s: %d notifications", events[0].Status.Name, len(events)))
}

func emailSubjectForEvents(email *notificationmodel.EmailTarget, events []chatbridge.NotificationEvent, links runLinks) string {
	if email != nil && strings.TrimSpace(email.SubjectTemplate) != "" {
		for _, event := range events {
			if event.Status == nil {
				continue
			}
			subject := strings.TrimSpace(renderNotificationTemplate(email.SubjectTemplate, event, links))
			if subject != "" {
				if namesNamespace(email.SubjectTemplate) {
					return subject
				}
				return links.withNamespace(subject)
			}
		}
		return titleForEvents(events, links)
	}
	subject := ""
	if email != nil {
		subject = email.SubjectPrefix
	}
	if subject == "" {
		subject = "[DAGU]"
	}
	return strings.TrimSpace(fmt.Sprintf("%s %s", subject, titleForEvents(events, links)))
}

func bodyForEvents(events []chatbridge.NotificationEvent, links runLinks) string {
	var b strings.Builder
	for i, event := range events {
		if event.Connection != nil {
			if i > 0 {
				b.WriteString("\n\n")
			}
			b.WriteString(connectionText(event, links))
			b.WriteString("\n")
			continue
		}
		if event.Status == nil {
			continue
		}
		if i > 0 {
			b.WriteString("\n\n")
		}
		status := event.Status
		if shown := links.shownNamespace(); shown != "" {
			fmt.Fprintf(&b, "Namespace: %s\n", shown)
		}
		fmt.Fprintf(&b, "DAG: %s\n", status.Name)
		fmt.Fprintf(&b, "Run ID: %s\n", status.DAGRunID)
		fmt.Fprintf(&b, "Status: %s\n", status.Status.String())
		if startedAt, err := stringutil.ParseTime(status.StartedAt); err == nil && !startedAt.IsZero() {
			fmt.Fprintf(&b, "Started: %s\n", startedAt.Format(time.RFC3339))
		}
		if finishedAt, err := stringutil.ParseTime(status.FinishedAt); err == nil && !finishedAt.IsZero() {
			fmt.Fprintf(&b, "Finished: %s\n", finishedAt.Format(time.RFC3339))
		}
		if runError := status.ErrorText(); runError != "" {
			fmt.Fprintf(&b, "Error: %s\n", runError)
		}
		if runLink := notificationRunLink(status, links); runLink != "" {
			fmt.Fprintf(&b, "%s\n", runLink)
		}
	}
	return b.String()
}

// messageForEvents renders template once per event, or the default body when
// template is blank. A non-nil escape is applied to every token value and to
// the default body, never to text written in the template.
func messageForEvents(
	template string,
	events []chatbridge.NotificationEvent,
	links runLinks,
	escape func(string) string,
) string {
	if strings.TrimSpace(template) == "" {
		body := bodyForEvents(events, links)
		if escape != nil {
			// The default body has only fixed plain-text labels around the
			// values, so escaping it whole equals escaping each value.
			return escape(body)
		}
		return body
	}
	// A template that places no namespace token is led by the namespace's
	// line, as the default body is. An HTML document must start with its
	// doctype, so it is left as written.
	namespaceLine := ""
	if shown := links.shownNamespace(); shown != "" && !namesNamespace(template) && !isHTMLDocument(template) {
		if escape != nil {
			shown = escape(shown)
		}
		namespaceLine = "Namespace: " + shown + "\n"
	}
	parts := make([]string, 0, len(events))
	for _, event := range events {
		if event.Status == nil {
			continue
		}
		rendered := strings.TrimSpace(renderTemplateTokens(template, notificationTemplateValues(event, links), escape))
		if rendered != "" {
			parts = append(parts, namespaceLine+rendered)
		}
	}
	return strings.Join(parts, "\n\n")
}

// namesNamespace reports whether template places a token of the namespace.
func namesNamespace(template string) bool {
	for _, match := range notificationTemplateTokenRE.FindAllStringSubmatch(template, -1) {
		switch match[1] {
		case "namespace.name", "namespace.displayName", legacyNamespaceToken + ".name", legacyNamespaceToken + ".displayName":
			return true
		}
	}
	return false
}

// isHTMLDocument reports whether template is an HTML document, as an email
// body is sent as HTML when it starts with its doctype.
func isHTMLDocument(template string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(template)), "<!doctype html")
}

var notificationTemplateTokenRE = regexp.MustCompile(`\{\{\s*([A-Za-z0-9_.-]+)\s*\}\}`)

func renderNotificationTemplate(template string, event chatbridge.NotificationEvent, links runLinks) string {
	return renderTemplateTokens(template, notificationTemplateValues(event, links), nil)
}

// renderWebhookBodyTemplate renders a user-supplied JSON request body. Token
// values are escaped as JSON string content, so a value carrying quotes or
// newlines cannot break out of the surrounding string literal.
func renderWebhookBodyTemplate(
	template string,
	event chatbridge.NotificationEvent,
	message string,
	links runLinks,
) string {
	values := notificationTemplateValues(event, links)
	values["message"] = message
	return renderTemplateTokens(template, values, escapeJSONStringContent)
}

func renderTemplateTokens(template string, values map[string]string, escape func(string) string) string {
	return notificationTemplateTokenRE.ReplaceAllStringFunc(template, func(token string) string {
		matches := notificationTemplateTokenRE.FindStringSubmatch(token)
		if len(matches) != 2 {
			return ""
		}
		value := values[matches[1]]
		if escape != nil {
			return escape(value)
		}
		return value
	})
}

func escapeJSONStringContent(value string) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return string(encoded[1 : len(encoded)-1])
}

func notificationTemplateValues(event chatbridge.NotificationEvent, links runLinks) map[string]string {
	values := map[string]string{
		"event.type": string(event.Type),
	}
	if links.namespace != "" {
		values["namespace.name"] = links.namespace
		values["namespace.displayName"] = links.displayName
		values[legacyNamespaceToken+".name"] = links.namespace
		values[legacyNamespaceToken+".displayName"] = links.displayName
	}
	if !event.ObservedAt.IsZero() {
		values["event.observedAt"] = event.ObservedAt.Format(time.RFC3339)
	}
	if event.Connection != nil {
		connectionTemplateValues(event, values)
		return values
	}
	if event.Status == nil {
		return values
	}
	status := event.Status
	workspaceName := eventWorkspaceName(event)
	values["dag.name"] = status.Name
	values["dagName"] = status.Name
	values["run.id"] = status.DAGRunID
	values["dagRunId"] = status.DAGRunID
	values["run.status"] = status.Status.String()
	values["status"] = status.Status.String()
	runError := status.ErrorText()
	values["run.error"] = runError
	values["error"] = runError
	maps.Copy(values, notificationStepStatusValues(status))
	values["run.startedAt"] = notificationTemplateTime(status.StartedAt)
	values["run.finishedAt"] = notificationTemplateTime(status.FinishedAt)
	values["run.attemptId"] = status.AttemptID
	values["attempt.id"] = status.AttemptID
	values["attemptId"] = status.AttemptID
	values["workspace"] = workspaceName
	values["worker.id"] = status.WorkerID
	values["eventType"] = string(event.Type)
	runPath := links.run(status)
	runURL := links.url(runPath)
	runLink := ""
	if runURL != "" {
		runLink = "Run: " + runURL
	}
	values["run.path"] = runPath
	values["runPath"] = runPath
	values["run.url"] = runURL
	values["runUrl"] = runURL
	values["run.link"] = runLink
	values["runLink"] = runLink
	return values
}

func notificationStepStatusValues(status *ir.DAGRunStatus) map[string]string {
	labels := map[ir.NodeStatus][]string{
		ir.NodeFailed:             nil,
		ir.NodePartiallySucceeded: nil,
		ir.NodeAborted:            nil,
		ir.NodeSucceeded:          nil,
	}
	for _, node := range status.Nodes {
		if node == nil {
			continue
		}
		if len(node.StatusDetails) == 0 {
			if _, ok := labels[node.Status]; ok {
				labels[node.Status] = append(labels[node.Status], node.Step.Name)
			}
			continue
		}
		detailMatchesNodeStatus := false
		for _, detail := range node.StatusDetails {
			if _, ok := labels[detail.Status]; !ok {
				continue
			}
			labels[detail.Status] = append(labels[detail.Status], notificationStatusDetailLabel(node.Step.Name, detail.Label))
			detailMatchesNodeStatus = detailMatchesNodeStatus || detail.Status == node.Status
		}
		if _, ok := labels[node.Status]; ok && !detailMatchesNodeStatus {
			labels[node.Status] = append(labels[node.Status], node.Step.Name)
		}
	}

	return map[string]string{
		"run.failed_steps":              strings.Join(labels[ir.NodeFailed], ", "),
		"run.partially_succeeded_steps": strings.Join(labels[ir.NodePartiallySucceeded], ", "),
		"run.aborted_steps":             strings.Join(labels[ir.NodeAborted], ", "),
		"run.succeeded_steps":           strings.Join(labels[ir.NodeSucceeded], ", "),
	}
}

func notificationStatusDetailLabel(stepName, detail string) string {
	switch {
	case stepName == "":
		return detail
	case detail == "":
		return stepName
	default:
		return fmt.Sprintf("%s[%s]", stepName, detail)
	}
}

func notificationTemplateTime(value string) string {
	if value == "" {
		return ""
	}
	parsed, err := stringutil.ParseTime(value)
	if err != nil || parsed.IsZero() {
		return value
	}
	return parsed.Format(time.RFC3339)
}

func notificationRunPath(status *ir.DAGRunStatus) string {
	if status == nil || status.Name == "" || status.DAGRunID == "" {
		return ""
	}

	root := status.Root
	if root.Zero() {
		root = ir.NewDAGRunRef(status.Name, status.DAGRunID)
	}
	if root.Name == "" || root.ID == "" {
		return ""
	}

	base := "/dag-runs/" + url.PathEscape(root.Name) + "/" + url.PathEscape(root.ID)
	if status.Parent.Zero() || (status.Name == root.Name && status.DAGRunID == root.ID) {
		return base
	}

	query := url.Values{}
	query.Set("subDAGRunId", status.DAGRunID)
	query.Set("dagRunId", root.ID)
	query.Set("dagRunName", root.Name)
	return base + "?" + query.Encode()
}

// runLinks builds the links that a message gives to the pages of runs.
type runLinks struct {
	publicURL string
	// namespace names the namespace of the runs, or is empty to name none.
	namespace string
	// displayName is the display name of namespace.
	displayName string
	// namespaces reports that namespaces are on, so a connection's owner is
	// its namespace.
	namespaces bool
}

// runLinks returns the links of the service's runs, which name their
// namespace only while namespaces are on.
func (s *Service) runLinks() runLinks {
	links := runLinks{publicURL: s.publicURL(), namespaces: s.namespacesEnabled}
	if s.namespacesEnabled && s.namespace != "" {
		links.namespace = s.namespace
		links.displayName = s.namespace
		if s.namespaceDisplayName != nil {
			if name := s.namespaceDisplayName(); name != "" {
				links.displayName = name
			}
		}
	}
	return links
}

// shownNamespace returns the display name a notification names its namespace
// by: that of a namespace other than the default one, and "" for the
// default namespace, whose notifications read as they did before namespaces.
func (l runLinks) shownNamespace() string {
	if l.namespace == "" || strings.EqualFold(l.namespace, namespace.DefaultName) {
		return ""
	}
	return l.displayName
}

// withNamespace returns title led by the namespace that shownNamespace names.
func (l runLinks) withNamespace(title string) string {
	if shown := l.shownNamespace(); shown != "" {
		return shown + " / " + title
	}
	return title
}

// run returns the path of the page of the run status reports, or "" when
// status names no run.
func (l runLinks) run(status *ir.DAGRunStatus) string {
	return l.page(notificationRunPath(status))
}

// namespacePageParam is the query parameter that names the namespace of a
// page of the UI.
const namespacePageParam = "namespace"

// legacyNamespaceToken is the old name of the namespace in templates and in
// the events of the webhook payload, which both still carry it so templates
// and receivers made for releases with projects keep working.
const legacyNamespaceToken = "project"

// page returns path with the query parameter that names the namespace of the
// runs.
func (l runLinks) page(path string) string {
	if path == "" || l.namespace == "" {
		return path
	}
	separator := "?"
	if strings.Contains(path, "?") {
		separator = "&"
	}
	return path + separator + namespacePageParam + "=" + url.QueryEscape(l.namespace)
}

// url returns the link to path, or "" without a public URL.
func (l runLinks) url(path string) string {
	return notificationRunURL(l.publicURL, path)
}

func notificationRunURL(publicURL, runPath string) string {
	if runPath == "" {
		return ""
	}
	publicURL = normalizeNotificationPublicURL(publicURL)
	if publicURL == "" {
		return ""
	}
	return strings.TrimRight(publicURL, "/") + "/" + strings.TrimLeft(runPath, "/")
}

func notificationRunLink(status *ir.DAGRunStatus, links runLinks) string {
	if runURL := links.url(links.run(status)); runURL != "" {
		return "Run: " + runURL
	}
	return ""
}

func normalizeNotificationPublicURL(rawURL string) string {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return ""
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return ""
	}
	parsed.RawQuery = ""
	parsed.Fragment = ""
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	return parsed.String()
}

// teamsPayloadForEvents builds a Message Card accepted by Teams Workflows and
// legacy connectors. The summary provides concise notification preview text.
func teamsPayloadForEvents(template string, events []chatbridge.NotificationEvent, links runLinks) map[string]any {
	title := titleForEvents(events, links)
	return map[string]any{
		"@type":    "MessageCard",
		"@context": "http://schema.org/extensions",
		"summary":  title,
		"title":    title,
		"text":     messageForEvents(template, events, links, nil),
	}
}

// teamsMaxPayloadBytes is the request body limit of Teams incoming webhooks,
// which reject larger messages instead of truncating them. Kept below the
// documented 28 KB.
const teamsMaxPayloadBytes = 28_000

// marshalTeamsPayload encodes payload, cutting its text with an ellipsis so the
// body fits teamsMaxPayloadBytes.
func marshalTeamsPayload(payload map[string]any) ([]byte, error) {
	body, err := json.Marshal(payload)
	if err != nil || len(body) <= teamsMaxPayloadBytes {
		return body, err
	}
	const ellipsis = "…"
	text, _ := payload["text"].(string)
	// Every text byte encodes to at least one JSON byte, so dropping the
	// overflow plus the ellipsis length from the raw text always fits.
	keep := max(len(text)-(len(body)-teamsMaxPayloadBytes)-len(ellipsis), 0)
	for keep > 0 && !utf8.RuneStart(text[keep]) {
		keep--
	}
	payload["text"] = text[:keep] + ellipsis
	return json.Marshal(payload)
}

// emailBodyForEvents renders an email body. The body is sent as HTML, so token
// values are HTML-escaped to show as written.
func emailBodyForEvents(template string, events []chatbridge.NotificationEvent, links runLinks) string {
	return messageForEvents(template, events, links, html.EscapeString)
}

// slackTextEscaper escapes the characters Slack reads as the start or end of
// a mention or link.
var slackTextEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// slackTextForEvents renders Slack message text. Token values are escaped so
// that they cannot form Slack mentions or links.
func slackTextForEvents(template string, events []chatbridge.NotificationEvent, links runLinks) string {
	return messageForEvents(template, events, links, slackTextEscaper.Replace)
}

func webhookPayloadForEvents(events []chatbridge.NotificationEvent, links runLinks) map[string]any {
	items := make([]map[string]any, 0, len(events))
	for _, event := range events {
		if event.Connection != nil {
			items = append(items, connectionWebhookItem(event, links))
			continue
		}
		if event.Status == nil {
			continue
		}
		runPath := links.run(event.Status)
		item := map[string]any{
			"eventType":  string(event.Type),
			"dagName":    event.Status.Name,
			"dagRunId":   event.Status.DAGRunID,
			"runPath":    runPath,
			"status":     event.Status.Status.String(),
			"error":      event.Status.ErrorText(),
			"observedAt": event.ObservedAt.Format(time.RFC3339Nano),
		}
		if runURL := links.url(runPath); runURL != "" {
			item["runUrl"] = runURL
		}
		if links.shownNamespace() != "" {
			item["namespace"] = links.namespace
			item[legacyNamespaceToken] = links.namespace
		}
		items = append(items, item)
	}
	return map[string]any{
		"version": "v1",
		"events":  items,
	}
}

var _ chatbridge.NotificationTransport = (*Service)(nil)
var _ chatbridge.NotificationBatchDeliveryPolicyTransport = (*Service)(nil)
var _ chatbridge.NotificationRoutingTransport = (*Service)(nil)
var _ chatbridge.NotificationProgressTransport = (*Service)(nil)
