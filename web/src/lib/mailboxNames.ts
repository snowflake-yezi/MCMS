export type ImportMode = 'single' | 'pairs' | 'cross'
export type ImportRow = { line: number; a: string; b: string }

const headers = new Set(['英文', '数字', '英文名', '姓名', '名称', '前缀', '邮箱前缀', '邮箱名', '账号', '用户名', '后缀', '编号', 'name', 'username', 'prefix', 'suffix', 'number', 'localpart', 'local_part'])
export function detectHeader(rows: ImportRow[]) {
  const first = rows[0]
  return !!first && headers.has(first.a.toLowerCase()) && (!first.b || headers.has(first.b.toLowerCase()))
}

export function generateNames(rows: ImportRow[], mode: ImportMode, skipFirst: boolean, prefix: string, separator: string) {
  const source = skipFirst ? rows.slice(1) : rows
  if (!source.length) throw new Error(skipFirst && rows.length === 1
    ? '文件里只有表头，请从第 2 行填写数据，保存后重新选择文件。'
    : '没有可用数据，请检查表头和工作表。')
  if (!/^[a-z0-9]{0,16}$/.test(prefix)) throw new Error('前缀最多 16 位，只能包含小写英文字母或数字。')
  const names = new Set<string>()
  const left = new Set<string>()
  const right = new Set<string>()
  let repeated = 0
  const add = (value: string, line?: number) => {
    const name = prefix + value
    if (!/^[a-z0-9][a-z0-9._+-]{0,63}$/.test(name) || name.includes('..') || name.endsWith('.')) {
      throw new Error((line ? '第 ' + line + ' 行' : '组合后') + '的邮箱名无效。名称须以字母或数字开头，最长 64 位，不能含连续点或以点结尾。')
    }
    if (names.has(name)) repeated++
    names.add(name)
  }
  for (const row of source) {
    const a = row.a.toLowerCase()
    const b = mode === 'single' ? '' : row.b.toLowerCase()
    if (!/^[a-z0-9._+-]*$/.test(a) || !/^[a-z0-9._+-]*$/.test(b)) {
      throw new Error('第 ' + row.line + ' 行有非法字符。只填写 @ 前面的部分，支持字母、数字及 . _ + -。')
    }
    if (mode === 'cross') {
      if (a) {
        if (left.has(a)) repeated++
        left.add(a)
      }
      if (b) {
        if (right.has(b)) repeated++
        right.add(b)
      }
    } else {
      if (!a || (mode === 'pairs' && !b)) throw new Error('第 ' + row.line + ' 行缺少' + (!a ? ' A ' : ' B ') + '列，请补齐或更换生成方式。')
      add(mode === 'single' ? a : a + separator + b, row.line)
    }
  }
  if (mode === 'cross') {
    if (!left.size || !right.size) throw new Error('交叉组合需要 A、B 两列都有数据。')
    if (left.size * right.size > 250000) throw new Error('交叉组合超过 25 万个，请拆分文件后导入。')
    for (const a of left) for (const b of right) add(a + separator + b)
  }
  return { names: Array.from(names), repeated, left: left.size, right: right.size }
}
