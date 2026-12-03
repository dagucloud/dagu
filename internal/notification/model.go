// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package notification

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/mail"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/mailer"
	"github.com/dagucloud/dagu/v2/internal/cmn/mailer/oauthconfig"
	"github.com/dagucloud/dagu/v2/internal/cmn/netutil"
	"github.com/google/uuid"

	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

type ProviderType string

const (
	ProviderEmail    ProviderType = "email"
	ProviderWebhook  ProviderType = "webhook"
	ProviderSlack    ProviderType = "slack"
	ProviderTelegram ProviderType = "telegram"
	ProviderTeams    ProviderType = "teams"
	ProviderCommand  ProviderType = "command"
)

var defaultEvents = []eventstore.EventType{
	eventstore.TypeDAGRunFailed,
	eventstore.TypeDAGRunWaiting,
	eventstore.TypeDAGRunAborted,
	eventstore.TypeDAGRunRejected,
}

var supportedEvents = []eventstore.EventType{
	eventstore.TypeDAGRunWaiting,
	eventstore.TypeDAGRunSucceeded,
	eventstore.TypeDAGRunPartiallySucceeded,
	eventstore.TypeDAGRunFailed,
	eventstore.TypeDAGRunAborted,
	eventstore.TypeDAGRunRejected,
}

// routeEvents are the events a route may select: the run events and the
// connection events, which only routes deliver. A route that selects none
// receives defaultEvents, so routes saved before connection events existed
// keep receiving only run events.
var routeEvents = append(slices.Clone(supportedEvents),
	eventstore.TypeConnectionNeedsAttention,
	eventstore.TypeConnectionRestored,
)

var (
	ErrSettingsNotFound   = errors.New("notification settings not found")
	ErrInvalidSettings    = errors.New("invalid notification settings")
	ErrChannelNotFound    = errors.New("notification channel not found")
	ErrChannelInUse       = errors.New("notification channel is in use")
	ErrRouteSetNotFound   = errors.New("notification route set not found")
	ErrTargetNotFound     = errors.New("notification target not found")
	ErrUnsupportedEvent   = errors.New("unsupported notification event")
	ErrUnsupportedTarget  = errors.New("unsupported notification target provider")
	ErrSecretStoreMissing = errors.New("notification secret store is not configured")
)

type RouteScope string

const (
	RouteScopeGlobal    RouteScope = "global"
	RouteScopeWorkspace RouteScope = "workspace"
)

type Settings struct {
	ID            string                 `json:"id"`
	DAGName       string                 `json:"dagName"`
	Enabled       bool                   `json:"enabled"`
	Events        []eventstore.EventType `json:"events"`
	Targets       []Target               `json:"targets"`
	Subscriptions []Subscription         `json:"subscriptions,omitempty"`
	CreatedAt     time.Time              `json:"createdAt"`
	UpdatedAt     time.Time              `json:"updatedAt"`
	UpdatedBy     string                 `json:"updatedBy,omitempty"`
}

type Channel struct {
	ID      string       `json:"id"`
	Name    string       `json:"name"`
	Type    ProviderType `json:"type"`
	Enabled bool         `json:"enabled"`

	Email    *EmailTarget    `json:"email,omitempty"`
	Webhook  *WebhookTarget  `json:"webhook,omitempty"`
	Slack    *SlackTarget    `json:"slack,omitempty"`
	Telegram *TelegramTarget `json:"telegram,omitempty"`
	Teams    *TeamsTarget    `json:"teams,omitempty"`
	Command  *CommandTarget  `json:"command,omitempty"`

	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	UpdatedBy string    `json:"updatedBy,omitempty"`
}

type WorkspaceSettings struct {
	SMTP *SMTPConfig `json:"smtp,omitempty"`

	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	UpdatedBy string    `json:"updatedBy,omitempty"`
}

type SMTPConfig struct {
	Host          string              `json:"host,omitempty"`
	Port          string              `json:"port,omitempty"`
	Username      string              `json:"username,omitempty"`
	Password      string              `json:"password,omitempty"`
	OAuth         *oauthconfig.Config `json:"oauth,omitempty"`
	From          string              `json:"from,omitempty"`
	ClearPassword bool                `json:"-"`
	// Connection signs in with the notification connection's token in
	// place of Password or OAuth.
	Connection bool `json:"connection,omitempty"`
}

type RouteSet struct {
	ID            string     `json:"id"`
	Scope         RouteScope `json:"scope"`
	Workspace     string     `json:"workspace,omitempty"`
	Enabled       bool       `json:"enabled"`
	InheritGlobal bool       `json:"inheritGlobal"`
	Routes        []Route    `json:"routes"`
	CreatedAt     time.Time  `json:"createdAt"`
	UpdatedAt     time.Time  `json:"updatedAt"`
	UpdatedBy     string     `json:"updatedBy,omitempty"`
}

type Route struct {
	ID        string                 `json:"id"`
	ChannelID string                 `json:"channelId"`
	Enabled   bool                   `json:"enabled"`
	Events    []eventstore.EventType `json:"events,omitempty"`
}

type Subscription struct {
	ID        string                 `json:"id"`
	ChannelID string                 `json:"channelId"`
	Enabled   bool                   `json:"enabled"`
	Events    []eventstore.EventType `json:"events,omitempty"`
}

type Target struct {
	ID      string                 `json:"id"`
	Name    string                 `json:"name,omitempty"`
	Type    ProviderType           `json:"type"`
	Enabled bool                   `json:"enabled"`
	Events  []eventstore.EventType `json:"events,omitempty"`

	Email    *EmailTarget    `json:"email,omitempty"`
	Webhook  *WebhookTarget  `json:"webhook,omitempty"`
	Slack    *SlackTarget    `json:"slack,omitempty"`
	Telegram *TelegramTarget `json:"telegram,omitempty"`
	Teams    *TeamsTarget    `json:"teams,omitempty"`
	Command  *CommandTarget  `json:"command,omitempty"`
}

