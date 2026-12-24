// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/webhookfilter"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
)

// Service errors.
var (
	ErrInvalidCredentials                = errors.New("invalid username or password")
	ErrInvalidToken                      = errors.New("invalid or expired token")
	ErrTokenExpired                      = errors.New("token has expired")
	ErrMissingSecret                     = errors.New("token secret is not configured")
	ErrPasswordMismatch                  = errors.New("current password is incorrect")
	ErrWeakPassword                      = errors.New("password does not meet requirements")
	ErrExternalAuthPasswordManagement    = errors.New("passwords for externally authenticated users are managed by their authentication provider")
	ErrCannotDeleteSelf                  = errors.New("cannot delete your own account")
	ErrLastAdmin                         = errors.New("at least one enabled admin must remain")
	ErrInvalidAPIKey                     = errors.New("invalid API key")
	ErrAPIKeyNotConfigured               = errors.New("API key management is not configured")
	ErrInvalidCreatorID                  = errors.New("creator ID is required")
	ErrInvalidWebhookToken               = errors.New("invalid webhook token")
	ErrWebhookNotConfigured              = errors.New("webhook management is not configured")
	ErrWebhookDisabled                   = errors.New("webhook is disabled")
	ErrWebhookReplaced                   = errors.New("webhook was replaced")
	ErrInvalidWebhookAuthMode            = errors.New("invalid webhook auth mode")
	ErrInvalidWebhookHMACEnforcementMode = errors.New("invalid webhook HMAC enforcement mode")
	ErrWebhookHMACNotSupported           = errors.New("webhook HMAC is not supported by this store")
	ErrMissingWebhookHMACSignature       = errors.New("missing webhook HMAC signature")
	ErrInvalidWebhookHMACSignature       = errors.New("invalid webhook HMAC signature")
	ErrWebhookHMACNotConfigured          = errors.New("webhook HMAC is not configured")
	ErrWebhookProfileTokenNotFound       = errors.New("webhook profile token not found")
	ErrWebhookProfileTokenLimit          = fmt.Errorf("a webhook can have at most %d profile tokens", maxWebhookProfileTokens)
	ErrWebhookProfileTokenRequiresToken  = errors.New("webhook profile tokens require token authentication")
	ErrUserDisabled                      = auth.ErrUserDisabled
)

const (
	// defaultBcryptCost is the default cost for bcrypt hashing.
	defaultBcryptCost = 12
	// minPasswordLength is the minimum required password length.
	minPasswordLength = 8
	// defaultTokenTTL is the default token time-to-live.
	defaultTokenTTL = 24 * time.Hour
	// apiKeyPrefix is the prefix for all API keys.
	apiKeyPrefix = "dagu_"
	// apiKeyRandomBytes is the number of random bytes for API key generation.
	apiKeyRandomBytes = 32
	// apiKeyPrefixLength is the length of the key prefix stored for identification.
	apiKeyPrefixLength = 8
	// apiKeyDigestPrefix identifies the digest format stored with API keys.
	apiKeyDigestPrefix = "sha256:v1:"
	// apiKeyDigestDomain separates API key digests from other SHA-256 uses.
	apiKeyDigestDomain = "dagu-api-key:v1\x00" //nolint:gosec // Domain separator, not a credential.
	// apiKeyLastUsedUpdateInterval limits persistence writes for active API keys.
	apiKeyLastUsedUpdateInterval = time.Minute
	// webhookTokenPrefix is the fixed prefix for all webhook tokens.
	webhookTokenPrefix = "dagu_wh_" //nolint:gosec // Not a credential, just a token prefix
	// webhookTokenRandomBytes is the number of random bytes for webhook token generation.
	webhookTokenRandomBytes = 32
	// webhookTokenPrefixLength is how many characters of the full token we persist.
	// Must be > len(webhookTokenPrefix) so the stored prefix includes random characters.
	webhookTokenPrefixLength = 12
	// maxWebhookProfileTokens is the maximum number of profile tokens per webhook.
	maxWebhookProfileTokens = 100
	// webhookHMACSecretRandomBytes is the number of random bytes for HMAC secret generation.
	webhookHMACSecretRandomBytes = 32
)

// Config holds the configuration for the auth service.
type Config struct {
	// TokenSecret is the opaque JWT signing key.
	TokenSecret auth.TokenSecret
	// TokenTTL is the token time-to-live.
	TokenTTL time.Duration
	// BcryptCost is the cost factor for bcrypt hashing.
	BcryptCost int
}

// Claims represents the JWT claims.
type Claims struct {
	jwt.RegisteredClaims
	UserID   string    `json:"uid"`
	Username string    `json:"username"`
	Role     auth.Role `json:"role"`
	// PasswordChangedAt is the Unix nanosecond timestamp of the user's last password
	// change at token issuance. Zero means the user had never changed their password.
	// Tokens issued before a subsequent password change are rejected.
	PasswordChangedAt int64 `json:"pwd_changed_at_ns,omitempty"`
}

// Service provides authentication and user management functionality.
type Service struct {
	store               auth.UserStore
	apiKeyStore         auth.APIKeyStore
	serviceAccountStore auth.ServiceAccountStore
	webhookStore        auth.WebhookStore
	config              Config
	// userLock serializes the user changes that can take away an enabled
	// admin, so a check across every user and its write do not interleave.
	userLock          persis.Lock
	apiKeyMigrationMu sync.Mutex
	// now gives the time that key expiry is checked against.
	now func() time.Time
}

// Option is a functional option for configuring the Service.
type Option func(*Service)

// WithAPIKeyStore sets the stores of the API keys and of the service
// accounts that own them.
func WithAPIKeyStore(keys auth.APIKeyStore, accounts auth.ServiceAccountStore) Option {
	return func(s *Service) {
		s.apiKeyStore = keys
		s.serviceAccountStore = accounts
	}
}

// WithWebhookStore sets the webhook store for the service.
func WithWebhookStore(store auth.WebhookStore) Option {
	return func(s *Service) {
		s.webhookStore = store
	}
}

// WithUserLock sets the lock that serializes user changes across every
// server sharing the user store. Without it, they are serialized only within
// this service.
func WithUserLock(lock persis.Lock) Option {
	return func(s *Service) {
		s.userLock = lock
	}
}

// New creates a new auth service using the provided user store and configuration.
// If TokenTTL or BcryptCost are not set (<= 0) they are replaced with package defaults.
func New(store auth.UserStore, config Config, opts ...Option) *Service {
	if config.TokenTTL <= 0 {
		config.TokenTTL = defaultTokenTTL
	}
	if config.BcryptCost <= 0 {
		config.BcryptCost = defaultBcryptCost
		// Under the race detector one hash at the default cost takes
		// seconds, so a test binary hashes at the lowest cost.
		if testing.Testing() {
			config.BcryptCost = bcrypt.MinCost
		}
	}
	svc := &Service{
		store:    store,
		config:   config,
		userLock: &localLock{},
		now:      time.Now,
	}
	for _, opt := range opts {
		opt(svc)
	}
	return svc
}

// localLock serializes holders within one process.
type localLock struct {
	mu sync.Mutex
}

func (l *localLock) Do(_ context.Context, fn func(held func() error) error) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return fn(func() error { return nil })
}

// dummyHash is a valid bcrypt hash used for timing attack prevention.
// When a user is not found, we still perform a bcrypt comparison against this
// hash to ensure consistent response times regardless of user existence.
// IMPORTANT: This hash uses cost 12, which must match defaultBcryptCost.
var dummyHash = []byte("$2a$12$K8gHXqrFdFvMwJBG0VlJGuAGz3FwBmTm8xnNQblN2tCxrQgPLmwHa")

// minCostDummyHash stands in for dummyHash at bcrypt.MinCost, the cost of a
// test binary.
var minCostDummyHash = []byte("$2a$04$ql6cK0DGzv//.RB2zfIOFeIjbA3CIg.GwyZPDbHPbRmaKbqzcPaL.")

// timingHash returns the dummy hash of the service's cost.
func (s *Service) timingHash() []byte {
	if s.config.BcryptCost == bcrypt.MinCost {
		return minCostDummyHash
	}
	return dummyHash
}

