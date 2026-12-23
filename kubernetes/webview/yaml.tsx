// A tab with one object's YAML, read only: webview/panel.tsx opens it through
// the process (openYaml), which reads the text without a Secret's values.
import { Alert, AlertDescription, flint, IconButton, Spinner, syncFlintTheme, ViewToolbar } from '@flint-ide/ui'
import { Copy, RotateCw } from '@flint-ide/ui/icons'
import { useCallback, useEffect, useMemo, useState } from 'react'
import { createRoot } from 'react-dom/client'
import { hasFlint, req, toast } from './bridge'
import { errorText, shortContext } from './kube'
import type { YamlTab } from './types'
import { yamlTokens } from './yamlTokens'
import './yaml.css'

/** Longer texts are shown without colors. */
const MAX_COLORED = 400_000

function Yaml({ tab }: { tab: YamlTab }) {
  const [text, setText] = useState('')
  const [error, setError] = useState('')
  const [loading, setLoading] = useState(false)

  const load = useCallback(async () => {
    setLoading(true)
    try {
      setText((await req<{ text: string }>('yaml', tab)).text)
      setError('')
    } catch (err) {
      setError(errorText(err))
    } finally {
      setLoading(false)
    }
  }, [tab])
  useEffect(() => void load(), [load])

  const lines = useMemo(() => (text.length > MAX_COLORED ? null : yamlTokens(text.replace(/\n$/, ''))), [text])
  const copy = () => {
    flint().copy(text)
    toast('Copied')
  }

  return (
    <div className="y-view">
      <ViewToolbar>
        <span className="y-title">
          {tab.kind} <b>{tab.name}</b> · {tab.namespace} · {shortContext(tab.context)}
        </span>
        <span className="fui-grow" />
        {loading && <Spinner aria-label="Loading" />}
        <IconButton variant="ghost" size="sm" aria-label="Copy" title="Copy" disabled={!text} onClick={copy}>
          <Copy />
        </IconButton>
        <IconButton variant="ghost" size="sm" aria-label="Refresh" title="Refresh" disabled={loading} onClick={() => void load()}>
          <RotateCw />
        </IconButton>
      </ViewToolbar>
      {error && (
        <Alert variant="negative" className="y-alert">
          <AlertDescription>{error}</AlertDescription>
        </Alert>
      )}
      <div className="y-text" tabIndex={0} role="document" aria-label={`${tab.kind} ${tab.name}`}>
        {lines
          ? lines.map((tokens, i) => (
              <div key={i} className="y-line">
                {tokens.map((t, j) => (
                  <span key={j} className={t.kind && `y-${t.kind}`}>
                    {t.text}
                  </span>
                ))}
              </div>
            ))
          : text && <div className="y-line">{text}</div>}
      </div>
    </div>
  )
}

syncFlintTheme()
const root = document.getElementById('root')
if (root && hasFlint) createRoot(root).render(<Yaml tab={flint().data as YamlTab} />)
