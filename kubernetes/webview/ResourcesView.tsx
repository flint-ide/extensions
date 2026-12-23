// The Resources view: workloads, pods, services, jobs, ConfigMaps and Secrets
// (names of keys only), filtered by the query.
import type { ReactNode } from 'react'
import type { Actions } from './actions'
import { ALL, age, matches, plural, podTone, rowKey, usageText, workloadKind, workloadTone } from './kube'
import { configMenu, jobMenu, resourcesPodMenu, resourcesWorkloadMenu, serviceMenu } from './menus'
import type { State } from './store'
import { Dot, Hint, Kind, Name, Ns, Row, Rows, Section, Status, UsageText } from './Tree'
import { Notice } from './Notices'
import type { Config, Job, Overview, Pod, Service, Workload } from './types'

type Props = { readonly ov: Overview; readonly state: State; readonly actions: Actions; readonly onToggle: (key: string) => void }

const jobTone = (status: string) => (/fail/.test(status) ? 'bad' : status === 'running' ? 'warn' : 'muted')

export function ResourcesView({ ov, state, actions: a, onToggle }: Props) {
  const q = state.query
  // Rows of several namespaces say theirs.
  const ns = (o: { readonly namespace: string }) => state.namespace === ALL && <Ns>{o.namespace}</Ns>
  const workloads = (ov.workloads || []).filter((w) => matches(q, w.name, w.kind, w.namespace))
  const pods = (ov.pods || []).filter((p) => matches(q, p.name, p.status, p.owner, p.namespace))
  const services = (ov.services || []).filter((s) => matches(q, s.name, s.type, s.namespace))
  const jobs = (ov.jobs || []).filter((j) => matches(q, j.name, j.status, j.namespace))
  const configs = (list: readonly Config[] | null | undefined) => (list || []).filter((c) => matches(q, c.name, c.type, c.namespace, ...(c.keys || [])))
  const configMaps = configs(state.configs?.configMaps)
  const secrets = configs(state.configs?.secrets)
  const open = (key: string) => !state.closed.has(key)
  function section<T>(key: string, title: string, items: readonly T[], row: (item: T) => ReactNode) {
    return (
      <Section title={title} count={items.length} open={open(key)} onToggle={() => onToggle(key)}>
        <Rows items={items}>{row}</Rows>
      </Section>
    )
  }
  const empty = workloads.length + pods.length + services.length + jobs.length + configMaps.length + secrets.length === 0

  return (
    <>
      {section('workloads', 'Workloads', workloads, (w) => <WorkloadRow key={rowKey(w.kind, w)} w={w} ns={ns(w)} state={state} a={a} />)}
      {section('pods', 'Pods', pods, (p) => <PodRow key={rowKey('Pod', p)} p={p} ns={ns(p)} state={state} a={a} />)}
      {section('services', 'Services', services, (s) => <ServiceRow key={rowKey('Service', s)} s={s} ns={ns(s)} a={a} />)}
      {section('jobs', 'Jobs', jobs, (j) => <JobRow key={rowKey(j.kind, j)} j={j} ns={ns(j)} now={state.now} a={a} />)}
      {section('configmaps', 'ConfigMaps', configMaps, (c) => <ConfigRow key={rowKey('ConfigMap', c)} kind="ConfigMap" c={c} ns={ns(c)} a={a} />)}
      {section('secrets', 'Secrets', secrets, (c) => <ConfigRow key={rowKey('Secret', c)} kind="Secret" c={c} ns={ns(c)} a={a} />)}
      {!state.error && empty && <Notice>{q ? 'Nothing matches.' : `${state.namespace === ALL ? 'The cluster' : `Namespace ${state.namespace}`} is empty.`}</Notice>}
    </>
  )
}

/** ns: the row's namespace, when rows of several are shown. */
type RowProps = { readonly ns: ReactNode; readonly a: Actions }