// Authenticate verifies credentials and returns the user if valid.
func (s *Service) Authenticate(ctx context.Context, username, password string) (*auth.User, error) {
	user, err := s.store.GetByUsername(ctx, username)
	if err != nil {
		// Always perform a bcrypt comparison to prevent timing attacks.
		// This ensures consistent response times regardless of error type.
		_ = bcrypt.CompareHashAndPassword(s.timingHash(), []byte(password))

		if errors.Is(err, auth.ErrUserNotFound) || errors.Is(err, auth.ErrInvalidUsername) {
			return nil, ErrInvalidCredentials
		}
		return nil, fmt.Errorf("failed to get user: %w", err)
	}

	if !user.CanUsePassword() {
		// Externally authenticated users must use their identity provider. Use the
		// dummy hash so this path has the same shape as an unknown username and
		// never accepts a legacy password hash that may still be persisted.
		_ = bcrypt.CompareHashAndPassword(s.timingHash(), []byte(password))
		return nil, ErrInvalidCredentials
	}

	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(password)); err != nil {
		return nil, ErrInvalidCredentials
	}

	// Check if user is disabled
	if user.IsDisabled {
		return nil, ErrUserDisabled
	}

	return user, nil
}

// TokenResult contains the generated token and its expiry time.
type TokenResult struct {
	Token     string
	ExpiresAt time.Time
}

// GenerateToken creates a JWT token for the given user.
// Returns the token string and its expiry time.
func (s *Service) GenerateToken(user *auth.User) (*TokenResult, error) {
	if !s.config.TokenSecret.IsValid() {
		return nil, ErrMissingSecret
	}

	now := time.Now()
	expiresAt := now.Add(s.config.TokenTTL)
	var pwdChangedAt int64
	if user.PasswordChangedAt != nil {
		pwdChangedAt = user.PasswordChangedAt.UnixNano()
	}
	claims := &Claims{
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   user.ID,
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(expiresAt),
		},
		UserID:            user.ID,
		Username:          user.Username,
		Role:              user.Role,
		PasswordChangedAt: pwdChangedAt,
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signedToken, err := token.SignedString(s.config.TokenSecret.SigningKey())
	if err != nil {
		return nil, err
	}

	return &TokenResult{
		Token:     signedToken,
		ExpiresAt: expiresAt,
	}, nil
}

// ValidateToken validates a JWT token and returns the claims.
func (s *Service) ValidateToken(tokenString string) (*Claims, error) {
	if !s.config.TokenSecret.IsValid() {
		return nil, ErrMissingSecret
	}

	token, err := jwt.ParseWithClaims(tokenString, &Claims{}, func(token *jwt.Token) (any, error) {
		if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", token.Header["alg"])
		}
		return s.config.TokenSecret.SigningKey(), nil
	})

	if err != nil {
		if errors.Is(err, jwt.ErrTokenExpired) {
			return nil, ErrTokenExpired
		}
		return nil, ErrInvalidToken
	}

	claims, ok := token.Claims.(*Claims)
	if !ok || !token.Valid {
		return nil, ErrInvalidToken
	}

	return claims, nil
}

// GetUserFromToken validates a token and returns the associated user.
func (s *Service) GetUserFromToken(ctx context.Context, tokenString string) (*auth.User, error) {
	claims, err := s.ValidateToken(tokenString)
	if err != nil {
		return nil, err
	}

	user, err := s.store.GetByID(ctx, claims.UserID)
	if err != nil {
		// If user was deleted after token was issued, treat as invalid token
		if errors.Is(err, auth.ErrUserNotFound) || errors.Is(err, auth.ErrInvalidUserID) {
			return nil, ErrInvalidToken
		}
		return nil, fmt.Errorf("failed to get user from token: %w", err)
	}

	// Check if user is disabled
	if user.IsDisabled {
		return nil, ErrUserDisabled
	}

	// Reject tokens issued before the user's last password change.
	// Zero claim (old tokens without the field) maps to epoch and is treated
	// as "before any real password change", so changing password invalidates them.
	if user.PasswordChangedAt != nil {
		if claims.PasswordChangedAt < user.PasswordChangedAt.UnixNano() {
			return nil, ErrInvalidToken
		}
	}

	return user, nil
}

// CreateUserInput contains the input for creating a user.
type CreateUserInput struct {
	Username        string
	Password        string
	Role            auth.Role
	WorkspaceAccess *auth.WorkspaceAccess
	// NamespaceGrants give roles in single namespaces. With them, workspace
	// access limited to no workspace leaves the user no server-wide role.
	NamespaceGrants []auth.NamespaceGrant
}

// CreateUser creates a new user.
func (s *Service) CreateUser(ctx context.Context, input CreateUserInput) (*auth.User, error) {
	if err := s.validatePassword(input.Password); err != nil {
		return nil, err
	}

	if !input.Role.Valid() {
		return nil, fmt.Errorf("invalid role: %s", input.Role)
	}
	if err := auth.ValidateAccess(input.Role, input.WorkspaceAccess, input.NamespaceGrants); err != nil {
		return nil, err
	}

	passwordHash, err := bcrypt.GenerateFromPassword([]byte(input.Password), s.config.BcryptCost)
	if err != nil {
		return nil, fmt.Errorf("failed to hash password: %w", err)
	}

	user := auth.NewUser(input.Username, string(passwordHash), input.Role)
	user.WorkspaceAccess = auth.CloneWorkspaceAccess(input.WorkspaceAccess)
	user.NamespaceGrants = slices.Clone(input.NamespaceGrants)
	if err := s.store.Create(ctx, user); err != nil {
		return nil, err
	}

	return user, nil
}

// GetUser retrieves a user by ID.
func (s *Service) GetUser(ctx context.Context, id string) (*auth.User, error) {
	return s.store.GetByID(ctx, id)
}

// ListUsers returns all users.
func (s *Service) ListUsers(ctx context.Context) ([]*auth.User, error) {
	return s.store.List(ctx)
}

// UpdateUserInput contains the input for updating a user.
// Note: Password field is supported by the service for direct usage,
// but the API handler intentionally omits it - password changes should
// go through ChangePassword (user self-service) or ResetPassword (admin).
type UpdateUserInput struct {
	Username        *string
	Role            *auth.Role
	WorkspaceAccess *auth.WorkspaceAccess
	// NamespaceGrants, when non-nil, replaces the user's namespace grants.
	NamespaceGrants *[]auth.NamespaceGrant
	Password        *string
	IsDisabled      *bool
}

// UpdateUser updates an existing user. It returns [ErrLastAdmin] when the
// change would leave no enabled admin.
func (s *Service) UpdateUser(ctx context.Context, id string, input UpdateUserInput) (*auth.User, error) {
	// Only a role or status change can take away an admin.
	if input.Role == nil && input.IsDisabled == nil {
		return s.updateUser(ctx, id, input, func() error { return nil })
	}
	var user *auth.User
	err := s.userLock.Do(ctx, func(held func() error) error {
		var err error
		user, err = s.updateUser(ctx, id, input, held)
		return err
	})
	return user, err
}

