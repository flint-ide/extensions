package kube

import (
	"context"
	"fmt"
	"strings"
)

// yamlKinds are the kinds YAML shows, as kubectl takes them.
var yamlKinds = map[string]string{
	"Deployment": "deployments.apps", "StatefulSet": "statefulsets.apps", "DaemonSet": "daemonsets.apps",
	"Pod": "pods", "Service": "services", "Ingress": "ingresses.networking.k8s.io",
	"Job": "jobs.batch", "CronJob": "cronjobs.batch", "ConfigMap": "configmaps", "Secret": "secrets",
	"Kustomization": "kustomizations.kustomize.toolkit.fluxcd.io",
}

// HasYAML reports whether YAML shows kind.
func HasYAML(kind string) bool { return yamlKinds[kind] != "" }

// maxYAML bounds what YAML returns.
const maxYAML = 1 << 20

// secretTemplate makes kubectl print a Secret as YAML without its values, so
// they never reach this process. Annotations are named only: tools keep copies
// of the whole object there (kubectl's last-applied-configuration).
const secretTemplate = `# Flint reads the names of the keys only; the values stay in the cluster.
apiVersion: v1
kind: Secret
metadata:
  name: {{.metadata.name}}
  namespace: {{.metadata.namespace}}
  creationTimestamp: "{{.metadata.creationTimestamp}}"
{{if .metadata.labels}}  labels:
{{range $key, $value := .metadata.labels}}    {{$key}}: {{printf "%q" $value}}
{{end}}{{end}}{{if .metadata.annotations}}  annotations:
{{range $key, $value := .metadata.annotations}}    {{$key}}: (hidden)
{{end}}{{end}}type: {{.type}}
{{if .immutable}}immutable: true
{{end}}{{if .data}}data:
{{range $key, $value := .data}}  {{$key}}: (hidden)
{{end}}{{end}}`

// YAML is one object as kubectl prints it, without managedFields (kubectl
// leaves them out) and last-applied-configuration, a copy of the object.
func (k *Kubectl) YAML(ctx context.Context, kubeContext, namespace, kind, name string) (string, error) {
	resource := yamlKinds[kind]
	if resource == "" || !validName(name) {
		return "", fmt.Errorf("cannot show %s %q", kind, name)
	}
	args, err := scope(kubeContext, namespace)
	if err != nil {
		return "", err
	}
	output := "yaml"
	if kind == "Secret" {
		output = "go-template=" + secretTemplate
	}
	out, err := k.run(ctx, readTimeout, append(args, "get", resource, name, "-o", output)...)
	if err != nil {
		return "", err
	}
	text := dropLastApplied(string(out))
	if len(text) > maxYAML {
		cut := strings.LastIndexByte(text[:maxYAML], '\n') + 1
		text = text[:cut] + "# … cut: the object is larger than 1 MiB\n"
	}
	return text, nil
}

// dropLastApplied removes the last-applied-configuration annotation and its
// value (the deeper indented lines after it), and annotations: when it was the
// only one. Only the object's own metadata counts, not manifests in its data.
func dropLastApplied(text string) string {
	const key = "    kubectl.kubernetes.io/last-applied-configuration:"
	lines := strings.SplitAfter(text, "\n")
	metadata := false
	for i, line := range lines {
		if !strings.HasPrefix(line, " ") {
			metadata = line == "metadata:\n"
		}
		if !metadata || !strings.HasPrefix(line, key) {
			continue
		}
		end := i + 1
		for end < len(lines) && strings.HasPrefix(lines[end], "     ") {
			end++
		}
		if lines[i-1] == "  annotations:\n" && (end == len(lines) || !strings.HasPrefix(lines[end], "    ")) {
			i--
		}
		return strings.Join(lines[:i], "") + strings.Join(lines[end:], "")
	}
	return text
}
