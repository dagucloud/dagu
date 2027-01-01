{{- define "dagu.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "dagu.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{- define "dagu.serviceAccountName" -}}
{{- if .Values.serviceAccount.create -}}
{{- default (include "dagu.fullname" .) .Values.serviceAccount.name -}}
{{- else -}}
{{- default "default" .Values.serviceAccount.name -}}
{{- end -}}
{{- end }}

{{- define "dagu.componentName" -}}
{{- $component := required "component is required" .component -}}
{{- if gt (len $component) 61 -}}
{{- fail (printf "component name %q must not exceed 61 characters" $component) -}}
{{- end -}}
{{- $base := include "dagu.fullname" .root -}}
{{- $name := printf "%s-%s" $base $component -}}
{{- if le (len $name) 63 -}}
{{- $name -}}
{{- else -}}
{{- $hash := $name | sha256sum | trunc 8 -}}
{{- printf "%s-%s" ($name | trunc 54 | trimSuffix "-") $hash -}}
{{- end -}}
{{- end }}

{{- define "dagu.distributedConfigChecksum" -}}
{{- dict "deploymentMode" .Values.deploymentMode "publicUrl" .Values.config.publicUrl "envPassthrough" .Values.config.envPassthrough "envPassthroughPrefixes" .Values.config.envPassthroughPrefixes "namespacesDir" (include "dagu.namespacesDir" .) "coordinatorHealthPort" .Values.coordinator.healthPort "workerHealthPort" .Values.worker.healthPort | toJson | sha256sum -}}
{{- end }}

{{- /*
The namespace access keys of an OIDC or proxy role mapping. Each key renders
only when set, so Dagu's defaults apply otherwise. defaultNamespaceAccess wins
over defaultWorkspaceAccess, which helm upgrade --reuse-values carries over
from an older chart's defaults. workspaceMappings renders beside the default
access that charts before 3.0 gave it, v2Default, unless another default
access is set, since Dagu needs one beside the mappings. With
requireDefault, as OIDC needs, namespaceMappings needs a default access.
*/ -}}
{{- define "dagu.namespaceAccess" -}}
{{- $rm := .roleMapping -}}
{{- if and $rm.namespaceMappings $rm.workspaceMappings }}
{{- fail (printf "%s: set namespaceMappings or workspaceMappings, not both" .path) }}
{{- end }}
{{- if and .requireDefault $rm.namespaceMappings (not $rm.defaultNamespaceAccess) (not $rm.defaultWorkspaceAccess) }}
{{- fail (printf "%s: namespaceMappings needs defaultNamespaceAccess, all or none" .path) }}
{{- end }}
{{- with $rm.namespaceMappings }}
namespace_mappings:
{{- toYaml . | nindent 2 }}
{{- end }}
{{- with $rm.defaultNamespaceAccess }}
default_namespace_access: {{ . | quote }}
{{- end }}
{{- with $rm.workspaceMappings }}
workspace_mappings:
{{- toYaml . | nindent 2 }}
{{- end }}
{{- if and (not $rm.defaultNamespaceAccess) (or $rm.defaultWorkspaceAccess $rm.workspaceMappings) }}
default_workspace_access: {{ default .v2Default $rm.defaultWorkspaceAccess | quote }}
{{- end }}
{{- end }}

{{- /*
paths.namespaces_dir. The fallback covers helm upgrade --reuse-values from a
chart without config.namespacesDir, whose stored values lack the key.
*/ -}}
{{- define "dagu.namespacesDir" -}}
{{- default "/data/dag-namespaces" .Values.config.namespacesDir -}}
{{- end }}

{{- /*
The access mode of the metrics endpoint. The fallback covers helm upgrade
--reuse-values from a chart without config.metrics, whose stored values lack
the key.
*/ -}}
{{- define "dagu.metricsAccess" -}}
{{- default "private" .Values.config.metrics -}}
{{- end }}

{{- define "dagu.imageTag" -}}
{{- default .Chart.AppVersion .Values.image.tag -}}
{{- end }}

{{- /*
The path of a worker's readiness probe. /ready answers 503 until the worker
reaches a coordinator; images before 2.28.0, its prereleases included, serve
only /health. Only the X.Y.Z core of a version tag is compared, so any
prerelease suffix is safe. A tag that is not a version, such as latest, is
taken to serve /ready.
*/ -}}
{{- define "dagu.workerReadyPath" -}}
{{- $tag := include "dagu.imageTag" . | trimPrefix "v" -}}
{{- $core := regexFind "^[0-9]+\\.[0-9]+\\.[0-9]+" $tag -}}
{{- $suffix := trimPrefix $core $tag -}}
{{- $version := and $core (or (eq $suffix "") (hasPrefix "-" $suffix)) -}}
{{- if and $version (or (semverCompare "<2.28.0" $core) (and (eq $core "2.28.0") (ne $suffix ""))) -}}
/health
{{- else -}}
/ready
{{- end -}}
{{- end }}

{{- define "dagu.versionLabel" -}}
{{- $version := include "dagu.imageTag" . | replace "+" "_" | trunc 63 | trimAll "._-" -}}
{{- default "unknown" $version -}}
{{- end }}

{{- define "dagu.labels" -}}
app.kubernetes.io/name: {{ include "dagu.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/version: {{ include "dagu.versionLabel" . | quote }}
helm.sh/chart: {{ .Chart.Name }}-{{ .Chart.Version | replace "+" "_" }}
{{- end }}

{{- define "dagu.selectorLabels" -}}
app.kubernetes.io/name: {{ include "dagu.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "dagu.workerLabels" -}}
{{- $pairs := list -}}
{{- range $key, $value := . -}}
{{- $pairs = append $pairs (printf "%s=%v" $key $value) -}}
{{- end -}}
{{- join "," $pairs -}}
{{- end }}

{{- define "dagu.image" -}}
{{- printf "%s:%s" .Values.image.repository (include "dagu.imageTag" .) -}}
{{- end }}

{{- define "dagu.pvcName" -}}
{{- default (include "dagu.componentName" (dict "root" . "component" "data")) .Values.persistence.existingClaim -}}
{{- end }}

{{- define "dagu.extraEnv" -}}
{{- with .Values.extraEnv }}
{{- toYaml . }}
{{- end }}
{{- end }}

{{- /*
The CA Secret applies to distributed mode only: start-all runs no coordinator.
dig keeps an upgrade that reuses an older chart's values working.
*/}}
{{- define "dagu.peerCASecret" -}}
{{- if eq .Values.deploymentMode "distributed" -}}
{{- dig "peer" "existingCASecret" "" .Values.AsMap -}}
{{- end -}}
{{- end }}

{{- define "dagu.peerCADir" -}}
/etc/dagu-peer-ca
{{- end }}

{{- define "dagu.peerCAVolumeMount" -}}
{{- if include "dagu.peerCASecret" . -}}
- name: peer-ca
  mountPath: {{ include "dagu.peerCADir" . }}
  readOnly: true
{{- end }}
{{- end }}

{{- /* Only the coordinator, called with withKey, gets ca.key. */}}
{{- define "dagu.peerCAVolume" -}}
{{- with include "dagu.peerCASecret" .root -}}
- name: peer-ca
  secret:
    secretName: {{ . | quote }}
    # 0400
    defaultMode: 256
    items:
      - key: ca.crt
        path: ca.crt
      {{- if $.withKey }}
      - key: ca.key
        path: ca.key
      {{- end }}
{{- end }}
{{- end }}
