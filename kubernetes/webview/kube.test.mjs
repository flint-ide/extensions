import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import { appKey, cpuText, memoryText, rowKey, usageText } from './kube.ts'
import { yamlTokens } from './yamlTokens.ts'

const Mi = 2 ** 20

describe('usage', () => {
  it('reads like kubectl top', () => {
    assert.deepEqual([212, 999, 1000, 1540, 12400].map(cpuText), ['212m', '999m', '1', '1.5', '12'])
    assert.deepEqual([0, 180 * Mi, 1023 * Mi, 1536 * Mi, 4096 * Mi].map(memoryText), ['0Mi', '180Mi', '1023Mi', '1.5Gi', '4Gi'])
  })
  it('compares with requests and limits', () => {
    const pod = (resources) => ({ resources })
    const used = { namespace: 'shop', pod: 'web', cpu: 212, memory: 240 * Mi }
    const u = usageText(pod({ cpuRequest: 100, cpuLimit: 500, memoryLimit: 256 * Mi }), used)
    assert.equal(u.text, '212m 240Mi')
    assert.equal(u.title, 'CPU 212m (requested 100m, limit 500m)\nMemory 240Mi (limit 256Mi)')
    assert.equal(u.tight, true)
    assert.equal(usageText(pod({ memoryLimit: 512 * Mi }), used).tight, false)
    assert.equal(usageText(pod({}), used).title, 'CPU 212m (no limit)\nMemory 240Mi (no limit)')
  })
})

describe('keys', () => {
  it('differ for the same name in two namespaces', () => {
    assert.notEqual(rowKey('Pod', { namespace: 'shop', name: 'web' }), rowKey('Pod', { namespace: 'billing', name: 'web' }))
    assert.notEqual(appKey({ namespace: 'shop', key: 'helm:web' }), appKey({ namespace: 'billing', key: 'helm:web' }))
  })
})

describe('yamlTokens', () => {
  const text = [
    '# read only',
    'kind: ConfigMap',
    'data:',
    '  app.yaml: |',
    '    feature: true',
    '',
    '    # not a comment',
    '  LOG_LEVEL: debug',
    'metadata:',
    '  labels:',
    '    app.kubernetes.io/name: web',
    '  url: http://example.com:80/x',
    'spec:',
    '  ports:',
    '  - port: 8080',
    '    enabled: true',
    '  args: [ ]',
    '  - "a: b"',
    '  - --flag=1',
  ].join('\n')
  const lines = yamlTokens(text)
  const kinds = (line) => lines[text.split('\n').indexOf(line)].filter((t) => t.text.trim()).map((t) => t.kind)

  it('keeps every character', () => assert.equal(lines.map((l) => l.map((t) => t.text).join('')).join('\n'), text))
  it('colors keys and values', () => {
    assert.deepEqual(kinds('kind: ConfigMap'), ['property', 'punct', 'string'])
    assert.deepEqual(kinds('  - port: 8080'), ['punct', 'property', 'punct', 'number'])
    assert.deepEqual(kinds('    enabled: true'), ['property', 'punct', 'keyword'])
    assert.deepEqual(kinds('    app.kubernetes.io/name: web'), ['property', 'punct', 'string'])
    assert.deepEqual(kinds('  url: http://example.com:80/x'), ['property', 'punct', 'string'])
    assert.deepEqual(kinds('  - "a: b"'), ['punct', 'string'])
    assert.deepEqual(kinds('  - --flag=1'), ['punct', 'string'])
    assert.deepEqual(kinds('# read only'), ['comment'])
  })
  it('reads block scalars as text', () => {
    assert.deepEqual(kinds('    feature: true'), ['string'])
    assert.deepEqual(kinds('    # not a comment'), ['string'])
    assert.deepEqual(kinds('  LOG_LEVEL: debug'), ['property', 'punct', 'string'])
  })
})
