// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import "encoding/json"

// UnmarshalJSON also reads the key project_id that older versions wrote. When
// both keys are present, namespace_id wins.
func (g *NamespaceGrant) UnmarshalJSON(data []byte) error {
	type plain NamespaceGrant
	var decoded struct {
		plain
		LegacyNamespaceID *string `json:"project_id"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*g = NamespaceGrant(decoded.plain)
	if g.NamespaceID == "" && decoded.LegacyNamespaceID != nil {
		g.NamespaceID = *decoded.LegacyNamespaceID
	}
	return nil
}

// legacyNamespaceGrants holds the grants that older versions wrote under the
// key project_grants.
type legacyNamespaceGrants struct {
	Grants []NamespaceGrant `json:"project_grants"`
}

// or returns grants, or the legacy grants when grants is nil.
func (l legacyNamespaceGrants) or(grants []NamespaceGrant) []NamespaceGrant {
	if grants == nil {
		return l.Grants
	}
	return grants
}

// UnmarshalJSON also reads the key project_grants that older versions wrote.
// When both keys are present, namespace_grants wins.
func (u *UserForStorage) UnmarshalJSON(data []byte) error {
	type plain UserForStorage
	var decoded struct {
		plain
		legacyNamespaceGrants
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*u = UserForStorage(decoded.plain)
	u.NamespaceGrants = decoded.or(u.NamespaceGrants)
	return nil
}

// UnmarshalJSON also reads the key project_grants that older versions wrote.
// When both keys are present, namespace_grants wins.
func (k *APIKeyForStorage) UnmarshalJSON(data []byte) error {
	type plain APIKeyForStorage
	var decoded struct {
		plain
		legacyNamespaceGrants
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*k = APIKeyForStorage(decoded.plain)
	k.NamespaceGrants = decoded.or(k.NamespaceGrants)
	return nil
}

// UnmarshalJSON also reads the key project_grants that older versions wrote.
// When both keys are present, namespace_grants wins.
func (a *ServiceAccount) UnmarshalJSON(data []byte) error {
	type plain ServiceAccount
	var decoded struct {
		plain
		legacyNamespaceGrants
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*a = ServiceAccount(decoded.plain)
	a.NamespaceGrants = decoded.or(a.NamespaceGrants)
	return nil
}