// updateUser applies input to the user with id, calling beforeWrite right
// before the write.
func (s *Service) updateUser(ctx context.Context, id string, input UpdateUserInput, beforeWrite func() error) (*auth.User, error) {
	user, err := s.store.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if input.Password != nil && !user.CanUsePassword() {
		return nil, ErrExternalAuthPasswordManagement
	}

	patch := auth.UserPatch{}
	if input.Username != nil && *input.Username != "" {
		username := *input.Username
		patch.Username = &username
	}

	effectiveRole := user.Role
	if input.Role != nil {
		if !input.Role.Valid() {
			return nil, fmt.Errorf("invalid role: %s", *input.Role)
		}
		role := *input.Role
		patch.Role = &role
		effectiveRole = role
	}

	effectiveWorkspaceAccess := auth.CloneWorkspaceAccess(user.WorkspaceAccess)
	if input.WorkspaceAccess != nil {
		patch.WorkspaceAccess = auth.CloneWorkspaceAccess(input.WorkspaceAccess)
		effectiveWorkspaceAccess = patch.WorkspaceAccess
	}

	effectiveNamespaceGrants := user.NamespaceGrants
	if input.NamespaceGrants != nil {
		grants := slices.Clone(*input.NamespaceGrants)
		patch.NamespaceGrants = &grants
		effectiveNamespaceGrants = grants
	}

	if input.Role != nil || input.WorkspaceAccess != nil || input.NamespaceGrants != nil {
		if err := auth.ValidateAccess(effectiveRole, effectiveWorkspaceAccess, effectiveNamespaceGrants); err != nil {
			return nil, err
		}
	}

	if input.Password != nil && *input.Password != "" {
		if err := s.validatePassword(*input.Password); err != nil {
			return nil, err
		}
		passwordHash, err := bcrypt.GenerateFromPassword([]byte(*input.Password), s.config.BcryptCost)
		if err != nil {
			return nil, fmt.Errorf("failed to hash password: %w", err)
		}
		hash := string(passwordHash)
		patch.PasswordHash = &hash
	}

	effectiveDisabled := user.IsDisabled
	if input.IsDisabled != nil {
		disabled := *input.IsDisabled
		patch.IsDisabled = &disabled
		effectiveDisabled = disabled
	}

	removesAdmin := isEnabledAdmin(user) && (!effectiveRole.IsAdmin() || effectiveDisabled)
	if removesAdmin {
		if err := s.requireOtherAdmin(ctx, id); err != nil {
			return nil, err
		}
	}
	if err := beforeWrite(); err != nil {
		return nil, err
	}
	updated, err := s.store.Patch(ctx, id, patch)
	if err == nil && removesAdmin {
		s.warnIfNoOtherAdmin(ctx, id)
	}
	return updated, err
}

// DeleteUser deletes a user by ID.
// The currentUserID prevents users from deleting themselves. It returns
// [ErrLastAdmin] unless an enabled admin other than the user remains.
func (s *Service) DeleteUser(ctx context.Context, id string, currentUserID string) error {
	if id == currentUserID {
		return ErrCannotDeleteSelf
	}
	return s.userLock.Do(ctx, func(held func() error) error {
		user, err := s.store.GetByID(ctx, id)
		if err != nil {
			return err
		}
		// Every delete needs another enabled admin, not only the delete of an
		// admin: a login sync can leave none, and deletes must still never
		// empty the store and reopen first-run setup.
		if err := s.requireOtherAdmin(ctx, id); err != nil {
			return err
		}
		if err := held(); err != nil {
			return err
		}
		if err := s.store.Delete(ctx, id); err != nil {
			return err
		}
		if isEnabledAdmin(user) {
			s.warnIfNoOtherAdmin(ctx, id)
		}
		return nil
	})
}

func isEnabledAdmin(user *auth.User) bool {
	return user.Role.IsAdmin() && !user.IsDisabled
}

// requireOtherAdmin returns [ErrLastAdmin] unless an enabled admin other
// than the user with id exists.
func (s *Service) requireOtherAdmin(ctx context.Context, id string) error {
	users, err := s.store.List(ctx)
	if err != nil {
		return err
	}
	for _, user := range users {
		if user.ID != id && isEnabledAdmin(user) {
			return nil
		}
	}
	return ErrLastAdmin
}

// warnIfNoOtherAdmin warns when no enabled admin other than the user with id
// remains after that user lost the role. A login sync, which does not take
// the users lock, can demote the admin that the check counted on.
func (s *Service) warnIfNoOtherAdmin(ctx context.Context, id string) {
	if errors.Is(s.requireOtherAdmin(ctx, id), ErrLastAdmin) {
		slog.Warn("No enabled admin remains: a login sync removed the admin role from the last enabled admin")
	}
}

// ChangePassword changes a user's password after verifying the old password.
func (s *Service) ChangePassword(ctx context.Context, userID, oldPassword, newPassword string) error {
	user, err := s.store.GetByID(ctx, userID)
	if err != nil {
		return err
	}
	if !user.CanUsePassword() {
		return ErrExternalAuthPasswordManagement
	}

	// Verify old password
	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(oldPassword)); err != nil {
		return ErrPasswordMismatch
	}

	// Validate new password
	if err := s.validatePassword(newPassword); err != nil {
		return err
	}

	// Hash new password
	passwordHash, err := bcrypt.GenerateFromPassword([]byte(newPassword), s.config.BcryptCost)
	if err != nil {
		return fmt.Errorf("failed to hash password: %w", err)
	}

	hash := string(passwordHash)
	_, err = s.store.Patch(ctx, userID, auth.UserPatch{PasswordHash: &hash})
	return err
}

// ResetPassword allows an admin to reset a user's password without knowing the old password.
func (s *Service) ResetPassword(ctx context.Context, userID, newPassword string) error {
	user, err := s.store.GetByID(ctx, userID)
	if err != nil {
		return err
	}
	if !user.CanUsePassword() {
		return ErrExternalAuthPasswordManagement
	}

	// Validate new password
	if err := s.validatePassword(newPassword); err != nil {
		return err
	}

	// Hash new password
	passwordHash, err := bcrypt.GenerateFromPassword([]byte(newPassword), s.config.BcryptCost)
	if err != nil {
		return fmt.Errorf("failed to hash password: %w", err)
	}

	hash := string(passwordHash)
	_, err = s.store.Patch(ctx, userID, auth.UserPatch{PasswordHash: &hash})
	return err
}

// CountUsers returns the total number of users in the store.
func (s *Service) CountUsers(ctx context.Context) (int64, error) {
	return s.store.Count(ctx)
}

// validatePassword checks if a password meets the minimum requirements.
func (s *Service) validatePassword(password string) error {
	if len(password) < minPasswordLength {
		return fmt.Errorf("%w: minimum length is %d characters", ErrWeakPassword, minPasswordLength)
	}
	return nil
}

// CreateAPIKeyInput contains the input for creating an API key.
type CreateAPIKeyInput struct {
	Name               string
	Description        string
	Role               auth.Role
	WorkspaceAccess    *auth.WorkspaceAccess
	AllowedSurfaces    []auth.APIKeySurface
	AttributionClass   auth.APIKeyAttributionClass
	OwnerUserID        string
	ServiceAccountName string
	// NamespaceGrants limit the key to namespaces. With them, workspace access
	// limited to no workspace leaves the key no server-wide role.
	NamespaceGrants []auth.NamespaceGrant
	// ExpiresAt, when set, is the time from which the key fails. It must be
	// in the future.
	ExpiresAt *time.Time
	// Admit, when set, runs once the key is stored. An error from it removes
	// the key and its account, and is returned.
	Admit func(ctx context.Context) error
}

// CreateAPIKeyResult contains the result of creating an API key.
type CreateAPIKeyResult struct {
	APIKey  *auth.APIKey
	FullKey string // Only returned once at creation
}

// CreateAPIKey creates a new API key.
func (s *Service) CreateAPIKey(ctx context.Context, input CreateAPIKeyInput, creatorID string) (*CreateAPIKeyResult, error) {
	if s.apiKeyStore == nil {
		return nil, ErrAPIKeyNotConfigured
	}

	if input.Name == "" {
		return nil, auth.ErrInvalidAPIKeyName
	}

	if !input.Role.Valid() {
		return nil, fmt.Errorf("invalid role: %s", input.Role)
	}
	if err := auth.ValidateAccess(input.Role, input.WorkspaceAccess, input.NamespaceGrants); err != nil {
		return nil, err
	}

	if creatorID == "" {
		return nil, ErrInvalidCreatorID
	}
	expiresAt, err := s.newKeyExpiry(input.ExpiresAt)
	if err != nil {
		return nil, err
	}

	// Generate API key
	keyParts, err := generateAPIKey(s.config.BcryptCost)
	if err != nil {
		return nil, fmt.Errorf("failed to generate API key: %w", err)
	}

	apiKey, err := auth.NewAPIKey(input.Name, input.Description, input.Role, keyParts.keyHash, keyParts.keyPrefix, creatorID)
	if err != nil {
		return nil, err
	}
	apiKey.KeyDigest = keyParts.keyDigest
	apiKey.ExpiresAt = expiresAt
	apiKey.WorkspaceAccess = auth.CloneWorkspaceAccess(input.WorkspaceAccess)
	apiKey.NamespaceGrants = slices.Clone(input.NamespaceGrants)
	if err := s.applyAPIKeyCreateMetadata(ctx, apiKey, input); err != nil {
		return nil, err
	}
	// The account is stored first, so the key never exists without it.
	var account *auth.ServiceAccount
	if apiKey.AttributionClass == auth.APIKeyAttributionServiceAccount {
		account = serviceAccountForKey(apiKey, uuid.NewString())
		if err := s.serviceAccountStore.CreateMissing(ctx, []*auth.ServiceAccount{account}); err != nil {
			return nil, err
		}
		apiKey.ServiceAccountID = account.ID
		applyServiceAccount(apiKey, account)
	}
	if err := s.apiKeyStore.Create(ctx, apiKey); err != nil {
		return nil, s.undoCreate(ctx, err, nil, account)
	}
	if input.Admit != nil {
		if err := input.Admit(ctx); err != nil {
			return nil, s.undoCreate(ctx, err, apiKey, account)
		}
	}

	return &CreateAPIKeyResult{
		APIKey:  apiKey,
		FullKey: keyParts.fullKey,
	}, nil
}

