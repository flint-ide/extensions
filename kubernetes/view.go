package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/flint-ide/extensions/kubernetes/internal/awsprof"
	"github.com/flint-ide/extensions/kubernetes/internal/kube"
)

// The panel is a declarative tree (extension contract 2): Flint draws it from
// the view model built here, with a toolbar (context and namespace pickers,
// buttons, the Apps/Resources choice, a filter Flint runs itself), banners
// (errors, the EKS login, loading, what isn't shown) and the items with their
// children inline. Building is pure: it reads a snapshot of the panel's
// state, so tests check the model without a process or a cluster.

// The view model, as protocol.md ("view/resolve", "Toolbar", "Banners")
// describes it.
type viewModel struct {
	Kind    string    `json:"kind"`
	Text    string    `json:"text,omitempty"`
	Items   []item    `json:"items,omitempty"`
	Actions []action  `json:"actions,omitempty"`
	Toolbar []control `json:"toolbar,omitempty"`
	Banners []banner  `json:"banners,omitempty"`
}

type item struct {
	ID          string   `json:"id"`
	Label       string   `json:"label"`
	Description string   `json:"description,omitempty"`
	Tooltip     string   `json:"tooltip,omitempty"`
	Icon        string   `json:"icon,omitempty"`
	Severity    string   `json:"severity,omitempty"`
	Badge       string   `json:"badge,omitempty"`
	Expanded    bool     `json:"expanded,omitempty"`
	Children    []item   `json:"children,omitempty"`
	Actions     []action `json:"actions,omitempty"`
}

type action struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	Separator bool   `json:"separator,omitempty"`
	Danger    bool   `json:"danger,omitempty"`
	Inline    bool   `json:"inline,omitempty"`
}

type control struct {
	ID        string   `json:"id"`
	Type      string   `json:"type"`
	Label     string   `json:"label"`
	Value     string   `json:"value,omitempty"`
	Options   []option `json:"options,omitempty"`
	MaxLength int      `json:"maxLength,omitempty"`
	Icon      string   `json:"icon,omitempty"`
}

type option struct {
	Value       string `json:"value"`
	Label       string `json:"label,omitempty"`
	Description string `json:"description,omitempty"`
}

type banner struct {
	Severity string   `json:"severity"`
	Text     string   `json:"text"`
	Actions  []action `json:"actions,omitempty"`
	Busy     bool     `json:"busy,omitempty"`
}

// Flint's limits on a view model (protocol.md): what is past them is cut
// here, so Flint never has to.
const (
	maxViewItems    = 5000
	maxBanners      = 3
	maxItemActions  = 10
	maxSelectOpts   = 1000
	maxControlValue = 256
	maxTextLen      = 2000
	maxBadgeLen     = 40
	namespaceMaxLen = 63 // a namespace is a DNS label
)

// Toolbar control ids, and the actions of banners and messages: all arrive
// as view/action with item "".
const (
	ctlContext     = "context"
	ctlNamespace   = "namespace"
	ctlUseCurrent  = "use-current"
	ctlTerminal    = "terminal"
	ctlRefresh     = "refresh"
	ctlView        = "view"
	ctlFilter      = "filter"
	actAWSRefresh  = "aws-refresh"
	actAWSLogin    = "aws-login"
	actFixRefresh  = "fix-aws-refresh" // the same, under an authentication error
	actFixLogin    = "fix-aws-login"
	busyAWSRefresh = "refreshing…"
)

// snapshot is what the panel shows, copied from the extension's state.
type snapshot struct {
	contexts       []kube.Context
	contextsLoaded bool
	contextsErr    string
	context        string // the shown context ("" before the kubeconfig is read)
	namespace      string
	namespaces     []string // listed; nil when unknown or not allowed
	view           string
	ov             *kube.Overview // the shown scope's last overview, nil before the first
	ovErr          string         // the last read's error (ov is then older)
	loading        bool           // a read of the shown scope is running
	aws            *awsprof.Profile
	awsRefreshing  bool
	awsNeedsInput  bool
	busy           map[string]string // item id → badge while an action runs
	now            time.Time
	itemLimit      int // 0: maxViewItems
	kubectlMissing string
}

