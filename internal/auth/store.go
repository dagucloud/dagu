// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"context"
	"errors"
)

// Common errors for user store operations.
var (
	// ErrUserNotFound is returned when a user cannot be found.
	ErrUserNotFound = errors.New("user not found")
	// ErrUserAlreadyExists is returned when attempting to create a user
	// with a username that already exists.
	ErrUserAlreadyExists = errors.New("user already exists")
	// ErrUserDisabled is returned when an operation requires an enabled user.
	ErrUserDisabled = errors.New("your account has been disabled, contact administrator")
	// ErrInvalidUsername is returned when the username is invalid.
	ErrInvalidUsername = errors.New("invalid username")
	// ErrInvalidUserID is returned when the user ID is invalid.
	ErrInvalidUserID = errors.New("invalid user ID")
	// ErrOIDCIdentityNotFound is returned when an OIDC identity cannot be found.
	ErrOIDCIdentityNotFound = errors.New("OIDC identity not found")
	// ErrOIDCIdentityAlreadyExists is returned when attempting to create a user
	// with an OIDC identity that already exists.
	ErrOIDCIdentityAlreadyExists = errors.New("OIDC identity already exists")
	// ErrTrustedProxyIdentityNotFound is returned when a proxy identity cannot be found.
	ErrTrustedProxyIdentityNotFound = errors.New("proxy identity not found")
	// ErrTrustedProxyIdentityAlreadyExists is returned when attempting to create a user
	// with a proxy identity that already exists.
	ErrTrustedProxyIdentityAlreadyExists = errors.New("proxy identity already exists")
	// ErrInvalidTrustedProxyIdentity is returned when the provider and trusted identity are inconsistent.
	ErrInvalidTrustedProxyIdentity = errors.New("invalid proxy identity")
	// ErrTrustedProxyIdentityImmutable is returned when an existing trusted identity is changed.
	ErrTrustedProxyIdentityImmutable = errors.New("proxy identity is immutable")
)

// Common errors for API key store operations.
var (
	// ErrAPIKeyNotFound is returned when an API key cannot be found.
	ErrAPIKeyNotFound = errors.New("API key not found")
	// ErrAPIKeyAlreadyExists is returned when attempting to create an API key
	// with a name that already exists.
	ErrAPIKeyAlreadyExists = errors.New("API key already exists")
	// ErrInvalidAPIKeyName is returned when the API key name is invalid.
	ErrInvalidAPIKeyName = errors.New("invalid API key name")
	// ErrInvalidAPIKeyID is returned when the API key ID is invalid.
	ErrInvalidAPIKeyID = errors.New("invalid API key ID")
	// ErrInvalidAPIKeyHash is returned when the API key hash is empty.
	ErrInvalidAPIKeyHash = errors.New("invalid API key hash")
	// ErrInvalidAPIKeySurface is returned when the API key surface allowlist is invalid.
	ErrInvalidAPIKeySurface = errors.New("invalid API key surface")
	// ErrInvalidAPIKeyAttribution is returned when API key attribution metadata is invalid.
	ErrInvalidAPIKeyAttribution = errors.New("invalid API key attribution")
	// ErrInvalidAPIKeyExpiry is returned when a new key's expiry is not in
	// the future, or when an expiry's UTC year is outside 1 through 9999.
	ErrInvalidAPIKeyExpiry = errors.New("invalid API key expiry")
	// ErrInvalidRole is returned when the role is not a valid role.
	ErrInvalidRole = errors.New("invalid role")
)

// Common errors for service account store operations.
var (
	// ErrServiceAccountNotFound is returned when a service account cannot be
	// found.
	ErrServiceAccountNotFound = errors.New("service account not found")
	// ErrServiceAccountIDTaken is returned when creating a service account
	// whose ID another account already has.
	ErrServiceAccountIDTaken = errors.New("service account ID already exists")
	// ErrServiceAccountNameTaken is returned when another service account
	// has the same name, ignoring case.
	ErrServiceAccountNameTaken = errors.New("service account name already exists")
	// ErrInvalidServiceAccountName is returned when a service account name is
	// empty or longer than 64 characters after trimming spaces.
	ErrInvalidServiceAccountName = errors.New("invalid service account name")
	// ErrInvalidServiceAccountDescription is returned when a service account
	// description is longer than 500 characters.
	ErrInvalidServiceAccountDescription = errors.New("invalid service account description")
	// ErrServiceAccountKeyLimit is returned when creating a key of a service
	// account that holds MaxServiceAccountKeys keys.
	ErrServiceAccountKeyLimit = errors.New("service account holds the most keys it may hold")
	// ErrServiceAccountHasOtherKeys is returned when a change through one key
	// would change the access or name of an account that holds other keys.
	ErrServiceAccountHasOtherKeys = errors.New("service account has other keys")
	// ErrServiceAccountManaged is returned when a change other than
	// disabling or enabling targets an account, or a key of an account,
	// that the server configuration manages.
	ErrServiceAccountManaged = errors.New("service account is managed by the server configuration")
)