type EmailTarget struct {
	From            string   `json:"from,omitempty"`
	To              []string `json:"to,omitempty"`
	Cc              []string `json:"cc,omitempty"`
	Bcc             []string `json:"bcc,omitempty"`
	SubjectPrefix   string   `json:"subjectPrefix,omitempty"`
	SubjectTemplate string   `json:"subjectTemplate,omitempty"`
	BodyTemplate    string   `json:"bodyTemplate,omitempty"`
	AttachLogs      bool     `json:"attachLogs,omitempty"`
}

type WebhookTarget struct {
	URL                 string            `json:"url,omitempty"`
	Headers             map[string]string `json:"headers,omitempty"`
	HMACSecret          string            `json:"hmacSecret,omitempty"`
	MessageTemplate     string            `json:"messageTemplate,omitempty"`
	BodyTemplate        string            `json:"bodyTemplate,omitempty"`
	AllowInsecureHTTP   bool              `json:"allowInsecureHttp,omitempty"`
	AllowPrivateNetwork bool              `json:"allowPrivateNetwork,omitempty"`
	ClearHeaders        bool              `json:"-"`
	ClearHMACSecret     bool              `json:"-"`
}

type SlackTarget struct {
	WebhookURL      string `json:"webhookUrl,omitempty"`
	MessageTemplate string `json:"messageTemplate,omitempty"`
}

type TelegramTarget struct {
	BotToken        string `json:"botToken,omitempty"`
	ChatID          string `json:"chatId,omitempty"`
	TopicID         string `json:"topicId,omitempty"`
	MessageTemplate string `json:"messageTemplate,omitempty"`
}

type TeamsTarget struct {
	WebhookURL      string `json:"webhookUrl,omitempty"`
	MessageTemplate string `json:"messageTemplate,omitempty"`
}

// CommandTarget is a shell command the notification server runs locally.
// The command string is stored as written. It is not a secret.
type CommandTarget struct {
	Command string `json:"command,omitempty"`
}

type PublicSettings struct {
	ID            string               `json:"id"`
	DAGName       string               `json:"dagName"`
	Enabled       bool                 `json:"enabled"`
	Events        []string             `json:"events"`
	Targets       []PublicTarget       `json:"targets"`
	Subscriptions []PublicSubscription `json:"subscriptions,omitempty"`
	CreatedAt     time.Time            `json:"createdAt"`
	UpdatedAt     time.Time            `json:"updatedAt"`
	UpdatedBy     string               `json:"updatedBy,omitempty"`
}

type PublicChannel struct {
	ID      string       `json:"id"`
	Name    string       `json:"name"`
	Type    ProviderType `json:"type"`
	Enabled bool         `json:"enabled"`

	Email    *EmailTarget          `json:"email,omitempty"`
	Webhook  *PublicWebhookTarget  `json:"webhook,omitempty"`
	Slack    *PublicSlackTarget    `json:"slack,omitempty"`
	Telegram *PublicTelegramTarget `json:"telegram,omitempty"`
	Teams    *PublicTeamsTarget    `json:"teams,omitempty"`
	Command  *CommandTarget        `json:"command,omitempty"`

	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	UpdatedBy string    `json:"updatedBy,omitempty"`
}

type PublicWorkspaceSettings struct {
	SMTP *PublicSMTPConfig `json:"smtp,omitempty"`

	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	UpdatedBy string    `json:"updatedBy,omitempty"`
}

type PublicSMTPConfig struct {
	Host               string                 `json:"host,omitempty"`
	Port               string                 `json:"port,omitempty"`
	Username           string                 `json:"username,omitempty"`
	OAuth              *PublicSMTPOAuthConfig `json:"oauth,omitempty"`
	Connection         bool                   `json:"connection,omitempty"`
	From               string                 `json:"from,omitempty"`
	PasswordConfigured bool                   `json:"passwordConfigured"`
}

type PublicSMTPOAuthConfig struct {
	Provider                     oauthconfig.Provider `json:"provider"`
	TenantID                     string               `json:"tenantId,omitempty"`
	ClientID                     string               `json:"clientId,omitempty"`
	ClientSecretConfigured       bool                 `json:"clientSecretConfigured"`
	RefreshTokenConfigured       bool                 `json:"refreshTokenConfigured"`
	ServiceAccountJSONConfigured bool                 `json:"serviceAccountJsonConfigured"`
}

type PublicRouteSet struct {
	ID            string        `json:"id"`
	Scope         RouteScope    `json:"scope"`
	Workspace     string        `json:"workspace,omitempty"`
	Enabled       bool          `json:"enabled"`
	InheritGlobal bool          `json:"inheritGlobal"`
	Routes        []PublicRoute `json:"routes"`
	CreatedAt     time.Time     `json:"createdAt"`
	UpdatedAt     time.Time     `json:"updatedAt"`
	UpdatedBy     string        `json:"updatedBy,omitempty"`
}

type PublicRoute struct {
	ID        string   `json:"id"`
	ChannelID string   `json:"channelId"`
	Enabled   bool     `json:"enabled"`
	Events    []string `json:"events,omitempty"`
}

type PublicSubscription struct {
	ID        string   `json:"id"`
	ChannelID string   `json:"channelId"`
	Enabled   bool     `json:"enabled"`
	Events    []string `json:"events,omitempty"`
}

type PublicTarget struct {
	ID      string       `json:"id"`
	Name    string       `json:"name,omitempty"`
	Type    ProviderType `json:"type"`
	Enabled bool         `json:"enabled"`
	Events  []string     `json:"events,omitempty"`

	Email    *EmailTarget          `json:"email,omitempty"`
	Webhook  *PublicWebhookTarget  `json:"webhook,omitempty"`
	Slack    *PublicSlackTarget    `json:"slack,omitempty"`
	Telegram *PublicTelegramTarget `json:"telegram,omitempty"`
	Teams    *PublicTeamsTarget    `json:"teams,omitempty"`
	Command  *CommandTarget        `json:"command,omitempty"`
}