function WorkloadRow({ w, ns, state, a }: RowProps & { w: Workload; state: State }) {
  return (
    <Row
      depth={1}
      menu={resourcesWorkloadMenu(a, w)}
      onDoubleClick={() => a.workloadLogs(w)}
      title={`${w.kind} ${w.name}\n${w.ready}/${w.desired} ready, ${w.updated} updated\nDouble-click: logs`}
    >
      <Kind>{workloadKind(w.kind, true)}</Kind>
      <Name>{w.name}</Name>
      {ns}
      <Hint>{age(w.created, state.now)}</Hint>
      <Status tone={workloadTone(w)} busy={state.busy.has(rowKey(w.kind, w))}>{`${w.ready}/${w.desired}`}</Status>
    </Row>
  )
}

function PodRow({ p, ns, state, a }: RowProps & { p: Pod; state: State }) {
  const tone = podTone(p)
  const used = state.usage.get(`${p.namespace}/${p.name}`)
  const usage = used && usageText(p, used)
  return (
    <Row
      depth={1}
      menu={resourcesPodMenu(a, p)}
      onDoubleClick={() => a.podLogs(p)}
      title={`${p.name}\n${p.status}, ${p.ready}/${p.total} ready, ${p.restarts} restarts${p.node ? `\nnode ${p.node}` : ''}${usage ? `\n${usage.title}` : ''}\nDouble-click: logs`}
    >
      <Dot tone={tone} />
      <Name>{p.name}</Name>
      {ns}
      <Hint>{[p.restarts ? `↺${p.restarts}` : '', age(p.created, state.now)].filter(Boolean).join(' ')}</Hint>
      {usage && <UsageText tight={usage.tight}>{usage.text}</UsageText>}
      <Status tone={tone} busy={state.busy.has(rowKey('Pod', p))}>{p.status === 'Running' ? `${p.ready}/${p.total}` : p.status}</Status>
    </Row>
  )
}

function ServiceRow({ s, ns, a }: RowProps & { s: Service }) {
  const ports = s.ports || []
  return (
    <Row depth={1} menu={serviceMenu(a, s, true)} title={`${s.type} ${s.clusterIP}\n${ports.map((p) => `${p.port} → ${p.target}/${p.protocol}`).join('\n')}`}>
      <Kind>SVC</Kind>
      <Name>{s.name}</Name>
      {ns}
      <Hint>{ports.map((p) => p.port).join(', ')}</Hint>
      <Status tone="muted">{s.type}</Status>
    </Row>
  )
}

function JobRow({ j, ns, now, a }: RowProps & { j: Job; now: number }) {
  return (
    <Row depth={1} menu={jobMenu(a, j)} title={j.schedule ? `schedule ${j.schedule}` : j.name}>
      <Kind>{j.kind === 'CronJob' ? 'CJ' : 'J'}</Kind>
      <Name>{j.name}</Name>
      {ns}
      <Hint>{j.schedule || age(j.created, now)}</Hint>
      <Status tone={jobTone(j.status)}>{j.status}</Status>
    </Row>
  )
}

/** A ConfigMap or a Secret with the names of its keys. */
function ConfigRow({ kind, c, ns, a }: RowProps & { kind: 'ConfigMap' | 'Secret'; c: Config }) {
  const keys = c.keys || []
  return (
    <Row depth={1} menu={configMenu(a, kind, c)} onDoubleClick={() => a.viewYaml(kind, c)} title={[`${kind} ${c.name}`, c.type, ...keys, 'Double-click: YAML'].filter(Boolean).join('\n')}>
      <Kind>{kind === 'Secret' ? 'SEC' : 'CM'}</Kind>
      <Name>{c.name}</Name>
      {ns}
      <Hint>{keys.join(', ')}</Hint>
      <Status tone="muted">{c.type && c.type !== 'Opaque' ? c.type.replace(/^kubernetes\.io\//, '') : plural(keys.length, 'key')}</Status>
    </Row>
  )
}
