# The provider accepts only tokens of one Dagu server, and the binding names
# one sub.
#
# The project of the pool needs the APIs iam.googleapis.com,
# cloudresourcemanager.googleapis.com, iamcredentials.googleapis.com, and
# sts.googleapis.com.
#
# This document holds the keys that the server publishes now. After a key
# rotation, use a new one.
#
# The Dagu server and its workers are one trust domain: whoever can write DAGs
# on this server can get a token for any of its DAGs, also when every run goes
# to workers. To separate teams, use separate Dagu servers.
#
# The provider serves this server alone: its keys, its attribute mapping, and
# its attribute condition are replaced. Its audiences stay.
#
# Set DAGU_PROJECT first to the ID of the project on which the DAG gets a role,
# and DAGU_ROLE to that role, such as roles/bigquery.dataEditor.
(
set -e
: "${DAGU_PROJECT:?is not set}"
: "${DAGU_ROLE:?is not set}"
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
issuer='https://dagu.osaka.example.com:8443/oidc'
audience='https://iam.googleapis.com/projects/123456789/locations/global/workloadIdentityPools/dagu/providers/osaka'
found=$(gcloud iam workload-identity-pools providers describe "$provider" \
  --format='value(oidc.issuerUri)')
if [ "$found" != "$issuer" ]; then
  echo "The provider trusts another issuer: $found" >&2
  exit 1
fi
audiences=$(gcloud iam workload-identity-pools providers describe "$provider" \
  --format='value(oidc.allowedAudiences.list())')
if [ -z "$audiences" ]; then
  audiences="//iam.googleapis.com/$provider,https://iam.googleapis.com/$provider"
fi
case ",$audiences," in
*",$audience,"*) ;;
*) audiences="$audiences,$audience" ;;
esac
gcloud iam workload-identity-pools providers update-oidc "$provider" \
  --issuer-uri="$issuer" \
  --allowed-audiences="$audiences" \
  --attribute-mapping=google.subject=assertion.sub \
  --attribute-condition='assertion.sub == "server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34" || assertion.sub.startsWith("server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:")' \
  --jwk-json-path="$keys"
gcloud projects add-iam-policy-binding "$DAGU_PROJECT" \
  --role="$DAGU_ROLE" \
  --member='principal://iam.googleapis.com/projects/123456789/locations/global/workloadIdentityPools/dagu/subject/server:0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34:namespace:plant' \
  --condition=None
)