type PublicWebhookTarget struct {
	URLConfigured        bool              `json:"urlConfigured"`
	URLPreview           string            `json:"urlPreview,omitempty"`
	Headers              map[string]string `json:"headers,omitempty"`
	HMACSecretConfigured bool              `json:"hmacSecretConfigured"`
	MessageTemplate      string            `json:"messageTemplate,omitempty"`
	BodyTemplate         string            `json:"bodyTemplate,omitempty"`
	AllowInsecureHTTP    bool              `json:"allowInsecureHttp"`
	AllowPrivateNetwork  bool              `json:"allowPrivateNetwork"`
}

type PublicSlackTarget struct {
	WebhookURLConfigured bool   `json:"webhookUrlConfigured"`
	WebhookURLPreview    string `json:"webhookUrlPreview,omitempty"`
	MessageTemplate      string `json:"messageTemplate,omitempty"`
}

type PublicTeamsTarget struct {
	WebhookURLConfigured bool   `json:"webhookUrlConfigured"`
	WebhookURLPreview    string `json:"webhookUrlPreview,omitempty"`
	MessageTemplate      string `json:"messageTemplate,omitempty"`
}

type PublicTelegramTarget struct {
	BotTokenConfigured bool   `json:"botTokenConfigured"`
	BotTokenPreview    string `json:"botTokenPreview,omitempty"`
	ChatID             string `json:"chatId,omitempty"`
	TopicID            string `json:"topicId,omitempty"`
	MessageTemplate    string `json:"messageTemplate,omitempty"`
}

// Store keeps a project's DAG routes and route sets, and reaches the
// server-wide channels and notification settings through its ChannelStore.
type Store interface {
	ChannelStore
	Save(ctx context.Context, settings *Settings) error
	GetByDAGName(ctx context.Context, dagName string) (*Settings, error)
	List(ctx context.Context) ([]*Settings, error)
	DeleteByDAGName(ctx context.Context, dagName string) error
	SaveRouteSet(ctx context.Context, routeSet *RouteSet) error
	GetRouteSet(ctx context.Context, scope RouteScope, workspace string) (*RouteSet, error)
	ListRouteSets(ctx context.Context) ([]*RouteSet, error)
	DeleteRouteSet(ctx context.Context, scope RouteScope, workspace string) error
}

// ChannelStore keeps the notification channels and notification settings
// that every project shares.
type ChannelStore interface {
	SaveWorkspaceSettings(ctx context.Context, settings *WorkspaceSettings) error
	GetWorkspaceSettings(ctx context.Context) (*WorkspaceSettings, error)
	SaveChannel(ctx context.Context, channel *Channel) error
	GetChannel(ctx context.Context, channelID string) (*Channel, error)
	ListChannels(ctx context.Context) ([]*Channel, error)
	DeleteChannel(ctx context.Context, channelID string) error
}

func NewSettings(dagName, updatedBy string) (*Settings, error) {
	if strings.TrimSpace(dagName) == "" {
		return nil, fmt.Errorf("%w: dagName is required", ErrInvalidSettings)
	}
	now := time.Now().UTC()
	return &Settings{
		ID:        uuid.New().String(),
		DAGName:   dagName,
		Enabled:   true,
		Events:    append([]eventstore.EventType(nil), defaultEvents...),
		CreatedAt: now,
		UpdatedAt: now,
		UpdatedBy: updatedBy,
	}, nil
}

func Normalize(settings *Settings, updatedBy string) (*Settings, error) {
	if settings == nil {
		return nil, fmt.Errorf("%w: settings is nil", ErrInvalidSettings)
	}
	settings.DAGName = strings.TrimSpace(settings.DAGName)
	if settings.DAGName == "" {
		return nil, fmt.Errorf("%w: dagName is required", ErrInvalidSettings)
	}
	if settings.ID == "" {
		settings.ID = uuid.New().String()
	}
	events := make([]eventstore.EventType, 0, len(settings.Events))
	for _, event := range settings.Events {
		if event == "" {
			continue
		}
		if !slices.Contains(supportedEvents, event) {
			return nil, fmt.Errorf("%w: %s", ErrUnsupportedEvent, event)
		}
		if !slices.Contains(events, event) {
			events = append(events, event)
		}
	}
	if len(events) == 0 {
		return nil, fmt.Errorf("%w: at least one notification event is required", ErrInvalidSettings)
	}
	settings.Events = events

	for i := range settings.Targets {
		if settings.Targets[i].Type == ProviderCommand {
			return nil, fmt.Errorf("%w: %s", ErrUnsupportedTarget, settings.Targets[i].Type)
		}
		if err := normalizeTarget(&settings.Targets[i]); err != nil {
			return nil, err
		}
	}
	channelIDs := make(map[string]struct{}, len(settings.Subscriptions))
	for i := range settings.Subscriptions {
		if err := normalizeSubscription(&settings.Subscriptions[i]); err != nil {
			return nil, err
		}
		if _, ok := channelIDs[settings.Subscriptions[i].ChannelID]; ok {
			return nil, fmt.Errorf("%w: duplicate notification channel subscription %s", ErrInvalidSettings, settings.Subscriptions[i].ChannelID)
		}
		channelIDs[settings.Subscriptions[i].ChannelID] = struct{}{}
	}

	now := time.Now().UTC()
	if settings.CreatedAt.IsZero() {
		settings.CreatedAt = now
	}
	settings.UpdatedAt = now
	settings.UpdatedBy = updatedBy
	return settings, nil
}

