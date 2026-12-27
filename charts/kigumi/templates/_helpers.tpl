{{- define "kigumi.fullname" -}}
{{- if .Values.fullnameOverride }}{{ .Values.fullnameOverride | trunc 40 | trimSuffix "-" }}
{{- else }}{{ $n := default .Chart.Name .Values.nameOverride }}
{{- if contains $n .Release.Name }}{{ .Release.Name | trunc 40 | trimSuffix "-" }}
{{- else }}{{ printf "%s-%s" .Release.Name $n | trunc 40 | trimSuffix "-" }}{{ end }}{{ end }}
{{- end }}

{{/* The name of a plugin's resources. dict "root" $ "name" plugin */}}
{{- define "kigumi.pluginName" -}}
{{- $n := printf "%s-%s" (include "kigumi.fullname" .root) .name }}
{{- if gt (len $n) 63 }}{{ fail (printf "the name %s is over 63 characters: set a shorter fullnameOverride" $n) }}{{ end }}
{{- $n }}
{{- end }}

{{/* dict "root" $ "component" core or a plugin's name */}}
{{- define "kigumi.selector" -}}
app.kubernetes.io/name: {{ default .root.Chart.Name .root.Values.nameOverride | quote }}
app.kubernetes.io/instance: {{ .root.Release.Name | quote }}
app.kubernetes.io/component: {{ .component | quote }}
{{- end }}

{{- define "kigumi.labels" -}}
{{ include "kigumi.selector" . }}
app.kubernetes.io/part-of: kigumi
app.kubernetes.io/version: {{ .root.Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .root.Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .root.Chart.Name .root.Chart.Version | replace "+" "_" }}
{{- with .root.Values.commonLabels }}
{{ toYaml . }}
{{- end }}
{{- end }}

{{/* dict "root" $ "image" an image's values */}}
{{- define "kigumi.image" -}}
{{- $i := .image }}
{{- $repo := $i.repository }}
{{- with default .root.Values.image.registry $i.registry }}{{ $repo = printf "%s/%s" . $repo }}{{ end }}
{{- if $i.digest }}{{ printf "%s@%s" $repo $i.digest }}
{{- else }}{{ printf "%s:%s" $repo (default .root.Chart.AppVersion $i.tag) }}{{ end }}
{{- end }}

{{- define "kigumi.serviceAccountName" -}}
{{- if .Values.serviceAccount.name }}{{ .Values.serviceAccount.name }}
{{- else if .Values.serviceAccount.create }}{{ include "kigumi.fullname" . }}
{{- else }}default{{ end }}
{{- end }}

{{/* "true" when core has a database, from config or its environment. */}}
{{- define "kigumi.hasDatabase" -}}
{{- if (.Values.config.database | default dict).url }}true
{{- else }}{{ range .Values.env }}{{ if has .name (list "KIGUMI__DATABASE__URL" "KIGUMI__DATABASE__URL_FILE") }}true{{ end }}{{ end }}{{ end }}
{{- end }}

{{/* The plugins that run in pods of their own, by name, with their defaults, as JSON. */}}
{{- define "kigumi.plugins" -}}
{{- $out := dict }}
{{- $items := dict }}
{{- range .Values.config.plugins }}{{ $_ := set $items .name . }}{{ end }}
{{- $db := include "kigumi.hasDatabase" . }}
{{- range $name, $given := .Values.plugins }}
{{- if ($given | default dict).enabled }}
{{- $p := mergeOverwrite (deepCopy $.Values.pluginDefaults) (deepCopy $given) }}
{{- $_ := set $p "trustRoot" (dig "trustRoot" false (get $items $name | default dict)) }}
{{- if not (hasKey $p.persistence "enabled") }}{{ $_ := set $p.persistence "enabled" (not $db) }}{{ end }}
{{- if and $p.persistence.enabled (gt (int $p.replicas) 1) }}
{{- fail (printf "plugins.%s: more than one replica can't share a volume. Set config.database, or persistence.enabled: false if the plugin keeps no records" $name) }}
{{- end }}
{{- $_ := set $out $name $p }}
{{- end }}
{{- end }}
{{- toJson $out }}
{{- end }}

{{/* kigumi.yml: config from the values, plus where each plugin runs. */}}
{{- define "kigumi.config" -}}
{{- $c := deepCopy .Values.config }}
{{- $apart := include "kigumi.plugins" . | fromJson }}
{{- $list := list }}
{{- $seen := dict }}
{{- range $c.plugins }}
{{- $p := . }}
{{- $_ := set $seen $p.name true }}
{{- $placed := or (hasKey $p "run") (hasKey $p "url") }}
{{- if hasKey $apart $p.name }}
{{- if $placed }}{{ fail (printf "config.plugins: %s has run or url, but plugins.%s runs it in pods of its own. Remove one" $p.name $p.name) }}{{ end }}
{{- $p = include "kigumi.placeApart" (dict "root" $ "item" $p "plugin" (get $apart $p.name)) | fromJson }}
{{- else if not $placed }}
{{- $_ := set $p "run" (printf "/usr/lib/kigumi/plugins/%s/%s" $p.name $p.name) }}
{{- end }}
{{- $list = append $list $p }}
{{- end }}
{{- range $name, $plugin := $apart }}
{{- if not (hasKey $seen $name) }}
{{- $list = append $list (include "kigumi.placeApart" (dict "root" $ "item" (dict "name" $name) "plugin" $plugin) | fromJson) }}
{{- end }}
{{- end }}
{{- $_ := set $c "plugins" $list }}
{{- toYaml $c }}
{{- end }}

{{- define "kigumi.placeApart" -}}
{{- $p := .item }}
{{- $_ := set $p "url" (printf "http://%s:8080" (include "kigumi.pluginName" (dict "root" .root "name" $p.name))) }}
{{- if not (or (hasKey $p "tokenFile") (hasKey $p "token")) }}{{ $_ := set $p "tokenFile" (printf "/etc/kigumi/plugin-tokens/%s" $p.name) }}{{ end }}
{{- if not (or (hasKey $p "manifest") (.plugin.image | default dict).repository) }}{{ $_ := set $p "manifest" (printf "/usr/lib/kigumi/plugins/%s/plugin.yml" $p.name) }}{{ end }}
{{- toJson $p }}
{{- end }}

{{/* The host of config.server.baseUrl, which Ingress and HTTPRoute need. */}}
{{- define "kigumi.host" -}}
{{- $u := (.Values.config.server | default dict).baseUrl | default "" }}
{{- $h := (urlParse $u).hostname }}
{{- if or (not $h) (contains "$" $u) }}{{ fail "ingress and httpRoute need config.server.baseUrl, the address people open, such as https://kigumi.example.com" }}{{ end }}
{{- $h }}
{{- end }}

{{/* Whether every label selector spreads pods over nodes and zones. */}}
{{- define "kigumi.spread" -}}
{{- $sel := include "kigumi.selector" . | fromYaml }}
{{- range $key := list "kubernetes.io/hostname" "topology.kubernetes.io/zone" }}
- maxSkew: 1
  topologyKey: {{ $key }}
  whenUnsatisfiable: ScheduleAnyway
  labelSelector:
    matchLabels:
      {{- toYaml $sel | nindent 6 }}
{{- end }}
{{- end }}