// Common errors for webhook store operations.
var (
	// ErrWebhookNotFound is returned when a webhook cannot be found.
	ErrWebhookNotFound = errors.New("webhook not found")
	// ErrWebhookAlreadyExists is returned when attempting to create a webhook
	// for a DAG that already has one.
	ErrWebhookAlreadyExists = errors.New("webhook already exists for this DAG")
	// ErrInvalidWebhookDAGName is returned when the DAG name is invalid.
	ErrInvalidWebhookDAGName = errors.New("invalid webhook DAG name")
	// ErrInvalidWebhookID is returned when the webhook ID is invalid.
	ErrInvalidWebhookID = errors.New("invalid webhook ID")
	// ErrInvalidWebhookTokenHash is returned when the webhook token hash is empty.
	ErrInvalidWebhookTokenHash = errors.New("invalid webhook token hash")
	// ErrWebhookHMACEncryptorRequired is returned when encrypted HMAC secret
	// storage is required but no encryptor is available.
	ErrWebhookHMACEncryptorRequired = errors.New("webhook HMAC secret requires encryptor")
	// ErrWebhookHMACDecryptFailed is returned when an encrypted HMAC secret
	// cannot be decrypted from storage.
	ErrWebhookHMACDecryptFailed = errors.New("failed to decrypt webhook HMAC secret")
	// ErrWebhookPublicEncryptorRequired is returned when a public webhook URL
	// is stored or read without an encryptor for its token and sender secret.
	ErrWebhookPublicEncryptorRequired = errors.New("webhook public URL requires encryptor")
	// ErrWebhookPublicDecryptFailed is returned when a public webhook URL's
	// token or sender secret cannot be decrypted.
	ErrWebhookPublicDecryptFailed = errors.New("failed to decrypt webhook public URL secrets")
)

// UserStore defines the interface for user persistence operations.
// Implementations must be safe for concurrent use.
type UserStore interface {
	// Create stores a new user.
	// Returns ErrUserAlreadyExists if a user with the same username exists.
	Create(ctx context.Context, user *User) error

	// GetByID retrieves a user by their unique ID.
	// Returns ErrUserNotFound if the user does not exist.
	GetByID(ctx context.Context, id string) (*User, error)

	// GetByUsername retrieves a user by their username.
	// Returns ErrUserNotFound if the user does not exist.
	GetByUsername(ctx context.Context, username string) (*User, error)

	// GetByOIDCIdentity retrieves a user by their OIDC identity (issuer + subject).
	// Returns ErrOIDCIdentityNotFound if no user exists with the given OIDC identity.
	GetByOIDCIdentity(ctx context.Context, issuer, subject string) (*User, error)

	// GetByTrustedProxyIdentity retrieves a user by their proxy identity source and user.
	// Returns ErrTrustedProxyIdentityNotFound if no user exists with the given identity.
	GetByTrustedProxyIdentity(ctx context.Context, source, user string) (*User, error)

	// List returns all users in the store.
	List(ctx context.Context) ([]*User, error)

	// Update modifies an existing user.
	// Returns ErrUserNotFound if the user does not exist.
	Update(ctx context.Context, user *User) error

	// Patch atomically applies the non-nil fields in patch to an existing user.
	// Returns the stored user after the update.
	Patch(ctx context.Context, id string, patch UserPatch) (*User, error)

	// Delete removes a user by their ID.
	// Returns ErrUserNotFound if the user does not exist.
	Delete(ctx context.Context, id string) error

	// Count returns the total number of users.
	Count(ctx context.Context) (int64, error)

	// RemoveNamespaceGrants removes every user's grant on the namespace with
	// the given ID. Each user changes only as read last, so an account
	// change made meanwhile is kept.
	RemoveNamespaceGrants(ctx context.Context, namespaceID string) error
}

// UserPatch contains independently updateable account fields.
type UserPatch struct {
	Username        *string
	Role            *Role
	WorkspaceAccess *WorkspaceAccess
	// NamespaceGrants, when non-nil, replaces the user's namespace grants.
	NamespaceGrants *[]NamespaceGrant
	PasswordHash    *string
	IsDisabled      *bool
}

