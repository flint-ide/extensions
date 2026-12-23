package kube

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"text/template"
)

const secretObject = `{"apiVersion": "v1", "kind": "Secret", "type": "Opaque", "immutable": true,
 "metadata": {"name": "web", "namespace": "shop", "creationTimestamp": "2026-10-30T10:00:00Z", "labels": {"app": "web"},
  "annotations": {"kubectl.kubernetes.io/last-applied-configuration": "{\"stringData\":{\"PASSWORD\":\"hunter2\"}}", "acme.io/copy": "aHVudGVyMg=="}},
 "data": {"PASSWORD": "aHVudGVyMg==", "tls.key": "aHVudGVyMg=="}}`

// asKubectl runs a template as kubectl -o go-template does: on the decoded JSON.
func asKubectl(t *testing.T, text, object string) string {
	t.Helper()
	var data any
	if err := json.Unmarshal([]byte(object), &data); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	if err := template.Must(template.New("").Parse(text)).Execute(&b, data); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// What kubectl prints for a Secret has the names of its keys and none of its
// values, so nothing this process holds, logs or sends can have them.
func TestSecretValuesAreNeverPrinted(t *testing.T) {
	list := asKubectl(t, configTemplate, `{"items": [`+secretObject+`, {"metadata": {"name": "empty", "namespace": "shop"}, "type": "Opaque"}]}`)
	one := asKubectl(t, secretTemplate, secretObject)
	for _, out := range []string{list, one} {
		if strings.Contains(out, "hunter2") || strings.Contains(out, "aHVudGVyMg") {
			t.Errorf("a value was printed:\n%s", out)
		}
	}
	items, total := parseConfigs(list)
	if total != 2 || items[1].Name != "web" || items[1].Type != "Opaque" || !slices.Equal(items[1].Keys, []string{"PASSWORD", "tls.key"}) || len(items[0].Keys) != 0 {
		t.Errorf("%d items: %+v", total, items)
	}
	for _, want := range []string{"kind: Secret\n", "  PASSWORD: (hidden)\n", "    app: \"web\"\n", "    acme.io/copy: (hidden)\n", "immutable: true\n"} {
		if !strings.Contains(one, want) {
			t.Errorf("missing %q in:\n%s", want, one)
		}
	}
}

func TestSecretsAreAskedForWithTheTemplatesOnly(t *testing.T) {
	k, calls := scriptKubectl(t, "")
	if _, err := k.Configs(t.Context(), "dev", AllNamespaces); err != nil {
		t.Fatal(err)
	}
	if _, err := k.YAML(t.Context(), "dev", "shop", "Secret", "web"); err != nil {
		t.Fatal(err)
	}
	secrets := 0
	for _, c := range calls() {
		if !strings.Contains(c, "secrets") {
			continue
		}
		secrets++
		if !strings.Contains(c, "-o go-template=") {
			t.Errorf("a Secret is read whole: %s", c)
		}
	}
	if secrets != 2 {
		t.Errorf("%d calls for Secrets: %q", secrets, calls())
	}
}

func TestConfigsWithoutAccessToSecrets(t *testing.T) {
	k, calls := scriptKubectl(t, `case "$*" in *secrets*) echo 'Error from server (Forbidden): secrets is forbidden: no' >&2; exit 1;; esac
printf 'shop\tweb\t\t2026-10-30T10:00:00Z\ta,b,\n'`)
	c, err := k.Configs(t.Context(), "dev", "shop")
	if err != nil || len(c.ConfigMaps) != 1 || !slices.Equal(c.ConfigMaps[0].Keys, []string{"a", "b"}) || !slices.Equal(c.Partial, []string{"secrets"}) || c.Secrets == nil {
		t.Errorf("%+v, %v", c, err)
	}
	if !strings.Contains(strings.Join(calls(), "\n"), "--field-selector=type!=helm.sh/release.v1") {
		t.Errorf("Helm's release records are read: %q", calls())
	}
	k, _ = scriptKubectl(t, "echo 'Unable to connect to the server' >&2; exit 1")
	if _, err := k.Configs(t.Context(), "dev", "shop"); err == nil {
		t.Error("an unreachable cluster has no ConfigMaps")
	}
}

func TestConfigsAreBounded(t *testing.T) {
	var out strings.Builder
	for i := range maxConfigs + 3 {
		fmt.Fprintf(&out, "shop\tc%d\t\t\t%s\n", i, strings.Repeat("k,", maxKeys+2))
	}
	items, total := parseConfigs(out.String())
	if len(items) != maxConfigs || total != maxConfigs+3 || len(items[0].Keys) != maxKeys+1 || items[0].Keys[maxKeys] != "… 2 more" {
		t.Errorf("%d of %d, keys %v", len(items), total, items[0].Keys)
	}
}