func NormalizeChannel(channel *Channel, updatedBy string) (*Channel, error) {
	if channel == nil {
		return nil, fmt.Errorf("%w: channel is nil", ErrInvalidSettings)
	}
	channel.ID = strings.TrimSpace(channel.ID)
	if channel.ID == "" {
		channel.ID = uuid.New().String()
	}
	channel.Name = strings.TrimSpace(channel.Name)
	if channel.Name == "" {
		return nil, fmt.Errorf("%w: channel name is required", ErrInvalidSettings)
	}
	target := channel.ToTarget()
	if err := normalizeTarget(&target); err != nil {
		return nil, err
	}
	channel.applyTarget(target)

	now := time.Now().UTC()
	if channel.CreatedAt.IsZero() {
		channel.CreatedAt = now
	}
	channel.UpdatedAt = now
	channel.UpdatedBy = updatedBy
	return channel, nil
}

func NormalizeWorkspaceSettings(settings *WorkspaceSettings, updatedBy string) (*WorkspaceSettings, error) {
	if settings == nil {
		settings = &WorkspaceSettings{}
	}
	if settings.SMTP != nil {
		normalized, err := normalizeSMTPConfig(settings.SMTP)
		if err != nil {
			return nil, err
		}
		settings.SMTP = normalized
	}

	now := time.Now().UTC()
	if settings.CreatedAt.IsZero() {
		settings.CreatedAt = now
	}
	settings.UpdatedAt = now
	settings.UpdatedBy = updatedBy
	return settings, nil
}

func NormalizeRouteSet(routeSet *RouteSet, updatedBy string) (*RouteSet, error) {
	if routeSet == nil {
		return nil, fmt.Errorf("%w: route set is nil", ErrInvalidSettings)
	}
	routeSet.Scope = RouteScope(strings.TrimSpace(string(routeSet.Scope)))
	routeSet.Workspace = strings.TrimSpace(routeSet.Workspace)
	switch routeSet.Scope {
	case RouteScopeGlobal:
		routeSet.Workspace = ""
		routeSet.InheritGlobal = true
	case RouteScopeWorkspace:
		if err := workspace.ValidateName(routeSet.Workspace); err != nil {
			return nil, fmt.Errorf("%w: invalid workspace route scope: %w", ErrInvalidSettings, err)
		}
	default:
		return nil, fmt.Errorf("%w: invalid notification route scope", ErrInvalidSettings)
	}
	if routeSet.ID == "" {
		routeSet.ID = uuid.New().String()
	}

	channelIDs := make(map[string]struct{}, len(routeSet.Routes))
	for i := range routeSet.Routes {
		if err := normalizeRoute(&routeSet.Routes[i]); err != nil {
			return nil, err
		}
		if _, ok := channelIDs[routeSet.Routes[i].ChannelID]; ok {
			return nil, fmt.Errorf("%w: duplicate notification route channel %s", ErrInvalidSettings, routeSet.Routes[i].ChannelID)
		}
		channelIDs[routeSet.Routes[i].ChannelID] = struct{}{}
	}

	now := time.Now().UTC()
	if routeSet.CreatedAt.IsZero() {
		routeSet.CreatedAt = now
	}
	routeSet.UpdatedAt = now
	routeSet.UpdatedBy = updatedBy
	return routeSet, nil
}

func normalizeRoute(route *Route) error {
	route.ID = strings.TrimSpace(route.ID)
	if route.ID == "" {
		route.ID = uuid.New().String()
	}
	route.ChannelID = strings.TrimSpace(route.ChannelID)
	if route.ChannelID == "" {
		return fmt.Errorf("%w: notification route channel id is required", ErrInvalidSettings)
	}
	events, err := normalizeEventList(route.Events, routeEvents, false)
	if err != nil {
		return err
	}
	route.Events = events
	return nil
}

func normalizeSMTPConfig(cfg *SMTPConfig) (*SMTPConfig, error) {
	if cfg == nil {
		return nil, nil
	}
	cfg.Host = strings.TrimSpace(cfg.Host)
	cfg.Port = strings.TrimSpace(cfg.Port)
	cfg.Username = strings.TrimSpace(cfg.Username)
	cfg.From = strings.TrimSpace(cfg.From)
	if cfg.Host == "" && cfg.Port == "" && cfg.Username == "" && cfg.Password == "" && cfg.OAuth == nil && !cfg.Connection && cfg.From == "" {
		return nil, nil
	}
	if cfg.Connection {
		// The connection's bound hosts decide where its token may go, so
		// the host stays, and XOAUTH2 names the user.
		switch {
		case cfg.Password != "" || cfg.OAuth != nil:
			return nil, fmt.Errorf("%w: smtp connection cannot be combined with password or oauth", ErrInvalidSettings)
		case cfg.Username == "":
			return nil, fmt.Errorf("%w: smtp username is required with connection", ErrInvalidSettings)
		}
	}
	if cfg.OAuth != nil {
		cfg.OAuth.Provider = strings.TrimSpace(cfg.OAuth.Provider)
		cfg.OAuth.TenantID = strings.TrimSpace(cfg.OAuth.TenantID)
		cfg.OAuth.ClientID = strings.TrimSpace(cfg.OAuth.ClientID)
		mailerConfig, err := mailer.BuildConfig(cfg.Host, cfg.Port, cfg.Username, cfg.Password, cfg.OAuth)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid smtp oauth config: %w", ErrInvalidSettings, err)
		}
		cfg.Host = mailerConfig.Host
		cfg.Port = mailerConfig.Port
		cfg.Username = mailerConfig.Username
	}
	if cfg.Host == "" {
		return nil, fmt.Errorf("%w: smtp host is required", ErrInvalidSettings)
	}
	if cfg.Port == "" {
		return nil, fmt.Errorf("%w: smtp port is required", ErrInvalidSettings)
	}
	port, err := strconv.Atoi(cfg.Port)
	if err != nil || port < 1 || port > 65535 {
		return nil, fmt.Errorf("%w: invalid smtp port", ErrInvalidSettings)
	}
	if cfg.From == "" {
		return nil, fmt.Errorf("%w: smtp sender address is required", ErrInvalidSettings)
	}
	if _, err := mail.ParseAddress(cfg.From); err != nil {
		return nil, fmt.Errorf("%w: invalid smtp sender address: %w", ErrInvalidSettings, err)
	}
	if cfg.Password != "" && cfg.Username == "" {
		return nil, fmt.Errorf("%w: smtp username is required when password is configured", ErrInvalidSettings)
	}
	return cfg, nil
}