// buildView is the panel's view model.
func buildView(s snapshot) viewModel {
	refresh := []action{{ID: ctlRefresh, Label: "Try Again"}}
	switch {
	case s.kubectlMissing != "":
		return viewModel{Kind: "message", Text: s.kubectlMissing, Actions: refresh}
	case !s.contextsLoaded && s.contextsErr == "":
		return viewModel{Kind: "tree", Items: []item{}, Banners: []banner{{Severity: "info", Text: "Reading the kubeconfig…", Busy: true}}}
	case s.contextsErr != "" && len(s.contexts) == 0:
		return viewModel{Kind: "message", Text: cutText(s.contextsErr, maxTextLen), Actions: refresh}
	case len(s.contexts) == 0:
		return viewModel{Kind: "message", Text: "No contexts in the kubeconfig.", Actions: refresh}
	}
	v := viewModel{Kind: "tree", Toolbar: toolbar(s), Items: []item{}}
	var banners []banner
	if s.contextsErr != "" {
		banners = append(banners, banner{Severity: "error", Text: cutText(s.contextsErr, maxTextLen)})
	}
	if s.ovErr != "" {
		banners = append(banners, errorBanner(s))
	}
	if b, ok := awsBanner(s); ok {
		banners = append(banners, b)
	}
	if s.ov == nil && s.ovErr == "" {
		banners = append(banners, banner{Severity: "info", Text: "Loading " + s.namespace + "…", Busy: true})
	}
	if s.ov != nil {
		if s.view == viewResources {
			v.Items = resourceItems(s)
		} else {
			v.Items = appItems(s)
		}
		if len(s.ov.Partial) > 0 {
			banners = append(banners, banner{Severity: "info", Text: cutText("Not shown (no access): "+strings.Join(s.ov.Partial, ", "), maxTextLen)})
		}
		if len(v.Items) == 0 && s.ovErr == "" {
			text := "No workloads in this namespace."
			if s.view == viewResources {
				text = "Namespace " + s.namespace + " is empty."
			}
			banners = append(banners, banner{Severity: "info", Text: text})
		}
		limit := s.itemLimit
		if limit <= 0 {
			limit = maxViewItems
		}
		if total := countItems(v.Items); total > limit {
			n := 0
			v.Items = limitItems(v.Items, &n, limit)
			banners = append([]banner{{Severity: "warning", Text: fmt.Sprintf("Showing the first %d of %d rows of this namespace.", limit, total)}}, banners...)
		}
	}
	if len(banners) > maxBanners {
		banners = banners[:maxBanners]
	}
	v.Banners = banners
	return v
}

func toolbar(s snapshot) []control {
	var contexts []option
	current := false
	for _, c := range s.contexts {
		if len(contexts) == maxSelectOpts {
			break
		}
		if len([]rune(c.Name)) > maxControlValue {
			continue // a value Flint can't send back
		}
		var hint []string
		if c.Current {
			hint = append(hint, "current")
		}
		if c.AWSProfile != "" {
			hint = append(hint, "aws:"+c.AWSProfile)
		}
		contexts = append(contexts, option{Value: c.Name, Label: cutText(shortContext(c.Name), 100), Description: cutText(strings.Join(hint, " · "), 200)})
		if c.Name == s.context {
			current = c.Current
		}
	}
	out := []control{{ID: ctlContext, Type: "select", Label: "Context", Value: s.context, Options: contexts}}
	if len(s.namespaces) > 0 && len(s.namespaces) <= maxSelectOpts {
		opts := make([]option, 0, len(s.namespaces)+1)
		seen := false
		for _, ns := range s.namespaces {
			opts = append(opts, option{Value: ns})
			seen = seen || ns == s.namespace
		}
		if !seen && s.namespace != "" && len(opts) < maxSelectOpts {
			opts = append(opts, option{Value: s.namespace}) // the chosen one, not listed (yet)
		}
		out = append(out, control{ID: ctlNamespace, Type: "select", Label: "Namespace", Value: s.namespace, Options: opts})
	} else {
		// Listing namespaces may be forbidden: a field (Enter applies it), as the page had.
		out = append(out, control{ID: ctlNamespace, Type: "text", Label: "Namespace", Value: s.namespace, MaxLength: namespaceMaxLen})
	}
	if !current && s.context != "" {
		out = append(out, control{ID: ctlUseCurrent, Type: "button", Label: "Make this the kubeconfig's current context (all terminals and tools)", Icon: "star"})
	}
	out = append(out,
		control{ID: ctlTerminal, Type: "button", Label: "Terminal in this context and namespace", Icon: "terminal"},
		control{ID: ctlRefresh, Type: "button", Label: "Refresh"},
		control{ID: ctlView, Type: "choice", Label: "View", Value: s.view, Options: []option{{Value: viewApps, Label: "Apps"}, {Value: viewResources, Label: "Resources"}}},
		control{ID: ctlFilter, Type: "filter", Label: "Filter"},
	)
	return out
}

