// A namespace where nothing runs: says so and offers the others. A context
// without a namespace of its own opens in "default", which is often empty while
// the apps run elsewhere.
import { Notice } from './Notices'
import { ALL, otherNamespaces } from './kube'
import type { Kube, State } from './store'
import { Name, Row } from './Tree'
import type { Overview } from './types'

const MAX_SHOWN = 12

export const isQuiet = (ov: Overview): boolean => !ov.workloads?.length && !ov.pods?.length && !ov.jobs?.length

/** Whether a quiet namespace still has something to list: the API server's own service doesn't count. */
export const hasRows = (ov: Overview): boolean =>
  !!ov.ingresses?.length || (ov.services || []).some((s) => s.namespace !== 'default' || s.name !== 'kubernetes')

export function QuietNamespace({ state, kube }: { state: State; kube: Kube }) {
  if (state.namespace === ALL) return <Notice>Nothing runs in this cluster.</Notice>
  const others = otherNamespaces(state.namespaces, state.namespace)
  const more = others.length - MAX_SHOWN
  return (
    <>
      <Notice>
        {`Nothing runs in ${state.namespace}.${others.length ? ' Show another namespace:' : ''}`}
      </Notice>
      {others.slice(0, MAX_SHOWN).map((ns) => (
        <Row key={ns} depth={1} onClick={() => kube.selectNamespace(ns)} title={`Show ${ns}`}>
          <Name>{ns}</Name>
        </Row>
      ))}
      {more > 0 && <Notice>{`${more} more in the namespace list above.`}</Notice>}
    </>
  )
}