func normalizeSubscription(subscription *Subscription) error {
	subscription.ID = strings.TrimSpace(subscription.ID)
	if subscription.ID == "" {
		subscription.ID = uuid.New().String()
	}
	subscription.ChannelID = strings.TrimSpace(subscription.ChannelID)
	if subscription.ChannelID == "" {
		return fmt.Errorf("%w: notification channel id is required", ErrInvalidSettings)
	}
	events, err := normalizeEventList(subscription.Events, supportedEvents, false)
	if err != nil {
		return err
	}
	subscription.Events = events
	return nil
}

func normalizeTarget(target *Target) error {
	target.ID = strings.TrimSpace(target.ID)
	if target.ID == "" {
		target.ID = uuid.New().String()
	}
	target.Name = strings.TrimSpace(target.Name)
	events, err := normalizeEventList(target.Events, supportedEvents, false)
	if err != nil {
		return err
	}
	target.Events = events
	switch target.Type {
	case ProviderEmail:
		if target.Email == nil {
			return fmt.Errorf("%w: email target config is required", ErrInvalidSettings)
		}
		target.Email.SubjectTemplate = normalizeTemplate(target.Email.SubjectTemplate)
		target.Email.BodyTemplate = normalizeTemplate(target.Email.BodyTemplate)
		if err := validateEmails(target.Email.To); err != nil {
			return err
		}
		if err := validateEmails(target.Email.Cc); err != nil {
			return err
		}
		if err := validateEmails(target.Email.Bcc); err != nil {
			return err
		}
		if len(target.Email.To) == 0 {
			return fmt.Errorf("%w: email target requires at least one recipient", ErrInvalidSettings)
		}
		if target.Email.From != "" {
			if _, err := mail.ParseAddress(target.Email.From); err != nil {
				return fmt.Errorf("%w: invalid from address: %w", ErrInvalidSettings, err)
			}
		}
	case ProviderWebhook:
		if target.Webhook == nil {
			return fmt.Errorf("%w: webhook target config is required", ErrInvalidSettings)
		}
		target.Webhook.MessageTemplate = normalizeTemplate(target.Webhook.MessageTemplate)
		target.Webhook.BodyTemplate = normalizeTemplate(target.Webhook.BodyTemplate)
		if target.Webhook.URL == "" {
			return fmt.Errorf("%w: webhook target requires url", ErrInvalidSettings)
		}
		if err := validateWebhookURL(target.Webhook.URL, target.Webhook.AllowInsecureHTTP, target.Webhook.AllowPrivateNetwork); err != nil {
			return err
		}
	case ProviderSlack:
		if target.Slack == nil {
			return fmt.Errorf("%w: slack target config is required", ErrInvalidSettings)
		}
		target.Slack.MessageTemplate = normalizeTemplate(target.Slack.MessageTemplate)
		if target.Slack.WebhookURL == "" {
			return fmt.Errorf("%w: slack target requires webhookUrl", ErrInvalidSettings)
		}
		if err := validateHTTPSURL(target.Slack.WebhookURL); err != nil {
			return err
		}
	case ProviderTelegram:
		if target.Telegram == nil {
			return fmt.Errorf("%w: telegram target config is required", ErrInvalidSettings)
		}
		target.Telegram.MessageTemplate = normalizeTemplate(target.Telegram.MessageTemplate)
		target.Telegram.BotToken = strings.TrimSpace(target.Telegram.BotToken)
		if target.Telegram.BotToken == "" {
			return fmt.Errorf("%w: telegram target requires botToken", ErrInvalidSettings)
		}
		target.Telegram.ChatID = strings.TrimSpace(target.Telegram.ChatID)
		if target.Telegram.ChatID == "" {
			return fmt.Errorf("%w: telegram target requires chatId", ErrInvalidSettings)
		}
		target.Telegram.TopicID = strings.TrimSpace(target.Telegram.TopicID)
		if target.Telegram.TopicID != "" {
			topicID, err := strconv.Atoi(target.Telegram.TopicID)
			if err != nil || topicID <= 0 {
				return fmt.Errorf("%w: telegram target topicId must be a positive integer", ErrInvalidSettings)
			}
		}
	case ProviderTeams:
		if target.Teams == nil {
			return fmt.Errorf("%w: teams target config is required", ErrInvalidSettings)
		}
		target.Teams.MessageTemplate = normalizeTemplate(target.Teams.MessageTemplate)
		if target.Teams.WebhookURL == "" {
			return fmt.Errorf("%w: teams target requires webhookUrl", ErrInvalidSettings)
		}
		if err := validateHTTPSURL(target.Teams.WebhookURL); err != nil {
			return err
		}
	case ProviderCommand:
		if target.Command == nil || strings.TrimSpace(target.Command.Command) == "" {
			return fmt.Errorf("%w: command target requires command", ErrInvalidSettings)
		}
		target.Command.Command = strings.TrimSpace(target.Command.Command)
		if strings.ContainsRune(target.Command.Command, 0) {
			return fmt.Errorf("%w: command contains a null byte", ErrInvalidSettings)
		}
	default:
		return fmt.Errorf("%w: %s", ErrUnsupportedTarget, target.Type)
	}
	return nil
}