// errorBanner is the overview's error; under an expired cluster login it
// offers to renew the AWS credentials of the context's profile.
func errorBanner(s snapshot) banner {
	b := banner{Severity: "error", Text: cutText(s.ovErr, maxTextLen)}
	if s.aws == nil || !isAuthError(s.ovErr) {
		return b
	}
	switch {
	case s.awsRefreshing:
		b.Text = cutText(s.ovErr+"\nRefreshing AWS credentials ("+s.aws.Name+")…", maxTextLen)
		b.Busy = true
	case s.aws.Refreshable && !s.awsNeedsInput:
		b.Actions = []action{{ID: actFixRefresh, Label: cutText("Refresh AWS credentials ("+s.aws.Name+")", 60)}}
	case len(s.aws.Login) > 0:
		b.Actions = []action{{ID: actFixLogin, Label: cutText("Log In ("+s.aws.Name+")", 60)}}
	}
	return b
}

// awsBanner is the EKS context's AWS profile: its credential status and how
// to renew it (Refresh without a terminal, or its login command).
func awsBanner(s snapshot) (banner, bool) {
	if s.aws == nil {
		return banner{}, false
	}
	st := profileStatus(*s.aws, s.now)
	b := banner{Severity: severity(st.tone), Text: "AWS " + s.aws.Name + ": " + st.text}
	if st.title != "" {
		b.Text += " (" + st.title + ")"
	}
	if b.Severity == "" {
		b.Severity = "info"
	}
	bad := st.tone == toneBad || st.tone == toneWarn
	switch {
	case s.awsRefreshing:
		b.Text = "AWS " + s.aws.Name + ": " + busyAWSRefresh
		b.Busy = true
	case bad && s.aws.Refreshable && !s.awsNeedsInput:
		b.Actions = []action{{ID: actAWSRefresh, Label: "Refresh"}}
	case bad && len(s.aws.Login) > 0:
		b.Actions = []action{{ID: actAWSLogin, Label: "Log In"}}
	}
	return b, true
}

// Item ids: what an action acts on is read back from them (actions.go), so
// they carry the kind and the name, never a position.
func appID(key string) string                { return "app:" + key }
func workloadID(kind, name string) string    { return "wl:" + kind + "/" + name }
func podID(name string) string               { return "pod:" + name }
func serviceID(name string) string           { return "svc:" + name }
func jobID(kind, name string) string         { return "job:" + kind + "/" + name }
func kustomizationID(ns, name string) string { return "ks:" + ns + "/" + name }