// apiKeyParts holds the components of a generated API key.
type apiKeyParts struct {
	fullKey   string
	keyPrefix string
	keyHash   string
	keyDigest string
}

// generateAPIKey generates a new API key with prefix, hash, and prefix for display.
func generateAPIKey(bcryptCost int) (*apiKeyParts, error) {
	randomBytes := make([]byte, apiKeyRandomBytes)
	if _, err := rand.Read(randomBytes); err != nil {
		return nil, fmt.Errorf("failed to generate random bytes: %w", err)
	}

	return hashAPIKey(apiKeyPrefix+stringutil.Base58Encode(randomBytes), bcryptCost)
}

// hashAPIKey returns the stored parts of fullKey.
func hashAPIKey(fullKey string, bcryptCost int) (*apiKeyParts, error) {
	// Store first N characters as prefix for identification
	var keyPrefix string
	if len(fullKey) >= apiKeyPrefixLength {
		keyPrefix = fullKey[:apiKeyPrefixLength]
	} else {
		keyPrefix = fullKey
	}

	// Hash the full key
	hashBytes, err := bcrypt.GenerateFromPassword([]byte(fullKey), bcryptCost)
	if err != nil {
		return nil, fmt.Errorf("failed to hash API key: %w", err)
	}

	return &apiKeyParts{
		fullKey:   fullKey,
		keyPrefix: keyPrefix,
		keyHash:   string(hashBytes),
		keyDigest: apiKeyDigest(fullKey),
	}, nil
}

func apiKeyDigest(fullKey string) string {
	sum := sha256.Sum256([]byte(apiKeyDigestDomain + fullKey))
	return apiKeyDigestPrefix + hex.EncodeToString(sum[:])
}

// GetAPIKey retrieves an API key by ID. A service-account key has its
// account's access and name; one whose account is missing is as stored. A
// user's key has its effective access.
func (s *Service) GetAPIKey(ctx context.Context, id string) (*auth.APIKey, error) {
	if s.apiKeyStore == nil {
		return nil, ErrAPIKeyNotConfigured
	}
	key, err := s.apiKeyStore.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	normalized := auth.NormalizeAPIKeyMetadata(key)
	if normalized.AttributionClass != auth.APIKeyAttributionServiceAccount {
		s.applyEffectiveAccess(ctx, []*auth.APIKey{key})
		return key, nil
	}
	account, err := s.serviceAccountStore.GetByID(ctx, normalized.ServiceAccountID)
	switch {
	case errors.Is(err, auth.ErrServiceAccountNotFound):
	case err != nil:
		return nil, err
	default:
		applyServiceAccount(key, account)
	}
	return key, nil
}

// ListAPIKeys returns all API keys. A service-account key has its account's
// access and name; one whose account is missing is as stored. A user's key
// has its effective access.
func (s *Service) ListAPIKeys(ctx context.Context) ([]*auth.APIKey, error) {
	if s.apiKeyStore == nil {
		return nil, ErrAPIKeyNotConfigured
	}
	keys, err := s.apiKeyStore.List(ctx)
	if err != nil {
		return nil, err
	}
	accounts, err := s.serviceAccountsByID(ctx)
	if err != nil {
		return nil, err
	}
	for _, key := range keys {
		normalized := auth.NormalizeAPIKeyMetadata(key)
		if account, ok := accounts[normalized.ServiceAccountID]; ok &&
			normalized.AttributionClass == auth.APIKeyAttributionServiceAccount {
			applyServiceAccount(key, account)
		}
	}
	s.applyEffectiveAccess(ctx, keys)
	return keys, nil
}

// UpdateAPIKeyInput contains the input for updating an API key.
type UpdateAPIKeyInput struct {
	Name               *string
	Description        *string
	Role               *auth.Role
	WorkspaceAccess    *auth.WorkspaceAccess
	AllowedSurfaces    *[]auth.APIKeySurface
	AttributionClass   *auth.APIKeyAttributionClass
	OwnerUserID        *string
	ServiceAccountName *string
	// NamespaceGrants, when non-nil, replaces the key's namespace grants.
	NamespaceGrants *[]auth.NamespaceGrant
	// ExpiresAt, when non-nil, replaces the key's expiry. Any time is
	// accepted; a past one expires the key at once.
	ExpiresAt *time.Time
	// ClearExpiresAt removes the key's expiry.
	ClearExpiresAt bool
	// Check, when set and the change writes a service-account key's account,
	// is given the account as stored and as it would be stored, and an error
	// from it refuses the change. It may run more than once; the last run
	// decides.
	Check func(before, after *auth.ServiceAccount) error
}

// UpdateAPIKey updates an existing API key. A change to the access or
// service account name of a key whose account holds other keys returns
// auth.ErrServiceAccountHasOtherKeys, since it would change those keys too.
// A key of a managed account returns auth.ErrServiceAccountManaged.
func (s *Service) UpdateAPIKey(ctx context.Context, id string, input UpdateAPIKeyInput) (*auth.APIKey, error) {
	if s.apiKeyStore == nil {
		return nil, ErrAPIKeyNotConfigured
	}

	apiKey, err := s.apiKeyStore.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	stored := auth.NormalizeAPIKeyMetadata(apiKey)
	if input.AttributionClass != nil {
		requested := *input.AttributionClass
		if requested == "" {
			requested = auth.APIKeyAttributionServiceAccount
		}
		if requested != stored.AttributionClass {
			return nil, auth.ErrInvalidAPIKeyAttribution
		}
	}
	// A service-account key's access and name are its account's, which the
	// changes below apply to.
	var account *auth.ServiceAccount
	if stored.AttributionClass == auth.APIKeyAttributionServiceAccount {
		if account, err = s.serviceAccountStore.GetByID(ctx, stored.ServiceAccountID); err != nil {
			return nil, err
		}
		if isManagedByConfig(account) {
			return nil, auth.ErrServiceAccountManaged
		}
		applyServiceAccount(apiKey, account)
	}

	if input.Name != nil && *input.Name != "" {
		apiKey.Name = *input.Name
	}

	if input.Description != nil {
		apiKey.Description = *input.Description
	}

	if input.Role != nil {
		if !input.Role.Valid() {
			return nil, fmt.Errorf("invalid role: %s", *input.Role)
		}
		apiKey.Role = *input.Role
	}

	if input.WorkspaceAccess != nil {
		apiKey.WorkspaceAccess = auth.CloneWorkspaceAccess(input.WorkspaceAccess)
	}
	if input.AllowedSurfaces != nil {
		if err := validateAPIKeySurfaces(*input.AllowedSurfaces); err != nil {
			return nil, err
		}
		apiKey.AllowedSurfaces = auth.CloneAPIKeySurfaces(*input.AllowedSurfaces)
	}
	if input.OwnerUserID != nil {
		apiKey.OwnerUserID = *input.OwnerUserID
	}
	if input.NamespaceGrants != nil {
		apiKey.NamespaceGrants = slices.Clone(*input.NamespaceGrants)
	}
	if input.ClearExpiresAt {
		apiKey.ExpiresAt = nil
	}
	if input.ExpiresAt != nil {
		if apiKey.ExpiresAt, err = utcKeyExpiry(*input.ExpiresAt); err != nil {
			return nil, err
		}
	}
	if err := s.applyAPIKeyUpdateMetadata(ctx, apiKey); err != nil {
		return nil, err
	}

	if err := auth.ValidateAccess(apiKey.Role, apiKey.WorkspaceAccess, apiKey.NamespaceGrants); err != nil {
		return nil, err
	}

	apiKey.UpdatedAt = time.Now().UTC()

	// The account is written first: it decides what the key may do, and the
	// key keeps a copy for older releases.
	var restoreAccount func() error
	if account != nil && (input.Role != nil || input.WorkspaceAccess != nil ||
		input.NamespaceGrants != nil || input.ServiceAccountName != nil) {
		input.Check = s.refuseSharedAccountChange(ctx, input.Check)
		previous, err := s.updateServiceAccount(ctx, account, apiKey, input)
		if err != nil {
			return nil, err
		}
		// The key write and a restore finish even when the request goes away,
		// so the account and the key's copy do not stay apart.
		ctx = context.WithoutCancel(ctx)
		applyServiceAccount(apiKey, account)
		written := *account
		restoreAccount = func() error { return s.restoreServiceAccount(ctx, &previous, &written) }
	}

	if err := s.apiKeyStore.Update(ctx, apiKey); err != nil {
		// A refused change, such as a taken key name, leaves the account as
		// it was.
		if restoreAccount != nil {
			if restoreErr := restoreAccount(); restoreErr != nil {
				return nil, errors.Join(err, restoreErr)
			}
		}
		return nil, err
	}

	return apiKey, nil
}

