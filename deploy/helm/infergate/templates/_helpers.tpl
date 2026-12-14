{{- define "infergate.selector" -}}
app.kubernetes.io/name: infergate
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}