// appItems is the Apps view: each app (worst first, as kube orders them)
// with its problems, Flux Kustomization, ingresses, services, and workloads
// with their pods; unhealthy apps start open.
func appItems(s snapshot) []item {
	ov := s.ov
	workloads := map[string]kube.Workload{}
	for _, w := range ov.Workloads {
		workloads[w.Kind+"/"+w.Name] = w
	}
	services := map[string]kube.Service{}
	for _, sv := range ov.Services {
		services[sv.Name] = sv
	}
	ingresses := map[string]kube.Ingress{}
	for _, in := range ov.Ingresses {
		ingresses[in.Name] = in
	}
	pods := map[string][]kube.Pod{}
	for _, p := range ov.Pods {
		if p.Owner != "" {
			pods[p.Owner] = append(pods[p.Owner], p)
		}
	}
	seen := map[string]bool{}
	unique := func(id string) bool {
		if seen[id] {
			return false
		}
		seen[id] = true
		return true
	}
	out := []item{}
	for _, a := range ov.Apps {
		if !unique(appID(a.Key)) {
			continue
		}
		// A pod's own problem is shown under the pod; the app keeps the rest.
		var withProblems []string
		for _, ref := range a.Workloads {
			_, name, _ := strings.Cut(ref, "/")
			for _, p := range pods[name] {
				if p.Problem != "" {
					withProblems = append(withProblems, p.Name)
				}
			}
		}
		var children []item
		if k := a.Kustomization; k != nil && unique(kustomizationID(k.Namespace, k.Name)) {
			children = append(children, kustomizationItem(*k))
		}
		for i, text := range a.Problems {
			if podProblem(text, withProblems) {
				continue
			}
			sev := "warning"
			if i < a.Critical {
				sev = "error"
			}
			children = append(children, item{ID: fmt.Sprintf("%s#p%d", appID(a.Key), i), Label: cutText(text, maxTextLen), Tooltip: cutText(text, maxTextLen), Icon: "alert", Severity: sev})
		}
		for _, name := range a.Ingresses {
			if in, ok := ingresses[name]; ok {
				for i, r := range in.Routes {
					if id := fmt.Sprintf("ing:%s#%d", in.Name, i); unique(id) {
						children = append(children, ingressItem(id, in, r))
					}
				}
			}
		}
		for _, name := range a.Services {
			if sv, ok := services[name]; ok && unique(serviceID(name)) {
				children = append(children, appServiceItem(sv))
			}
		}
		for _, ref := range a.Workloads {
			w, ok := workloads[ref]
			if !ok || !unique(workloadID(w.Kind, w.Name)) {
				continue
			}
			wi := appWorkloadItem(w, a, s.busy)
			for _, p := range pods[w.Name] {
				if unique(podID(p.Name)) {
					wi.Children = append(wi.Children, appPodItem(p, s.busy))
				}
			}
			wi.Expanded = len(wi.Children) > 0
			children = append(children, wi)
		}
		desc := appSourceLabel(a.Source)
		badge := "healthy"
		if len(a.Problems) > 0 {
			badge = plural(len(a.Problems), "issue")
		}
		it := item{
			ID: appID(a.Key), Label: a.Name, Description: desc, Badge: badge, Severity: severity(healthTone(a.Health)),
			Tooltip: cutText(orDefault(strings.Join(a.Problems, "\n"), "Healthy"), maxTextLen), Expanded: a.Health != kube.HealthOK && len(children) > 0,
			Children: children,
		}
		if a.Health != kube.HealthOK {
			it.Actions = []action{{ID: "diagnose", Label: "Diagnose with AI", Inline: true}}
		}
		if b := s.busy[it.ID]; b != "" {
			it.Badge = b
		}
		out = append(out, it)
	}
	return out
}

// podProblem: a problem line about one of the pods listed (shown under the pod).
func podProblem(text string, pods []string) bool {
	for _, p := range pods {
		if strings.HasPrefix(text, p+": ") || strings.HasPrefix(text, "Pod "+p+": ") {
			return true
		}
	}
	return false
}

func kustomizationItem(k kube.Kustomization) item {
	tone, text := toneWarn, "reconciling"
	switch {
	case k.Suspended:
		tone, text = toneWarn, "suspended"
	case k.Ready == "True":
		tone, text = toneOK, "ready"
	case k.Ready == "False":
		tone, text = toneBad, "not ready"
	}
	desc := k.Namespace
	if k.Revision != "" {
		desc = shortRevision(k.Revision)
	}
	return item{
		ID: kustomizationID(k.Namespace, k.Name), Label: k.Name, Description: "Kustomization · " + desc, Badge: text, Severity: severity(tone),
		Icon: "fork", Tooltip: cutText(strings.TrimSpace(k.Namespace+"/"+k.Name+"\n"+k.Message), maxTextLen),
		Actions: []action{{ID: "reconcile", Label: "Reconcile (flux reconcile --with-source)"}, {ID: "describe", Label: "Describe"}},
	}
}

func ingressItem(id string, in kube.Ingress, r kube.IngressRoute) item {
	tip := "Ingress " + in.Name
	if in.Class != "" {
		tip += " (" + in.Class + ")"
	}
	if in.Address != "" {
		tip += "\n" + in.Address
	}
	badge := "http"
	if in.TLS {
		badge = "tls"
	}
	return item{
		ID: id, Label: r.Host + r.Path, Description: "→ " + r.Service + ":" + r.Port, Badge: badge, Icon: "cloud",
		Tooltip: cutText(tip, maxTextLen), Actions: []action{{ID: "describe", Label: "Describe"}},
	}
}

