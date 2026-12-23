// Colors for YAML as kubectl prints it: one key or list item per line, block
// scalars after | or >.

export type Token = { readonly kind: '' | 'property' | 'punct' | 'string' | 'number' | 'keyword' | 'comment'; readonly text: string }

const LINE = /^(\s*(?:- )*)(?:("(?:[^"\\]|\\.)*"|[^\s"'#:][^:]*|[^\s"'#:].*?)(:)(?=\s|$))?(.*)$/

function valueKind(value: string): Token['kind'] {
  if (/^\s*#/.test(value)) return 'comment'
  const v = value.trim()
  if (/^(true|false|null|~)$/.test(v)) return 'keyword'
  if (/^[-+]?[\d.]+(e[-+]?\d+)?$/i.test(v)) return 'number'
  return /^([|>][-+\d]*|[[\]{}]+)$/.test(v) ? 'punct' : 'string'
}

/** Each line of text as colored pieces; joined they are the text again. */
export function yamlTokens(text: string): readonly (readonly Token[])[] {
  let block = -1 // the indent of the key a block scalar belongs to, -1 outside one
  return text.split('\n').map((line) => {
    const indent = line.search(/\S/)
    if (block >= 0 && (indent < 0 || indent > block)) return [{ kind: 'string' as const, text: line }]
    block = -1
    const [, lead = '', key, colon, value = ''] = LINE.exec(line) || []
    if (/^\s*[|>][-+\d]*$/.test(value)) block = lead.search(/\S|$/)
    const tokens: Token[] = [
      { kind: 'punct', text: lead },
      { kind: 'property', text: key || '' },
      { kind: 'punct', text: colon || '' },
      { kind: valueKind(value), text: value },
    ]
    return tokens.filter((t) => t.text)
  })
}