// DeleteAPIKey deletes an API key by ID. A key of a managed account returns
// auth.ErrServiceAccountManaged.
func (s *Service) DeleteAPIKey(ctx context.Context, id string) error {
	if s.apiKeyStore == nil {
		return ErrAPIKeyNotConfigured
	}
	key, err := s.apiKeyStore.GetByID(ctx, id)
	if err != nil {
		return err
	}
	if key = auth.NormalizeAPIKeyMetadata(key); key.AttributionClass == auth.APIKeyAttributionServiceAccount {
		// A key whose account is missing has no manager.
		account, err := s.serviceAccountStore.GetByID(ctx, key.ServiceAccountID)
		switch {
		case errors.Is(err, auth.ErrServiceAccountNotFound):
		case err != nil:
			return err
		case isManagedByConfig(account):
			return auth.ErrServiceAccountManaged
		}
	}
	return s.apiKeyStore.Delete(ctx, id)
}

// ValidateAPIKey validates an API key and returns the associated APIKey if valid.
func (s *Service) ValidateAPIKey(ctx context.Context, keySecret string) (*auth.APIKey, error) {
	if s.apiKeyStore == nil {
		return nil, ErrAPIKeyNotConfigured
	}

	// Check for correct prefix
	if !strings.HasPrefix(keySecret, apiKeyPrefix) {
		return nil, ErrInvalidAPIKey
	}

	digest := apiKeyDigest(keySecret)
	key, err := s.apiKeyStore.GetByDigest(ctx, digest)
	if err == nil {
		return s.finishAPIKeyValidation(ctx, key)
	}
	if !errors.Is(err, auth.ErrAPIKeyNotFound) {
		return nil, fmt.Errorf("failed to get API key by digest: %w", err)
	}

	return s.validateLegacyAPIKey(ctx, keySecret, digest)
}

func (s *Service) validateLegacyAPIKey(ctx context.Context, keySecret, digest string) (*auth.APIKey, error) {
	s.apiKeyMigrationMu.Lock()
	defer s.apiKeyMigrationMu.Unlock()

	key, err := s.apiKeyStore.GetByDigest(ctx, digest)
	if err == nil {
		return s.finishAPIKeyValidation(ctx, key)
	}
	if !errors.Is(err, auth.ErrAPIKeyNotFound) {
		return nil, fmt.Errorf("failed to recheck API key digest: %w", err)
	}

	keys, err := s.apiKeyStore.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to list legacy API keys: %w", err)
	}

	for _, key := range keys {
		if !matchesLegacyAPIKey(key, keySecret) {
			continue
		}

		if err := s.apiKeyStore.PromoteDigest(ctx, key.ID, digest); err != nil {
			slog.Error("failed to promote legacy API key digest", "keyID", key.ID, "error", err)
		} else {
			key.KeyDigest = digest
		}
		return s.finishAPIKeyValidation(ctx, key)
	}

	return nil, ErrInvalidAPIKey
}

// matchesLegacyAPIKey reports whether key, stored without a digest, is
// fullKey.
func matchesLegacyAPIKey(key *auth.APIKey, fullKey string) bool {
	return key.KeyDigest == "" && key.KeyPrefix == fullKey[:min(len(fullKey), apiKeyPrefixLength)] &&
		bcrypt.CompareHashAndPassword([]byte(key.KeyHash), []byte(fullKey)) == nil
}

// finishAPIKeyValidation checks the expiry and the owner of a found key. A
// service-account key is returned with its account's access and name, and a
// user's key with its effective access, which decide what the request may do.
func (s *Service) finishAPIKeyValidation(ctx context.Context, key *auth.APIKey) (*auth.APIKey, error) {
	// An expired key fails as an unknown key does.
	if key == nil || key.Expired(s.now()) {
		return nil, ErrInvalidAPIKey
	}
	key = auth.NormalizeAPIKeyMetadata(key)
	if key.AttributionClass == auth.APIKeyAttributionServiceAccount {
		// A missing or disabled account fails as an unknown key does.
		account, err := s.serviceAccountStore.GetByID(ctx, key.ServiceAccountID)
		if err != nil && !errors.Is(err, auth.ErrServiceAccountNotFound) {
			slog.Error("failed to read the service account of an API key", "keyID", key.ID, "error", err)
		}
		if err != nil || account.Disabled {
			return nil, ErrInvalidAPIKey
		}
		applyServiceAccount(key, account)
	}
	if err := s.applyAPIKeyOwner(ctx, key); err != nil {
		return nil, err
	}
	s.updateAPIKeyLastUsed(ctx, key)
	return key, nil
}

// newKeyExpiry returns the expiry of a new key in UTC, refusing one that is
// not in the future.
func (s *Service) newKeyExpiry(expiresAt *time.Time) (*time.Time, error) {
	if expiresAt == nil {
		return nil, nil
	}
	if !expiresAt.After(s.now()) {
		return nil, auth.ErrInvalidAPIKeyExpiry
	}
	return utcKeyExpiry(*expiresAt)
}

// utcKeyExpiry returns expiresAt in UTC, refusing a time whose year there
// falls outside 1 to 9999, which a stored key cannot hold.
func utcKeyExpiry(expiresAt time.Time) (*time.Time, error) {
	utc := expiresAt.UTC()
	if year := utc.Year(); year < 1 || year > 9999 {
		return nil, auth.ErrInvalidAPIKeyExpiry
	}
	return &utc, nil
}

func (s *Service) updateAPIKeyLastUsed(ctx context.Context, key *auth.APIKey) {
	now := time.Now().UTC()
	if key.LastUsedAt != nil && now.Sub(*key.LastUsedAt) < apiKeyLastUsedUpdateInterval {
		return
	}
	if err := s.apiKeyStore.UpdateLastUsed(ctx, key.ID); err != nil {
		slog.Error("failed to update API key last used timestamp", "keyID", key.ID, "error", err)
	}
}

func (s *Service) applyAPIKeyCreateMetadata(ctx context.Context, key *auth.APIKey, input CreateAPIKeyInput) error {
	if err := validateAPIKeySurfaces(input.AllowedSurfaces); err != nil {
		return err
	}
	key.AllowedSurfaces = auth.CloneAPIKeySurfaces(input.AllowedSurfaces)
	if input.AttributionClass == "" {
		input.AttributionClass = auth.APIKeyAttributionServiceAccount
	}
	key.AttributionClass = input.AttributionClass
	key.OwnerUserID = input.OwnerUserID
	key.ServiceAccountName = input.ServiceAccountName
	return s.applyAPIKeyUpdateMetadata(ctx, key)
}