func appServiceItem(sv kube.Service) item {
	tone := toneOK
	switch {
	case sv.Backends == 0:
		tone = toneMuted
	case sv.Ready == 0:
		tone = toneBad
	case sv.Ready < sv.Backends:
		tone = toneWarn
	}
	return item{
		ID: serviceID(sv.Name), Label: sv.Name, Description: "Service · " + servicePorts(sv), Icon: "updown", Severity: severity(tone),
		Badge:   fmt.Sprintf("%d/%d", sv.Ready, sv.Backends),
		Tooltip: fmt.Sprintf("%s %s\n%d of %d backing pods ready", sv.Type, sv.ClusterIP, sv.Ready, sv.Backends),
		Actions: serviceActions(sv, false),
	}
}

func appWorkloadItem(w kube.Workload, a kube.App, busy map[string]string) item {
	rb := rolloutBadge(w)
	images := make([]string, 0, len(w.Images))
	for _, im := range w.Images {
		images = append(images, lastPart(im))
	}
	var acts []action
	if a.Health != kube.HealthOK {
		acts = append(acts, action{ID: "diagnose", Label: "Diagnose with AI"})
	}
	acts = append(acts,
		action{ID: "rollout-status", Label: "Rollout Status", Separator: len(acts) > 0, Inline: true},
		action{ID: "rollout-history", Label: "Rollout History"},
		action{ID: "logs", Label: "Logs"},
		action{ID: "describe", Label: "Describe"},
		action{ID: "restart", Label: "Rollout Restart", Separator: true},
		action{ID: "undo", Label: "Undo Rollout (previous revision)", Danger: true},
	)
	if w.Kind != "DaemonSet" {
		acts = append(acts, scaleActions(w, false)...)
	}
	it := item{
		ID: workloadID(w.Kind, w.Name), Label: w.Name, Icon: "ship", Severity: severity(rb.tone), Badge: rb.text,
		Description: strings.Join(nonEmpty(workloadKind(w.Kind, false), fmt.Sprintf("%d/%d", w.Ready, w.Desired), strings.Join(images, ", ")), " · "),
		Tooltip:     cutText(strings.Join(nonEmpty(w.Kind+" "+w.Name, rb.title, strings.Join(w.Images, "\n")), "\n"), maxTextLen),
		Actions:     capActions(acts),
	}
	if b := busy[it.ID]; b != "" {
		it.Badge = b
	}
	return it
}

func appPodItem(p kube.Pod, busy map[string]string) item {
	it := podItem(p, busy, nonEmpty(ifThen(p.Old, "old revision"), restarts(p)))
	it.Actions = podActions(p, false)
	if p.Problem != "" {
		it.Tooltip = cutText(p.Name+"\n"+p.Problem, maxTextLen)
		it.Children = []item{{ID: podID(p.Name) + "#p", Label: cutText(p.Problem, maxTextLen), Tooltip: cutText(p.Problem, maxTextLen), Icon: "alert", Severity: "error"}}
		it.Expanded = true
	}
	return it
}

// podItem is a pod's row: the badge is ready/total while running, else the status.
func podItem(p kube.Pod, busy map[string]string, desc []string) item {
	tone := podTone(p)
	badge := p.Status
	if p.Status == "Running" {
		badge = fmt.Sprintf("%d/%d", p.Ready, p.Total)
	}
	if b := busy[podID(p.Name)]; b != "" {
		badge = b
	}
	return item{ID: podID(p.Name), Label: p.Name, Description: strings.Join(desc, " · "), Icon: "dot", Severity: severity(tone), Badge: badge, Tooltip: p.Name}
}