func normalizeTemplate(value string) string {
	if strings.TrimSpace(value) == "" {
		return ""
	}
	return value
}

func validateEmails(values []string) error {
	for _, value := range values {
		if strings.TrimSpace(value) == "" {
			continue
		}
		if _, err := mail.ParseAddress(value); err != nil {
			return fmt.Errorf("%w: invalid email address %q: %w", ErrInvalidSettings, value, err)
		}
	}
	return nil
}

func normalizeEventList(values, supported []eventstore.EventType, requireNonEmpty bool) ([]eventstore.EventType, error) {
	events := make([]eventstore.EventType, 0, len(values))
	for _, event := range values {
		if event == "" {
			continue
		}
		if !slices.Contains(supported, event) {
			return nil, fmt.Errorf("%w: %s", ErrUnsupportedEvent, event)
		}
		if !slices.Contains(events, event) {
			events = append(events, event)
		}
	}
	if requireNonEmpty && len(events) == 0 {
		return nil, fmt.Errorf("%w: at least one notification event is required", ErrInvalidSettings)
	}
	return events, nil
}

func validateAbsoluteURL(value string) (*url.URL, error) {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, fmt.Errorf("%w: invalid target url", ErrInvalidSettings)
	}
	if parsed.Scheme != "https" && parsed.Scheme != "http" {
		return nil, fmt.Errorf("%w: target url must use http or https", ErrInvalidSettings)
	}
	return parsed, nil
}

func validateHTTPSURL(value string) error {
	parsed, err := validateAbsoluteURL(value)
	if err != nil {
		return err
	}
	if parsed.Scheme != "https" {
		return fmt.Errorf("%w: target url must use https", ErrInvalidSettings)
	}
	return nil
}

func validateWebhookURL(value string, allowInsecureHTTP, allowPrivateNetwork bool) error {
	parsed, err := validateAbsoluteURL(value)
	if err != nil {
		return err
	}
	if isSlackIncomingWebhookURL(parsed) {
		return fmt.Errorf("%w: Slack incoming webhook URLs must use the slack provider, not generic webhook", ErrInvalidSettings)
	}
	if parsed.Scheme == "http" && !allowInsecureHTTP {
		return fmt.Errorf("%w: webhook url must use https unless allowInsecureHttp is enabled", ErrInvalidSettings)
	}
	if !allowPrivateNetwork && isBlockedPrivateHostLiteral(parsed.Hostname()) {
		return fmt.Errorf("%w: webhook url must not target loopback or private network unless allowPrivateNetwork is enabled", ErrInvalidSettings)
	}
	return nil
}

func IsSlackIncomingWebhookURL(value string) bool {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil {
		return false
	}
	return isSlackIncomingWebhookURL(parsed)
}

func isSlackIncomingWebhookURL(parsed *url.URL) bool {
	if parsed == nil {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(parsed.Hostname()), ".")
	if host != "hooks.slack.com" && host != "hooks.slack-gov.com" {
		return false
	}
	return strings.HasPrefix(parsed.Path, "/services/")
}

