// What the rows do: requests to the process, confirmed first where they hurt.
// Each names the namespace of its own row, also when all namespaces are shown.
import { useMemo } from 'react'
import { req, toast } from './bridge'
import { useConfirm } from './Confirm'
import { ALL, appKey, errorText, resourceRef, rowKey, shortContext } from './kube'
import type { Kube, State } from './store'
import type { App, Kustomization, Pod, Service, Workload } from './types'

type Named = { readonly namespace: string; readonly name: string }

export function useActions(kube: Kube) {
  const confirm = useConfirm()
  return useMemo(() => {
    const { act, openTab } = kube
    const context = () => kube.current().context
    /** "web in shop (prod)": what a confirmation is about. */
    const place = (o: Named) => `${o.name} in ${o.namespace} (${shortContext(context())})`

    const openLogs = (o: Named, target: string) => openTab('logs', { namespace: o.namespace, target })
    const openShell = (p: Pod, container?: string) => openTab('exec', { namespace: p.namespace, pod: p.name, container: container || '' })
    const describe = (kind: string, o: Named) => openTab('describe', { namespace: o.namespace, kind, name: o.name })
    const viewYaml = (kind: string, o: Named) => openTab('openYaml', { namespace: o.namespace, kind, name: o.name })
    const portForward = (kind: string, o: Pod | Service, port: number) => openTab('portForward', { namespace: o.namespace, target: resourceRef(kind, o.name), port })
    const rolloutStatus = (w: Workload) => openTab('rolloutStatus', { namespace: w.namespace, kind: w.kind, name: w.name })
    const rolloutHistory = (w: Workload) => openTab('rolloutHistory', { namespace: w.namespace, kind: w.kind, name: w.name })
    // All namespaces: the shell starts in the context's own.
    const contextTerminal = ({ namespace }: State) => openTab('shell', { namespace: namespace === ALL ? '' : namespace })
    // reconcile: the namespace is the Kustomization's own (often flux-system).
    const reconcile = (k: Kustomization) => openTab('reconcile', { namespace: k.namespace, name: k.name })

    /** Runs a request on one object, after a question if there is one, in the context asked about; its row is busy meanwhile. */
    const run = async (method: string, kind: string, o: Named, done: string, ask?: readonly [question: string, yes: string, danger?: boolean] | null, more: object = {}) => {
      const params = { context: context(), namespace: o.namespace, kind, name: o.name, ...more }
      if (ask && !(await confirm(...ask))) return
      await act(rowKey(kind, o), method, params, done)
    }

    const restartWorkload = (w: Workload) => run('restart', w.kind, w, `Restarting ${w.name}`, [`Restart all pods of ${w.kind} ${place(w)}?`, 'Restart'])
    const scaleWorkload = (w: Workload, replicas: number) =>
      run('scale', w.kind, w, `${w.name} scaled to ${replicas}`, replicas === 0 ? [`Scale ${place(w)} to 0? All its pods stop.`, 'Scale to 0', true] : null, { replicas })
    const deletePod = (p: Pod) =>
      run('deletePod', 'Pod', p, `Deleting ${p.name}`, [`Delete pod ${place(p)}?${p.owner ? ` ${p.owner} starts a new one.` : ''}`, 'Delete', true])
    const undoRollout = (w: Workload) => {
      const from = w.revision ? ` from revision ${w.revision}` : ''
      return run('undo', w.kind, w, `Rolling back ${w.name}`, [`Roll ${w.kind} ${place(w)} back${from} to the previous revision?`, 'Undo Rollout', true])
    }

    /** Gathers the app's state and failing pods' logs (redacted by the process) into the agent chat's draft. */
    const diagnose = async (app: App) => {
      const key = `app:${appKey(app)}`
      kube.setBusy(key, true)
      try {
        await req('diagnose', { context: context(), namespace: app.namespace, app: app.key, name: app.name })
        toast('Diagnosis ready in the agent chat — review it and press Enter to send')
      } catch (err) {
        toast(errorText(err), 'error')
      } finally {
        kube.setBusy(key, false)
      }
    }

    return {
      openShell, describe, viewYaml, portForward, rolloutStatus, rolloutHistory, contextTerminal, reconcile,
      restartWorkload, scaleWorkload, deletePod, undoRollout, diagnose,
      workloadLogs: (w: Workload) => openLogs(w, resourceRef(w.kind, w.name)),
      podLogs: (p: Pod) => openLogs(p, `pod/${p.name}`),
    }
  }, [kube, confirm])
}

export type Actions = ReturnType<typeof useActions>