// AuthorizationSyncResult describes an atomic authorization synchronization.
type AuthorizationSyncResult struct {
	// User is the current stored user.
	User *User
	// Changed reports whether the synchronization modified authorization.
	Changed bool
	// PreviousRole is the role observed immediately before synchronization.
	PreviousRole Role
	// PreviousWorkspaceAccess is the workspace policy observed immediately before synchronization.
	PreviousWorkspaceAccess *WorkspaceAccess
	// PreviousNamespaceGrants are the namespace grants observed immediately before synchronization.
	PreviousNamespaceGrants []NamespaceGrant
}

// AuthorizationSyncUserStore atomically synchronizes externally managed authorization.
type AuthorizationSyncUserStore interface {
	UserStore

	// SyncAuthorization updates role and, when non-nil, workspace access and namespace grants
	// on an enabled user. Namespace grants compare without regard to order.
	// It returns the current user and the authorization state observed under the same lock.
	SyncAuthorization(
		ctx context.Context,
		id string,
		role Role,
		workspaceAccess *WorkspaceAccess,
		namespaceGrants *[]NamespaceGrant,
	) (AuthorizationSyncResult, error)
}

// APIKeyStore defines the interface for API key persistence operations.
// Implementations must be safe for concurrent use.
type APIKeyStore interface {
	// Create stores a new API key.
	// Returns ErrAPIKeyAlreadyExists if an API key with the same name exists.
	Create(ctx context.Context, key *APIKey) error

	// GetByID retrieves an API key by its unique ID.
	// Returns ErrAPIKeyNotFound if the API key does not exist.
	GetByID(ctx context.Context, id string) (*APIKey, error)

	// GetByDigest retrieves an API key by its credential digest.
	// Returns ErrAPIKeyNotFound if the API key does not exist.
	GetByDigest(ctx context.Context, digest string) (*APIKey, error)

	// List returns all API keys in the store.
	List(ctx context.Context) ([]*APIKey, error)

	// Update modifies an existing API key.
	// Credential fields and a newer LastUsedAt value in storage are preserved.
	// Returns ErrAPIKeyNotFound if the API key does not exist.
	Update(ctx context.Context, key *APIKey) error

	// Delete removes an API key by its ID.
	// Returns ErrAPIKeyNotFound if the API key does not exist.
	Delete(ctx context.Context, id string) error

	// PromoteDigest atomically assigns a credential digest to an API key.
	// Repeating the promotion with the same digest is idempotent.
	PromoteDigest(ctx context.Context, id, digest string) error

	// UpdateLastUsed records recent API key use without persisting more than once per minute.
	UpdateLastUsed(ctx context.Context, id string) error

	// CopyServiceAccount sets the role, workspace access, namespace grants,
	// and service account name of key id to those of account, keeping its
	// other fields as stored. A write by another process meanwhile is kept.
	// Returns ErrAPIKeyNotFound if the API key does not exist.
	CopyServiceAccount(ctx context.Context, id string, account *ServiceAccount) error

	// RemoveNamespaceGrants removes every key's grant on the namespace with the
	// given ID, and deletes each key left with no role: no namespace grant
	// and no server-wide role. A service-account key for whose account
	// hasAccount reports true is not deleted, since its account decides its
	// access. Each key changes only as read last, so a change made
	// meanwhile is kept, and a key it gave another role stays.
	RemoveNamespaceGrants(ctx context.Context, namespaceID string, hasAccount func(accountID string) bool) error
}