func (s *Service) applyAPIKeyUpdateMetadata(ctx context.Context, key *auth.APIKey) error {
	if key == nil {
		return auth.ErrInvalidAPIKeyAttribution
	}
	key.AllowedSurfaces = auth.CloneAPIKeySurfaces(key.AllowedSurfaces)
	switch key.AttributionClass {
	case "", auth.APIKeyAttributionServiceAccount:
		key.AttributionClass = auth.APIKeyAttributionServiceAccount
		key.OwnerUserID = ""
		key.OwnerUsername = ""
	case auth.APIKeyAttributionUserOwned:
		if strings.TrimSpace(key.OwnerUserID) == "" {
			return auth.ErrInvalidAPIKeyAttribution
		}
		if s.store == nil {
			return auth.ErrInvalidAPIKeyAttribution
		}
		owner, err := s.store.GetByID(ctx, key.OwnerUserID)
		if err != nil || owner == nil || owner.IsDisabled {
			return auth.ErrInvalidAPIKeyAttribution
		}
		key.OwnerUsername = owner.Username
		key.ServiceAccountID = ""
		key.ServiceAccountName = ""
		setEffectiveAccess(key, owner)
	default:
		return auth.ErrInvalidAPIKeyAttribution
	}
	return nil
}

// applyAPIKeyOwner checks the owner of a user's key and gives the key the
// access its owner caps it to.
func (s *Service) applyAPIKeyOwner(ctx context.Context, key *auth.APIKey) error {
	if key == nil || key.AttributionClass != auth.APIKeyAttributionUserOwned {
		return nil
	}
	if strings.TrimSpace(key.OwnerUserID) == "" {
		return ErrInvalidAPIKey
	}
	if s.store == nil {
		return ErrInvalidAPIKey
	}
	owner, err := s.store.GetByID(ctx, key.OwnerUserID)
	if err != nil || owner == nil || owner.IsDisabled {
		return ErrInvalidAPIKey
	}
	access := auth.OwnerCappedAccess(key, owner)
	key.Role, key.WorkspaceAccess, key.NamespaceGrants = access.Role, access.WorkspaceAccess, access.NamespaceGrants
	return nil
}

func validateAPIKeySurfaces(surfaces []auth.APIKeySurface) error {
	for _, surface := range surfaces {
		if !auth.ValidAPIKeySurface(surface) {
			return auth.ErrInvalidAPIKeySurface
		}
	}
	return nil
}

// HasAPIKeyStore returns true if API key management is configured.
func (s *Service) HasAPIKeyStore() bool {
	return s.apiKeyStore != nil
}

// HasWebhookStore returns true if webhook management is configured.
func (s *Service) HasWebhookStore() bool {
	return s.webhookStore != nil
}

// CreateWebhookResult contains the result of creating a webhook.
type CreateWebhookResult struct {
	Webhook   *auth.Webhook
	FullToken string // Only returned once at creation
}

// WebhookHMACSecretResult contains the result of enabling or rotating HMAC.
type WebhookHMACSecretResult struct {
	Webhook    *auth.Webhook
	FullSecret string // Only returned once at creation or rotation
}

// CreateWebhook creates a new webhook for a DAG.
func (s *Service) CreateWebhook(ctx context.Context, dagName, creatorID string) (*CreateWebhookResult, error) {
	if s.webhookStore == nil {
		return nil, ErrWebhookNotConfigured
	}

	if dagName == "" {
		return nil, auth.ErrInvalidWebhookDAGName
	}

	if creatorID == "" {
		return nil, ErrInvalidCreatorID
	}

	// Generate webhook token
	tokenParts, err := generateWebhookToken(s.config.BcryptCost)
	if err != nil {
		return nil, fmt.Errorf("failed to generate webhook token: %w", err)
	}

	webhook, err := auth.NewWebhook(dagName, tokenParts.tokenHash, tokenParts.tokenPrefix, creatorID)
	if err != nil {
		return nil, err
	}

	if err := s.webhookStore.Create(ctx, webhook); err != nil {
		return nil, err
	}

	return &CreateWebhookResult{
		Webhook:   webhook,
		FullToken: tokenParts.fullToken,
	}, nil
}

// webhookTokenParts holds the components of a generated webhook token.
type webhookTokenParts struct {
	fullToken   string
	tokenPrefix string
	tokenHash   string
}

// generateWebhookToken generates a new webhook token with prefix, hash, and prefix for display.
func generateWebhookToken(bcryptCost int) (*webhookTokenParts, error) {
	randomBytes := make([]byte, webhookTokenRandomBytes)
	if _, err := rand.Read(randomBytes); err != nil {
		return nil, fmt.Errorf("failed to generate random bytes: %w", err)
	}

	encoded := stringutil.Base58Encode(randomBytes)
	fullToken := webhookTokenPrefix + encoded

	// Store first N characters as prefix for identification
	var tokenPrefix string
	if len(fullToken) >= webhookTokenPrefixLength {
		tokenPrefix = fullToken[:webhookTokenPrefixLength]
	} else {
		tokenPrefix = fullToken
	}

	// Hash the full token
	hashBytes, err := bcrypt.GenerateFromPassword([]byte(fullToken), bcryptCost)
	if err != nil {
		return nil, fmt.Errorf("failed to hash webhook token: %w", err)
	}

	return &webhookTokenParts{
		fullToken:   fullToken,
		tokenPrefix: tokenPrefix,
		tokenHash:   string(hashBytes),
	}, nil
}

func generateWebhookHMACSecret() (string, error) {
	randomBytes := make([]byte, webhookHMACSecretRandomBytes)
	if _, err := rand.Read(randomBytes); err != nil {
		return "", fmt.Errorf("failed to generate random bytes: %w", err)
	}

	return stringutil.Base58Encode(randomBytes), nil
}

func mapWebhookHMACCapabilityError(err error) error {
	if errors.Is(err, auth.ErrWebhookHMACEncryptorRequired) {
		return ErrWebhookHMACNotSupported
	}
	return err
}

// updateWebhook applies mutate to the stored webhook for dagName as one atomic
// store update, so concurrent changes are never overwritten by a stale copy.
func (s *Service) updateWebhook(ctx context.Context, dagName string, mutate func(*auth.Webhook) error) (*auth.Webhook, error) {
	webhook, err := s.webhookStore.UpdateByDAGName(ctx, dagName, func(webhook *auth.Webhook) error {
		if err := mutate(webhook); err != nil {
			return err
		}
		webhook.UpdatedAt = time.Now().UTC()
		return nil
	})
	if err != nil {
		return nil, mapWebhookHMACCapabilityError(err)
	}
	return webhook, nil
}

// GetWebhookByDAGName retrieves the webhook for a specific DAG.
func (s *Service) GetWebhookByDAGName(ctx context.Context, dagName string) (*auth.Webhook, error) {
	if s.webhookStore == nil {
		return nil, ErrWebhookNotConfigured
	}
	webhook, err := s.webhookStore.GetByDAGName(ctx, dagName)
	if err != nil {
		return nil, mapWebhookHMACCapabilityError(err)
	}
	return webhook, nil
}

// ListWebhooks returns all webhooks.
func (s *Service) ListWebhooks(ctx context.Context) ([]*auth.Webhook, error) {
	if s.webhookStore == nil {
		return nil, ErrWebhookNotConfigured
	}
	return s.webhookStore.List(ctx)
}

// DeleteWebhook deletes a webhook by DAG name.
func (s *Service) DeleteWebhook(ctx context.Context, dagName string) error {
	if s.webhookStore == nil {
		return ErrWebhookNotConfigured
	}
	return s.webhookStore.DeleteByDAGName(ctx, dagName)
}

// RegenerateWebhookToken generates a new token for an existing webhook.
// The old token becomes invalid immediately.
func (s *Service) RegenerateWebhookToken(ctx context.Context, dagName string) (*CreateWebhookResult, error) {
	if s.webhookStore == nil {
		return nil, ErrWebhookNotConfigured
	}

	tokenParts, err := generateWebhookToken(s.config.BcryptCost)
	if err != nil {
		return nil, fmt.Errorf("failed to generate webhook token: %w", err)
	}

	webhook, err := s.updateWebhook(ctx, dagName, func(webhook *auth.Webhook) error {
		webhook.TokenHash = tokenParts.tokenHash
		webhook.TokenPrefix = tokenParts.tokenPrefix
		return nil
	})
	if err != nil {
		return nil, err
	}

	return &CreateWebhookResult{
		Webhook:   webhook,
		FullToken: tokenParts.fullToken,
	}, nil
}