func isBlockedPrivateHostLiteral(host string) bool {
	host = strings.TrimSpace(strings.TrimSuffix(strings.ToLower(host), "."))
	if host == "" {
		return true
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return netutil.IsPrivateAddr(addr)
}

func IsEventEnabled(settings *Settings, event eventstore.EventType) bool {
	if settings == nil || !settings.Enabled {
		return false
	}
	return matchesConfiguredEvent(settings.Events, event)
}

func IsTargetEventEnabled(settings *Settings, target Target, event eventstore.EventType) bool {
	if !IsEventEnabled(settings, event) || !target.Enabled {
		return false
	}
	if len(target.Events) == 0 {
		return true
	}
	return matchesConfiguredEvent(target.Events, event)
}

func IsSubscriptionEventEnabled(settings *Settings, subscription Subscription, event eventstore.EventType) bool {
	if !IsEventEnabled(settings, event) || !subscription.Enabled {
		return false
	}
	if len(subscription.Events) == 0 {
		return true
	}
	return matchesConfiguredEvent(subscription.Events, event)
}

func IsRouteEventEnabled(routeSet *RouteSet, route Route, event eventstore.EventType) bool {
	if routeSet == nil || !routeSet.Enabled || !route.Enabled {
		return false
	}
	if len(route.Events) == 0 {
		return matchesConfiguredEvent(defaultEvents, event)
	}
	return matchesConfiguredEvent(route.Events, event)
}

func matchesConfiguredEvent(events []eventstore.EventType, actual eventstore.EventType) bool {
	if slices.Contains(events, actual) {
		return true
	}
	return actual == eventstore.TypeDAGRunPartiallySucceeded &&
		slices.Contains(events, eventstore.TypeDAGRunSucceeded)
}

func ToPublic(settings *Settings) *PublicSettings {
	if settings == nil {
		return nil
	}
	events := make([]string, 0, len(settings.Events))
	for _, event := range settings.Events {
		events = append(events, string(event))
	}
	targets := make([]PublicTarget, 0, len(settings.Targets))
	for _, target := range settings.Targets {
		targets = append(targets, target.ToPublic())
	}
	subscriptions := make([]PublicSubscription, 0, len(settings.Subscriptions))
	for _, subscription := range settings.Subscriptions {
		subscriptions = append(subscriptions, subscription.ToPublic())
	}
	return &PublicSettings{
		ID:            settings.ID,
		DAGName:       settings.DAGName,
		Enabled:       settings.Enabled,
		Events:        events,
		Targets:       targets,
		Subscriptions: subscriptions,
		CreatedAt:     settings.CreatedAt,
		UpdatedAt:     settings.UpdatedAt,
		UpdatedBy:     settings.UpdatedBy,
	}
}

func (s Subscription) ToPublic() PublicSubscription {
	return PublicSubscription{
		ID:        s.ID,
		ChannelID: s.ChannelID,
		Enabled:   s.Enabled,
		Events:    eventStrings(s.Events),
	}
}

func (c Channel) ToPublic() PublicChannel {
	target := c.ToTarget().ToPublic()
	return PublicChannel{
		ID:        c.ID,
		Name:      c.Name,
		Type:      c.Type,
		Enabled:   c.Enabled,
		Email:     target.Email,
		Webhook:   target.Webhook,
		Slack:     target.Slack,
		Telegram:  target.Telegram,
		Teams:     target.Teams,
		Command:   target.Command,
		CreatedAt: c.CreatedAt,
		UpdatedAt: c.UpdatedAt,
		UpdatedBy: c.UpdatedBy,
	}
}

func (s WorkspaceSettings) ToPublic() PublicWorkspaceSettings {
	pub := PublicWorkspaceSettings{
		CreatedAt: s.CreatedAt,
		UpdatedAt: s.UpdatedAt,
		UpdatedBy: s.UpdatedBy,
	}
	if s.SMTP != nil {
		pub.SMTP = &PublicSMTPConfig{
			Host:               s.SMTP.Host,
			Port:               s.SMTP.Port,
			Username:           s.SMTP.Username,
			Connection:         s.SMTP.Connection,
			From:               s.SMTP.From,
			PasswordConfigured: s.SMTP.Password != "",
		}
		if s.SMTP.OAuth != nil {
			pub.SMTP.OAuth = &PublicSMTPOAuthConfig{
				Provider:                     s.SMTP.OAuth.Provider,
				TenantID:                     s.SMTP.OAuth.TenantID,
				ClientID:                     s.SMTP.OAuth.ClientID,
				ClientSecretConfigured:       s.SMTP.OAuth.ClientSecret != "",
				RefreshTokenConfigured:       s.SMTP.OAuth.RefreshToken != "",
				ServiceAccountJSONConfigured: s.SMTP.OAuth.ServiceAccountJSON != "",
			}
		}
	}
	return pub
}

func (s RouteSet) ToPublic() PublicRouteSet {
	routes := make([]PublicRoute, 0, len(s.Routes))
	for _, route := range s.Routes {
		routes = append(routes, route.ToPublic())
	}
	return PublicRouteSet{
		ID:            s.ID,
		Scope:         s.Scope,
		Workspace:     s.Workspace,
		Enabled:       s.Enabled,
		InheritGlobal: s.InheritGlobal,
		Routes:        routes,
		CreatedAt:     s.CreatedAt,
		UpdatedAt:     s.UpdatedAt,
		UpdatedBy:     s.UpdatedBy,
	}
}

func (r Route) ToPublic() PublicRoute {
	return PublicRoute{
		ID:        r.ID,
		ChannelID: r.ChannelID,
		Enabled:   r.Enabled,
		Events:    eventStrings(r.Events),
	}
}

func (c Channel) ToTarget() Target {
	target := Target{
		ID:      c.ID,
		Name:    c.Name,
		Type:    c.Type,
		Enabled: c.Enabled,
	}
	if c.Email != nil {
		copy := *c.Email
		copy.To = append([]string(nil), c.Email.To...)
		copy.Cc = append([]string(nil), c.Email.Cc...)
		copy.Bcc = append([]string(nil), c.Email.Bcc...)
		target.Email = &copy
	}
	if c.Webhook != nil {
		copy := *c.Webhook
		copy.Headers = cloneStringMap(c.Webhook.Headers)
		target.Webhook = &copy
	}
	if c.Slack != nil {
		copy := *c.Slack
		target.Slack = &copy
	}
	if c.Telegram != nil {
		copy := *c.Telegram
		target.Telegram = &copy
	}
	if c.Teams != nil {
		copy := *c.Teams
		target.Teams = &copy
	}
	if c.Command != nil {
		copy := *c.Command
		target.Command = &copy
	}
	return target
}

func (c *Channel) applyTarget(target Target) {
	c.ID = target.ID
	c.Name = target.Name
	c.Type = target.Type
	c.Enabled = target.Enabled
	c.Email = target.Email
	c.Webhook = target.Webhook
	c.Slack = target.Slack
	c.Telegram = target.Telegram
	c.Teams = target.Teams
	c.Command = target.Command
}

func (t Target) ToPublic() PublicTarget {
	pub := PublicTarget{
		ID:      t.ID,
		Name:    t.Name,
		Type:    t.Type,
		Enabled: t.Enabled,
		Events:  eventStrings(t.Events),
	}
	switch t.Type {
	case ProviderEmail:
		if t.Email != nil {
			copy := *t.Email
			pub.Email = &copy
		}
	case ProviderWebhook:
		if t.Webhook != nil {
			pub.Webhook = &PublicWebhookTarget{
				URLConfigured:        t.Webhook.URL != "",
				URLPreview:           PreviewSecret(t.Webhook.URL),
				Headers:              previewHeaderValues(t.Webhook.Headers),
				HMACSecretConfigured: t.Webhook.HMACSecret != "",
				MessageTemplate:      t.Webhook.MessageTemplate,
				BodyTemplate:         t.Webhook.BodyTemplate,
				AllowInsecureHTTP:    t.Webhook.AllowInsecureHTTP,
				AllowPrivateNetwork:  t.Webhook.AllowPrivateNetwork,
			}
		}
	case ProviderSlack:
		if t.Slack != nil {
			pub.Slack = &PublicSlackTarget{
				WebhookURLConfigured: t.Slack.WebhookURL != "",
				WebhookURLPreview:    PreviewSecret(t.Slack.WebhookURL),
				MessageTemplate:      t.Slack.MessageTemplate,
			}
		}
	case ProviderTelegram:
		if t.Telegram != nil {
			pub.Telegram = &PublicTelegramTarget{
				BotTokenConfigured: t.Telegram.BotToken != "",
				BotTokenPreview:    PreviewSecret(t.Telegram.BotToken),
				ChatID:             t.Telegram.ChatID,
				TopicID:            t.Telegram.TopicID,
				MessageTemplate:    t.Telegram.MessageTemplate,
			}
		}
	case ProviderTeams:
		if t.Teams != nil {
			pub.Teams = &PublicTeamsTarget{
				WebhookURLConfigured: t.Teams.WebhookURL != "",
				WebhookURLPreview:    PreviewSecret(t.Teams.WebhookURL),
				MessageTemplate:      t.Teams.MessageTemplate,
			}
		}
	case ProviderCommand:
		if t.Command != nil {
			copy := *t.Command
			pub.Command = &copy
		}
	}
	return pub
}

func eventStrings(events []eventstore.EventType) []string {
	if len(events) == 0 {
		return nil
	}
	result := make([]string, 0, len(events))
	for _, event := range events {
		result = append(result, string(event))
	}
	return result
}

func PreviewSecret(value string) string {
	if value == "" {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= 8 {
		return "********"
	}
	return string(runes[:4]) + "..." + string(runes[len(runes)-4:])
}

func previewHeaderValues(headers map[string]string) map[string]string {
	if len(headers) == 0 {
		return nil
	}
	result := make(map[string]string, len(headers))
	for key, value := range headers {
		result[key] = PreviewSecret(value)
	}
	return result
}

func cloneStringMap(values map[string]string) map[string]string {
	if len(values) == 0 {
		return nil
	}
	result := make(map[string]string, len(values))
	maps.Copy(result, values)
	return result
}

func PreserveSecrets(next, existing *Settings) {
	if next == nil || existing == nil {
		return
	}
	existingByID := make(map[string]Target, len(existing.Targets))
	for _, target := range existing.Targets {
		existingByID[target.ID] = target
	}
	for i := range next.Targets {
		prev, ok := existingByID[next.Targets[i].ID]
		if !ok {
			continue
		}
		preserveTargetSecrets(&next.Targets[i], prev)
	}
}

func PreserveChannelSecrets(next, existing *Channel) {
	if next == nil || existing == nil {
		return
	}
	nextTarget := next.ToTarget()
	preserveTargetSecrets(&nextTarget, existing.ToTarget())
	next.applyTarget(nextTarget)
}

func PreserveWorkspaceSecrets(next, existing *WorkspaceSettings) {
	if next == nil || existing == nil || next.SMTP == nil || existing.SMTP == nil {
		return
	}
	// The stored password goes only to the host and port it was entered for.
	// An OAuth provider fixes its own host and port, so its secrets follow the
	// OAuth identity.
	sameServer := strings.EqualFold(strings.TrimSpace(next.SMTP.Host), strings.TrimSpace(existing.SMTP.Host)) &&
		strings.TrimSpace(next.SMTP.Port) == strings.TrimSpace(existing.SMTP.Port)
	if sameServer && next.SMTP.OAuth == nil && existing.SMTP.OAuth == nil && !next.SMTP.Connection && next.SMTP.Password == "" && !next.SMTP.ClearPassword {
		next.SMTP.Password = existing.SMTP.Password
	}
	if !sameSMTPOAuthIdentity(next.SMTP, existing.SMTP) {
		return
	}
	if next.SMTP.OAuth.ClientSecret == "" {
		next.SMTP.OAuth.ClientSecret = existing.SMTP.OAuth.ClientSecret
	}
	if next.SMTP.OAuth.RefreshToken == "" {
		next.SMTP.OAuth.RefreshToken = existing.SMTP.OAuth.RefreshToken
	}
	if next.SMTP.OAuth.ServiceAccountJSON == "" {
		next.SMTP.OAuth.ServiceAccountJSON = existing.SMTP.OAuth.ServiceAccountJSON
	}
}

func sameSMTPOAuthIdentity(next, existing *SMTPConfig) bool {
	if next.OAuth == nil || existing.OAuth == nil {
		return false
	}
	return strings.TrimSpace(string(next.OAuth.Provider)) == strings.TrimSpace(string(existing.OAuth.Provider)) &&
		strings.TrimSpace(next.Username) == strings.TrimSpace(existing.Username) &&
		strings.TrimSpace(next.OAuth.TenantID) == strings.TrimSpace(existing.OAuth.TenantID) &&
		strings.TrimSpace(next.OAuth.ClientID) == strings.TrimSpace(existing.OAuth.ClientID)
}

func preserveTargetSecrets(next *Target, prev Target) {
	if next.Webhook != nil && prev.Webhook != nil {
		if next.Webhook.URL == "" {
			next.Webhook.URL = prev.Webhook.URL
		}
		// Stored headers and the HMAC secret go only to the URL they were
		// entered for; a new URL needs them entered again.
		sameURL := strings.TrimSpace(next.Webhook.URL) == strings.TrimSpace(prev.Webhook.URL)
		if sameURL && next.Webhook.HMACSecret == "" && !next.Webhook.ClearHMACSecret {
			next.Webhook.HMACSecret = prev.Webhook.HMACSecret
		}
		if sameURL && next.Webhook.Headers == nil && !next.Webhook.ClearHeaders {
			next.Webhook.Headers = prev.Webhook.Headers
		}
	}
	if next.Slack != nil && prev.Slack != nil && next.Slack.WebhookURL == "" {
		next.Slack.WebhookURL = prev.Slack.WebhookURL
	}
	if next.Telegram != nil && prev.Telegram != nil && next.Telegram.BotToken == "" {
		next.Telegram.BotToken = prev.Telegram.BotToken
	}
	if next.Teams != nil && prev.Teams != nil && next.Teams.WebhookURL == "" {
		next.Teams.WebhookURL = prev.Teams.WebhookURL
	}
}