// ServiceAccountStore defines the interface for service account persistence
// operations. Implementations must be safe for concurrent use, also by other
// processes sharing the store.
//
// Create, Update, and Modify store the name with surrounding spaces trimmed.
// They return ErrInvalidServiceAccountName for an invalid name,
// ErrInvalidServiceAccountDescription for a description that is too long,
// and the errors of ValidateAccess for invalid access.
type ServiceAccountStore interface {
	// Create stores a new service account.
	// Returns ErrServiceAccountIDTaken if an account with the same ID exists,
	// checked first, and ErrServiceAccountNameTaken if an account with the
	// same name exists.
	Create(ctx context.Context, account *ServiceAccount) error

	// CreateMissing stores, in order, each of accounts whose ID no stored
	// account has, and skips the others. An account whose name a stored or
	// earlier account has, ignoring case, takes the first free name that
	// NumberedServiceAccountName gives. It sets the stored name on each
	// account it stores.
	CreateMissing(ctx context.Context, accounts []*ServiceAccount) error

	// GetByID retrieves a service account by its ID.
	// Returns ErrServiceAccountNotFound if the account does not exist.
	GetByID(ctx context.Context, id string) (*ServiceAccount, error)

	// List returns all service accounts in the store.
	List(ctx context.Context) ([]*ServiceAccount, error)

	// Update replaces an existing service account.
	// Returns ErrServiceAccountNotFound if the account does not exist, and
	// ErrServiceAccountNameTaken if another account has the new name.
	Update(ctx context.Context, account *ServiceAccount) error

	// Modify applies mutate to the stored account with the given ID and
	// stores the result, atomically with respect to other writes, also by
	// other processes, and returns it. mutate runs again on the newer account
	// when another write intervenes, so it must only change the account it is
	// given. An error from mutate stores nothing and is returned unchanged.
	// Returns ErrServiceAccountNotFound if the account does not exist, and
	// ErrServiceAccountNameTaken if another account has the new name.
	Modify(ctx context.Context, id string, mutate func(*ServiceAccount) error) (*ServiceAccount, error)

	// AddKey runs add with the stored account of the given ID while no
	// other write of the account, its delete included, runs, and returns the
	// error of add. add calls held right before it writes the key, and must
	// not write it when held fails. Once add succeeds, the account counts as
	// changed, so a Modify that read it before the key existed runs mutate
	// again. Returns ErrServiceAccountNotFound if the account does not
	// exist.
	AddKey(
		ctx context.Context, id string,
		add func(ctx context.Context, account *ServiceAccount, held func() error) error,
	) error

	// Delete removes a service account by its ID once deleteKeys, when set,
	// has deleted the account's keys. No other write of the account, AddKey
	// included, runs between deleteKeys and the delete, so no key outlives
	// its account. The account stays when deleteKeys fails.
	// Returns ErrServiceAccountNotFound if the account does not exist.
	Delete(ctx context.Context, id string, deleteKeys func(ctx context.Context, accountID string) error) error

	// RemoveNamespaceGrants removes every account's grant on the namespace with
	// the given ID, and deletes each account left with no role, as
	// APIKeyStore.RemoveNamespaceGrants defines it. It deletes such an
	// account only after deleteKeys has deleted the account's keys, and
	// keeps the account and its grant when deleteKeys fails. deleteKeys is
	// required, and may be called again for the same account, so it must
	// succeed when some or all of the keys are already gone. No other write
	// of the account runs between deleteKeys and its deletion. Each account
	// changes only as read last, so a change made meanwhile is kept. It
	// returns the accounts it deleted, also when it fails.
	RemoveNamespaceGrants(
		ctx context.Context, namespaceID string, deleteKeys func(ctx context.Context, accountID string) error,
	) ([]ServiceAccount, error)
}

// WebhookStore defines the interface for webhook persistence operations.
// Implementations must be safe for concurrent use.
// Each DAG can have at most one webhook (1:1 relationship).
type WebhookStore interface {
	// Create stores a new webhook.
	// Returns ErrWebhookAlreadyExists if a webhook for the DAG already exists.
	Create(ctx context.Context, webhook *Webhook) error

	// GetByID retrieves a webhook by its unique ID.
	// Returns ErrWebhookNotFound if the webhook does not exist.
	GetByID(ctx context.Context, id string) (*Webhook, error)

	// GetByDAGName retrieves the webhook for a specific DAG.
	// Returns ErrWebhookNotFound if no webhook exists for the DAG.
	GetByDAGName(ctx context.Context, dagName string) (*Webhook, error)

	// List returns all webhooks in the store.
	List(ctx context.Context) ([]*Webhook, error)

	// UpdateByDAGName applies mutate to the current webhook for a DAG and
	// stores the result atomically with respect to other writes, including
	// writes from other processes sharing the store, so concurrent updates
	// never overwrite each other. mutate may run more than once when a
	// concurrent write intervenes, so it must only modify the webhook it is
	// given. An error from mutate aborts the update and is returned unchanged.
	// Returns ErrWebhookNotFound if no webhook exists for the DAG.
	UpdateByDAGName(ctx context.Context, dagName string, mutate func(*Webhook) error) (*Webhook, error)

	// Delete removes a webhook by its ID.
	// Returns ErrWebhookNotFound if the webhook does not exist.
	Delete(ctx context.Context, id string) error

	// DeleteByDAGName removes a webhook by its DAG name.
	// Returns ErrWebhookNotFound if no webhook exists for the DAG.
	DeleteByDAGName(ctx context.Context, dagName string) error

	// RenameDAG moves a DAG's webhook to the DAG's new name, keeping its
	// tokens and settings.
	// Returns ErrWebhookAlreadyExists if a webhook exists for newName,
	// checked first, and ErrWebhookNotFound if none exists for oldName.
	RenameDAG(ctx context.Context, oldName, newName string) error

	// UpdateLastUsed records recent use of a webhook and, when profileTokenID
	// is not empty, of that profile token, persisting each timestamp at most
	// once per minute. This is called when the webhook is triggered.
	UpdateLastUsed(ctx context.Context, id, profileTokenID string) error
}
