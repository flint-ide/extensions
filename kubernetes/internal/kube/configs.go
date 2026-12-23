package kube

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
)

// Config is a ConfigMap or a Secret with the names of its keys, never values.
type Config struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	// Type of a Secret ("Opaque", "kubernetes.io/tls").
	Type    string   `json:"type,omitempty"`
	Keys    []string `json:"keys"`
	Created string   `json:"created"`
}

// Configs are the ConfigMaps and Secrets of a namespace.
type Configs struct {
	ConfigMaps []Config `json:"configMaps"`
	Secrets    []Config `json:"secrets"`
	// Partial lists what couldn't be read or was cut.
	Partial []string `json:"partial"`
}

// Limits of what Configs returns.
const (
	maxConfigs = 1000
	maxKeys    = 50
)

// configTemplate makes kubectl print one line per object with the names of its
// keys only: the values never reach this process, its memory or its log.
// Names, types and keys have no tabs or commas (the API server checks them).
const configTemplate = `{{range .items}}` +
	`{{.metadata.namespace}}{{"\t"}}{{.metadata.name}}{{"\t"}}{{with .type}}{{.}}{{end}}{{"\t"}}{{.metadata.creationTimestamp}}{{"\t"}}` +
	`{{range $key, $value := .data}}{{$key}},{{end}}{{range $key, $value := .binaryData}}{{$key}},{{end}}{{"\n"}}{{end}}`

// Configs lists the ConfigMaps and Secrets of a namespace or AllNamespaces.
// Helm's release records are left out: they are large, and many.
func (k *Kubectl) Configs(ctx context.Context, kubeContext, namespace string) (Configs, error) {
	var (
		wg      sync.WaitGroup
		out     [2][]byte
		errs    [2]error
		configs = Configs{ConfigMaps: []Config{}, Secrets: []Config{}, Partial: []string{}}
	)
	for i, get := range [][]string{{"get", "configmaps"}, {"get", "secrets", "--field-selector=type!=helm.sh/release.v1"}} {
		args, err := list(kubeContext, namespace, append(get, "-o", "go-template="+configTemplate)...)
		if err != nil {
			return Configs{}, err
		}
		wg.Go(func() { out[i], errs[i] = k.run(ctx, readTimeout, args...) })
	}
	wg.Wait()
	for i, kind := range []struct {
		name string
		to   *[]Config
	}{{"configmaps", &configs.ConfigMaps}, {"secrets", &configs.Secrets}} {
		if errs[i] != nil {
			if !strings.Contains(errs[i].Error(), "(Forbidden)") {
				return Configs{}, errs[i]
			}
			configs.Partial = append(configs.Partial, kind.name)
			continue
		}
		items, total := parseConfigs(string(out[i]))
		if *kind.to = items; total > len(items) {
			configs.Partial = append(configs.Partial, fmt.Sprintf("%s (first %d of %d)", kind.name, len(items), total))
		}
	}
	return configs, nil
}

// parseConfigs reads configTemplate's lines: at most maxConfigs, and how many there were.
func parseConfigs(out string) (items []Config, total int) {
	items = []Config{}
	for line := range strings.Lines(out) {
		f := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		if len(f) != 5 {
			continue
		}
		if total++; total > maxConfigs {
			continue
		}
		keys := strings.FieldsFunc(f[4], func(r rune) bool { return r == ',' })
		if len(keys) > maxKeys {
			keys = append(keys[:maxKeys:maxKeys], fmt.Sprintf("… %d more", len(keys)-maxKeys))
		}
		items = append(items, Config{Namespace: f[0], Name: f[1], Type: f[2], Created: f[3], Keys: keys})
	}
	slices.SortFunc(items, func(a, b Config) int {
		return strings.Compare(a.Name+"\x00"+a.Namespace, b.Name+"\x00"+b.Namespace)
	})
	return items, total
}