// resourceItems is the Resources view: Workloads, Pods, Services and Jobs,
// each a section with its count, open at first.
func resourceItems(s snapshot) []item {
	ov := s.ov
	var workloads, pods, services, jobs []item
	for _, w := range ov.Workloads {
		it := item{
			ID: workloadID(w.Kind, w.Name), Label: w.Name, Icon: "ship", Severity: severity(workloadTone(w)),
			Description: strings.Join(nonEmpty(workloadKind(w.Kind, true), age(w.Created, s.now)), " · "),
			Badge:       fmt.Sprintf("%d/%d", w.Ready, w.Desired),
			Tooltip:     fmt.Sprintf("%s %s\n%d/%d ready, %d updated", w.Kind, w.Name, w.Ready, w.Desired, w.Updated),
		}
		acts := []action{
			{ID: "logs", Label: "Logs", Inline: true},
			{ID: "describe", Label: "Describe"},
			{ID: "restart", Label: "Rollout Restart"},
		}
		if w.Kind != "DaemonSet" {
			sc := scaleActions(w, true)
			if len(sc) > 0 {
				sc[0].Separator = true
			}
			acts = append(acts, sc...)
		}
		it.Actions = capActions(acts)
		if b := s.busy[it.ID]; b != "" {
			it.Badge = b
		}
		workloads = append(workloads, it)
	}
	for _, p := range ov.Pods {
		it := podItem(p, s.busy, nonEmpty(restarts(p), age(p.Created, s.now)))
		it.Tooltip = fmt.Sprintf("%s\n%s, %d/%d ready, %d restarts", p.Name, p.Status, p.Ready, p.Total, p.Restarts)
		if p.Node != "" {
			it.Tooltip += "\nnode " + p.Node
		}
		if p.Problem != "" {
			it.Tooltip += "\n" + p.Problem
		}
		it.Tooltip = cutText(it.Tooltip, maxTextLen)
		it.Actions = podActions(p, true)
		pods = append(pods, it)
	}
	for _, sv := range ov.Services {
		lines := []string{sv.Type + " " + sv.ClusterIP}
		for _, p := range sv.Ports {
			lines = append(lines, fmt.Sprintf("%d → %s/%s", p.Port, p.Target, p.Protocol))
		}
		services = append(services, item{
			ID: serviceID(sv.Name), Label: sv.Name, Description: servicePorts(sv), Icon: "updown", Badge: sv.Type,
			Tooltip: cutText(strings.Join(lines, "\n"), maxTextLen), Actions: serviceActions(sv, true),
		})
	}
	for _, j := range ov.Jobs {
		desc := j.Schedule
		if desc == "" {
			desc = age(j.Created, s.now)
		}
		tip := j.Name
		if j.Schedule != "" {
			tip = "schedule " + j.Schedule
		}
		kind := "J"
		if j.Kind == "CronJob" {
			kind = "CJ"
		}
		jobs = append(jobs, item{
			ID: jobID(j.Kind, j.Name), Label: j.Name, Description: strings.Join(nonEmpty(kind, desc), " · "), Icon: "checkbox",
			Severity: severity(jobTone(j.Status)), Badge: j.Status, Tooltip: tip, Actions: []action{{ID: "describe", Label: "Describe"}},
		})
	}
	if len(workloads)+len(pods)+len(services)+len(jobs) == 0 {
		return []item{}
	}
	section := func(id, title string, children []item) item {
		// children is never nil: an empty section is a leaf, not a lazy node.
		return item{ID: "sec:" + id, Label: title, Badge: strconv.Itoa(len(children)), Expanded: len(children) > 0, Children: append([]item{}, children...)}
	}
	return []item{
		section("workloads", "Workloads", workloads),
		section("pods", "Pods", pods),
		section("services", "Services", services),
		section("jobs", "Jobs", jobs),
	}
}

func scaleActions(w kube.Workload, withZero bool) []action {
	out := []action{{ID: fmt.Sprintf("scale:%d", w.Desired+1), Label: fmt.Sprintf("Scale to %d", w.Desired+1)}}
	if w.Desired > 0 {
		out = append(out, action{ID: fmt.Sprintf("scale:%d", w.Desired-1), Label: fmt.Sprintf("Scale to %d", w.Desired-1)})
	}
	if withZero && w.Desired > 1 {
		out = append(out, action{ID: "scale:0", Label: "Scale to 0", Danger: true})
	}
	return out
}

// podActions: logs, a shell (one per container in the Resources view),
// describe, a port forward per port, delete. At most 10 entries: port
// forwards, then shells, give way first.
func podActions(p kube.Pod, perContainer bool) []action {
	shells := []action{{ID: "shell", Label: "Shell"}}
	if perContainer && len(p.Containers) > 1 {
		shells = shells[:0]
		for _, c := range p.Containers {
			shells = append(shells, action{ID: "shell:" + c, Label: cutText("Shell: "+c, 60)})
		}
	}
	var ports []action
	for _, port := range p.Ports {
		ports = append(ports, action{ID: fmt.Sprintf("pf:%d", port), Label: fmt.Sprintf("Port Forward :%d", port)})
	}
	room := maxItemActions - 3 // logs, describe, delete
	if len(shells) > room {
		shells = shells[:room]
	}
	if len(ports) > room-len(shells) {
		ports = ports[:room-len(shells)]
	}
	out := []action{{ID: "logs", Label: "Logs", Inline: true}}
	out = append(out, shells...)
	out = append(out, action{ID: "describe", Label: "Describe"})
	out = append(out, ports...)
	return append(out, action{ID: "delete", Label: "Delete Pod", Separator: true, Danger: true})
}