// ToggleWebhook enables or disables a webhook without changing the token.
func (s *Service) ToggleWebhook(ctx context.Context, dagName string, enabled bool) (*auth.Webhook, error) {
	if s.webhookStore == nil {
		return nil, ErrWebhookNotConfigured
	}

	return s.updateWebhook(ctx, dagName, func(webhook *auth.Webhook) error {
		webhook.Enabled = enabled
		return nil
	})
}

// ConfigureWebhookFilter replaces the predicate on this webhook's request body.
func (s *Service) ConfigureWebhookFilter(ctx context.Context, dagName, filter string, expectedID *string) (*auth.Webhook, error) {
	if s.webhookStore == nil {
		return nil, ErrWebhookNotConfigured
	}
	if err := webhookfilter.Validate(filter); err != nil {
		return nil, err
	}
	if strings.TrimSpace(filter) == "" {
		filter = ""
	}
	return s.updateWebhook(ctx, dagName, func(webhook *auth.Webhook) error {
		if expectedID != nil && webhook.ID != *expectedID {
			return ErrWebhookReplaced
		}
		webhook.JQFilter = filter
		return nil
	})
}

// ConfigureWebhookProfiles replaces the runtime profiles that webhook callers
// may select.
func (s *Service) ConfigureWebhookProfiles(ctx context.Context, dagName string, allowedProfiles []string) (*auth.Webhook, error) {
	if s.webhookStore == nil {
		return nil, ErrWebhookNotConfigured
	}

	return s.updateWebhook(ctx, dagName, func(webhook *auth.Webhook) error {
		webhook.AllowedProfiles = append([]string(nil), allowedProfiles...)
		return nil
	})
}

// CreateWebhookProfileToken adds a token bound to one runtime profile and
// returns the token exactly once. Profile tokens require a webhook auth mode
// that checks tokens.
func (s *Service) CreateWebhookProfileToken(ctx context.Context, dagName, name, profile, creatorID string) (*CreateWebhookResult, error) {
	if s.webhookStore == nil {
		return nil, ErrWebhookNotConfigured
	}
	if creatorID == "" {
		return nil, ErrInvalidCreatorID
	}

	tokenParts, err := generateWebhookToken(s.config.BcryptCost)
	if err != nil {
		return nil, fmt.Errorf("failed to generate webhook token: %w", err)
	}

	webhook, err := s.updateWebhook(ctx, dagName, func(webhook *auth.Webhook) error {
		if webhook.EffectiveAuthMode() == auth.WebhookAuthModeHMACOnly {
			return ErrWebhookProfileTokenRequiresToken
		}
		if len(webhook.ProfileTokens) >= maxWebhookProfileTokens {
			return ErrWebhookProfileTokenLimit
		}
		webhook.ProfileTokens = append(webhook.ProfileTokens, auth.NewWebhookProfileToken(
			name, profile, tokenParts.tokenHash, tokenParts.tokenPrefix, creatorID,
		))
		return nil
	})
	if err != nil {
		return nil, err
	}

	return &CreateWebhookResult{
		Webhook:   webhook,
		FullToken: tokenParts.fullToken,
	}, nil
}

// RevokeWebhookProfileToken removes a profile token. The token stops working
// immediately.
func (s *Service) RevokeWebhookProfileToken(ctx context.Context, dagName, tokenID string) (*auth.Webhook, error) {
	if s.webhookStore == nil {
		return nil, ErrWebhookNotConfigured
	}

	return s.updateWebhook(ctx, dagName, func(webhook *auth.Webhook) error {
		idx := slices.IndexFunc(webhook.ProfileTokens, func(t auth.WebhookProfileToken) bool {
			return t.ID == tokenID
		})
		if idx < 0 {
			return ErrWebhookProfileTokenNotFound
		}
		webhook.ProfileTokens = slices.Delete(webhook.ProfileTokens, idx, idx+1)
		return nil
	})
}

// EnableWebhookHMAC configures HMAC auth for an existing webhook and returns
// the generated secret exactly once.
func (s *Service) EnableWebhookHMAC(
	ctx context.Context,
	dagName string,
	authMode auth.WebhookAuthMode,
	enforcementMode auth.WebhookHMACEnforcementMode,
) (*WebhookHMACSecretResult, error) {
	if s.webhookStore == nil {
		return nil, ErrWebhookNotConfigured
	}
	if authMode == auth.WebhookAuthModeTokenOnly {
		return nil, ErrInvalidWebhookAuthMode
	}

	enforcementMode, err := validateWebhookHMACMode(authMode, enforcementMode)
	if err != nil {
		return nil, err
	}

	fullSecret, err := generateWebhookHMACSecret()
	if err != nil {
		return nil, fmt.Errorf("failed to generate webhook HMAC secret: %w", err)
	}

	webhook, err := s.updateWebhook(ctx, dagName, func(webhook *auth.Webhook) error {
		now := time.Now().UTC()
		webhook.AuthMode = authMode
		webhook.HMACEnforcementMode = enforcementMode
		webhook.HMACSecret = fullSecret
		webhook.HMACSecretGeneratedAt = &now
		return nil
	})
	if err != nil {
		return nil, err
	}

	return &WebhookHMACSecretResult{
		Webhook:    webhook,
		FullSecret: fullSecret,
	}, nil
}

// ConfigureWebhookHMAC updates HMAC auth mode or enforcement without rotating the secret.
func (s *Service) ConfigureWebhookHMAC(
	ctx context.Context,
	dagName string,
	authMode auth.WebhookAuthMode,
	enforcementMode auth.WebhookHMACEnforcementMode,
) (*auth.Webhook, error) {
	if s.webhookStore == nil {
		return nil, ErrWebhookNotConfigured
	}
	if authMode == auth.WebhookAuthModeTokenOnly {
		return nil, ErrInvalidWebhookAuthMode
	}

	return s.updateWebhook(ctx, dagName, func(webhook *auth.Webhook) error {
		if webhook.HMACSecret == "" {
			return ErrWebhookHMACNotConfigured
		}
		mode, err := normalizeWebhookHMACModeForConfigure(webhook, authMode, enforcementMode)
		if err != nil {
			return err
		}
		webhook.AuthMode = authMode
		webhook.HMACEnforcementMode = mode
		return nil
	})
}

// DisableWebhookHMAC removes HMAC auth from the webhook and returns it to token-only mode.
func (s *Service) DisableWebhookHMAC(ctx context.Context, dagName string) (*auth.Webhook, error) {
	if s.webhookStore == nil {
		return nil, ErrWebhookNotConfigured
	}

	return s.updateWebhook(ctx, dagName, func(webhook *auth.Webhook) error {
		webhook.AuthMode = auth.WebhookAuthModeTokenOnly
		webhook.HMACEnforcementMode = ""
		webhook.HMACSecret = ""
		webhook.HMACSecretGeneratedAt = nil
		return nil
	})
}

// RegenerateWebhookHMACSecret rotates the HMAC secret immediately and returns the
// new secret exactly once.
func (s *Service) RegenerateWebhookHMACSecret(ctx context.Context, dagName string) (*WebhookHMACSecretResult, error) {
	if s.webhookStore == nil {
		return nil, ErrWebhookNotConfigured
	}

	fullSecret, err := generateWebhookHMACSecret()
	if err != nil {
		return nil, fmt.Errorf("failed to generate webhook HMAC secret: %w", err)
	}

	webhook, err := s.updateWebhook(ctx, dagName, func(webhook *auth.Webhook) error {
		if !webhook.HMACEnabled() {
			return ErrWebhookHMACNotConfigured
		}
		now := time.Now().UTC()
		webhook.HMACSecret = fullSecret
		webhook.HMACSecretGeneratedAt = &now
		return nil
	})
	if err != nil {
		return nil, err
	}

	return &WebhookHMACSecretResult{
		Webhook:    webhook,
		FullSecret: fullSecret,
	}, nil
}

