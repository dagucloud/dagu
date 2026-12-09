{{- /* The Go libraries for generate.sh, one per line: path, version, and
license file. go-licenses lists a library once per license that its file
holds, so each prints once. */ -}}
{{- $last := "" }}
{{- range . }}
{{- if ne .Name $last }}{{ .Name }} {{ .Version }} {{ .LicensePath }}
{{ end }}
{{- $last = .Name }}
{{- end -}}