func serviceActions(sv kube.Service, withTargets bool) []action {
	var out []action
	for _, p := range sv.Ports {
		label := fmt.Sprintf("Port Forward :%d", p.Port)
		if withTargets {
			label += " → " + p.Target
		}
		out = append(out, action{ID: fmt.Sprintf("pf:%d", p.Port), Label: cutText(label, 60)})
	}
	if len(out) > maxItemActions-1 {
		out = out[:maxItemActions-1]
	}
	return append(out, action{ID: "describe", Label: "Describe"})
}

// capActions keeps Flint's 10 entries per row.
func capActions(a []action) []action {
	if len(a) > maxItemActions {
		return a[:maxItemActions]
	}
	return a
}

func servicePorts(sv kube.Service) string {
	ports := make([]string, 0, len(sv.Ports))
	for _, p := range sv.Ports {
		ports = append(ports, strconv.Itoa(p.Port))
	}
	return strings.Join(ports, ", ")
}

// limitItems keeps the first limit items, depth first, children included.
func limitItems(list []item, n *int, limit int) []item {
	out := make([]item, 0, len(list))
	for _, it := range list {
		if *n >= limit {
			break
		}
		*n++
		if it.Children != nil {
			it.Children = limitItems(it.Children, n, limit)
		}
		out = append(out, it)
	}
	return out
}

func countItems(list []item) int {
	n := len(list)
	for _, it := range list {
		n += countItems(it.Children)
	}
	return n
}

// boundedView builds the view and keeps its JSON under Flint's 4 MiB per
// message, showing fewer rows when it has to.
func boundedView(s snapshot) (json.RawMessage, error) {
	for {
		data, err := json.Marshal(buildView(s))
		if err != nil {
			return nil, err
		}
		if len(data) <= maxAnswer {
			return data, nil
		}
		if s.itemLimit == 0 {
			s.itemLimit = maxViewItems
		}
		if s.itemLimit <= 1 {
			return nil, fmt.Errorf("the panel's answer is too large (%d MiB)", len(data)>>20)
		}
		s.itemLimit /= 2
	}
}

// Tones, as the panel's former page had them: a severity of
// the theme, or none for "muted".
const (
	toneOK    = "ok"
	toneWarn  = "warn"
	toneBad   = "bad"
	toneMuted = "muted"
)

func severity(tone string) string {
	switch tone {
	case toneOK:
		return "ok"
	case toneWarn:
		return "warning"
	case toneBad:
		return "error"
	}
	return ""
}

var badPodStatus = regexp.MustCompile(`(?i)BackOff|Err|Error|Failed|OOMKilled|Evicted|Invalid`)

func podTone(p kube.Pod) string {
	switch {
	case p.Healthy:
		return toneOK
	case badPodStatus.MatchString(p.Status):
		return toneBad
	case p.Status == "Completed" || p.Status == "Succeeded":
		return toneMuted
	}
	return toneWarn
}

func workloadTone(w kube.Workload) string {
	switch {
	case w.Desired == 0:
		return toneMuted
	case w.Ready >= w.Desired:
		return toneOK
	case w.Ready == 0:
		return toneBad
	}
	return toneWarn
}

func jobTone(status string) string {
	switch {
	case strings.Contains(status, "fail"):
		return toneBad
	case status == "running":
		return toneWarn
	}
	return toneMuted
}

func healthTone(h string) string {
	switch h {
	case kube.HealthOK:
		return toneOK
	case kube.HealthBad:
		return toneBad
	}
	return toneWarn
}

type badgeText struct{ text, tone, title string }

