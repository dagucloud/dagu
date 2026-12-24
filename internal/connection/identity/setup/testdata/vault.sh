# VAULT_ADDR must already name the Vault of the role. The CLI sends your token
# there, so set it only to a Vault that you know.
#
# This setup makes the role trust one sub of one Dagu server. A new role gets
# no policy but the default one. Add token_policies separately. A role that
# exists keeps its policies and the subs that it trusts already.
#
# The auth mount serves this server alone. This document holds the keys that
# the server publishes now. After a key rotation, run a new one.
#
# The Dagu server and its workers are one trust domain: whoever can write DAGs
# on this server can get a token for any of its DAGs, also when every run goes
# to workers. To separate teams, use separate Dagu servers.
(
set -e
address='https://vault.example.com:8200'
if [ "${VAULT_ADDR%/}" != "$address" ]; then
  echo "The identity is in the Vault at $address, and VAULT_ADDR is ${VAULT_ADDR:-not set}." >&2
  exit 1
fi
export VAULT_ADDR
unset VAULT_AGENT_ADDR VAULT_FORMAT
export VAULT_NAMESPACE=admin/plant
exists() {
  if found=$("$@" 2>&1); then
    return
  fi
  case $found in
  *'No value found at '*) return 1 ;;
  esac
  echo "$found" >&2
  exit 1
}
mount=dagu/osaka
replace_keys() {
  found=$(vault read -field=bound_issuer "auth/$mount/config")
  if [ "$found" != 'https://dagu.osaka.example.com:8443/oidc' ]; then
    echo "The auth mount $mount serves another issuer: $found. Give the identity another mount." >&2
    exit 1
  fi
  config=$(vault read -format=json -field=data "auth/$mount/config")
  case $config in
  *'"jwt_validation_pubkeys": ['[!]]*) ;;
  *)
    echo "The auth mount $mount holds no keys that this could replace: it fetches them." >&2
    exit 1
    ;;
  esac
  {
    printf '{"jwt_validation_pubkeys": %s,\n' '["-----BEGIN PUBLIC KEY-----\nMIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAs65LLk4fVkBgtNC8AKFC\njxL/nywPd5W9rHGypKSxQaDFPbW9/Zmv1dt8Fu5iSRcJYBS2RWB2+oGZ8bVOi4fR\ng/bLhF6UJn68zzwDo+rsOiQjjbAeXrMzhAU7q4M7/DWdolFb9gm6pNGrpdbP/839\nbLX9r54RPM+P75OhBST+Z/fNZeq94ipZw8W4Fp3ULw/gZBftuf9ux8SMjH8YqZ8G\nB2MxrIqLmuS6x7P9XQ/GJjdUQZSK3lLt9+EsPR6elpn0LLqER5QJTMeloYuxrTUI\nrqgojEVWaNW1o4E+H/X77k+8RYgA6o18oaEAQ2AOC7CZjvx7SmAT1tj0DLSDg6V/\nsQIDAQAB\n-----END PUBLIC KEY-----","-----BEGIN PUBLIC KEY-----\nMIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAlsD66Z/icGZCgGiWPujR\n68mkneb1ui2EIIC5bw6iHn1jGzc4UXck+7RlZDvf0GRHc9rMYRjrU3ytMS4ssLl8\nTKsb0RBAKl1s4YhxuQyOKP4VUohOeg31ofrU78ZG4l/MDEr20KvXLFBdWU+jplEf\ncxr1NY23JAo1S/5SoYshwhe9d3bIkpz3bI8opOroZps42OVL1mjHbg6wEkQRGgF6\nXar43xENKZOBBHQiCjPqePT5SifE/E/Ry7rNPqIRfl1AFqGXEuT5hUuPbJMK9Wad\nasMqkbutswRPShTLyV0lJDUTCRxeaLGwC9VGfGrFJUupAkGiiafk2VSmbJRred92\nkQIDAQAB\n-----END PUBLIC KEY-----"]'
    printf '%s\n' "$config" | sed -e 1d -e '/^  "jwt_validation_pubkeys": \[$/,/^  \],$/d'
  } | vault write "auth/$mount/config" -
}

if exists vault read "auth/$mount/config"; then
  replace_keys