// ValidateWebhookToken validates a webhook token for a specific DAG. Both the
// default token and profile tokens are accepted.
// Returns the webhook if valid and enabled.
func (s *Service) ValidateWebhookToken(ctx context.Context, dagName, token string) (*auth.Webhook, error) {
	if s.webhookStore == nil {
		return nil, ErrWebhookNotConfigured
	}

	// Check for correct prefix
	if !strings.HasPrefix(token, webhookTokenPrefix) {
		return nil, ErrInvalidWebhookToken
	}

	webhook, err := s.GetWebhookByDAGName(ctx, dagName)
	if err != nil {
		if errors.Is(err, auth.ErrWebhookNotFound) {
			return nil, ErrInvalidWebhookToken
		}
		return nil, err
	}

	profileToken, err := matchWebhookToken(webhook, token)
	if err != nil {
		return nil, err
	}

	// Check if webhook is enabled
	if !webhook.Enabled {
		return nil, ErrWebhookDisabled
	}

	// Update last used timestamp
	if err := s.webhookStore.UpdateLastUsed(ctx, webhook.ID, webhookProfileTokenID(profileToken)); err != nil {
		slog.Error("failed to update webhook last used timestamp", "webhookID", webhook.ID, "error", err)
	}

	return webhook, nil
}

// AuthorizeWebhookRequestInput contains the credentials and signed content for a webhook request.
type AuthorizeWebhookRequestInput struct {
	// Webhooks holds the webhooks of the namespace the request reaches; nil
	// means the service's own store.
	Webhooks    auth.WebhookStore
	DAGName     string
	Token       string
	Signature   string
	ProfileName string
	Body        []byte
}

// WebhookAuthorization is the result of an authorized webhook request.
type WebhookAuthorization struct {
	Webhook *auth.Webhook
	// ProfileToken is the profile token that authorized the request, or nil
	// when the default token or HMAC alone authorized it.
	ProfileToken *auth.WebhookProfileToken
}

// AuthorizeWebhookRequest validates the request according to the webhook's auth mode.
func (s *Service) AuthorizeWebhookRequest(ctx context.Context, input AuthorizeWebhookRequestInput) (*WebhookAuthorization, error) {
	store := input.Webhooks
	if store == nil {
		store = s.webhookStore
	}
	if store == nil {
		return nil, ErrWebhookNotConfigured
	}

	webhook, err := store.GetByDAGName(ctx, input.DAGName)
	if err != nil {
		err = mapWebhookHMACCapabilityError(err)
		if errors.Is(err, auth.ErrWebhookNotFound) {
			return nil, ErrInvalidWebhookToken
		}
		return nil, err
	}
	if !webhook.Enabled {
		return nil, ErrWebhookDisabled
	}

	var profileToken *auth.WebhookProfileToken
	switch webhook.EffectiveAuthMode() {
	case auth.WebhookAuthModeTokenOnly:
		if profileToken, err = matchWebhookToken(webhook, input.Token); err != nil {
			return nil, err
		}
	case auth.WebhookAuthModeTokenAndHMAC:
		if profileToken, err = matchWebhookToken(webhook, input.Token); err != nil {
			return nil, err
		}
		if webhook.HMACEnforcementMode == auth.WebhookHMACEnforcementModeObserve {
			if err := validateWebhookHMACSignature(webhook, input.Signature, input.ProfileName, input.Body); err != nil {
				slog.Warn("webhook HMAC validation observed failure",
					"dagName", webhook.DAGName,
					"error", err,
				)
			}
		} else if err := validateWebhookHMACSignature(webhook, input.Signature, input.ProfileName, input.Body); err != nil {
			return nil, err
		}
	case auth.WebhookAuthModeHMACOnly:
		if err := validateWebhookHMACSignature(webhook, input.Signature, input.ProfileName, input.Body); err != nil {
			return nil, err
		}
	default:
		return nil, ErrInvalidWebhookAuthMode
	}

	if err := store.UpdateLastUsed(ctx, webhook.ID, webhookProfileTokenID(profileToken)); err != nil {
		slog.Error("failed to update webhook last used timestamp", "webhookID", webhook.ID, "error", err)
	}

	return &WebhookAuthorization{Webhook: webhook, ProfileToken: profileToken}, nil
}

func validateWebhookHMACMode(
	authMode auth.WebhookAuthMode,
	enforcementMode auth.WebhookHMACEnforcementMode,
) (auth.WebhookHMACEnforcementMode, error) {
	switch authMode {
	case auth.WebhookAuthModeTokenOnly:
		return "", ErrInvalidWebhookAuthMode
	case auth.WebhookAuthModeTokenAndHMAC:
		if enforcementMode == "" {
			return auth.WebhookHMACEnforcementModeStrict, nil
		}
		if enforcementMode != auth.WebhookHMACEnforcementModeStrict && enforcementMode != auth.WebhookHMACEnforcementModeObserve {
			return "", ErrInvalidWebhookHMACEnforcementMode
		}
		return enforcementMode, nil
	case auth.WebhookAuthModeHMACOnly:
		if enforcementMode == "" || enforcementMode == auth.WebhookHMACEnforcementModeStrict {
			return auth.WebhookHMACEnforcementModeStrict, nil
		}
		return "", ErrInvalidWebhookHMACEnforcementMode
	default:
		return "", ErrInvalidWebhookAuthMode
	}
}

func normalizeWebhookHMACModeForConfigure(
	webhook *auth.Webhook,
	authMode auth.WebhookAuthMode,
	enforcementMode auth.WebhookHMACEnforcementMode,
) (auth.WebhookHMACEnforcementMode, error) {
	if enforcementMode != "" {
		return validateWebhookHMACMode(authMode, enforcementMode)
	}
	if authMode == auth.WebhookAuthModeHMACOnly {
		return auth.WebhookHMACEnforcementModeStrict, nil
	}

	current := webhook.HMACEnforcementMode
	if current == "" {
		current = auth.WebhookHMACEnforcementModeStrict
	}
	return validateWebhookHMACMode(authMode, current)
}

// matchWebhookToken returns the profile token that token matches, or nil when
// it matches the default token. Only tokens whose stored prefix matches are
// compared, so a request costs one bcrypt comparison in the common case.
func matchWebhookToken(webhook *auth.Webhook, token string) (*auth.WebhookProfileToken, error) {
	if !strings.HasPrefix(token, webhookTokenPrefix) {
		return nil, ErrInvalidWebhookToken
	}
	if strings.HasPrefix(token, webhook.TokenPrefix) && tokenMatchesHash(webhook.TokenHash, token) {
		return nil, nil
	}
	for i := range webhook.ProfileTokens {
		profileToken := &webhook.ProfileTokens[i]
		if strings.HasPrefix(token, profileToken.TokenPrefix) && tokenMatchesHash(profileToken.TokenHash, token) {
			return profileToken, nil
		}
	}
	return nil, ErrInvalidWebhookToken
}

func webhookProfileTokenID(token *auth.WebhookProfileToken) string {
	if token == nil {
		return ""
	}
	return token.ID
}

func tokenMatchesHash(hash, token string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(token)) == nil
}

func validateWebhookHMACSignature(webhook *auth.Webhook, signature, profileName string, body []byte) error {
	if webhook.HMACSecret == "" {
		return ErrWebhookHMACNotConfigured
	}
	if signature == "" {
		return ErrMissingWebhookHMACSignature
	}

	providedHex, found := strings.CutPrefix(signature, "sha256=")
	if !found || providedHex == "" {
		return ErrInvalidWebhookHMACSignature
	}

	provided, err := hex.DecodeString(providedHex)
	if err != nil {
		return ErrInvalidWebhookHMACSignature
	}

	mac := hmac.New(sha256.New, []byte(webhook.HMACSecret))
	if profileName != "" {
		_, _ = mac.Write([]byte("x-dagu-profile:" + profileName + "\n"))
	}
	_, _ = mac.Write(body)
	expected := mac.Sum(nil)

	if !hmac.Equal(expected, provided) {
		return ErrInvalidWebhookHMACSignature
	}

	return nil
}