func rolloutBadge(w kube.Workload) badgeText {
	rev := ""
	if w.Revision != "" {
		rev = "rev " + w.Revision
	}
	switch w.Rollout {
	case kube.RolloutComplete:
		if rev != "" {
			return badgeText{rev + " ✓", toneOK, "Rolled out"}
		}
		return badgeText{"✓", toneOK, "Rolled out"}
	case kube.RolloutProgressing:
		return badgeText{"rolling out", toneWarn, orDefault(w.RolloutMessage, "Rollout in progress")}
	case kube.RolloutFailed:
		return badgeText{"failed", toneBad, orDefault(w.RolloutMessage, "Rollout failed")}
	case kube.RolloutPaused:
		return badgeText{"paused", toneWarn, "Rollout paused"}
	case kube.RolloutScaledDown:
		return badgeText{"scaled to 0", toneMuted, "No replicas"}
	}
	return badgeText{cutText(w.Rollout, maxBadgeLen), toneMuted, ""}
}

// soon is when an expiry turns the AWS status to a warning.
const soon = 15 * time.Minute

func profileStatus(p awsprof.Profile, now time.Time) badgeText {
	if t, err := time.Parse(time.RFC3339, p.ExpiresAt); err == nil {
		left := t.Sub(now)
		at := t.Local().Format("2006-01-02 15:04")
		if left <= 0 {
			return badgeText{"expired", toneBad, "since " + at}
		}
		tone := toneOK
		if left < soon {
			tone = toneWarn
		}
		return badgeText{timeLeft(left) + " left", tone, "valid until " + at}
	}
	switch p.Status {
	case awsprof.StatusLoggedOut:
		return badgeText{"logged out", toneBad, "no cached login: log in first"}
	case awsprof.StatusStatic:
		return badgeText{"keys", toneMuted, "long-term access keys, no expiry"}
	}
	if p.Source != "" {
		return badgeText{"—", toneMuted, "uses the credentials of " + p.Source}
	}
	return badgeText{"—", toneMuted, "checked when used"}
}

func timeLeft(d time.Duration) string {
	s := int(d.Round(time.Second) / time.Second)
	if s < 60 {
		return fmt.Sprintf("%ds", s)
	}
	m := s / 60
	if m < 60 {
		return fmt.Sprintf("%dm", m)
	}
	h := m / 60
	if h < 48 {
		return fmt.Sprintf("%dh %02dm", h, m%60)
	}
	return fmt.Sprintf("%dd", h/24)
}

// age is "40s", "12m", "3h", "5d" since an RFC 3339 time.
func age(created string, now time.Time) string {
	t, err := time.Parse(time.RFC3339, created)
	if err != nil {
		return ""
	}
	s := max(0, int(now.Sub(t).Round(time.Second)/time.Second))
	switch {
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return fmt.Sprintf("%dm", s/60)
	case s < 86400:
		return fmt.Sprintf("%dh", s/3600)
	}
	return fmt.Sprintf("%dd", s/86400)
}

// authError: kubectl failures that mean the cluster login (e.g. AWS) expired.
var authError = regexp.MustCompile(`(?i)expired|ExpiredToken|InvalidClientTokenId|Unauthorized|You must be logged in|get-token|credentials|SSO session`)

func isAuthError(s string) bool { return authError.MatchString(s) }

var sourceLabels = map[string]string{"flux": "Flux", "argo": "Argo CD", "helm": "Helm", "label": "label", "workload": ""}

func appSourceLabel(s string) string {
	if l, ok := sourceLabels[s]; ok {
		return l
	}
	return s
}

var revisionRe = regexp.MustCompile(`^(?:(.+)@)?(?:sha1|sha256):([0-9a-f]{7})[0-9a-f]*$`)

func shortRevision(r string) string {
	m := revisionRe.FindStringSubmatch(r)
	switch {
	case m == nil:
		return r
	case m[1] != "":
		return m[1] + "@" + m[2]
	}
	return m[2]
}

// workloadKind is the short kind shown before a workload's details.
func workloadKind(kind string, short bool) string {
	switch kind {
	case "Deployment":
		return "D"
	case "StatefulSet":
		if short {
			return "S"
		}
		return "STS"
	}
	return "DS"
}

func restarts(p kube.Pod) string {
	if p.Restarts == 0 {
		return ""
	}
	return fmt.Sprintf("↺%d", p.Restarts)
}

func plural(n int, word string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, word)
	}
	return fmt.Sprintf("%d %ss", n, word)
}

func nonEmpty(s ...string) []string {
	out := s[:0:0]
	for _, x := range s {
		if x != "" {
			out = append(out, x)
		}
	}
	return out
}

func ifThen(ok bool, s string) string {
	if ok {
		return s
	}
	return ""
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// cutText shortens s to n characters.
func cutText(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