else
  if ! found=$(vault auth enable -path="$mount" jwt 2>&1); then
    case $found in
    *'path is already in use'*) ;;
    *)
      echo "$found" >&2
      exit 1
      ;;
    esac
  fi
  vault write "auth/$mount/config" - <<'EOF'
{
  "bound_issuer": "https://dagu.osaka.example.com:8443/oidc",
  "jwt_supported_algs": [
    "RS256"
  ],
  "jwt_validation_pubkeys": [
    "-----BEGIN PUBLIC KEY-----\nMIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAs65LLk4fVkBgtNC8AKFC\njxL/nywPd5W9rHGypKSxQaDFPbW9/Zmv1dt8Fu5iSRcJYBS2RWB2+oGZ8bVOi4fR\ng/bLhF6UJn68zzwDo+rsOiQjjbAeXrMzhAU7q4M7/DWdolFb9gm6pNGrpdbP/839\nbLX9r54RPM+P75OhBST+Z/fNZeq94ipZw8W4Fp3ULw/gZBftuf9ux8SMjH8YqZ8G\nB2MxrIqLmuS6x7P9XQ/GJjdUQZSK3lLt9+EsPR6elpn0LLqER5QJTMeloYuxrTUI\nrqgojEVWaNW1o4E+H/X77k+8RYgA6o18oaEAQ2AOC7CZjvx7SmAT1tj0DLSDg6V/\nsQIDAQAB\n-----END PUBLIC KEY-----",
    "-----BEGIN PUBLIC KEY-----\nMIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAlsD66Z/icGZCgGiWPujR\n68mkneb1ui2EIIC5bw6iHn1jGzc4UXck+7RlZDvf0GRHc9rMYRjrU3ytMS4ssLl8\nTKsb0RBAKl1s4YhxuQyOKP4VUohOeg31ofrU78ZG4l/MDEr20KvXLFBdWU+jplEf\ncxr1NY23JAo1S/5SoYshwhe9d3bIkpz3bI8opOroZps42OVL1mjHbg6wEkQRGgF6\nXar43xENKZOBBHQiCjPqePT5SifE/E/Ry7rNPqIRfl1AFqGXEuT5hUuPbJMK9Wad\nasMqkbutswRPShTLyV0lJDUTCRxeaLGwC9VGfGrFJUupAkGiiafk2VSmbJRred92\nkQIDAQAB\n-----END PUBLIC KEY-----"
  ]
}
EOF
fi
echo 'Once per server: the auth mount accepts the tokens of this Dagu server.' >&2

role="auth/$mount/role/"nightly-backup
if ! exists vault read "$role"; then
  vault write "$role" - <<'EOF'
{
  "role_type": "jwt",
  "user_claim": "sub",
  "bound_audiences": [
    "vault"
  ],
  "bound_claims": {
    "iss": "https://dagu.osaka.example.com:8443/oidc",
    "sub": [
      "server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:namespace:ops:dag:etl/nightly-backup"
    ]
  }
}
EOF
  echo 'Per DAG: the new role trusts its sub.' >&2
  exit
fi
audiences=$(vault read -format=json -field=bound_audiences "$role" 2>/dev/null || echo none)
claims=$(vault read -format=json -field=bound_claims "$role" 2>/dev/null || echo none)
case $audiences$claims in
*'"vault"'*'"iss": "https://dagu.osaka.example.com:8443/oidc"'*'"server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:namespace:ops:dag:etl/nightly-backup"'*)
  echo 'Per DAG: the role trusts its sub already.' >&2
  ;;
*'"vault"'*'"iss": "https://dagu.osaka.example.com:8443/oidc"'*'"sub": ['*)
  claims=$(printf '%s\n' "$claims" | sed 's|"sub": \[|&"server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:namespace:ops:dag:etl/nightly-backup",|')
  printf '{"role_type": "jwt", "bound_claims_type": "%s", "bound_claims": %s}\n' \
    "$(vault read -field=bound_claims_type "$role")" "$claims" | vault write "$role" -
  echo 'Per DAG: the role trusts its sub too.' >&2
  ;;
*)
  echo "$role exists, and this setup did not make it. Give the identity another role." >&2
  echo "Its bound_audiences are $audiences, and its bound_claims are $claims." >&2
  exit 1
  ;;
esac
)
