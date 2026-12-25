# The provider accepts only tokens of one Dagu server, and the binding names
# one sub.
#
# The project of the pool needs the APIs iam.googleapis.com,
# cloudresourcemanager.googleapis.com, iamcredentials.googleapis.com, and
# sts.googleapis.com.
#
# This document holds the keys that the server publishes now. After a key
# rotation, run a new one.
#
# The provider serves this server alone: the keys of one that exists are
# replaced. Its audiences, its attribute mapping, and its attribute condition
# stay.
#
# Run this script in a Unix shell. On Windows, that is WSL.
#
# The Dagu server and its workers are one trust domain: whoever can write DAGs
# on this server can get a token for any of its DAGs, also when every run goes
# to workers. To separate teams, use separate Dagu servers.
#
# The DAG gets every role that the service account has.
(
set -e
exists() {
  if found=$("$@" 2>&1); then
    return
  fi
  case $found in
  *NOT_FOUND*) return 1 ;;
  esac
  echo "$found" >&2
  exit 1
}
keys=$(mktemp)
trap 'rm -f "$keys"' EXIT
cat >"$keys" <<'EOF'
{
  "keys": [
    {
      "kty": "RSA",
      "alg": "RS256",
      "use": "sig",
      "kid": "_wtOuQF4Tze1MWfcPITHgmCqeHIFl35gr9QaXUWfXeQ",
      "n": "s65LLk4fVkBgtNC8AKFCjxL_nywPd5W9rHGypKSxQaDFPbW9_Zmv1dt8Fu5iSRcJYBS2RWB2-oGZ8bVOi4fRg_bLhF6UJn68zzwDo-rsOiQjjbAeXrMzhAU7q4M7_DWdolFb9gm6pNGrpdbP_839bLX9r54RPM-P75OhBST-Z_fNZeq94ipZw8W4Fp3ULw_gZBftuf9ux8SMjH8YqZ8GB2MxrIqLmuS6x7P9XQ_GJjdUQZSK3lLt9-EsPR6elpn0LLqER5QJTMeloYuxrTUIrqgojEVWaNW1o4E-H_X77k-8RYgA6o18oaEAQ2AOC7CZjvx7SmAT1tj0DLSDg6V_sQ",
      "e": "AQAB"
    },
    {
      "kty": "RSA",
      "alg": "RS256",
      "use": "sig",
      "kid": "wBKzTRal8h5bJYyFZseFL_jEU0WvYmv05ec8or4N-og",
      "n": "lsD66Z_icGZCgGiWPujR68mkneb1ui2EIIC5bw6iHn1jGzc4UXck-7RlZDvf0GRHc9rMYRjrU3ytMS4ssLl8TKsb0RBAKl1s4YhxuQyOKP4VUohOeg31ofrU78ZG4l_MDEr20KvXLFBdWU-jplEfcxr1NY23JAo1S_5SoYshwhe9d3bIkpz3bI8opOroZps42OVL1mjHbg6wEkQRGgF6Xar43xENKZOBBHQiCjPqePT5SifE_E_Ry7rNPqIRfl1AFqGXEuT5hUuPbJMK9WadasMqkbutswRPShTLyV0lJDUTCRxeaLGwC9VGfGrFJUupAkGiiafk2VSmbJRred92kQ",
      "e": "AQAB"
    }
  ]
}
EOF

provider=projects/123456789/locations/global/workloadIdentityPools/dagu/providers/osaka
check_issuer() {
  found=$(gcloud iam workload-identity-pools providers describe "$provider" \
    --format='value(oidc.issuerUri)')
  if [ "$found" != 'https://dagu.osaka.example.com:8443/oidc' ]; then
    echo "The provider trusts another issuer: $found" >&2
    exit 1
  fi
}

audience='https://iam.googleapis.com/projects/123456789/locations/global/workloadIdentityPools/dagu/providers/osaka'
if exists gcloud iam workload-identity-pools providers describe "$provider"; then
  check_issuer
  audiences=$(gcloud iam workload-identity-pools providers describe "$provider" \
    --format='value(oidc.allowedAudiences.list())')
  if [ -z "$audiences" ]; then
    audiences="//iam.googleapis.com/$provider,https://iam.googleapis.com/$provider"
  fi
  case ",$audiences," in
  *",$audience,"*) ;;
  *) audiences="$audiences,$audience" ;;
  esac
  echo "Replacing all keys of $provider with those that this Dagu server publishes now." >&2
  echo "Adding the audience $audience to it, if it lacks it." >&2
  gcloud iam workload-identity-pools providers update-oidc "$provider" \
    --allowed-audiences="$audiences" \
    --jwk-json-path="$keys"
else
  pool=projects/123456789/locations/global/workloadIdentityPools/dagu
  if ! exists gcloud iam workload-identity-pools describe "$pool"; then
    gcloud iam workload-identity-pools create "$pool"
  fi
  gcloud iam workload-identity-pools providers create-oidc "$provider" \
    --issuer-uri='https://dagu.osaka.example.com:8443/oidc' \
    --allowed-audiences="$audience" \
    --attribute-mapping=google.subject=assertion.sub \
    --attribute-condition='assertion.sub == "server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34" || assertion.sub.startsWith("server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:")' \
    --jwk-json-path="$keys"
fi
echo 'Once per server: the pool provider accepts the tokens of this Dagu server.' >&2

member='principal://iam.googleapis.com/projects/123456789/locations/global/workloadIdentityPools/dagu/subject/server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34'
account='loader@example-plant.iam.gserviceaccount.com'
echo "Adding to the members of roles/iam.workloadIdentityUser on $account, if it is not there yet: $member" >&2
gcloud iam service-accounts add-iam-policy-binding \
  "projects/-/serviceAccounts/$account" \
  --role=roles/iam.workloadIdentityUser \
  --member="$member" \
  --condition=None
echo 'Per server: its sub has the access.' >&2
)
