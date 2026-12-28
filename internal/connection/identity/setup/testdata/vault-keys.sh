# This gives the auth mount the keys that the Dagu server publishes now, in
# place of all that it holds. Its other settings and its roles stay. The script
# edits the settings with jq. Run it in a Unix shell. On Windows, that is WSL.
#
# VAULT_ADDR must already name the Vault of the mount. The CLI sends your token
# there, so set it only to a Vault that you know.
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
need_jq() {
  if ! command -v jq >/dev/null; then
    echo "$1 exists, and this script needs jq to edit it. Install jq from https://jqlang.org and run the script again." >&2
    exit 1
  fi
}
issuer='https://dagu.osaka.example.com:8443/oidc'
mount=dagu/osaka
keys='[
  "-----BEGIN PUBLIC KEY-----\nMIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAs65LLk4fVkBgtNC8AKFC\njxL/nywPd5W9rHGypKSxQaDFPbW9/Zmv1dt8Fu5iSRcJYBS2RWB2+oGZ8bVOi4fR\ng/bLhF6UJn68zzwDo+rsOiQjjbAeXrMzhAU7q4M7/DWdolFb9gm6pNGrpdbP/839\nbLX9r54RPM+P75OhBST+Z/fNZeq94ipZw8W4Fp3ULw/gZBftuf9ux8SMjH8YqZ8G\nB2MxrIqLmuS6x7P9XQ/GJjdUQZSK3lLt9+EsPR6elpn0LLqER5QJTMeloYuxrTUI\nrqgojEVWaNW1o4E+H/X77k+8RYgA6o18oaEAQ2AOC7CZjvx7SmAT1tj0DLSDg6V/\nsQIDAQAB\n-----END PUBLIC KEY-----",
  "-----BEGIN PUBLIC KEY-----\nMIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAlsD66Z/icGZCgGiWPujR\n68mkneb1ui2EIIC5bw6iHn1jGzc4UXck+7RlZDvf0GRHc9rMYRjrU3ytMS4ssLl8\nTKsb0RBAKl1s4YhxuQyOKP4VUohOeg31ofrU78ZG4l/MDEr20KvXLFBdWU+jplEf\ncxr1NY23JAo1S/5SoYshwhe9d3bIkpz3bI8opOroZps42OVL1mjHbg6wEkQRGgF6\nXar43xENKZOBBHQiCjPqePT5SifE/E/Ry7rNPqIRfl1AFqGXEuT5hUuPbJMK9Wad\nasMqkbutswRPShTLyV0lJDUTCRxeaLGwC9VGfGrFJUupAkGiiafk2VSmbJRred92\nkQIDAQAB\n-----END PUBLIC KEY-----"
]'

settings() {
  answer=$(vault read -format=json "$1") || return
  printf '%s\n' "$answer" | jq .data
}
edit() {
  target=$1 before=$2 after=$3 changed=$4
  printf '%s\n' "$after" | vault write "$target" -
  now=$(settings "$target")
  lost=$(jq -nc --argjson before "$before" --argjson now "$now" --arg changed "$changed" '
    # A write can reset what it leaves out, so all other settings must be as before.
    $before | del(.[$changed]) | with_entries(select(.value != $now[.key]))')
  if [ "$lost" != '{}' ]; then
    printf 'Vault did not keep all settings of %s. Write all of them again, with these values, which a second run does not show: %s\n' "$target" "$lost" >&2
    exit 1
  fi
}
replace_keys() {
  need_jq "The auth mount $mount"
  config=$(settings "auth/$mount/config")
  found=$(printf '%s\n' "$config" | jq -r .bound_issuer)
  if [ "$found" != "$issuer" ]; then
    echo "The auth mount $mount serves another issuer: $found. Give the identity another mount." >&2
    exit 1
  fi
  if [ "$(printf '%s\n' "$config" | jq '.jwt_validation_pubkeys | length')" = 0 ]; then
    echo "The auth mount $mount holds no keys that this could replace: it fetches them." >&2
    exit 1
  fi
  edited=$(printf '%s\n' "$config" | jq --argjson keys "$keys" '.jwt_validation_pubkeys = $keys')
  if [ "$edited" != "$config" ]; then
    echo "Replacing all keys of the auth mount $mount with those that this Dagu server publishes now." >&2
    edit "auth/$mount/config" "$config" "$edited" jwt_validation_pubkeys
  fi
}

if ! exists vault read "auth/$mount/config"; then
  echo "There is no auth mount $mount to give keys to. The setup of a DAG makes it." >&2
  exit 1
fi
replace_keys
echo "The auth mount $mount trusts only the keys that this Dagu server publishes now." >&2
)
