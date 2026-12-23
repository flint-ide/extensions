// The rows' context menus (Flint's KubePanel.tsx and KubeApps.tsx).
import type { Actions } from './actions'
import { resourceRef } from './kube'
import type { App, Config, Ingress, Job, Kustomization, MenuEntry, Pod, Service, Workload } from './types'

type Entries = readonly (MenuEntry | false)[]

type Named = { readonly namespace: string; readonly name: string }

/** What every row offers: kubectl describe in a terminal, the YAML in a tab. */
const inspect = (a: Actions, kind: string, o: Named): Entries => [
  { label: 'Describe', onSelect: () => a.describe(kind, o) },
  { label: 'View YAML', onSelect: () => a.viewYaml(kind, o) },
]

const scaleEntries = (a: Actions, w: Workload, withZero: boolean): Entries => [
  { label: `Scale to ${w.desired + 1}`, onSelect: () => void a.scaleWorkload(w, w.desired + 1) },
  w.desired > 0 && { label: `Scale to ${w.desired - 1}`, onSelect: () => void a.scaleWorkload(w, w.desired - 1) },
  withZero && w.desired > 1 && { label: 'Scale to 0', danger: true, onSelect: () => void a.scaleWorkload(w, 0) },
]

const portForwards = (a: Actions, p: Pod): Entries =>
  (p.ports || []).map((port) => ({ label: `Port Forward :${port}`, onSelect: () => a.portForward('Pod', p, port) }))

export const resourcesWorkloadMenu = (a: Actions, w: Workload): Entries => [
  { label: 'Logs', hint: resourceRef(w.kind, w.name), onSelect: () => a.workloadLogs(w) },
  ...inspect(a, w.kind, w),
  { label: 'Rollout Restart', onSelect: () => void a.restartWorkload(w) },
  ...(w.kind === 'DaemonSet' ? [] : ['separator' as const, ...scaleEntries(a, w, true)]),
]

export function resourcesPodMenu(a: Actions, p: Pod): Entries {
  const containers = p.containers || []
  const shells: Entries =
    containers.length > 1
      ? containers.map((c) => ({ label: `Shell: ${c}`, onSelect: () => a.openShell(p, c) }))
      : [{ label: 'Shell', onSelect: () => a.openShell(p) }]
  return [
    { label: 'Logs', onSelect: () => a.podLogs(p) },
    ...shells,
    ...inspect(a, 'Pod', p),
    ...portForwards(a, p),
    'separator',
    { label: 'Delete Pod', danger: true, onSelect: () => void a.deletePod(p) },
  ]
}

/** withTargets: the Resources view shows where each port goes. */
export const serviceMenu = (a: Actions, s: Service, withTargets: boolean): Entries => [
  ...(s.ports || []).map((port) => ({
    label: `Port Forward :${port.port}`,
    hint: withTargets ? `→ ${port.target}` : undefined,
    onSelect: () => a.portForward('Service', s, port.port),
  })),
  ...inspect(a, 'Service', s),
]

export const jobMenu = (a: Actions, j: Job): Entries => inspect(a, j.kind, j)

export const ingressMenu = (a: Actions, ing: Ingress): Entries => inspect(a, 'Ingress', ing)

/** kind: ConfigMap or Secret. Describe shows a Secret's sizes, YAML hides its values. */
export const configMenu = (a: Actions, kind: string, c: Config): Entries => inspect(a, kind, c)

export const kustomizationMenu = (a: Actions, k: Kustomization): Entries => [
  { label: 'Reconcile', hint: 'flux reconcile --with-source', onSelect: () => a.reconcile(k) },
  { label: 'Describe', onSelect: () => a.describe('kustomizations.kustomize.toolkit.fluxcd.io', k) },
  { label: 'View YAML', onSelect: () => a.viewYaml('Kustomization', k) },
]

export const appWorkloadMenu = (a: Actions, w: Workload, app: App): Entries => [
  ...(app.health !== 'ok' ? [{ label: 'Diagnose with AI', hint: 'agent chat', onSelect: () => void a.diagnose(app) }, 'separator' as const] : []),
  { label: 'Rollout Status', hint: 'kubectl rollout status', onSelect: () => a.rolloutStatus(w) },
  { label: 'Rollout History', onSelect: () => a.rolloutHistory(w) },
  { label: 'Logs', onSelect: () => a.workloadLogs(w) },
  ...inspect(a, w.kind, w),
  'separator',
  { label: 'Rollout Restart', onSelect: () => void a.restartWorkload(w) },
  { label: 'Undo Rollout', hint: 'previous revision', danger: true, onSelect: () => void a.undoRollout(w) },
  ...(w.kind === 'DaemonSet' ? [] : scaleEntries(a, w, false)),
]

export const appPodMenu = (a: Actions, p: Pod): Entries => [
  { label: 'Logs', onSelect: () => a.podLogs(p) },
  { label: 'Shell', onSelect: () => a.openShell(p) },
  ...inspect(a, 'Pod', p),
  ...portForwards(a, p),
  'separator',
  { label: 'Delete Pod', danger: true, onSelect: () => void a.deletePod(p) },
]
