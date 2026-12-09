{{- /* The Go part of the third-party notices (generate.sh). go-licenses
lists a library once per license that its file holds, so each prints once. */ -}}
{{- $last := "" }}
{{- range . }}
{{- if ne .Name $last }}
--------------------------------------------------------------------------------
{{ .Name }} {{ .Version }}

{{ .LicenseText }}
{{- end }}
{{- $last = .Name }}
{{- end }}
